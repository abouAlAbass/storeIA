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
	"storestore/internal/sdui"
	"storestore/internal/storage"
)

type stubDashboardStore struct {
	session           DashboardSessionInfo
	orders            []DashboardOrderRecord
	updatedID         string
	updatedStat       string
	yalidineID        string
	yalidineErr       error
	publishedPage     DashboardPageRecord
	integrations      DashboardStoreIntegrations
	lastUpdateParams  UpdateStoreIntegrationsParams
}

func (s *stubDashboardStore) GetSessionInfo(_ context.Context, claims middleware.AuthClaims) (DashboardSessionInfo, error) {
	out := s.session
	out.UserID = claims.UserID
	out.TenantID = claims.TenantID
	return out, nil
}

func (s *stubDashboardStore) GetCurrentPage(_ context.Context, _ string) (DashboardPageRecord, error) {
	return DashboardPageRecord{}, ErrNotFound
}

func (s *stubDashboardStore) SaveCurrentPage(_ context.Context, _, title string, schema sdui.PageSchema) (DashboardPageRecord, error) {
	return DashboardPageRecord{ID: "p1", Slug: "home", Title: title, Status: "draft", Version: 1, SDUISchema: schema}, nil
}

func (s *stubDashboardStore) PublishCurrentPage(_ context.Context, _ string) (DashboardPageRecord, error) {
	if s.publishedPage.ID != "" {
		return s.publishedPage, nil
	}
	return DashboardPageRecord{ID: "p1", Slug: "home", Status: "published", Version: 2}, nil
}

func (s *stubDashboardStore) GetStoreIntegrations(_ context.Context, _ string) (DashboardStoreIntegrations, error) {
	return s.integrations, nil
}

func (s *stubDashboardStore) UpdateStoreIntegrations(_ context.Context, _ string, p UpdateStoreIntegrationsParams) (DashboardStoreIntegrations, error) {
	s.lastUpdateParams = p
	out := s.integrations
	if p.AdsCurrency != nil {
		out.AdsCurrency = *p.AdsCurrency
	}
	if p.AdsFXRateDZD != nil {
		out.AdsFXRateDZD = *p.AdsFXRateDZD
	}
	if p.GSheetsSpreadsheetID != nil {
		out.GSheetsSpreadsheetID = *p.GSheetsSpreadsheetID
	}
	if p.GSheetsSheetName != nil {
		out.GSheetsSheetName = *p.GSheetsSheetName
	}
	if p.GSheetsAccessToken != nil && strings.TrimSpace(*p.GSheetsAccessToken) != "" {
		out.HasGSheetsAccessToken = true
	}
	s.integrations = out
	return out, nil
}

func (s *stubDashboardStore) ListOrders(_ context.Context, _, _ string, _ int) ([]DashboardOrderRecord, error) {
	return s.orders, nil
}

func (s *stubDashboardStore) UpdateOrderStatus(_ context.Context, _, orderID, status string) (DashboardOrderRecord, error) {
	s.updatedID = orderID
	s.updatedStat = status
	return DashboardOrderRecord{ID: orderID, Status: status, OrderNumber: "ORD-1"}, nil
}

func (s *stubDashboardStore) EnqueueYalidineExport(_ context.Context, _, orderID string) error {
	s.yalidineID = orderID
	return s.yalidineErr
}

