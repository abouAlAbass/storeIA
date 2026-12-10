package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	EnvDevelopment = "development"
	EnvStaging     = "staging"
	EnvProduction  = "production"

	StorageDriverAuto  = "auto"
	StorageDriverLocal = "local"
	StorageDriverR2    = "r2"

	// MaxAllowedDBConns enforces the low-memory backend ceiling for the pgx pool.
	MaxAllowedDBConns int32 = 20

	// AES256KeySize is the required byte length for AES-256-GCM encryption keys.
	AES256KeySize = 32
)

// Config holds all validated runtime configuration for the server.
type Config struct {
	Server        ServerConfig
	DB            DBConfig
	Auth          AuthConfig
	Storage       StorageConfig
	R2            R2Config
	Cloudflare    CloudflareConfig
	Gemini        GeminiConfig
	Chargily      ChargilyConfig
	Telegram      TelegramConfig
	EncryptionKey []byte
}

// AuthConfig holds JWT session signing and cookie settings.
type AuthConfig struct {
	JWTSecret    []byte
	SessionTTL   time.Duration
	CookieSecure bool
}

// ServerConfig holds HTTP server and runtime settings.
type ServerConfig struct {
	Env             string
	Port            int
	BaseURL         string
	BaseDomain      string
	LogLevel        string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	IdleTimeout     time.Duration
	ShutdownTimeout time.Duration
}

// DBConfig holds PostgreSQL connection pool configuration.
type DBConfig struct {
	URL             string
	MaxConns        int32
	MinConns        int32
	MaxConnLifetime time.Duration
	MaxConnIdleTime time.Duration
	ConnectTimeout  time.Duration
	AutoMigrate     bool
}

// StorageConfig selects between server-local disk storage (default in development/staging)
// and Cloudflare R2 object storage (default in production).
type StorageConfig struct {
	Driver             string
	LocalDir           string
	LocalPublicBaseURL string
}

// R2Config holds Cloudflare R2 object storage credentials and endpoints.
type R2Config struct {
	AccountID       string
	AccessKeyID     string
	SecretAccessKey string
	Bucket          string
	PublicBaseURL   string
}

// CloudflareConfig holds Cloudflare API and Turnstile anti-abuse settings.
type CloudflareConfig struct {
	APIToken           string
	ZoneID             string
	TurnstileSiteKey   string
	TurnstileSecretKey string
}

// GeminiConfig holds Google Gemini API settings.
type GeminiConfig struct {
	APIKey  string
	Model   string
	Timeout time.Duration
}

// ChargilyConfig holds Chargily Pay v2 settings.
type ChargilyConfig struct {
	APIKey        string
	SecretKey     string
	Mode          string
	WebhookSecret string
}

// TelegramConfig holds Telegram Bot notification settings.
type TelegramConfig struct {
	BotToken      string
	AdminChatID   string
	WebhookSecret string
}

// LookupFunc matches os.LookupEnv for testable configuration loading.
type LookupFunc func(key string) (string, bool)

