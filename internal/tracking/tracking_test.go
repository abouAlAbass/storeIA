package tracking

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestPhoneHashingCompliance(t *testing.T) {
	t.Parallel()

	inputs := []string{
		"0550123456",
		"+213 550 12 34 56",
		"00213-550-123-456",
		"213550123456",
		"550123456",
	}

	expectedMeta := sha256Hex("213550123456")    // E.164 WITHOUT '+'
	expectedTikTok := sha256Hex("+213550123456") // E.164 WITH '+'

	if expectedMeta == expectedTikTok {
		t.Fatal("meta and tiktok hashes must differ")
	}

	for _, raw := range inputs {
		if got := HashPhoneMeta(raw); got != expectedMeta {
			t.Errorf("HashPhoneMeta(%q) = %q, want %q", raw, got, expectedMeta)
		}
		if got := HashPhoneTikTok(raw); got != expectedTikTok {
			t.Errorf("HashPhoneTikTok(%q) = %q, want %q", raw, got, expectedTikTok)
		}
	}
}

func TestConvertDZDForAds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		dzd      int64
		curr     string
		rate     float64
		wantVal  float64
		wantCurr string
	}{
		{"usd conversion", 4400, "USD", 220.0, 20.0, "USD"},
		{"eur conversion rounded", 5000, "eur", 240.0, 20.83, "EUR"},
		{"dzd passthrough", 4500, "DZD", 220.0, 4500.0, "DZD"},
		{"zero rate fallback to dzd", 4500, "USD", 0, 4500.0, "DZD"},
		{"empty currency fallback to dzd", 4500, "", 220.0, 4500.0, "DZD"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotVal, gotCurr := ConvertDZDForAds(tc.dzd, tc.curr, tc.rate)
			if gotVal != tc.wantVal || gotCurr != tc.wantCurr {
				t.Fatalf("ConvertDZDForAds(%d, %q, %v) = (%v, %q), want (%v, %q)",
					tc.dzd, tc.curr, tc.rate, gotVal, gotCurr, tc.wantVal, tc.wantCurr)
			}
		})
	}
}

func TestMetaCAPIClient_SendPurchase(t *testing.T) {
	t.Parallel()

	var capturedAuth string
	var capturedPath string
	var capturedBody metaCAPIRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		capturedPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&capturedBody); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"events_received":1}`))
	}))
	defer srv.Close()

	client := NewMetaCAPIClient(MetaCAPIClientConfig{
		BaseURL: srv.URL,
	})

	storeCfg := StoreTrackingConfig{
		StoreID:       "store-1",
		MetaPixelID:   "1234567890",
		MetaCAPIToken: "secret-meta-token",
		AdsCurrency:   "USD",
		AdsFXRateDZD:  220.0,
	}

	ev := EventPayload{
		EventName:       EventPurchase,
		EventID:         "11111111-1111-4111-8111-111111111111",
		EventTime:       1700000000,
		OrderNumber:     "DZ-20261204-ABCD",
		ValueDZD:        4400,
		Phone:           "0550123456",
		FBC:             "fb.1.1700000000.IwAR123",
		FBP:             "fb.1.1700000000.987654",
		ClientIP:        "41.100.1.1",
		ClientUserAgent: "Mozilla/5.0",
		NumItems:        2,
	}

	if err := client.SendEvent(context.Background(), storeCfg, ev); err != nil {
		t.Fatalf("SendEvent failed: %v", err)
	}

	if capturedAuth != "Bearer secret-meta-token" {
		t.Errorf("unexpected Authorization header: %q", capturedAuth)
	}
	if capturedPath != "/1234567890/events" {
		t.Errorf("unexpected path: %q", capturedPath)
	}
	if len(capturedBody.Data) != 1 {
		t.Fatalf("expected 1 event, got %d", len(capturedBody.Data))
	}
	got := capturedBody.Data[0]
	if got.EventName != "Purchase" {
		t.Errorf("event_name = %q, want Purchase", got.EventName)
	}
	if got.EventID != ev.EventID {
		t.Errorf("event_id = %q, want %q", got.EventID, ev.EventID)
	}
	wantPH := sha256Hex("213550123456")
	if len(got.UserData.PH) != 1 || got.UserData.PH[0] != wantPH {
		t.Errorf("user_data.ph = %v, want [%s]", got.UserData.PH, wantPH)
	}
	if got.UserData.FBC != ev.FBC || got.UserData.FBP != ev.FBP {
		t.Errorf("fbc/fbp mismatch: got (%q, %q)", got.UserData.FBC, got.UserData.FBP)
	}
	if got.CustomData == nil || got.CustomData.Value != 20.0 || got.CustomData.Currency != "USD" {
		t.Errorf("unexpected custom_data: %+v", got.CustomData)
	}
}

func TestMetaCAPIClient_PermanentVsRetryableErrors(t *testing.T) {
	t.Parallel()

	srv400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid pixel"}}`))
	}))
	defer srv400.Close()

	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`internal error`))
	}))
	defer srv500.Close()

	cfg := StoreTrackingConfig{MetaPixelID: "123", MetaCAPIToken: "tok"}
	ev := EventPayload{EventName: EventPageView, EventID: "evt-1"}

	err400 := NewMetaCAPIClient(MetaCAPIClientConfig{BaseURL: srv400.URL}).SendEvent(context.Background(), cfg, ev)
	if err400 == nil || !IsPermanentError(err400) {
		t.Errorf("expected PermanentError for 400, got: %v", err400)
	}

	err500 := NewMetaCAPIClient(MetaCAPIClientConfig{BaseURL: srv500.URL}).SendEvent(context.Background(), cfg, ev)
	if err500 == nil || IsPermanentError(err500) {
		t.Errorf("expected retryable error for 500, got: %v", err500)
	}
}

