package storefront

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"storestore/internal/api"
	"storestore/internal/middleware"
	"storestore/internal/storefront/templates"
)

type stubPageStore struct {
	rec PublishedPageRecord
	err error
}

func (s *stubPageStore) GetPublishedHomePage(_ context.Context, _ string) (PublishedPageRecord, error) {
	if s.err != nil {
		return PublishedPageRecord{}, s.err
	}
	return s.rec, nil
}

const sampleValidSchemaJSON = `{
	"schema_version": 1,
	"locale": "ar",
	"theme": {
		"brand_primary": "#1D4ED8",
		"brand_surface": "#FFFFFF"
	},
	"blocks": [
		{
			"id": "hero-1",
			"type": "hero",
			"props": {
				"headline": "عطر فاخر",
				"subheadline": "توصيل سريع 58 ولاية",
				"image_url": "https://cdn.example.dz/perfume.webp",
				"price_dzd": 3500,
				"cta_label": "اطلب الآن"
			}
		},
		{
			"id": "cod-1",
			"type": "cod_form",
			"props": {
				"title": "استمارة الطلب",
				"submit_label": "تأكيد الطلب",
				"unit_price_dzd": 3500,
				"enable_stop_desk": true,
				"show_quantity": true
			}
		}
	]
}`

func TestHandlePublicHomeSetsCacheControlAndRendersHTML(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	store := &stubPageStore{
		rec: PublishedPageRecord{
			StoreID:       "store-1",
			StoreName:     "متجر الأصالة",
			DefaultLocale: "ar",
			Currency:      "DZD",
			BrandPrimary:  "#1D4ED8",
			BrandSurface:  "#FFFFFF",
			RawSDUISchema: []byte(sampleValidSchemaJSON),
			ShippingRates: []templates.WilayaShippingOption{
				{Code: 16, Name: "Alger", HomeFeeDZD: 400, StopDeskFeeDZD: 300},
			},
		},
	}

	h := NewHandler(HandlerConfig{
		Store:         store,
		StylesheetURL: "/assets/storefront.css",
		Logger:        logger,
	})

	r := chi.NewRouter()
	h.MountPublic(r)

	req := httptest.NewRequest(http.MethodGet, "https://asala.domaine.dz/", nil)
	req = req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
		TenantID: "tenant-1",
		Slug:     "asala",
		Status:   "active",
		Host:     "asala.domaine.dz",
	}))
	rec := httptest.NewRecorder()

	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("unexpected Content-Type: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != PublicCacheControlHeader {
		t.Errorf("expected Cache-Control %q, got %q", PublicCacheControlHeader, cc)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`lang="ar" dir="rtl"`,
		`--brand-primary:#1D4ED8`,
		`--brand-on-primary:#FFFFFF`,
		`property="og:url" content="https://asala.domaine.dz/"`,
		`<link rel="stylesheet" href="/assets/storefront.css"`,
		`3 500 DZD`,
		`data-preview="false"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("response HTML missing %q", want)
		}
	}
	if strings.Contains(body, "fbevents.js") || strings.Contains(body, "analytics.tiktok.com") {
		t.Error("pixels should not be injected when pixel IDs are unset")
	}
}

func TestHandlePublicHomeAppliesStoreDefaultsBeforeValidation(t *testing.T) {
	const minimalSchemaJSON = `{
		"schema_version": 1,
		"blocks": [
			{
				"id": "hero-1",
				"type": "hero",
				"props": {
					"headline": "Montre Classique",
					"image_url": "https://cdn.example.dz/watch.webp",
					"price_dzd": 4900,
					"cta_label": "Commander"
				}
			}
		]
	}`

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	store := &stubPageStore{
		rec: PublishedPageRecord{
			StoreID:       "store-fr",
			StoreName:     "Atelier Alger",
			DefaultLocale: "fr",
			Currency:      "EUR",
			BrandPrimary:  "#FACC15", // bright yellow -> YIQ contrast should compute dark text (#111827)
			BrandSurface:  "#F8FAFC",
			RawSDUISchema: []byte(minimalSchemaJSON),
		},
	}

	h := NewHandler(HandlerConfig{
		Store:         store,
		StylesheetURL: "/assets/storefront.css",
		Logger:        logger,
	})

	r := chi.NewRouter()
	h.MountPublic(r)

	req := httptest.NewRequest(http.MethodGet, "https://atelier.domaine.dz/", nil)
	req = req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
		TenantID: "tenant-fr",
		Slug:     "atelier",
		Status:   "active",
		Host:     "atelier.domaine.dz",
	}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	for _, want := range []string{
		`lang="fr" dir="ltr"`,
		`--brand-primary:#FACC15`,
		`--brand-on-primary:#111827`,
		`--brand-surface:#F8FAFC`,
		`4 900 EUR`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("response HTML missing store default %q", want)
		}
	}
}

