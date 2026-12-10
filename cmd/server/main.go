package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/ai"
	"storestore/internal/api"
	"storestore/internal/config"
	"storestore/internal/crypto"
	"storestore/internal/dashboard"
	"storestore/internal/db"
	"storestore/internal/integrations"
	appmw "storestore/internal/middleware"
	"storestore/internal/storage"
	"storestore/internal/storefront"
	"storestore/internal/tracking"
	"storestore/internal/worker"
	dashboardassets "storestore/web/dashboard"
)

const healthzPayload = `{"status":"ok"}`

func main() {
	healthcheck := flag.Bool("healthcheck", false, "probe local /healthz endpoint and exit")
	migrateOnly := flag.Bool("migrate", false, "apply pending database migrations and exit")
	flag.Parse()

	if *healthcheck {
		if err := runHealthcheck(); err != nil {
			fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	bootLogger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(bootLogger)

	if *migrateOnly {
		if err := runMigrateOnly(context.Background(), bootLogger); err != nil {
			slog.Error("database migration failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
		return
	}

	if err := run(context.Background()); err != nil {
		slog.Error("server exited with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func runHealthcheck() error {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}

func runMigrateOnly(parentCtx context.Context, logger *slog.Logger) error {
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	ctx, stop := signal.NotifyContext(parentCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := newDBPool(ctx, config.DBConfig{
		URL:             dbURL,
		MaxConns:        2,
		MinConns:        1,
		MaxConnLifetime: 5 * time.Minute,
		MaxConnIdleTime: time.Minute,
		ConnectTimeout:  30 * time.Second,
	}, logger)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer pool.Close()

	applied, err := db.RunMigrations(ctx, pool, logger)
	if err != nil {
		return err
	}
	logger.Info("database migrations complete", slog.Int("applied", applied))
	return nil
}

func run(parentCtx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.Server.SlogLevel(),
	}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(parentCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := newDBPool(ctx, cfg.DB, logger)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer pool.Close()

	if cfg.DB.AutoMigrate {
		applied, migErr := db.RunMigrations(ctx, pool, logger)
		if migErr != nil {
			return fmt.Errorf("run database migrations: %w", migErr)
		}
		if applied > 0 {
			logger.Info("database migrations applied on startup", slog.Int("applied", applied))
		}
	}

	jwtMgr, err := appmw.NewJWTManager(cfg.Auth.JWTSecret, cfg.Auth.SessionTTL, appmw.DefaultJWTIssuer)
	if err != nil {
		return fmt.Errorf("initialize jwt manager: %w", err)
	}

	cookieCfg := appmw.DefaultCookieConfig(cfg.Auth.SessionTTL)
	cookieCfg.Secure = cfg.Auth.CookieSecure
	authHandler := api.NewAuthHandler(api.NewPGXAuthStore(pool), jwtMgr, cookieCfg, logger)

	tenantResolver := appmw.NewPGXTenantResolver(pool)
	tenantCache := appmw.NewTenantLRUCache(appmw.MaxTenantCacheBytes, appmw.DefaultTenantCacheTTL)
	tenantMW := appmw.TenantMiddleware(appmw.TenantMiddlewareConfig{
		BaseDomain: cfg.Server.BaseDomain,
		Resolver:   tenantResolver,
		Cache:      tenantCache,
		Logger:     logger,
	})
	tenantSlugMW := appmw.TenantFromSlugMiddleware(appmw.TenantMiddlewareConfig{
		Resolver: tenantResolver,
		Cache:    tenantCache,
		Logger:   logger,
	})
	authMW := appmw.RequireAuth(jwtMgr, cookieCfg.Name, logger)
	storefrontHandler := storefront.NewHandler(storefront.HandlerConfig{
		Store:            storefront.NewPGXPageStore(pool),
		StylesheetURL:    "/assets/storefront.css",
		TurnstileSiteKey: cfg.Cloudflare.TurnstileSiteKey,
		Logger:           logger,
	})

	var turnstileVerifier api.TurnstileVerifier
	enforceTurnstile := cfg.Cloudflare.TurnstileSecretKey != ""
	if enforceTurnstile {
		turnstileVerifier = api.NewCloudflareTurnstileVerifier(cfg.Cloudflare.TurnstileSecretKey)
	}
	publicOrdersHandler := api.NewPublicOrdersHandler(api.PublicOrdersHandlerConfig{
		Store:            api.NewPGXPublicOrderStore(pool),
		Turnstile:        turnstileVerifier,
		EnforceTurnstile: enforceTurnstile,
		Logger:           logger,
	})
	trackingBeaconHandler := api.NewTrackingBeaconHandler(api.TrackingBeaconHandlerConfig{
		Store:  api.NewPGXBeaconEventStore(pool),
		Logger: logger,
	})

	secretCipher, err := crypto.NewAESGCM(cfg.EncryptionKey)
	if err != nil {
		return fmt.Errorf("initialize aes-256-gcm cipher: %w", err)
	}

	outboxWorker := worker.NewOutboxWorker(worker.OutboxWorkerConfig{
		Store:           worker.NewPGXOutboxStore(pool),
		Logger:          logger,
		ShutdownTimeout: cfg.Server.ShutdownTimeout,
	})
	trackingHandler := worker.NewTrackingOutboxHandler(
		worker.NewPGXStoreTrackingConfigLoader(pool, secretCipher),
		tracking.NewMetaCAPIClient(tracking.MetaCAPIClientConfig{}),
		tracking.NewTikTokEventsClient(tracking.TikTokEventsClientConfig{}),
		logger,
	)
	outboxWorker.Register(tracking.OutboxEventTrackingBeacon, trackingHandler)
	outboxWorker.Register(tracking.OutboxEventTrackingPurchase, trackingHandler)

	yalidineHandler := integrations.NewYalidineOutboxHandler(
		integrations.NewPGXYalidineStore(pool, secretCipher),
		integrations.NewYalidineClient(integrations.YalidineClientConfig{}),
		logger,
	)
	outboxWorker.Register(integrations.OutboxEventYalidineCreateParcel, yalidineHandler)

	gsheetsHandler := integrations.NewGSheetsOutboxHandler(
		integrations.NewPGXGSheetsStore(pool, secretCipher),
		integrations.NewGSheetsClient(integrations.GSheetsClientConfig{}),
		logger,
	)
	outboxWorker.Register(integrations.OutboxEventGSheetsAppendOrder, gsheetsHandler)

	ordersExportHandler := integrations.NewOrdersCSVExportHandler(
		integrations.NewPGXOrdersExportStore(pool),
		logger,
	)

	aiGenerator := ai.NewGenerator(ai.GeneratorConfig{
		APIKey:  cfg.Gemini.APIKey,
		Model:   cfg.Gemini.Model,
		Timeout: cfg.Gemini.Timeout,
		Logger:  logger,
	})
	aiGenerateHandler := api.NewAIGenerateHandler(api.AIGenerateHandlerConfig{
		Credits:   api.NewPGXAICreditsStore(pool),
		Generator: aiGenerator,
		Logger:    logger,
	})

	var (
		uploadSigner   api.UploadSigner
		receiptStorage api.ReceiptStorage
		localStorage   *storage.LocalStorage
	)
	switch cfg.Storage.Driver {
	case config.StorageDriverLocal:
		ls, lsErr := storage.NewLocalStorage(storage.LocalStorageConfig{
			BaseDir:       cfg.Storage.LocalDir,
			PublicBaseURL: cfg.Storage.LocalPublicBaseURL,
			SigningKey:    cfg.EncryptionKey,
			Logger:        logger,
		})
		if lsErr != nil {
			return fmt.Errorf("initialize local disk storage: %w", lsErr)
		}
		localStorage = ls
		uploadSigner = ls
		receiptStorage = ls
		logger.Info("media storage initialized",
			slog.String("driver", config.StorageDriverLocal),
			slog.String("dir", cfg.Storage.LocalDir),
			slog.String("public_base_url", cfg.Storage.LocalPublicBaseURL),
		)
	default:
		if signer, r2Err := storage.NewR2Signer(storage.R2Config{
			AccountID:       cfg.R2.AccountID,
			AccessKeyID:     cfg.R2.AccessKeyID,
			SecretAccessKey: cfg.R2.SecretAccessKey,
			Bucket:          cfg.R2.Bucket,
			PublicBaseURL:   cfg.R2.PublicBaseURL,
		}); r2Err == nil {
			uploadSigner = signer
			receiptStorage = signer
			logger.Info("media storage initialized",
				slog.String("driver", config.StorageDriverR2),
				slog.String("bucket", cfg.R2.Bucket),
			)
		} else if !errors.Is(r2Err, storage.ErrR2NotConfigured) {
			return fmt.Errorf("initialize cloudflare r2 signer: %w", r2Err)
		}
	}

	var cfPurger api.PageCachePurger
	if purger, cfErr := storage.NewCloudflarePurger(storage.CloudflarePurgerConfig{
		APIToken: cfg.Cloudflare.APIToken,
		ZoneID:   cfg.Cloudflare.ZoneID,
	}); cfErr == nil {
		cfPurger = purger
	} else if !errors.Is(cfErr, storage.ErrCloudflareNotConfigured) {
		return fmt.Errorf("initialize cloudflare cache purger: %w", cfErr)
	}

	dashboardAPIHandler := api.NewDashboardHandler(api.DashboardHandlerConfig{
		Store:       api.NewPGXDashboardStore(pool, secretCipher),
		R2Signer:    uploadSigner,
		CachePurger: cfPurger,
		BaseDomain:  cfg.Server.BaseDomain,
		Cookie:      cookieCfg,
		Logger:      logger,
	})

	var chargilyClient *integrations.ChargilyClient
	if client, chErr := integrations.NewChargilyClient(integrations.ChargilyClientConfig{
		APIKey:        cfg.Chargily.APIKey,
		SecretKey:     cfg.Chargily.SecretKey,
		Mode:          cfg.Chargily.Mode,
		WebhookSecret: cfg.Chargily.WebhookSecret,
	}); chErr == nil {
		chargilyClient = client
	} else if !errors.Is(chErr, integrations.ErrChargilyNotConfigured) {
		return fmt.Errorf("initialize chargily client: %w", chErr)
	}

	var telegramClient *integrations.TelegramBotClient
	if client, tgErr := integrations.NewTelegramBotClient(integrations.TelegramBotConfig{
		BotToken:      cfg.Telegram.BotToken,
		AdminChatID:   cfg.Telegram.AdminChatID,
		WebhookSecret: cfg.Telegram.WebhookSecret,
	}); tgErr == nil {
		telegramClient = client
	} else if !errors.Is(tgErr, integrations.ErrTelegramNotConfigured) {
		return fmt.Errorf("initialize telegram admin bot client: %w", tgErr)
	}

	billingHandler := api.NewBillingHandler(api.BillingHandlerConfig{
		Store:    api.NewPGXBillingStore(pool),
		Chargily: chargilyClient,
		Storage:  receiptStorage,
		Telegram: telegramClient,
		BaseURL:  cfg.Server.BaseURL,
		Logger:   logger,
	})

	distFS, err := dashboardassets.DistFS()
	if err != nil {
		return fmt.Errorf("load embedded dashboard spa: %w", err)
	}
	dashboardSPAHandler := dashboard.NewHandler(distFS, logger)

	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		if err := outboxWorker.Run(workerCtx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("outbox worker exited with error", slog.String("error", err.Error()))
		}
	}()

	router := newRouter(logger, routerDeps{
		authHandler:           authHandler,
		dashboardAPIHandler:   dashboardAPIHandler,
		dashboardSPAHandler:   dashboardSPAHandler,
		billingHandler:        billingHandler,
		localStorage:          localStorage,
		storefrontHandler:     storefrontHandler,
		publicOrdersHandler:   publicOrdersHandler,
		trackingBeaconHandler: trackingBeaconHandler,
		ordersExportHandler:   ordersExportHandler,
		aiGenerateHandler:     aiGenerateHandler,
		tenantMiddleware:      tenantMW,
		tenantSlugMiddleware:  tenantSlugMW,
		authMiddleware:        authMW,
	})

	srv := &http.Server{
		Addr:              cfg.Server.Addr(),
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.Server.ReadTimeout,
		WriteTimeout:      cfg.Server.WriteTimeout,
		IdleTimeout:       cfg.Server.IdleTimeout,
		MaxHeaderBytes:    1 << 20, // 1 MiB
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server starting",
			slog.String("addr", srv.Addr),
			slog.String("env", cfg.Server.Env),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("listen and serve: %w", err)
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		workerCancel()
		<-workerDone
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining connections",
			slog.Duration("timeout", cfg.Server.ShutdownTimeout),
		)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		workerCancel()
		<-workerDone
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	workerCancel()
	<-workerDone

	logger.Info("http server stopped cleanly")
	return nil
}

func newDBPool(ctx context.Context, cfg config.DBConfig, logger *slog.Logger) (*pgxpool.Pool, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	poolCfg.MaxConns = cfg.MaxConns
	poolCfg.MinConns = cfg.MinConns
	poolCfg.MaxConnLifetime = cfg.MaxConnLifetime
	poolCfg.MaxConnIdleTime = cfg.MaxConnIdleTime

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}

	connectTimeout := cfg.ConnectTimeout
	if connectTimeout <= 0 {
		connectTimeout = 30 * time.Second
	}
	deadline := time.Now().Add(connectTimeout)
	backoff := 500 * time.Millisecond

	var lastErr error
	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		lastErr = pool.Ping(pingCtx)
		cancel()
		if lastErr == nil {
			return pool, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			pool.Close()
			return nil, fmt.Errorf("ping database after %d attempts: %w", attempt, lastErr)
		}
		if logger != nil {
			logger.Warn("waiting for postgres to become ready",
				slog.Int("attempt", attempt),
				slog.Duration("retry_in", backoff),
				slog.String("error", lastErr.Error()),
			)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			pool.Close()
			return nil, fmt.Errorf("ping database cancelled: %w", ctx.Err())
		case <-timer.C:
		}
		if backoff < 2*time.Second {
			backoff *= 2
			if backoff > 2*time.Second {
				backoff = 2 * time.Second
			}
		}
	}
}

type routerDeps struct {
	authHandler           *api.AuthHandler
	dashboardAPIHandler   *api.DashboardHandler
	dashboardSPAHandler   *dashboard.Handler
	billingHandler        *api.BillingHandler
	localStorage          *storage.LocalStorage
	storefrontHandler     *storefront.Handler
	publicOrdersHandler   *api.PublicOrdersHandler
	trackingBeaconHandler *api.TrackingBeaconHandler
	ordersExportHandler   *integrations.OrdersCSVExportHandler
	aiGenerateHandler     *api.AIGenerateHandler
	tenantMiddleware      func(http.Handler) http.Handler
	tenantSlugMiddleware  func(http.Handler) http.Handler
	authMiddleware        func(http.Handler) http.Handler
}

func newRouter(logger *slog.Logger, deps ...routerDeps) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(slogRequestLogger(logger))
	r.Use(middleware.Recoverer)

	r.Get("/healthz", handleHealthz)

	var d routerDeps
	if len(deps) > 0 {
		d = deps[0]
	}

	if d.authHandler != nil {
		d.authHandler.Mount(r)
	}
	if d.dashboardAPIHandler != nil {
		d.dashboardAPIHandler.MountPublic(r)
	}
	if d.billingHandler != nil {
		d.billingHandler.MountWebhooks(r)
	}
	if d.localStorage != nil {
		d.localStorage.Mount(r)
	}

	if d.dashboardSPAHandler != nil {
		d.dashboardSPAHandler.Mount(r)
	}

	if d.ordersExportHandler != nil || d.aiGenerateHandler != nil || d.dashboardAPIHandler != nil || d.billingHandler != nil {
		r.Group(func(authed chi.Router) {
			if d.authMiddleware != nil {
				authed.Use(d.authMiddleware)
			}
			if d.dashboardAPIHandler != nil {
				d.dashboardAPIHandler.Mount(authed)
			}
			if d.billingHandler != nil {
				d.billingHandler.Mount(authed)
			}
			if d.ordersExportHandler != nil {
				d.ordersExportHandler.Mount(authed)
			}
			if d.aiGenerateHandler != nil {
				d.aiGenerateHandler.Mount(authed)
			}
		})
	}

	if d.storefrontHandler != nil {
		// Global cacheable storefront assets (/data/dz-geo-v1.json, /assets/cod-checkout.js, /assets/storefront.css).
		d.storefrontHandler.MountAssets(r)

		// Dashboard iframe live preview (authenticated seller session).
		r.Group(func(pr chi.Router) {
			if d.authMiddleware != nil {
				pr.Use(d.authMiddleware)
			}
			d.storefrontHandler.MountPreview(pr)
		})

		// Single-domain path-based storefront (/s/{slug}), tracking beacon (/s/{slug}/e) & public COD orders (/s/{slug}/api/public/orders).
		r.Route("/s/{slug}", func(slugPub chi.Router) {
			if d.tenantSlugMiddleware != nil {
				slugPub.Use(d.tenantSlugMiddleware)
			}
			d.storefrontHandler.MountPublic(slugPub)
			if d.publicOrdersHandler != nil {
				d.publicOrdersHandler.Mount(slugPub)
			}
			if d.trackingBeaconHandler != nil {
				d.trackingBeaconHandler.Mount(slugPub)
			}
		})

		// Public SSR storefront, tracking beacon (POST /e) & public COD orders API (tenant resolved from Host subdomain).
		r.Group(func(pub chi.Router) {
			if d.tenantMiddleware != nil {
				pub.Use(d.tenantMiddleware)
			}
			d.storefrontHandler.MountPublic(pub)
			if d.publicOrdersHandler != nil {
				d.publicOrdersHandler.Mount(pub)
			}
			if d.trackingBeaconHandler != nil {
				d.trackingBeaconHandler.Mount(pub)
			}
		})
	} else if d.publicOrdersHandler != nil || d.trackingBeaconHandler != nil {
		r.Group(func(pub chi.Router) {
			if d.tenantMiddleware != nil {
				pub.Use(d.tenantMiddleware)
			}
			if d.publicOrdersHandler != nil {
				d.publicOrdersHandler.Mount(pub)
			}
			if d.trackingBeaconHandler != nil {
				d.trackingBeaconHandler.Mount(pub)
			}
		})
	}

	return r
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(healthzPayload))
}

func slogRequestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

			next.ServeHTTP(ww, r)

			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}

			logger.InfoContext(r.Context(), "http request",
				slog.String("request_id", middleware.GetReqID(r.Context())),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", status),
				slog.Int("bytes", ww.BytesWritten()),
				slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			)
		})
	}
}
