package integrations

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChargilyClient_CreateCheckout_EdahabiaAndCIB(t *testing.T) {
	var capturedAuth string
	var capturedPayload map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/checkouts" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		capturedAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&capturedPayload); err != nil {
			t.Fatalf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chk_01JTEST123",
			"entity": "checkout",
			"livemode": false,
			"amount": 5900,
			"currency": "dzd",
			"status": "pending",
			"payment_method": "cib",
			"checkout_url": "https://pay.chargily.net/test/checkouts/chk_01JTEST123/pay"
		}`))
	}))
	defer srv.Close()

	client, err := NewChargilyClient(ChargilyClientConfig{
		SecretKey:  "test_sk_secret_123",
		Mode:       ChargilyModeTest,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewChargilyClient failed: %v", err)
	}

	resp, err := client.CreateCheckout(context.Background(), ChargilyCheckoutRequest{
		AmountDZD:       5900,
		PaymentMethod:   ChargilyPaymentMethodCIB,
		SuccessURL:      "https://app.storestore.dz/dashboard/billing?status=success",
		FailureURL:      "https://app.storestore.dz/dashboard/billing?status=failure",
		WebhookEndpoint: "https://app.storestore.dz/api/webhooks/chargily",
		Description:     "StoreStore Pro (1 mois)",
		Locale:          "fr",
		Metadata: map[string]any{
			"tenant_id":  "11111111-1111-1111-1111-111111111111",
			"receipt_id": "22222222-2222-2222-2222-222222222222",
			"plan":       "pro",
			"months":     1,
		},
	})
	if err != nil {
		t.Fatalf("CreateCheckout failed: %v", err)
	}

	if capturedAuth != "Bearer test_sk_secret_123" {
		t.Fatalf("unexpected Authorization header: %q", capturedAuth)
	}
	if capturedPayload["currency"] != "dzd" {
		t.Fatalf("expected currency dzd, got %v", capturedPayload["currency"])
	}
	if capturedPayload["payment_method"] != "cib" {
		t.Fatalf("expected payment_method cib, got %v", capturedPayload["payment_method"])
	}
	if resp.ID != "chk_01JTEST123" || !strings.Contains(resp.CheckoutURL, "chk_01JTEST123") {
		t.Fatalf("unexpected checkout response: %+v", resp)
	}
}

func TestVerifyChargilySignature(t *testing.T) {
	secret := "whsec_chargily_test_key"
	body := []byte(`{"id":"evt_1","type":"checkout.paid","data":{"id":"chk_1","amount":5900}}`)

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	validSig := hex.EncodeToString(mac.Sum(nil))

	if !VerifyChargilySignature(body, validSig, secret) {
		t.Fatal("expected valid HMAC-SHA256 signature to pass")
	}
	if !VerifyChargilySignature(body, strings.ToUpper(validSig), secret) {
		t.Fatal("expected uppercase hex HMAC-SHA256 signature to pass")
	}
	if VerifyChargilySignature([]byte(`{"tampered":true}`), validSig, secret) {
		t.Fatal("expected tampered body to fail verification")
	}
	if VerifyChargilySignature(body, validSig, "wrong_secret") {
		t.Fatal("expected wrong secret to fail verification")
	}
	if VerifyChargilySignature(body, "not-hex", secret) {
		t.Fatal("expected malformed hex signature to fail verification")
	}
}

func TestBaridiMobCallbackData_RoundTripWithinTelegramLimit(t *testing.T) {
	tenantID := "11111111-2222-3333-4444-555555555555"
	receiptID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

	for _, action := range []string{BaridiMobActionApprove, BaridiMobActionReject} {
		encoded, err := EncodeBaridiMobCallbackData(action, tenantID, receiptID)
		if err != nil {
			t.Fatalf("EncodeBaridiMobCallbackData(%s) failed: %v", action, err)
		}
		if len(encoded) > 64 {
			t.Fatalf("encoded callback_data exceeds Telegram 64-byte limit: %d bytes (%q)", len(encoded), encoded)
		}

		gotAction, gotTenant, gotReceipt, err := DecodeBaridiMobCallbackData(encoded)
		if err != nil {
			t.Fatalf("DecodeBaridiMobCallbackData(%q) failed: %v", encoded, err)
		}
		if gotAction != action || gotTenant != tenantID || gotReceipt != receiptID {
			t.Fatalf("roundtrip mismatch: got (%q, %q, %q), want (%q, %q, %q)",
				gotAction, gotTenant, gotReceipt, action, tenantID, receiptID)
		}
	}
}

func TestTelegramBotClient_SendBaridiMobNotificationAndVerifySecret(t *testing.T) {
	var calledMethod string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calledMethod = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&capturedBody); err != nil {
			t.Fatalf("decode telegram request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
	}))
	defer srv.Close()

	bot, err := NewTelegramBotClient(TelegramBotConfig{
		BotToken:      "123456:ABCDEF",
		AdminChatID:   "-10099887766",
		WebhookSecret: "tg_secret_token_xyz",
		BaseURL:       srv.URL,
		HTTPClient:    srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewTelegramBotClient failed: %v", err)
	}

	if !bot.VerifyWebhookSecret("tg_secret_token_xyz") {
		t.Fatal("expected valid telegram secret token to pass")
	}
	if bot.VerifyWebhookSecret("wrong_token") {
		t.Fatal("expected wrong telegram secret token to fail")
	}
	if !bot.IsAdminChat(-10099887766) || bot.IsAdminChat(999999) {
		t.Fatal("unexpected IsAdminChat result")
	}

	msgID, err := bot.SendBaridiMobReceiptNotification(context.Background(), BaridiMobReceiptNotification{
		ReceiptID:        "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		TenantID:         "11111111-2222-3333-4444-555555555555",
		TenantName:       "Boutique Alger",
		Plan:             "pro",
		Months:           2,
		AmountDZD:        11800,
		ReceiptImageURL:  "https://cdn.storestore.dz/tenants/111/receipts/abc.png",
		SubmittedByEmail: "owner@shop.dz",
		ReferenceNote:    "RIP 0079999900123456",
	})
	if err != nil {
		t.Fatalf("SendBaridiMobReceiptNotification failed: %v", err)
	}
	if msgID != 42 {
		t.Fatalf("expected message_id 42, got %d", msgID)
	}
	if !strings.HasSuffix(calledMethod, "/sendPhoto") {
		t.Fatalf("expected /sendPhoto call, got %q", calledMethod)
	}
	if capturedBody["chat_id"] != "-10099887766" {
		t.Fatalf("unexpected chat_id: %v", capturedBody["chat_id"])
	}
	if capturedBody["reply_markup"] == nil {
		t.Fatal("expected inline keyboard reply_markup")
	}
}