// Load reads and validates configuration from process environment variables.
func Load() (Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LoadFrom reads and validates configuration using the provided lookup function.
func LoadFrom(lookup LookupFunc) (Config, error) {
	var errs []error
	r := envReader{lookup: lookup, errs: &errs}

	env := strings.ToLower(r.stringDefault("APP_ENV", EnvDevelopment))
	if env != EnvDevelopment && env != EnvStaging && env != EnvProduction {
		errs = append(errs, fmt.Errorf("APP_ENV must be one of %q, %q, %q", EnvDevelopment, EnvStaging, EnvProduction))
	}
	isProd := env == EnvProduction

	rawStorageDriver := strings.ToLower(r.stringDefault("STORAGE_DRIVER", StorageDriverAuto))
	storageDriver := rawStorageDriver
	switch rawStorageDriver {
	case StorageDriverAuto:
		if isProd {
			storageDriver = StorageDriverR2
		} else {
			storageDriver = StorageDriverLocal
		}
	case StorageDriverLocal, StorageDriverR2:
	default:
		errs = append(errs, fmt.Errorf("STORAGE_DRIVER must be one of %q, %q, %q", StorageDriverAuto, StorageDriverLocal, StorageDriverR2))
	}
	requireR2 := storageDriver == StorageDriverR2

	baseURL := r.stringDefault("APP_BASE_URL", "http://localhost:8080")

	cfg := Config{
		Server: ServerConfig{
			Env:             env,
			Port:            r.intDefault("PORT", 8080),
			BaseURL:         baseURL,
			BaseDomain:      strings.ToLower(r.stringDefault("APP_BASE_DOMAIN", "")),
			LogLevel:        strings.ToLower(r.stringDefault("LOG_LEVEL", "info")),
			ReadTimeout:     r.durationDefault("HTTP_READ_TIMEOUT", 10*time.Second),
			WriteTimeout:    r.durationDefault("HTTP_WRITE_TIMEOUT", 30*time.Second),
			IdleTimeout:     r.durationDefault("HTTP_IDLE_TIMEOUT", 60*time.Second),
			ShutdownTimeout: r.durationDefault("HTTP_SHUTDOWN_TIMEOUT", 15*time.Second),
		},
		Auth: AuthConfig{
			SessionTTL:   r.durationDefault("JWT_TTL", 24*time.Hour),
			CookieSecure: r.boolDefault("COOKIE_SECURE", true),
		},
		DB: DBConfig{
			URL:             r.stringRequired("DATABASE_URL"),
			MaxConns:        int32(r.intDefault("DB_MAX_CONNS", int(MaxAllowedDBConns))),
			MinConns:        int32(r.intDefault("DB_MIN_CONNS", 2)),
			MaxConnLifetime: r.durationDefault("DB_MAX_CONN_LIFETIME", 30*time.Minute),
			MaxConnIdleTime: r.durationDefault("DB_MAX_CONN_IDLE_TIME", 5*time.Minute),
			ConnectTimeout:  r.durationDefault("DB_CONNECT_TIMEOUT", 30*time.Second),
			AutoMigrate:     r.boolDefault("AUTO_MIGRATE", true),
		},
		Storage: StorageConfig{
			Driver:             storageDriver,
			LocalDir:           r.stringDefault("STORAGE_LOCAL_DIR", "./uploads"),
			LocalPublicBaseURL: r.stringDefault("STORAGE_LOCAL_PUBLIC_BASE_URL", baseURL),
		},
		R2: R2Config{
			AccountID:       r.stringMaybeRequired("R2_ACCOUNT_ID", requireR2),
			AccessKeyID:     r.stringMaybeRequired("R2_ACCESS_KEY_ID", requireR2),
			SecretAccessKey: r.stringMaybeRequired("R2_SECRET_ACCESS_KEY", requireR2),
			Bucket:          r.stringMaybeRequired("R2_BUCKET", requireR2),
			PublicBaseURL:   r.stringMaybeRequired("R2_PUBLIC_BASE_URL", requireR2),
		},
		Cloudflare: CloudflareConfig{
			APIToken:           r.stringMaybeRequired("CLOUDFLARE_API_TOKEN", isProd),
			ZoneID:             r.stringMaybeRequired("CLOUDFLARE_ZONE_ID", isProd),
			TurnstileSiteKey:   r.stringMaybeRequired("CLOUDFLARE_TURNSTILE_SITE_KEY", isProd),
			TurnstileSecretKey: r.stringMaybeRequired("CLOUDFLARE_TURNSTILE_SECRET_KEY", isProd),
		},
		Gemini: GeminiConfig{
			APIKey:  r.stringMaybeRequired("GEMINI_API_KEY", isProd),
			Model:   r.stringDefault("GEMINI_MODEL", "gemini-2.5-flash"),
			Timeout: r.durationDefault("GEMINI_TIMEOUT", 20*time.Second),
		},
		Chargily: ChargilyConfig{
			APIKey:        r.stringMaybeRequired("CHARGILY_API_KEY", isProd),
			SecretKey:     r.stringMaybeRequired("CHARGILY_SECRET_KEY", isProd),
			Mode:          strings.ToLower(r.stringDefault("CHARGILY_MODE", "test")),
			WebhookSecret: r.stringMaybeRequired("CHARGILY_WEBHOOK_SECRET", isProd),
		},
		Telegram: TelegramConfig{
			BotToken:      r.stringMaybeRequired("TELEGRAM_BOT_TOKEN", isProd),
			AdminChatID:   r.stringMaybeRequired("TELEGRAM_ADMIN_CHAT_ID", isProd),
			WebhookSecret: r.stringMaybeRequired("TELEGRAM_WEBHOOK_SECRET", isProd),
		},
	}

	rawEncKey := r.stringRequired("ENCRYPTION_KEY")
	if rawEncKey != "" {
		key, err := decodeEncryptionKey(rawEncKey)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid ENCRYPTION_KEY: %w", err))
		} else {
			cfg.EncryptionKey = key
		}
	}

	if rawJWTSecret, ok := r.get("JWT_SECRET"); ok {
		if key, err := decodeEncryptionKey(rawJWTSecret); err == nil {
			cfg.Auth.JWTSecret = key
		} else if len(rawJWTSecret) >= AES256KeySize {
			cfg.Auth.JWTSecret = []byte(rawJWTSecret)
		} else {
			errs = append(errs, fmt.Errorf("JWT_SECRET must be at least 32 bytes (raw, 64-char hex, or base64)"))
		}
	} else if len(cfg.EncryptionKey) == AES256KeySize {
		// Derive an isolated HS256 signing key when JWT_SECRET is not explicitly provided.
		mac := hmac.New(sha256.New, cfg.EncryptionKey)
		_, _ = mac.Write([]byte("storestore-jwt-hs256-v1"))
		cfg.Auth.JWTSecret = mac.Sum(nil)
	}

	if cfg.Server.BaseDomain == "" {
		if u, err := url.Parse(cfg.Server.BaseURL); err == nil && u.Hostname() != "" {
			cfg.Server.BaseDomain = strings.ToLower(u.Hostname())
		}
	}

	validateConfig(&cfg, &errs)

	if len(errs) > 0 {
		return Config{}, fmt.Errorf("config validation failed: %w", errors.Join(errs...))
	}

	return cfg, nil
}

