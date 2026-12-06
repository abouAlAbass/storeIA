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

func TestNormalizeAndValidateDZPhone(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"0550482916", "0550482916"},
		{"0661 84 29 53", "0661842953"},
		{"+213 770-45-89-12", "0770458912"},
		{"00213 552.88.14.90", "0552881490"},
		{"213662194832", "0662194832"},
		{"551928374", "0551928374"},
		{"٠٥٥١٩٢٨٣٧٤", "0551928374"},
	}
	for _, tc := range validCases {
		got, err := NormalizeAndValidateDZPhone(tc.in)
		if err != nil {
			t.Errorf("NormalizeAndValidateDZPhone(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeAndValidateDZPhone(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalidCases := []string{
		"",
		"0214567890",  // landline 02, not 05/06/07
		"0850123456",  // invalid prefix 08
		"055012345",   // too short
		"05501234567", // too long
		"0555555555",  // repeated digits
		"0666666666",  // repeated digits
		"0700000000",  // repeated zeros
		"0511111112",  // 7 identical subscriber digits
		"0512345678",  // ascending sequence
		"0550123456",  // 7-digit ascending sequence
		"0698765432",  // descending sequence
		"0712121212",  // repeating 2-digit pattern
		"0501010101",  // repeating 2-digit pattern
	}
	for _, raw := range invalidCases {
		if got, err := NormalizeAndValidateDZPhone(raw); err == nil {
			t.Errorf("NormalizeAndValidateDZPhone(%q) expected error, got %q", raw, got)
		}
	}
}

func TestPhoneHashingMetaAndTikTokCompliance(t *testing.T) {
	metaHash := HashPhoneForMetaCAPI("0550123456")
	ttHash := HashPhoneForTikTokEvents("0550123456")
	if len(metaHash) != 64 || len(ttHash) != 64 {
		t.Fatalf("expected 64-char SHA-256 hex hashes, got len(%d) and len(%d)", len(metaHash), len(ttHash))
	}
	if metaHash == ttHash {
		t.Fatal("Meta (213...) and TikTok (+213...) phone hashes must differ")
	}
}

func TestCloudflareTurnstileVerifier(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.FormValue("secret") != "test-secret" {
			t.Errorf("unexpected secret: %q", r.FormValue("secret"))
		}
		w.Header().Set("Content-Type", "application/json")
		if r.FormValue("response") == "good-token" {
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":false,"error-codes":["invalid-input-response"]}`))
	}))
	defer srv.Close()

	v := NewCloudflareTurnstileVerifier("test-secret")
	v.verifyURL = srv.URL

	ok, err := v.Verify(context.Background(), "good-token", "1.2.3.4")
	if err != nil || !ok {
		t.Fatalf("expected valid token to pass, ok=%v err=%v", ok, err)
	}
	ok, err = v.Verify(context.Background(), "bad-token", "1.2.3.4")
	if err != nil || ok {
		t.Fatalf("expected invalid token to fail cleanly, ok=%v err=%v", ok, err)
	}
}

type stubPublicOrderStore struct {
	storeCtx StoreOrderContext
	history  PhoneRiskHistory
	lastIn   CreateOrderInput
	err      error
}

func (s *stubPublicOrderStore) CreatePublicOrder(
	_ context.Context,
	_ string,
	_ int16,
	_ string,
	_ time.Time,
	build func(storeCtx StoreOrderContext, history PhoneRiskHistory) (CreateOrderInput, error),
) (CreatedOrderRecord, StoreOrderContext, error) {
	if s.err != nil {
		return CreatedOrderRecord{}, StoreOrderContext{}, s.err
	}
	in, err := build(s.storeCtx, s.history)
	if err != nil {
		return CreatedOrderRecord{}, StoreOrderContext{}, err
	}
	s.lastIn = in
	return CreatedOrderRecord{
		ID:          "11111111-1111-4111-8111-111111111111",
		OrderNumber: in.OrderNumber,
		Status:      "new",
		CreatedAt:   time.Now().UTC(),
	}, s.storeCtx, nil
}

type stubTurnstile struct {
	ok  bool
	err error
}

func (s stubTurnstile) Verify(_ context.Context, _, _ string) (bool, error) {
	return s.ok, s.err
}

