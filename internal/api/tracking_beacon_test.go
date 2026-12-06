package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"storestore/internal/middleware"
	"storestore/internal/tracking"
)

type fakeBeaconStore struct {
	tenantID string
	payload  tracking.EventPayload
	called   bool
	err      error
}

func (f *fakeBeaconStore) EnqueueBeaconEvent(_ context.Context, tenantID string, payload tracking.EventPayload) error {
	f.called = true
	f.tenantID = tenantID
	f.payload = payload
	return f.err
}

func TestTrackingBeaconHandler_PageViewAndViewContent(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 4, 22, 30, 0, 0, time.UTC)
	store := &fakeBeaconStore{}
	h := NewTrackingBeaconHandler(TrackingBeaconHandlerConfig{
		Store:  store,
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	})

	r := chi.NewRouter()
	h.Mount(r)

	body := `{"event_name":"ViewContent","event_id":"11111111-1111-4111-8111-111111111111","fbc":"fb.1.123.abc","fbp":"fb.1.123.def","ttclid":"tt-click-1","url":"https://shop.domaine.dz/p/watch","content_ids":["sku-1"],"value_dzd":3500}`
	// sendBeacon often sends text/plain;charset=UTF-8.
	req := httptest.NewRequest(http.MethodPost, "/e", strings.NewReader(body))
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	req.Header.Set("User-Agent", "Mozilla/5.0 Test")
	req.Header.Set("CF-Connecting-IP", "41.100.12.34")
	req.AddCookie(&http.Cookie{Name: "_ttp", Value: "cookie-ttp-1"})
	req = req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
		TenantID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Slug:     "shop",
		Status:   "active",
	}))

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected status 204, got %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("expected Cache-Control to contain no-store, got %q", cc)
	}
	if !store.called {
		t.Fatal("expected EnqueueBeaconEvent to be called")
	}
	if store.tenantID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Errorf("unexpected tenantID: %q", store.tenantID)
	}
	if store.payload.EventName != tracking.EventViewContent {
		t.Errorf("event_name = %q, want ViewContent", store.payload.EventName)
	}
	if store.payload.EventID != "11111111-1111-4111-8111-111111111111" {
		t.Errorf("unexpected event_id: %q", store.payload.EventID)
	}
	if store.payload.FBC != "fb.1.123.abc" || store.payload.FBP != "fb.1.123.def" || store.payload.TTCLID != "tt-click-1" || store.payload.TTP != "cookie-ttp-1" {
		t.Errorf("unexpected tracking ids: %+v", store.payload)
	}
	if store.payload.ClientIP != "41.100.12.34" {
		t.Errorf("client_ip = %q, want 41.100.12.34", store.payload.ClientIP)
	}
	if store.payload.EventTime != fixedNow.Unix() {
		t.Errorf("event_time = %d, want %d", store.payload.EventTime, fixedNow.Unix())
	}
}

func TestTrackingBeaconHandler_RejectsPurchaseAndInvalidEventID(t *testing.T) {
	t.Parallel()

	store := &fakeBeaconStore{}
	h := NewTrackingBeaconHandler(TrackingBeaconHandlerConfig{
		Store:  store,
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	r := chi.NewRouter()
	h.Mount(r)

	tests := []struct {
		name string
		body string
	}{
		{"rejects Purchase via beacon", `{"event_name":"Purchase","event_id":"11111111-1111-4111-8111-111111111111"}`},
		{"rejects invalid UUID", `{"event_name":"PageView","event_id":"not-a-uuid"}`},
		{"rejects empty payload", ``},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/e", strings.NewReader(tc.body))
			req = req.WithContext(middleware.WithTenant(req.Context(), middleware.TenantInfo{
				TenantID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
				Slug:     "shop",
				Status:   "active",
			}))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
			}
		})
	}

	if store.called {
		t.Error("store should not have been called for invalid requests")
	}
}

func TestBuildPurchaseTrackingPayload(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 12, 4, 22, 45, 0, 0, time.UTC)
	payload := buildPurchaseTrackingPayload(
		CreateOrderInput{
			StoreID:         "store-1",
			CustomerPhone:   "0550123456",
			TotalDZD:        4400,
			TrackingEventID: "33333333-3333-4333-8333-333333333333",
			MetaFBC:         "fb.1.123.fbc",
			MetaFBP:         "fb.1.123.fbp",
			TikTokTTCLID:    "ttclid-1",
			TikTokTTP:       "ttp-1",
			ClientIP:        "41.100.1.2",
			ClientUserAgent: "Mozilla/5.0",
			EventSourceURL:  "https://shop.domaine.dz/",
			Items: []OrderItem{
				{PackID: "pack-2", Label: "Offre 2 pièces", Quantity: 2, UnitPriceDZD: 2200, LineTotalDZD: 4400},
			},
		},
		CreatedOrderRecord{
			ID:          "order-1",
			OrderNumber: "DZ-20261204-1234",
			Status:      "new",
			CreatedAt:   createdAt,
		},
		StoreOrderContext{
			StoreID:  "store-1",
			Currency: "DZD",
		},
	)

	if payload.EventName != tracking.EventPurchase {
		t.Errorf("event_name = %q, want Purchase", payload.EventName)
	}
	if payload.EventID != "33333333-3333-4333-8333-333333333333" {
		t.Errorf("unexpected event_id: %q", payload.EventID)
	}
	if payload.PhoneSHA256Meta != tracking.HashPhoneMeta("0550123456") {
		t.Errorf("meta phone hash mismatch")
	}
	if payload.PhoneSHA256TikTok != tracking.HashPhoneTikTok("0550123456") {
		t.Errorf("tiktok phone hash mismatch")
	}
	if payload.PhoneSHA256Meta == payload.PhoneSHA256TikTok {
		t.Errorf("meta and tiktok hashes must differ (+ vs no +)")
	}
	if payload.NumItems != 2 || len(payload.ContentIDs) != 1 || payload.ContentIDs[0] != "pack-2" {
		t.Errorf("unexpected items info: num=%d ids=%v", payload.NumItems, payload.ContentIDs)
	}
}