func TestHandlePublicHomeInjectsPixelsConditionallyAndSkipsInPreview(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	store := &stubPageStore{
		rec: PublishedPageRecord{
			StoreID:       "store-1",
			StoreName:     "متجر الأصالة",
			DefaultLocale: "ar",
			Currency:      "DZD",
			BrandPrimary:  "#1D4ED8",
			BrandSurface:  "#FFFFFF",
			MetaPixelID:   "123456789012345",
			TikTokPixelID: "CABCDEF123456",
			RawSDUISchema: []byte(sampleValidSchemaJSON),
			ShippingRates: []templates.WilayaShippingOption{
				{Code: 16, Name: "Alger", HomeFeeDZD: 400, StopDeskFeeDZD: 300},
			},
		},
	}

	h := NewHandler(HandlerConfig{
		Store:         store,
		StylesheetURL: "/assets/storefront.css",
		Logger:        logger,
	})

	r := chi.NewRouter()
	h.MountPublic(r)
	h.MountPreview(r)

	t.Run("public home injects Meta and TikTok pixels", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://asala.domaine.dz/", nil)
		req = req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
			TenantID: "tenant-1",
			Slug:     "asala",
			Status:   "active",
			Host:     "asala.domaine.dz",
		}))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			`data-meta-pixel="123456789012345"`,
			`https://connect.facebook.net/en_US/fbevents.js`,
			`data-tiktok-pixel="CABCDEF123456"`,
			`https://analytics.tiktok.com/i18n/pixel/events.js`,
			`name="event_id" value=""`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("public HTML missing %q", want)
			}
		}
	})

	t.Run("preview mode never injects pixels", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/preview/render", bytes.NewBufferString(sampleValidSchemaJSON))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "fbevents.js") || strings.Contains(body, "analytics.tiktok.com") {
			t.Error("preview HTML must not inject Meta or TikTok pixels")
		}
	})
}

func TestHandlePublicHomeReturns404WhenNotFound(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	h := NewHandler(HandlerConfig{
		Store:  &stubPageStore{err: ErrPageNotFound},
		Logger: logger,
	})

	r := chi.NewRouter()
	h.MountPublic(r)

	req := httptest.NewRequest(http.MethodGet, "https://asala.domaine.dz/", nil)
	req = req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
		TenantID: "tenant-1",
		Slug:     "asala",
		Status:   "active",
	}))
	rec := httptest.NewRecorder()

	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("expected Cache-Control no-store on 404, got %q", cc)
	}
}