const sampleOrderPageSchema = `{
	"schema_version": 1,
	"locale": "ar",
	"currency": "DZD",
	"blocks": [
		{
			"id": "hero-1",
			"type": "hero",
			"props": {
				"headline": "ساعة ذكية برو",
				"image_url": "https://cdn.example.dz/watch.webp",
				"price_dzd": 4900,
				"cta_label": "اطلب الآن"
			}
		},
		{
			"id": "packs-1",
			"type": "offer_packs",
			"props": {
				"title": "اختر العرض",
				"packs": [
					{"id": "pack-1", "label": "قطعة واحدة", "quantity": 1, "price_dzd": 4900, "is_default": true},
					{"id": "pack-2", "label": "قطعتان", "quantity": 2, "price_dzd": 8500, "free_shipping": true}
				]
			}
		},
		{
			"id": "cod-1",
			"type": "cod_form",
			"props": {
				"title": "استمارة الطلب",
				"submit_label": "تأكيد الطلب",
				"unit_price_dzd": 4900,
				"enable_stop_desk": true,
				"show_quantity": true
			}
		}
	]
}`

func newOrderTestRequest(t *testing.T, payload any) *http.Request {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://noor.domaine.dz/api/public/orders", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	return req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
		TenantID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Slug:     "noor",
		Status:   "active",
		Host:     "noor.domaine.dz",
	}))
}