func TestDashboardHandler_PresignOrdersAndYalidine(t *testing.T) {
	signer, err := storage.NewR2Signer(storage.R2Config{
		AccountID:       "acct123",
		AccessKeyID:     "AKIA_TEST",
		SecretAccessKey: "SECRET_TEST",
		Bucket:          "storestore-media",
		PublicBaseURL:   "https://cdn.storestore.dz",
		Now:             func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("NewR2Signer: %v", err)
	}

	store := &stubDashboardStore{
		session: DashboardSessionInfo{StoreName: "Dzair Shop", Subdomain: "dzair", AICreditsRemaining: 5},
		orders: []DashboardOrderRecord{
			{ID: "ord-1", OrderNumber: "DZ-1001", Status: "new", CustomerPhone: "0550123456", RiskScore: 15},
		},
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	h := NewDashboardHandler(DashboardHandlerConfig{
		Store:    store,
		R2Signer: signer,
		Logger:   logger,
	})

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := middleware.WithAuth(req.Context(), middleware.AuthClaims{
				UserID:   "u-1",
				TenantID: "t-1",
				Email:    "seller@dz.com",
				Role:     "owner",
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.Mount(r)

	t.Run("presign upload enforces webp and returns signed R2 url", func(t *testing.T) {
		body := bytes.NewBufferString(`{"content_type":"image/webp","content_length":120000,"variant":"full"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/uploads/presign", body)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var out storage.PresignedUpload
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal presigned: %v", err)
		}
		if !strings.HasPrefix(out.PublicURL, "https://cdn.storestore.dz/tenants/t-1/") {
			t.Errorf("unexpected public_url: %q", out.PublicURL)
		}
		if !strings.HasSuffix(out.ObjectKey, "-full.webp") {
			t.Errorf("expected -full.webp suffix, got %q", out.ObjectKey)
		}
	})

	t.Run("presign rejects non-webp or >400KiB", func(t *testing.T) {
		body := bytes.NewBufferString(`{"content_type":"image/png","content_length":120000,"variant":"full"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/uploads/presign", body)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for png, got %d", rec.Code)
		}
	})

	t.Run("update order status works", func(t *testing.T) {
		body := bytes.NewBufferString(`{"status":"confirmed"}`)
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/orders/ord-1/status", body)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if store.updatedID != "ord-1" || store.updatedStat != "confirmed" {
			t.Errorf("unexpected status update: %s -> %s", store.updatedID, store.updatedStat)
		}
	})

	t.Run("1-click yalidine export queues outbox event", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/orders/ord-1/yalidine", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
		}
		if store.yalidineID != "ord-1" {
			t.Errorf("expected yalidine order ord-1, got %q", store.yalidineID)
		}
	})
}

func TestDashboardHandler_PublishPurgesCloudflareAndIntegrationsFields(t *testing.T) {
	var purgedFiles []string
	cfServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/zones/zone-123/purge_cache" {
			t.Errorf("unexpected cloudflare path: %s", r.URL.Path)
		}
		var payload struct {
			Files []string `json:"files"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode purge payload: %v", err)
		}
		purgedFiles = append(purgedFiles, payload.Files...)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"errors":[]}`))
	}))
	defer cfServer.Close()

	purger, err := storage.NewCloudflarePurger(storage.CloudflarePurgerConfig{
		APIToken: "cf-test-token",
		ZoneID:   "zone-123",
		BaseURL:  cfServer.URL,
	})
	if err != nil {
		t.Fatalf("NewCloudflarePurger: %v", err)
	}

	store := &stubDashboardStore{
		publishedPage: DashboardPageRecord{
			ID:           "p1",
			Slug:         "home",
			Status:       "published",
			Version:      3,
			StoreName:    "Dzair Shop",
			Subdomain:    "dzair",
			CustomDomain: "dzairshop.dz",
		},
		integrations: DashboardStoreIntegrations{
			StoreID:          "st-1",
			StoreName:        "Dzair Shop",
			Subdomain:        "dzair",
			AdsCurrency:      "USD",
			AdsFXRateDZD:     220,
			GSheetsSheetName: "Orders",
		},
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	h := NewDashboardHandler(DashboardHandlerConfig{
		Store:       store,
		CachePurger: purger,
		BaseDomain:  "storestore.dz",
		Logger:      logger,
	})

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := middleware.WithAuth(req.Context(), middleware.AuthClaims{
				UserID:   "u-1",
				TenantID: "t-1",
				Email:    "seller@dz.com",
				Role:     "owner",
			})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.Mount(r)

	t.Run("publish purges subdomain and active custom domain from cloudflare", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/pages/current/publish", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		want := map[string]bool{
			"https://dzair.storestore.dz/": false,
			"https://dzairshop.dz/":        false,
		}
		for _, f := range purgedFiles {
			if _, ok := want[f]; ok {
				want[f] = true
			}
		}
		for u, seen := range want {
			if !seen {
				t.Errorf("expected cloudflare purge for %s, got %v", u, purgedFiles)
			}
		}
	})

	t.Run("update and get store integrations handles gsheets and ads fx fields", func(t *testing.T) {
		body := bytes.NewBufferString(`{
			"ads_currency": "eur",
			"ads_fx_rate_dzd": 245.5,
			"gsheets_spreadsheet_id": "sheet-abc-123",
			"gsheets_sheet_name": "Commandes",
			"gsheets_access_token": "ya29.secret-token"
		}`)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/store/integrations", body)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var out DashboardStoreIntegrations
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal integrations: %v", err)
		}
		if out.AdsCurrency != "EUR" || out.AdsFXRateDZD != 245.5 {
			t.Errorf("unexpected ads fx fields: currency=%q rate=%v", out.AdsCurrency, out.AdsFXRateDZD)
		}
		if out.GSheetsSpreadsheetID != "sheet-abc-123" || out.GSheetsSheetName != "Commandes" || !out.HasGSheetsAccessToken {
			t.Errorf("unexpected gsheets fields: %+v", out)
		}
		if strings.Contains(rec.Body.String(), "ya29.secret-token") {
			t.Error("gsheets_access_token must never be returned in plaintext")
		}
	})

	t.Run("update store integrations rejects invalid ads_currency and ads_fx_rate_dzd", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/store/integrations", bytes.NewBufferString(`{"ads_currency":"GBP"}`))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid ads_currency, got %d", rec.Code)
		}

		req2 := httptest.NewRequest(http.MethodPut, "/api/v1/store/integrations", bytes.NewBufferString(`{"ads_fx_rate_dzd":0}`))
		rec2 := httptest.NewRecorder()
		r.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for non-positive ads_fx_rate_dzd, got %d", rec2.Code)
		}
	})
}