// Addr returns the HTTP listen address (":<port>").
func (c ServerConfig) Addr() string {
	return fmt.Sprintf(":%d", c.Port)
}

// SlogLevel converts LogLevel to slog.Level.
func (c ServerConfig) SlogLevel() slog.Level {
	switch c.LogLevel {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func validateConfig(cfg *Config, errs *[]error) {
	// Server validation
	if cfg.Server.Port < 1 || cfg.Server.Port > 65535 {
		*errs = append(*errs, fmt.Errorf("PORT must be between 1 and 65535"))
	}
	if err := validateHTTPURL("APP_BASE_URL", cfg.Server.BaseURL); err != nil {
		*errs = append(*errs, err)
	}
	switch cfg.Server.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		*errs = append(*errs, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error"))
	}
	if cfg.Server.ReadTimeout <= 0 {
		*errs = append(*errs, fmt.Errorf("HTTP_READ_TIMEOUT must be positive"))
	}
	if cfg.Server.WriteTimeout <= 0 {
		*errs = append(*errs, fmt.Errorf("HTTP_WRITE_TIMEOUT must be positive"))
	}
	if cfg.Server.IdleTimeout <= 0 {
		*errs = append(*errs, fmt.Errorf("HTTP_IDLE_TIMEOUT must be positive"))
	}
	if cfg.Server.ShutdownTimeout <= 0 {
		*errs = append(*errs, fmt.Errorf("HTTP_SHUTDOWN_TIMEOUT must be positive"))
	}

	// DB validation
	if cfg.DB.URL != "" {
		u, err := url.Parse(cfg.DB.URL)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
			*errs = append(*errs, fmt.Errorf("DATABASE_URL must be a valid postgres:// or postgresql:// URL"))
		}
	}
	if cfg.DB.MaxConns < 1 || cfg.DB.MaxConns > MaxAllowedDBConns {
		*errs = append(*errs, fmt.Errorf("DB_MAX_CONNS must be between 1 and %d", MaxAllowedDBConns))
	}
	if cfg.DB.MinConns < 0 || cfg.DB.MinConns > cfg.DB.MaxConns {
		*errs = append(*errs, fmt.Errorf("DB_MIN_CONNS must be between 0 and DB_MAX_CONNS"))
	}
	if cfg.DB.MaxConnLifetime <= 0 {
		*errs = append(*errs, fmt.Errorf("DB_MAX_CONN_LIFETIME must be positive"))
	}
	if cfg.DB.MaxConnIdleTime <= 0 {
		*errs = append(*errs, fmt.Errorf("DB_MAX_CONN_IDLE_TIME must be positive"))
	}
	if cfg.DB.ConnectTimeout <= 0 {
		*errs = append(*errs, fmt.Errorf("DB_CONNECT_TIMEOUT must be positive"))
	}

	// Storage validation
	if cfg.Storage.Driver == StorageDriverLocal {
		if strings.TrimSpace(cfg.Storage.LocalDir) == "" {
			*errs = append(*errs, fmt.Errorf("STORAGE_LOCAL_DIR must not be empty when STORAGE_DRIVER=local"))
		}
		if cfg.Storage.LocalPublicBaseURL != "" {
			if err := validateHTTPURL("STORAGE_LOCAL_PUBLIC_BASE_URL", cfg.Storage.LocalPublicBaseURL); err != nil {
				*errs = append(*errs, err)
			}
		}
	}

	// R2 validation
	if cfg.R2.PublicBaseURL != "" {
		if err := validateHTTPURL("R2_PUBLIC_BASE_URL", cfg.R2.PublicBaseURL); err != nil {
			*errs = append(*errs, err)
		}
	}

	// Gemini validation
	if cfg.Gemini.Timeout <= 0 {
		*errs = append(*errs, fmt.Errorf("GEMINI_TIMEOUT must be positive"))
	}

	// Chargily validation
	if cfg.Chargily.Mode != "test" && cfg.Chargily.Mode != "live" {
		*errs = append(*errs, fmt.Errorf("CHARGILY_MODE must be either \"test\" or \"live\""))
	}
	if cfg.Server.Env == EnvProduction && cfg.Chargily.Mode != "live" {
		*errs = append(*errs, fmt.Errorf("CHARGILY_MODE must be \"live\" in production"))
	}

	// Auth validation
	if cfg.Auth.SessionTTL <= 0 {
		*errs = append(*errs, fmt.Errorf("JWT_TTL must be positive"))
	}
	if cfg.Server.Env == EnvProduction && !cfg.Auth.CookieSecure {
		*errs = append(*errs, fmt.Errorf("COOKIE_SECURE must be true in production"))
	}
}

func validateHTTPURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be a valid http:// or https:// URL", name)
	}
	return nil
}

