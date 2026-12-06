package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/crypto"
	"storestore/internal/db"
	"storestore/internal/tracking"
)

// StoreTrackingConfigLoader loads decrypted tracking credentials and FX settings for a store.
type StoreTrackingConfigLoader interface {
	LoadStoreTrackingConfig(ctx context.Context, tenantID, storeID string) (tracking.StoreTrackingConfig, error)
}

// TrackingSender is satisfied by *tracking.MetaCAPIClient and *tracking.TikTokEventsClient.
type TrackingSender interface {
	SendEvent(ctx context.Context, storeCfg tracking.StoreTrackingConfig, ev tracking.EventPayload) error
}

// PGXStoreTrackingConfigLoader loads encrypted Meta/TikTok secrets inside an RLS-scoped
// tenant transaction and decrypts them with AES-256-GCM.
type PGXStoreTrackingConfigLoader struct {
	pool   *pgxpool.Pool
	cipher *crypto.Cipher
}

// NewPGXStoreTrackingConfigLoader creates a PostgreSQL + AES-256-GCM StoreTrackingConfigLoader.
func NewPGXStoreTrackingConfigLoader(pool *pgxpool.Pool, cipher *crypto.Cipher) *PGXStoreTrackingConfigLoader {
	return &PGXStoreTrackingConfigLoader{
		pool:   pool,
		cipher: cipher,
	}
}

// LoadStoreTrackingConfig fetches store tracking configuration inside an RLS-scoped transaction
// and decrypts third-party API tokens bound to tenantID + provider AAD.
func (l *PGXStoreTrackingConfigLoader) LoadStoreTrackingConfig(
	ctx context.Context,
	tenantID, storeID string,
) (tracking.StoreTrackingConfig, error) {
	if l == nil || l.pool == nil {
		return tracking.StoreTrackingConfig{}, errors.New("tracking config loader pool is nil")
	}

	var (
		cfg             tracking.StoreTrackingConfig
		metaPixelID     *string
		metaTokenEnc    []byte
		tiktokPixelID   *string
		tiktokTokenEnc  []byte
	)

	err := db.WithReadOnlyTenantTx(ctx, l.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT
				id::text,
				meta_pixel_id,
				meta_capi_token_enc,
				tiktok_pixel_id,
				tiktok_access_token_enc,
				ads_currency,
				ads_fx_rate_dzd::double precision
			FROM stores
			WHERE tenant_id = $1 AND id = $2
		`, tenantID, storeID).Scan(
			&cfg.StoreID,
			&metaPixelID,
			&metaTokenEnc,
			&tiktokPixelID,
			&tiktokTokenEnc,
			&cfg.AdsCurrency,
			&cfg.AdsFXRateDZD,
		)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return tracking.StoreTrackingConfig{}, &tracking.PermanentError{
				Err: fmt.Errorf("store %s not found for tenant %s", storeID, tenantID),
			}
		}
		return tracking.StoreTrackingConfig{}, fmt.Errorf("load store tracking config: %w", err)
	}

	if metaPixelID != nil {
		cfg.MetaPixelID = *metaPixelID
	}
	if tiktokPixelID != nil {
		cfg.TikTokPixelID = *tiktokPixelID
	}

	if l.cipher != nil {
		if len(metaTokenEnc) > 0 {
			tok, err := l.cipher.DecryptToken(tenantID, crypto.ProviderMetaCAPI, metaTokenEnc)
			if err != nil {
				return tracking.StoreTrackingConfig{}, &tracking.PermanentError{
					Err: fmt.Errorf("decrypt meta capi token: %w", err),
				}
			}
			cfg.MetaCAPIToken = tok
		}
		if len(tiktokTokenEnc) > 0 {
			tok, err := l.cipher.DecryptToken(tenantID, crypto.ProviderTikTokEvents, tiktokTokenEnc)
			if err != nil {
				return tracking.StoreTrackingConfig{}, &tracking.PermanentError{
					Err: fmt.Errorf("decrypt tiktok access token: %w", err),
				}
			}
			cfg.TikTokAccessToken = tok
		}
	}

	return cfg, nil
}

// NewTrackingOutboxHandler builds an EventHandler that dispatches tracking.beacon and
// tracking.purchase outbox events to Meta CAPI and TikTok Events API.
func NewTrackingOutboxHandler(
	loader StoreTrackingConfigLoader,
	metaClient TrackingSender,
	tiktokClient TrackingSender,
	logger *slog.Logger,
) EventHandler {
	if logger == nil {
		logger = slog.Default()
	}

	return func(ctx context.Context, ev OutboxEvent) error {
		var payload tracking.EventPayload
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			return &tracking.PermanentError{Err: fmt.Errorf("unmarshal tracking payload: %w", err)}
		}
		if payload.StoreID == "" {
			return &tracking.PermanentError{Err: errors.New("tracking payload missing store_id")}
		}

		storeCfg, err := loader.LoadStoreTrackingConfig(ctx, ev.TenantID, payload.StoreID)
		if err != nil {
			return err
		}

		var errs []error
		allPermanent := true

		if metaClient != nil && storeCfg.MetaPixelID != "" && storeCfg.MetaCAPIToken != "" {
			if err := metaClient.SendEvent(ctx, storeCfg, payload); err != nil {
				errs = append(errs, fmt.Errorf("meta capi: %w", err))
				if !tracking.IsPermanentError(err) {
					allPermanent = false
				}
			}
		}

		if tiktokClient != nil && storeCfg.TikTokPixelID != "" && storeCfg.TikTokAccessToken != "" {
			if err := tiktokClient.SendEvent(ctx, storeCfg, payload); err != nil {
				errs = append(errs, fmt.Errorf("tiktok events: %w", err))
				if !tracking.IsPermanentError(err) {
					allPermanent = false
				}
			}
		}

		if len(errs) == 0 {
			logger.DebugContext(ctx, "dispatched tracking outbox event",
				slog.String("event_id", ev.ID),
				slog.String("tenant_id", ev.TenantID),
				slog.String("event_name", payload.EventName),
			)
			return nil
		}

		combined := errors.Join(errs...)
		if allPermanent {
			return &tracking.PermanentError{Err: combined}
		}
		return combined
	}
}
