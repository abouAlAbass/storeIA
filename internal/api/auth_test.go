package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"storestore/internal/middleware"
)

type memoryAuthStore struct {
	tenants      map[string]middleware.TenantInfo
	users        map[string]UserAuthRecord // key: tenantID + ":" + email
	lastRegister RegisterParams
	touchedLogin bool
}

func newMemoryAuthStore() *memoryAuthStore {
	return &memoryAuthStore{
		tenants: make(map[string]middleware.TenantInfo),
		users:   make(map[string]UserAuthRecord),
	}
}

func (m *memoryAuthStore) RegisterTenant(_ context.Context, params RegisterParams) (RegisterResult, error) {
	if _, exists := m.tenants[params.Subdomain]; exists {
		return RegisterResult{}, ErrConflict
	}
	m.lastRegister = params
	tenantID := "11111111-1111-4111-8111-111111111111"
	userID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	storeID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	m.tenants[params.Subdomain] = middleware.TenantInfo{
		TenantID: tenantID,
		Slug:     params.Subdomain,
		Status:   "active",
	}
	m.users[tenantID+":"+params.Email] = UserAuthRecord{
		ID:           userID,
		TenantID:     tenantID,
		Email:        params.Email,
		PasswordHash: params.PasswordHash,
		FullName:     params.FullName,
		Role:         "owner",
		IsActive:     true,
	}

	return RegisterResult{
		Tenant: TenantSummary{
			ID:     tenantID,
			Name:   params.StoreName,
			Slug:   params.Subdomain,
			Plan:   "free",
			Status: "active",
		},
		User: UserSummary{
			ID:       userID,
			TenantID: tenantID,
			Email:    params.Email,
			FullName: params.FullName,
			Role:     "owner",
		},
		Store: StoreSummary{
			ID:            storeID,
			TenantID:      tenantID,
			Name:          params.StoreName,
			Subdomain:     params.Subdomain,
			DefaultLocale: params.DefaultLocale,
			Currency:      "DZD",
		},
		ShippingRatesCount: len(params.ShippingRates),
	}, nil
}

func (m *memoryAuthStore) FindTenantBySubdomain(_ context.Context, subdomain string) (middleware.TenantInfo, error) {
	info, ok := m.tenants[subdomain]
	if !ok {
		return middleware.TenantInfo{}, ErrNotFound
	}
	return info, nil
}

func (m *memoryAuthStore) AuthenticateUser(_ context.Context, tenantID, email string) (UserAuthRecord, error) {
	rec, ok := m.users[tenantID+":"+strings.ToLower(email)]
	if !ok {
		return UserAuthRecord{}, ErrNotFound
	}
	return rec, nil
}

func (m *memoryAuthStore) TouchUserLastLogin(_ context.Context, _, _ string) error {
	m.touchedLogin = true
	return nil
}

func TestDefaultDZShippingRates_All58Wilayas(t *testing.T) {
	rates := DefaultDZShippingRates()
	if len(rates) != 58 {
		t.Fatalf("expected 58 wilayas, got %d", len(rates))
	}
	seen := make(map[int16]bool, 58)
	for i, r := range rates {
		expectedCode := int16(i + 1)
		if r.WilayaCode != expectedCode {
			t.Errorf("index %d: expected wilaya code %d, got %d", i, expectedCode, r.WilayaCode)
		}
		if r.WilayaName == "" {
			t.Errorf("wilaya %d has empty name", r.WilayaCode)
		}
		if r.HomeFeeDZD <= 0 || r.StopDeskFeeDZD <= 0 || r.StopDeskFeeDZD > r.HomeFeeDZD {
			t.Errorf("wilaya %d (%s) has invalid fees: home=%d stop_desk=%d",
				r.WilayaCode, r.WilayaName, r.HomeFeeDZD, r.StopDeskFeeDZD)
		}
		seen[r.WilayaCode] = true
	}
	if len(seen) != 58 {
		t.Fatalf("expected 58 unique wilaya codes, got %d", len(seen))
	}
}