func TestPublicOrdersHandlerEndToEnd(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))

	baseStore := func() *stubPublicOrderStore {
		return &stubPublicOrderStore{
			storeCtx: StoreOrderContext{
				StoreID:        "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
				StoreName:      "متجر النور",
				Locale:         "ar",
				Currency:       "DZD",
				WhatsAppPhone:  "0551928374",
				PageID:         "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
				RawSDUISchema:  []byte(sampleOrderPageSchema),
				HomeFeeDZD:     400,
				StopDeskFeeDZD: 250,
				HasShippingRow: true,
			},
		}
	}

	t.Run("valid order with pack and stop-desk succeeds", func(t *testing.T) {
		store := baseStore()
		h := NewPublicOrdersHandler(PublicOrdersHandlerConfig{
			Store:            store,
			Turnstile:        stubTurnstile{ok: true},
			EnforceTurnstile: true,
			Logger:           logger,
		})
		r := chi.NewRouter()
		h.Mount(r)

		rec := httptest.NewRecorder()
		req := newOrderTestRequest(t, PublicOrderRequest{
			CustomerName:        "كريم بن علي",
			CustomerPhone:       "+213 551 92 83 74",
			WilayaCode:          16,
			Commune:             "Bab Ezzouar",
			DeliveryType:        "stop_desk",
			SelectedPackID:      "pack-1",
			Variant:             "أسود",
			Quantity:            1,
			EventID:             "dddddddd-dddd-4ddd-8ddd-dddddddddddd",
			FillTimeMs:          8500,
			CFTurnstileResponse: "valid-token",
		})
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp PublicOrderResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.SubtotalDZD != 4900 || resp.ShippingDZD != 250 || resp.TotalDZD != 5150 {
			t.Errorf("unexpected pricing: %+v", resp)
		}
		if resp.RiskScore != 0 {
			t.Errorf("expected risk_score 0 for clean order, got %d", resp.RiskScore)
		}
		if resp.TrackingEventID != "dddddddd-dddd-4ddd-8ddd-dddddddddddd" {
			t.Errorf("expected client event_id preserved, got %q", resp.TrackingEventID)
		}
		if !strings.HasPrefix(resp.WhatsAppURL, "https://wa.me/213551928374?text=") {
			t.Errorf("unexpected whatsapp_url: %q", resp.WhatsAppURL)
		}
		if !strings.HasPrefix(resp.ThankYouURL, "/orders/DZ-") {
			t.Errorf("unexpected thank_you_url: %q", resp.ThankYouURL)
		}
		if store.lastIn.CustomerPhone != "0551928374" {
			t.Errorf("expected normalized phone 0551928374, got %q", store.lastIn.CustomerPhone)
		}
	})

	t.Run("rejects honeypot", func(t *testing.T) {
		h := NewPublicOrdersHandler(PublicOrdersHandlerConfig{Store: baseStore(), Logger: logger})
		r := chi.NewRouter()
		h.Mount(r)

		rec := httptest.NewRecorder()
		req := newOrderTestRequest(t, PublicOrderRequest{
			CustomerName:  "Karim Benali",
			CustomerPhone: "0551928374",
			WilayaCode:    16,
			Commune:       "Bab Ezzouar",
			DeliveryType:  "home",
			FillTimeMs:    5000,
			Website:       "https://spam.bot",
		})
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on honeypot, got %d", rec.Code)
		}
	})

	t.Run("rejects fill time under 2 seconds", func(t *testing.T) {
		h := NewPublicOrdersHandler(PublicOrdersHandlerConfig{Store: baseStore(), Logger: logger})
		r := chi.NewRouter()
		h.Mount(r)

		rec := httptest.NewRecorder()
		req := newOrderTestRequest(t, PublicOrderRequest{
			CustomerName:  "Karim Benali",
			CustomerPhone: "0551928374",
			WilayaCode:    16,
			Commune:       "Bab Ezzouar",
			DeliveryType:  "home",
			FillTimeMs:    1200,
		})
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on fast submit, got %d", rec.Code)
		}
	})

	t.Run("rejects failed turnstile", func(t *testing.T) {
		h := NewPublicOrdersHandler(PublicOrdersHandlerConfig{
			Store:            baseStore(),
			Turnstile:        stubTurnstile{ok: false},
			EnforceTurnstile: true,
			Logger:           logger,
		})
		r := chi.NewRouter()
		h.Mount(r)

		rec := httptest.NewRecorder()
		req := newOrderTestRequest(t, PublicOrderRequest{
			CustomerName:        "Karim Benali",
			CustomerPhone:       "0551928374",
			WilayaCode:          16,
			Commune:             "Bab Ezzouar",
			DeliveryType:        "home",
			FillTimeMs:          5000,
			CFTurnstileResponse: "invalid",
		})
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on failed turnstile, got %d", rec.Code)
		}
	})

	t.Run("rejects stop_desk when commune has_stopdesk is false", func(t *testing.T) {
		h := NewPublicOrdersHandler(PublicOrdersHandlerConfig{Store: baseStore(), Logger: logger})
		r := chi.NewRouter()
		h.Mount(r)

		rec := httptest.NewRecorder()
		req := newOrderTestRequest(t, PublicOrderRequest{
			CustomerName:  "Karim Benali",
			CustomerPhone: "0551928374",
			WilayaCode:    16,
			Commune:       "Baraki",
			DeliveryType:  "stop_desk",
			FillTimeMs:    5000,
		})
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 when stop_desk unavailable in commune, got %d", rec.Code)
		}
	})

	t.Run("enforces phone rate limit max 2 per 24h per store", func(t *testing.T) {
		store := baseStore()
		store.history.Recent24hCount = 2
		h := NewPublicOrdersHandler(PublicOrdersHandlerConfig{Store: store, Logger: logger})
		r := chi.NewRouter()
		h.Mount(r)

		rec := httptest.NewRecorder()
		req := newOrderTestRequest(t, PublicOrderRequest{
			CustomerName:  "Karim Benali",
			CustomerPhone: "0551928374",
			WilayaCode:    16,
			Commune:       "Bab Ezzouar",
			DeliveryType:  "home",
			FillTimeMs:    5000,
		})
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 on 3rd order in 24h, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("computes elevated risk_score for repeat order and previous returns", func(t *testing.T) {
		store := baseStore()
		store.history.Recent24hCount = 1
		store.history.ReturnedOrCancelledCount = 1
		h := NewPublicOrdersHandler(PublicOrdersHandlerConfig{
			Store:            store,
			Turnstile:        stubTurnstile{ok: true},
			EnforceTurnstile: true,
			Logger:           logger,
		})
		r := chi.NewRouter()
		h.Mount(r)

		rec := httptest.NewRecorder()
		req := newOrderTestRequest(t, PublicOrderRequest{
			CustomerName:        "Ali",
			CustomerPhone:       "0551928374",
			WilayaCode:          16,
			Commune:             "Bab Ezzouar",
			DeliveryType:        "home",
			SelectedPackID:      "pack-2",
			FillTimeMs:          2500,
			CFTurnstileResponse: "valid-token",
		})
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp PublicOrderResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		// Expected: repeat(25) + returned(30) + fast_fill(15) + short_name(15) + missing_address(10) = 95
		if resp.RiskScore != 95 {
			t.Errorf("expected risk_score 95, got %d", resp.RiskScore)
		}
		// pack-2 has free_shipping=true -> shipping must be 0
		if resp.ShippingDZD != 0 || resp.SubtotalDZD != 8500 || resp.TotalDZD != 8500 {
			t.Errorf("expected free shipping on pack-2, got %+v", resp)
		}
	})
}
