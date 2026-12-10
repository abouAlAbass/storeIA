package middleware

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type stubTenantResolver struct {
	tenants map[string]TenantInfo
	calls   atomic.Int32
}

func (s *stubTenantResolver) ResolveBySubdomain(_ context.Context, subdomain string) (TenantInfo, error) {
	s.calls.Add(1)
	info, ok := s.tenants[subdomain]
	if !ok {
		return TenantInfo{}, ErrTenantNotFound
	}
	return info, nil
}

func TestExtractSubdomain(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		base    string
		want    string
		wantErr error
	}{
		{name: "valid subdomain", host: "boutique.domaine.dz", base: "domaine.dz", want: "boutique"},
		{name: "valid with port and uppercase", host: "Ma-Boutique.Domaine.DZ:8080", base: "domaine.dz", want: "ma-boutique"},
		{name: "valid trailing dot", host: "shop1.domaine.dz.", base: "domaine.dz", want: "shop1"},
		{name: "reserved www", host: "www.domaine.dz", base: "domaine.dz", wantErr: ErrReservedSubdomain},
		{name: "reserved api", host: "api.domaine.dz", base: "domaine.dz", wantErr: ErrReservedSubdomain},
		{name: "reserved admin", host: "admin.domaine.dz", base: "domaine.dz", wantErr: ErrReservedSubdomain},
		{name: "reserved dashboard", host: "dashboard.domaine.dz", base: "domaine.dz", wantErr: ErrReservedSubdomain},
		{name: "apex domain", host: "domaine.dz", base: "domaine.dz", wantErr: ErrInvalidSubdomain},
		{name: "multi-level subdomain", host: "a.b.domaine.dz", base: "domaine.dz", wantErr: ErrInvalidSubdomain},
		{name: "ip address", host: "127.0.0.1:8080", base: "domaine.dz", wantErr: ErrInvalidSubdomain},
		{name: "leading hyphen", host: "-bad.domaine.dz", base: "domaine.dz", wantErr: ErrInvalidSubdomain},
		{name: "underscore invalid", host: "my_shop.domaine.dz", base: "domaine.dz", wantErr: ErrInvalidSubdomain},
		{name: "wrong base domain", host: "boutique.other.dz", base: "domaine.dz", wantErr: ErrInvalidSubdomain},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractSubdomain(tc.host, tc.base)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected error %v, got %v (sub=%q)", tc.wantErr, err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTenantLRUCache_BoundedEvictionAndTTL(t *testing.T) {
	// Size budget small enough to hold only 2 entries.
	sample := TenantInfo{
		TenantID: "11111111-1111-4111-8111-111111111111",
		Slug:     "shop1",
		Status:   "active",
		Host:     "shop1.domaine.dz",
	}
	entrySize := estimateTenantItemBytes("shop1", sample)
	cache := NewTenantLRUCache(entrySize*2+10, 1*time.Minute)

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }

	cache.Set("shop1", sample)
	cache.Set("shop2", TenantInfo{TenantID: "22222222-2222-4222-8222-222222222222", Slug: "shop2", Status: "active", Host: "shop2.domaine.dz"})

	// Access shop1 so shop2 becomes LRU.
	if _, ok := cache.Get("shop1"); !ok {
		t.Fatal("expected shop1 cache hit")
	}

	// Inserting shop3 must evict shop2 and stay <= maxBytes.
	cache.Set("shop3", TenantInfo{TenantID: "33333333-3333-4333-8333-333333333333", Slug: "shop3", Status: "active", Host: "shop3.domaine.dz"})

	if cache.Bytes() > cache.maxBytes {
		t.Fatalf("cache exceeded maxBytes: %d > %d", cache.Bytes(), cache.maxBytes)
	}
	if _, ok := cache.Get("shop2"); ok {
		t.Fatal("expected shop2 to be evicted as LRU")
	}
	if _, ok := cache.Get("shop1"); !ok {
		t.Fatal("expected shop1 to remain cached")
	}
	if _, ok := cache.Get("shop3"); !ok {
		t.Fatal("expected shop3 to be cached")
	}

	// Advance clock past TTL.
	now = now.Add(2 * time.Minute)
	if _, ok := cache.Get("shop1"); ok {
		t.Fatal("expected shop1 to expire after TTL")
	}
}

func TestTenantLRUCache_ClampsTo25MiB(t *testing.T) {
	cache := NewTenantLRUCache(100*1024*1024, time.Minute)
	if cache.maxBytes != MaxTenantCacheBytes {
		t.Fatalf("expected maxBytes clamped to %d, got %d", MaxTenantCacheBytes, cache.maxBytes)
	}
}

