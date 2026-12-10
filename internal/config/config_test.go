package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func mapLookup(m map[string]string) LookupFunc {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func TestLoadFrom_DevelopmentDefaults(t *testing.T) {
	hexKey := strings.Repeat("ab", 32)
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"DATABASE_URL":   "postgres://user:pass@localhost:5432/storestore?sslmode=disable",
		"ENCRYPTION_KEY": hexKey,
	}))
	if err != nil {
		t.Fatalf("expected valid development config, got error: %v", err)
	}

	if cfg.Server.Env != EnvDevelopment {
		t.Errorf("expected env %q, got %q", EnvDevelopment, cfg.Server.Env)
	}
	if cfg.Server.Port != 8080 {
		t.Errorf("expected default port 8080, got %d", cfg.Server.Port)
	}
	if cfg.DB.MaxConns != MaxAllowedDBConns {
		t.Errorf("expected DB_MAX_CONNS=%d, got %d", MaxAllowedDBConns, cfg.DB.MaxConns)
	}
	if len(cfg.EncryptionKey) != AES256KeySize {
		t.Errorf("expected 32-byte encryption key, got %d bytes", len(cfg.EncryptionKey))
	}
}

func TestLoadFrom_Base64EncryptionKey(t *testing.T) {
	b64Key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"DATABASE_URL":   "postgresql://user:pass@localhost:5432/storestore",
		"ENCRYPTION_KEY": b64Key,
	}))
	if err != nil {
		t.Fatalf("expected base64 encryption key to succeed, got: %v", err)
	}
	if len(cfg.EncryptionKey) != AES256KeySize {
		t.Fatalf("expected 32 bytes, got %d", len(cfg.EncryptionKey))
	}
}

func TestLoadFrom_RejectsDBMaxConnsAboveLimit(t *testing.T) {
	hexKey := strings.Repeat("11", 32)
	_, err := LoadFrom(mapLookup(map[string]string{
		"DATABASE_URL":   "postgres://user:pass@localhost:5432/storestore",
		"ENCRYPTION_KEY": hexKey,
		"DB_MAX_CONNS":   "25",
	}))
	if err == nil {
		t.Fatal("expected error when DB_MAX_CONNS > 20, got nil")
	}
	if !strings.Contains(err.Error(), "DB_MAX_CONNS") {
		t.Errorf("expected DB_MAX_CONNS error, got: %v", err)
	}
}

func TestLoadFrom_ProductionRequiresAllIntegrations(t *testing.T) {
	hexKey := strings.Repeat("22", 32)
	_, err := LoadFrom(mapLookup(map[string]string{
		"APP_ENV":        "production",
		"DATABASE_URL":   "postgres://user:pass@db.internal:5432/storestore",
		"ENCRYPTION_KEY": hexKey,
	}))
	if err == nil {
		t.Fatal("expected error in production when integration vars are missing")
	}

	requiredKeys := []string{
		"R2_ACCOUNT_ID",
		"CLOUDFLARE_API_TOKEN",
		"GEMINI_API_KEY",
		"CHARGILY_API_KEY",
		"TELEGRAM_BOT_TOKEN",
		"CHARGILY_MODE",
	}
	for _, k := range requiredKeys {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("expected error to mention %s, got: %v", k, err)
		}
	}
}

func TestLoadFrom_ProductionFullValid(t *testing.T) {
	hexKey := strings.Repeat("33", 32)
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"APP_ENV":                       "production",
		"APP_BASE_URL":                  "https://storestore.dz",
		"DATABASE_URL":                  "postgres://user:pass@db.internal:5432/storestore",
		"ENCRYPTION_KEY":                hexKey,
		"R2_ACCOUNT_ID":                 "acc_123",
		"R2_ACCESS_KEY_ID":              "key_123",
		"R2_SECRET_ACCESS_KEY":          "sec_123",
		"R2_BUCKET":                     "storestore-media",
		"R2_PUBLIC_BASE_URL":            "https://cdn.storestore.dz",
		"CLOUDFLARE_API_TOKEN":          "cf_tok",
		"CLOUDFLARE_ZONE_ID":            "cf_zone",
		"CLOUDFLARE_TURNSTILE_SITE_KEY": "ts_site",
		"CLOUDFLARE_TURNSTILE_SECRET_KEY": "ts_sec",
		"GEMINI_API_KEY":                "gem_key",
		"CHARGILY_API_KEY":              "chg_key",
		"CHARGILY_SECRET_KEY":           "chg_sec",
		"CHARGILY_MODE":                 "live",
		"CHARGILY_WEBHOOK_SECRET":       "chg_wh",
		"TELEGRAM_BOT_TOKEN":            "tg_tok",
		"TELEGRAM_ADMIN_CHAT_ID":        "-100123456",
		"TELEGRAM_WEBHOOK_SECRET":       "tg_wh",
	}))
	if err != nil {
		t.Fatalf("expected valid production config, got: %v", err)
	}
	if cfg.Chargily.Mode != "live" {
		t.Errorf("expected live chargily mode, got %q", cfg.Chargily.Mode)
	}
	if cfg.Storage.Driver != StorageDriverR2 {
		t.Errorf("expected production default storage driver %q, got %q", StorageDriverR2, cfg.Storage.Driver)
	}
}

func TestLoadFrom_StagingDefaultsToLocalStorage(t *testing.T) {
	hexKey := strings.Repeat("44", 32)
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"APP_ENV":      "staging",
		"APP_BASE_URL": "https://staging.domaine.dz",
		"DATABASE_URL": "postgres://user:pass@db.internal:5432/storestore",
		"ENCRYPTION_KEY": hexKey,
	}))
	if err != nil {
		t.Fatalf("expected valid staging config without R2 vars, got: %v", err)
	}
	if cfg.Storage.Driver != StorageDriverLocal {
		t.Errorf("expected staging storage driver %q, got %q", StorageDriverLocal, cfg.Storage.Driver)
	}
	if cfg.Storage.LocalDir != "./uploads" {
		t.Errorf("expected default STORAGE_LOCAL_DIR ./uploads, got %q", cfg.Storage.LocalDir)
	}
	if cfg.Storage.LocalPublicBaseURL != "https://staging.domaine.dz" {
		t.Errorf("expected default STORAGE_LOCAL_PUBLIC_BASE_URL https://staging.domaine.dz, got %q", cfg.Storage.LocalPublicBaseURL)
	}
}

func TestLoadFrom_ExplicitR2DriverRequiresR2Credentials(t *testing.T) {
	hexKey := strings.Repeat("55", 32)
	_, err := LoadFrom(mapLookup(map[string]string{
		"APP_ENV":        "staging",
		"STORAGE_DRIVER": "r2",
		"DATABASE_URL":   "postgres://user:pass@db.internal:5432/storestore",
		"ENCRYPTION_KEY": hexKey,
	}))
	if err == nil {
		t.Fatal("expected error when STORAGE_DRIVER=r2 without R2 credentials")
	}
	if !strings.Contains(err.Error(), "R2_ACCOUNT_ID") {
		t.Errorf("expected error to mention R2_ACCOUNT_ID, got: %v", err)
	}
}