func TestHandlePreviewRenderDirectAndWrappedPayloads(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	h := NewHandler(HandlerConfig{Logger: logger})

	r := chi.NewRouter()
	h.MountPreview(r)

	t.Run("direct schema json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/preview/render", bytes.NewBufferString(sampleValidSchemaJSON))
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("unexpected Content-Type: %q", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("expected Cache-Control no-store, got %q", cc)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
			t.Errorf("expected iframe-safe CSP, got %q", csp)
		}
		if !strings.Contains(rec.Body.String(), `data-preview="true"`) {
			t.Error("expected preview attribute in rendered HTML")
		}
	})

	t.Run("wrapped envelope json", func(t *testing.T) {
		wrapped := `{"store_name":"Boutique Test","sdui_schema":` + sampleValidSchemaJSON + `}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/preview/render", bytes.NewBufferString(wrapped))
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Boutique Test") {
			t.Error("expected wrapped store_name in rendered HTML")
		}
	})

	t.Run("invalid draft returns 400 json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/preview/render", bytes.NewBufferString(`{"schema_version":99,"blocks":[]}`))
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("expected JSON error response, got %q", ct)
		}
	})
}

type stubThankYouStore struct {
	rec api.OrderThankYouRecord
	err error
}

func (s *stubThankYouStore) GetOrderForThankYou(_ context.Context, _, _ string) (api.OrderThankYouRecord, error) {
	if s.err != nil {
		return api.OrderThankYouRecord{}, s.err
	}
	return s.rec, nil
}

func TestStorefrontAssetsAndAlpineSizeLimit(t *testing.T) {
	js := CODCheckoutJS()
	if len(js) == 0 {
		t.Fatal("CODCheckoutJS is empty")
	}
	if len(js) >= 15*1000 {
		t.Fatalf("CODCheckoutJS exceeds 15 Ko budget: %d bytes", len(js))
	}
	jsStr := string(js)
	for _, want := range []string{
		"crypto.randomUUID",
		"getSlugPrefix() + '/e'",
		"navigator.sendBeacon(beaconUrl",
		"'PageView'",
		"'ViewContent'",
		"'Purchase'",
		"'_fbp'",
		"'_fbc'",
		"'_ttp'",
		"'ttclid'",
		"meta_fbp",
		"meta_fbc",
		"tiktok_ttp",
		"tiktok_ttclid",
		"eventID",
		"event_id",
	} {
		if !strings.Contains(jsStr, want) {
			t.Errorf("CODCheckoutJS missing expected tracking snippet %q", want)
		}
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	h := NewHandler(HandlerConfig{Logger: logger})
	r := chi.NewRouter()
	h.MountAssets(r)

	t.Run("serves dz-geo-v1.json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/data/dz-geo-v1.json", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("unexpected Content-Type: %q", ct)
		}
		if !strings.Contains(rec.Body.String(), `"El Meniaa"`) {
			t.Error("expected wilaya 58 El Meniaa in dz-geo-v1.json response")
		}
	})

	t.Run("serves cod-checkout.js", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/cod-checkout.js", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "codCheckout") {
			t.Error("expected codCheckout Alpine component in JS response")
		}
	})

	t.Run("serves storefront.css", func(t *testing.T) {
		if len(StorefrontCSS()) == 0 {
			t.Fatal("StorefrontCSS is empty")
		}
		req := httptest.NewRequest(http.MethodGet, "/assets/storefront.css", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/css; charset=utf-8" {
			t.Errorf("unexpected Content-Type: %q", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=86400" {
			t.Errorf("expected Cache-Control %q, got %q", "public, max-age=86400", cc)
		}
		if rec.Body.Len() == 0 {
			t.Error("expected non-empty CSS body")
		}
	})
}

func TestHandleThankYouRendersOrderAndWhatsAppButton(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	h := NewHandler(HandlerConfig{
		OrderStore: &stubThankYouStore{
			rec: api.OrderThankYouRecord{
				StoreName:     "متجر الأصالة",
				Locale:        "ar",
				Currency:      "DZD",
				BrandPrimary:  "#1D4ED8",
				BrandSurface:  "#FFFFFF",
				WhatsAppPhone: "0551928374",
				OrderNumber:   "DZ-261204-AB12CD",
				CustomerName:  "كريم بن علي",
				CustomerPhone: "0661842953",
				WilayaCode:    16,
				WilayaNameFR:  "Alger",
				WilayaNameAR:  "الجزائر",
				Commune:       "Bab Ezzouar",
				DeliveryType:  "stop_desk",
				Items: []api.OrderItem{
					{Label: "عطر فاخر", Variant: "100ml", Quantity: 1, UnitPriceDZD: 3500, LineTotalDZD: 3500},
				},
				SubtotalDZD: 3500,
				ShippingDZD: 300,
				TotalDZD:    3800,
			},
		},
		Logger: logger,
	})

	r := chi.NewRouter()
	h.MountPublic(r)

	req := httptest.NewRequest(http.MethodGet, "https://asala.domaine.dz/orders/DZ-261204-AB12CD/thank-you", nil)
	req = req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
		TenantID: "tenant-1",
		Slug:     "asala",
		Status:   "active",
	}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("expected Cache-Control no-store on thank-you page, got %q", cc)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`DZ-261204-AB12CD`,
		`3 800 DZD`,
		`https://wa.me/213551928374?text=`,
		`data-whatsapp-confirm`,
		`dir="ltr" class="tabular-nums`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("thank-you HTML missing %q", want)
		}
	}
}