func TestTenantMiddleware_ResolvesCachesAndRejects(t *testing.T) {
	resolver := &stubTenantResolver{
		tenants: map[string]TenantInfo{
			"boutique": {
				TenantID: "11111111-1111-4111-8111-111111111111",
				Slug:     "boutique",
				Status:   "active",
			},
			"suspended": {
				TenantID: "22222222-2222-4222-8222-222222222222",
				Slug:     "suspended",
				Status:   "suspended",
			},
		},
	}

	mw := TenantMiddleware(TenantMiddlewareConfig{
		BaseDomain: "domaine.dz",
		Resolver:   resolver,
		Cache:      NewTenantLRUCache(MaxTenantCacheBytes, 5*time.Minute),
		Logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	var captured TenantInfo
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info, ok := TenantFromContext(r.Context())
		if !ok {
			t.Error("expected tenant in context")
		}
		captured = info
		w.WriteHeader(http.StatusOK)
	}))

	// First request hits resolver.
	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	req1.Host = "boutique.domaine.dz"
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec1.Code, rec1.Body.String())
	}
	if captured.TenantID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("unexpected tenant id: %q", captured.TenantID)
	}
	if resolver.calls.Load() != 1 {
		t.Fatalf("expected 1 resolver call, got %d", resolver.calls.Load())
	}

	// Second request served from LRU cache.
	req2 := httptest.NewRequest(http.MethodGet, "/products", nil)
	req2.Host = "BOUTIQUE.domaine.dz:443"
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on cached request, got %d", rec2.Code)
	}
	if resolver.calls.Load() != 1 {
		t.Fatalf("expected cached lookup (1 resolver call), got %d", resolver.calls.Load())
	}

	// Reserved subdomain rejected with 403 without hitting resolver.
	reqReserved := httptest.NewRequest(http.MethodGet, "/", nil)
	reqReserved.Host = "admin.domaine.dz"
	recReserved := httptest.NewRecorder()
	handler.ServeHTTP(recReserved, reqReserved)

	if recReserved.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reserved subdomain, got %d", recReserved.Code)
	}
	if resolver.calls.Load() != 1 {
		t.Fatalf("reserved subdomain should not call resolver, got %d calls", resolver.calls.Load())
	}

	// Unknown tenant returns 404.
	reqUnknown := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUnknown.Host = "inconnu.domaine.dz"
	recUnknown := httptest.NewRecorder()
	handler.ServeHTTP(recUnknown, reqUnknown)

	if recUnknown.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown tenant, got %d", recUnknown.Code)
	}

	// Suspended tenant returns 403.
	reqSusp := httptest.NewRequest(http.MethodGet, "/", nil)
	reqSusp.Host = "suspended.domaine.dz"
	recSusp := httptest.NewRecorder()
	handler.ServeHTTP(recSusp, reqSusp)

	if recSusp.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for suspended tenant, got %d", recSusp.Code)
	}
}

func TestTenantFromSlugMiddleware(t *testing.T) {
	resolver := &stubTenantResolver{
		tenants: map[string]TenantInfo{
			"piassa": {
				TenantID: "tenant-piassa",
				Slug:     "piassa",
				Status:   "active",
			},
		},
	}

	r := chi.NewRouter()
	r.Route("/s/{slug}", func(pub chi.Router) {
		pub.Use(TenantFromSlugMiddleware(TenantMiddlewareConfig{
			Resolver: resolver,
			Cache:    NewTenantLRUCache(MaxTenantCacheBytes, time.Minute),
			Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
		}))
		pub.Get("/", func(w http.ResponseWriter, r *http.Request) {
			info, ok := TenantFromContext(r.Context())
			if !ok {
				t.Errorf("expected tenant in context")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(info.TenantID))
		})
	})

	// Both /s/piassa and /s/piassa/ must resolve the tenant on a single domain host.
	for _, path := range []string{"/s/piassa", "/s/piassa/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "store.itkan.tech"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "tenant-piassa" {
			t.Fatalf("path %s: expected 200 tenant-piassa, got %d %q", path, rec.Code, rec.Body.String())
		}
	}
	if resolver.calls.Load() != 1 {
		t.Fatalf("expected 1 resolver call with LRU cache hit on second request, got %d", resolver.calls.Load())
	}

	// Reserved slug must return 403.
	reqRes := httptest.NewRequest(http.MethodGet, "/s/admin", nil)
	reqRes.Host = "store.itkan.tech"
	recRes := httptest.NewRecorder()
	r.ServeHTTP(recRes, reqRes)
	if recRes.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reserved slug, got %d", recRes.Code)
	}

	// Unknown slug must return 404.
	reqMissing := httptest.NewRequest(http.MethodGet, "/s/unknown-shop", nil)
	reqMissing.Host = "store.itkan.tech"
	recMissing := httptest.NewRecorder()
	r.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown slug, got %d", recMissing.Code)
	}
}