func TestAuthEndpoints_RegisterAndLoginFlow(t *testing.T) {
	store := newMemoryAuthStore()
	jwtMgr, err := middleware.NewJWTManager([]byte("0123456789abcdef0123456789abcdef"), 24*time.Hour, "storestore")
	if err != nil {
		t.Fatalf("NewJWTManager failed: %v", err)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	handler := NewAuthHandler(store, jwtMgr, middleware.DefaultCookieConfig(24*time.Hour), logger)

	r := chi.NewRouter()
	handler.Mount(r)

	// 1. Register rejects reserved subdomain.
	badBody := `{"email":"owner@dz.com","password":"Password123!","store_name":"Admin Shop","subdomain":"admin"}`
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(badBody))
	recBad := httptest.NewRecorder()
	r.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for reserved subdomain, got %d: %s", recBad.Code, recBad.Body.String())
	}

	// 2. Valid registration creates tenant + user + store + 58 DZ shipping rates and sets HttpOnly Secure cookie.
	regBody := `{"email":"Owner@Boutique.DZ","password":"Password123!","full_name":"Karim","phone":"0551234567","store_name":"Boutique Alger","subdomain":"boutique-alger","default_locale":"ar"}`
	reqReg := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(regBody))
	recReg := httptest.NewRecorder()
	r.ServeHTTP(recReg, reqReg)

	if recReg.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", recReg.Code, recReg.Body.String())
	}
	if strings.Contains(recReg.Body.String(), "password_hash") {
		t.Fatal("register response must never leak password_hash")
	}

	var regResp RegisterResult
	if err := json.Unmarshal(recReg.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("unmarshal register response: %v", err)
	}
	if regResp.ShippingRatesCount != 58 {
		t.Fatalf("expected 58 default DZ shipping rates, got %d", regResp.ShippingRatesCount)
	}
	if !strings.HasPrefix(store.lastRegister.PasswordHash, "$argon2id$") {
		t.Fatalf("expected argon2id password hash, got %q", store.lastRegister.PasswordHash)
	}

	cookies := recReg.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("expected 1 HttpOnly Secure JWT cookie, got %+v", cookies)
	}
	if _, err := jwtMgr.Verify(cookies[0].Value); err != nil {
		t.Fatalf("register issued invalid JWT: %v", err)
	}

	// 3. Duplicate subdomain returns 409 Conflict.
	reqDup := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(regBody))
	recDup := httptest.NewRecorder()
	r.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for duplicate subdomain, got %d", recDup.Code)
	}

	// 4. Login with wrong password returns 401 Unauthorized.
	wrongLogin := `{"subdomain":"boutique-alger","email":"owner@boutique.dz","password":"WrongPassword!"}`
	reqWrong := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(wrongLogin))
	recWrong := httptest.NewRecorder()
	r.ServeHTTP(recWrong, reqWrong)
	if recWrong.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong password, got %d", recWrong.Code)
	}

	// 5. Login with valid password succeeds, updates last_login_at, and sets HttpOnly Secure cookie.
	okLogin := `{"subdomain":"boutique-alger","email":"owner@boutique.dz","password":"Password123!"}`
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(okLogin))
	recLogin := httptest.NewRecorder()
	r.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on login, got %d: %s", recLogin.Code, recLogin.Body.String())
	}
	if !store.touchedLogin {
		t.Error("expected TouchUserLastLogin to be called")
	}
	loginCookies := recLogin.Result().Cookies()
	if len(loginCookies) != 1 || !loginCookies[0].HttpOnly || !loginCookies[0].Secure {
		t.Fatalf("expected HttpOnly Secure cookie on login, got %+v", loginCookies)
	}
	claims, err := jwtMgr.Verify(loginCookies[0].Value)
	if err != nil {
		t.Fatalf("login issued invalid JWT: %v", err)
	}
	if claims.TenantID != regResp.Tenant.ID || claims.UserID != regResp.User.ID {
		t.Fatalf("unexpected JWT claims: %+v", claims)
	}
}