func TestTikTokEventsClient_SendPurchase(t *testing.T) {
	t.Parallel()

	var capturedToken string
	var capturedBody tikTokTrackRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedToken = r.Header.Get("Access-Token")
		if err := json.NewDecoder(r.Body).Decode(&capturedBody); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"message":"OK"}`))
	}))
	defer srv.Close()

	client := NewTikTokEventsClient(TikTokEventsClientConfig{
		EndpointURL: srv.URL,
	})

	storeCfg := StoreTrackingConfig{
		StoreID:           "store-1",
		TikTokPixelID:     "TTPIXEL123",
		TikTokAccessToken: "secret-tt-token",
		AdsCurrency:       "EUR",
		AdsFXRateDZD:      250.0,
	}

	ev := EventPayload{
		EventName:       EventPurchase,
		EventID:         "22222222-2222-4222-8222-222222222222",
		EventTime:       1700000000,
		OrderNumber:     "DZ-20261204-EFGH",
		ValueDZD:        5000,
		Phone:           "0550123456",
		TTCLID:          "ttclid-abc",
		TTP:             "ttp-xyz",
		ClientIP:        "41.100.1.1",
		ClientUserAgent: "Mozilla/5.0",
	}

	if err := client.SendEvent(context.Background(), storeCfg, ev); err != nil {
		t.Fatalf("SendEvent failed: %v", err)
	}

	if capturedToken != "secret-tt-token" {
		t.Errorf("unexpected Access-Token header: %q", capturedToken)
	}
	if capturedBody.EventSourceID != "TTPIXEL123" || len(capturedBody.Data) != 1 {
		t.Fatalf("unexpected payload: %+v", capturedBody)
	}
	got := capturedBody.Data[0]
	if got.Event != "Purchase" {
		t.Errorf("event = %q, want Purchase", got.Event)
	}
	wantPhone := sha256Hex("+213550123456")
	if got.User.Phone != wantPhone {
		t.Errorf("user.phone = %q, want %q", got.User.Phone, wantPhone)
	}
	if got.User.TTCLID != "ttclid-abc" || got.User.TTP != "ttp-xyz" {
		t.Errorf("ttclid/ttp mismatch: %+v", got.User)
	}
	if got.Properties == nil || got.Properties.Value != 20.0 || got.Properties.Currency != "EUR" {
		t.Errorf("unexpected properties: %+v", got.Properties)
	}
}

func TestTikTokEventsClient_NonZeroCodeError(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":40002,"message":"invalid access token"}`))
	}))
	defer srv.Close()

	cfg := StoreTrackingConfig{TikTokPixelID: "TT1", TikTokAccessToken: "bad"}
	ev := EventPayload{EventName: EventPageView, EventID: "evt-2"}

	err := NewTikTokEventsClient(TikTokEventsClientConfig{EndpointURL: srv.URL}).SendEvent(context.Background(), cfg, ev)
	if err == nil || !IsPermanentError(err) {
		t.Errorf("expected PermanentError for TikTok code 40002, got: %v", err)
	}
}
