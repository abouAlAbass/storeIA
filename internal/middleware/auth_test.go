package middleware

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHashAndVerifyPassword_Argon2id(t *testing.T) {
	hash, err := HashPassword("Sup3rS3cur3DZ!")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("expected PHC argon2id prefix, got %q", hash)
	}

	ok, err := VerifyPassword("Sup3rS3cur3DZ!", hash)
	if err != nil {
		t.Fatalf("VerifyPassword failed: %v", err)
	}
	if !ok {
		t.Fatal("expected valid password to verify")
	}

	ok, err = VerifyPassword("WrongPassword", hash)
	if err != nil {
		t.Fatalf("VerifyPassword wrong password returned unexpected error: %v", err)
	}
	if ok {
		t.Fatal("expected wrong password to fail verification")
	}

	if _, err := VerifyPassword("test", "not-a-valid-hash"); !errors.Is(err, ErrInvalidPasswordHash) {
		t.Fatalf("expected ErrInvalidPasswordHash, got %v", err)
	}
}

func TestJWTManager_SignVerifyAndExpiry(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	if _, err := NewJWTManager([]byte("short"), time.Hour, "storestore"); !errors.Is(err, ErrInvalidJWTSecret) {
		t.Fatalf("expected ErrInvalidJWTSecret, got %v", err)
	}

	mgr, err := NewJWTManager(secret, time.Hour, "storestore")
	if err != nil {
		t.Fatalf("NewJWTManager failed: %v", err)
	}

	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	mgr.now = func() time.Time { return now }

	token, err := mgr.Sign(AuthClaims{
		UserID:   "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		TenantID: "11111111-1111-4111-8111-111111111111",
		Email:    "seller@boutique.dz",
		Role:     "owner",
	})
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}

	claims, err := mgr.Verify(token)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if claims.UserID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" || claims.TenantID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Tampered token must fail.
	tampered := token[:len(token)-1] + "A"
	if tampered == token {
		tampered = token[:len(token)-1] + "B"
	}
	if _, err := mgr.Verify(tampered); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for tampered token, got %v", err)
	}

	// Expired token must fail.
	now = now.Add(2 * time.Hour)
	if _, err := mgr.Verify(token); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expected ErrTokenExpired, got %v", err)
	}
}

func TestRequireAuthMiddleware_CookieAndTenantIsolation(t *testing.T) {
	mgr, _ := NewJWTManager([]byte("0123456789abcdef0123456789abcdef"), time.Hour, "storestore")
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	token, err := mgr.Sign(AuthClaims{
		UserID:   "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		TenantID: "11111111-1111-4111-8111-111111111111",
		Email:    "owner@shop.dz",
		Role:     "owner",
	})
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}

	var gotClaims AuthClaims
	var gotTenantID string
	protected := RequireAuth(mgr, DefaultSessionCookieName, logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotClaims, _ = AuthFromContext(r.Context())
		gotTenantID, _ = TenantIDFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	// Missing cookie -> 401.
	reqMissing := httptest.NewRequest(http.MethodGet, "/api/v1/stores", nil)
	recMissing := httptest.NewRecorder()
	protected.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without cookie, got %d", recMissing.Code)
	}

	// Valid cookie -> 200 and context populated.
	reqValid := httptest.NewRequest(http.MethodGet, "/api/v1/stores", nil)
	reqValid.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: token})
	recValid := httptest.NewRecorder()
	protected.ServeHTTP(recValid, reqValid)
	if recValid.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid cookie, got %d", recValid.Code)
	}
	if gotClaims.UserID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("unexpected user_id: %q", gotClaims.UserID)
	}
	if gotTenantID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("unexpected tenant_id: %q", gotTenantID)
	}

	// Cross-tenant cookie against a different Host tenant -> 403.
	reqCross := httptest.NewRequest(http.MethodGet, "/api/v1/stores", nil)
	reqCross = reqCross.WithContext(WithTenant(reqCross.Context(), TenantInfo{
		TenantID: "22222222-2222-4222-8222-222222222222",
		Slug:     "other-shop",
		Status:   "active",
	}))
	reqCross.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: token})
	recCross := httptest.NewRecorder()
	protected.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on tenant mismatch, got %d", recCross.Code)
	}
}

func TestSetSessionCookie_Flags(t *testing.T) {
	rec := httptest.NewRecorder()
	SetSessionCookie(rec, "tok123", DefaultCookieConfig(24*time.Hour))

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != DefaultSessionCookieName || c.Value != "tok123" {
		t.Fatalf("unexpected cookie name/value: %+v", c)
	}
	if !c.HttpOnly {
		t.Error("expected HttpOnly=true")
	}
	if !c.Secure {
		t.Error("expected Secure=true")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("expected SameSite=Lax, got %v", c.SameSite)
	}
}
