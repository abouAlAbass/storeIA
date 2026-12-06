package dashboard

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-chi/chi/v5"
)

func TestDashboardHandler_ServesSPAAndAssets(t *testing.T) {
	mockFS := fstest.MapFS{
		"index.html": {
			Data: []byte("<!doctype html><html><body><div id=\"root\"></div></body></html>"),
		},
		"assets/app-abc123.js": {
			Data: []byte("console.log('storestore');"),
		},
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := chi.NewRouter()
	NewHandler(mockFS, logger).Mount(r)

	t.Run("root /app redirects to /app/", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusMovedPermanently {
			t.Fatalf("expected 301, got %d", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/app/" {
			t.Fatalf("expected Location /app/, got %q", loc)
		}
	})

	t.Run("/app/ serves index.html with no-store", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app/", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("expected Cache-Control no-store, got %q", cc)
		}
		if !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("expected index.html body, got %q", rec.Body.String())
		}
	})

	t.Run("SPA deep link falls back to index.html", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app/orders/123", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `id="root"`) {
			t.Errorf("expected SPA index fallback, got %q", rec.Body.String())
		}
	})

	t.Run("hashed asset gets immutable cache header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app/assets/app-abc123.js", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("expected immutable Cache-Control, got %q", cc)
		}
		if !strings.Contains(rec.Body.String(), "storestore") {
			t.Errorf("unexpected asset body %q", rec.Body.String())
		}
	})

	t.Run("missing asset returns 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/app/assets/missing.js", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("/dashboard redirects to /app/", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusMovedPermanently {
			t.Fatalf("expected 301, got %d", rec.Code)
		}
	})
}