// decodeEncryptionKey accepts a 64-character hex string or a base64-encoded 32-byte key.
func decodeEncryptionKey(raw string) ([]byte, error) {
	if len(raw) == AES256KeySize*2 {
		if b, err := hex.DecodeString(raw); err == nil && len(b) == AES256KeySize {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil && len(b) == AES256KeySize {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(raw); err == nil && len(b) == AES256KeySize {
		return b, nil
	}
	return nil, fmt.Errorf("must be a 32-byte key encoded as 64-char hex or base64")
}

type envReader struct {
	lookup LookupFunc
	errs   *[]error
}

func (r envReader) get(key string) (string, bool) {
	v, ok := r.lookup(key)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", false
	}
	return v, true
}

func (r envReader) stringDefault(key, def string) string {
	if v, ok := r.get(key); ok {
		return v
	}
	return def
}

func (r envReader) stringRequired(key string) string {
	v, ok := r.get(key)
	if !ok {
		*r.errs = append(*r.errs, fmt.Errorf("%s is required", key))
		return ""
	}
	return v
}

func (r envReader) stringMaybeRequired(key string, required bool) string {
	if required {
		return r.stringRequired(key)
	}
	v, _ := r.get(key)
	return v
}

func (r envReader) intDefault(key string, def int) int {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		*r.errs = append(*r.errs, fmt.Errorf("%s must be an integer: %w", key, err))
		return def
	}
	return n
}

func (r envReader) durationDefault(key string, def time.Duration) time.Duration {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		*r.errs = append(*r.errs, fmt.Errorf("%s must be a valid duration: %w", key, err))
		return def
	}
	return d
}

func (r envReader) boolDefault(key string, def bool) bool {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		*r.errs = append(*r.errs, fmt.Errorf("%s must be a boolean: %w", key, err))
		return def
	}
	return b
}
