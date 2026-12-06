package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"storestore/internal/integrations"
	"storestore/internal/middleware"
	"storestore/internal/storage"
)

type fakeBillingStore struct {
	mu                 sync.Mutex
	now                time.Time
	tenantPlan         string
	tenantStatus       string
	subscriptionEndsAt *time.Time
	receipts           map[string]*PaymentReceiptRecord
	receiptMonths      map[string]int
	completeCalls      int
	reviewCalls        int
}

func newFakeBillingStore(now time.Time) *fakeBillingStore {
	return &fakeBillingStore{
		now:           now,
		tenantPlan:    "free",
		tenantStatus:  "active",
		receipts:      make(map[string]*PaymentReceiptRecord),
		receiptMonths: make(map[string]int),
	}
}

func (s *fakeBillingStore) GetBillingStatus(_ context.Context, tenantID string) (BillingStatusResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs := make([]PaymentReceiptRecord, 0, len(s.receipts))
	for _, r := range s.receipts {
		if r.TenantID == tenantID {
			recs = append(recs, *r)
		}
	}
	return BillingStatusResponse{
		Plan:               s.tenantPlan,
		Status:             s.tenantStatus,
		SubscriptionEndsAt: s.subscriptionEndsAt,
		Plans:              integrations.ListSubscriptionPlans(),
		Receipts:           recs,
	}, nil
}

func (s *fakeBillingStore) GetTenantName(_ context.Context, _ string) (string, error) {
	return "Boutique Test DZ", nil
}

func (s *fakeBillingStore) CreatePendingReceipt(_ context.Context, params CreatePaymentReceiptParams) (PaymentReceiptRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := "22222222-2222-2222-2222-222222222222"
	rec := &PaymentReceiptRecord{
		ID:                id,
		TenantID:          params.TenantID,
		Provider:          params.Provider,
		Plan:              params.Plan,
		AmountDZD:         params.AmountDZD,
		Currency:          "DZD",
		Status:            "pending",
		ExternalReference: params.ExternalReference,
		ReceiptImageURL:   params.ReceiptImageURL,
		CreatedAt:         s.now,
	}
	s.receipts[id] = rec
	if m, ok := params.Metadata["months"].(int); ok && m > 0 {
		s.receiptMonths[id] = m
	} else {
		s.receiptMonths[id] = 1
	}
	return *rec, nil
}

func (s *fakeBillingStore) AttachExternalReference(_ context.Context, tenantID, receiptID, externalRef string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.receipts[receiptID]
	if !ok || rec.TenantID != tenantID {
		return ErrNotFound
	}
	rec.ExternalReference = externalRef
	return nil
}

func (s *fakeBillingStore) CompleteChargilyPayment(_ context.Context, params CompleteChargilyPaymentParams) (SubscriptionExtensionResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completeCalls++

	var rec *PaymentReceiptRecord
	for _, r := range s.receipts {
		if r.TenantID == params.TenantID && (r.ID == params.ReceiptID || (params.CheckoutID != "" && r.ExternalReference == params.CheckoutID)) {
			rec = r
			break
		}
	}
	if rec == nil {
		return SubscriptionExtensionResult{}, ErrNotFound
	}
	if rec.Status == "paid" || rec.Status == "approved" {
		return SubscriptionExtensionResult{
			ReceiptID:        rec.ID,
			Status:           rec.Status,
			Plan:             rec.Plan,
			AlreadyProcessed: true,
			PeriodStartsAt:   rec.PeriodStartsAt,
			PeriodEndsAt:     rec.PeriodEndsAt,
		}, nil
	}

	months := params.Months
	if months <= 0 {
		months = s.receiptMonths[rec.ID]
	}
	if months <= 0 {
		months = 1
	}

	start := s.now
	if s.subscriptionEndsAt != nil && s.subscriptionEndsAt.After(s.now) {
		start = *s.subscriptionEndsAt
	}
	end := start.AddDate(0, 0, months*integrations.SubscriptionPeriodDays)

	rec.Status = "paid"
	rec.PeriodStartsAt = &start
	rec.PeriodEndsAt = &end
	s.tenantPlan = rec.Plan
	s.tenantStatus = "active"
	s.subscriptionEndsAt = &end

	return SubscriptionExtensionResult{
		ReceiptID:        rec.ID,
		Status:           "paid",
		Plan:             rec.Plan,
		AlreadyProcessed: false,
		PeriodStartsAt:   &start,
		PeriodEndsAt:     &end,
	}, nil
}

func (s *fakeBillingStore) MarkChargilyReceiptFailed(_ context.Context, tenantID, receiptID, checkoutID, targetStatus, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.receipts {
		if r.TenantID == tenantID && r.Status == "pending" && (r.ID == receiptID || r.ExternalReference == checkoutID) {
			r.Status = targetStatus
			r.RejectionReason = reason
		}
	}
	return nil
}

func (s *fakeBillingStore) ReviewBaridiMobReceipt(_ context.Context, params ReviewBaridiMobReceiptParams) (SubscriptionExtensionResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reviewCalls++

	rec, ok := s.receipts[params.ReceiptID]
	if !ok || rec.TenantID != params.TenantID {
		return SubscriptionExtensionResult{}, ErrNotFound
	}
	if rec.Status != "pending" {
		return SubscriptionExtensionResult{
			ReceiptID:        rec.ID,
			Status:           rec.Status,
			Plan:             rec.Plan,
			AlreadyProcessed: true,
			PeriodStartsAt:   rec.PeriodStartsAt,
			PeriodEndsAt:     rec.PeriodEndsAt,
		}, nil
	}
	if !params.Approve {
		rec.Status = "rejected"
		rec.RejectionReason = params.RejectionReason
		return SubscriptionExtensionResult{
			ReceiptID:        rec.ID,
			Status:           "rejected",
			Plan:             rec.Plan,
			AlreadyProcessed: false,
		}, nil
	}

	months := s.receiptMonths[rec.ID]
	if months <= 0 {
		months = 1
	}
	start := s.now
	if s.subscriptionEndsAt != nil && s.subscriptionEndsAt.After(s.now) {
		start = *s.subscriptionEndsAt
	}
	end := start.AddDate(0, 0, months*integrations.SubscriptionPeriodDays)

	rec.Status = "approved"
	rec.PeriodStartsAt = &start
	rec.PeriodEndsAt = &end
	s.tenantPlan = rec.Plan
	s.tenantStatus = "active"
	s.subscriptionEndsAt = &end

	return SubscriptionExtensionResult{
		ReceiptID:        rec.ID,
		Status:           "approved",
		Plan:             rec.Plan,
		AlreadyProcessed: false,
		PeriodStartsAt:   &start,
		PeriodEndsAt:     &end,
	}, nil
}

type fakeChargilyProvider struct {
	webhookSecret string
	lastReq       integrations.ChargilyCheckoutRequest
}

func (f *fakeChargilyProvider) CreateCheckout(_ context.Context, req integrations.ChargilyCheckoutRequest) (integrations.ChargilyCheckoutResponse, error) {
	f.lastReq = req
	return integrations.ChargilyCheckoutResponse{
		ID:            "chk_fake_001",
		Entity:        "checkout",
		Amount:        req.AmountDZD,
		Currency:      "dzd",
		Status:        "pending",
		PaymentMethod: req.PaymentMethod,
		CheckoutURL:   "https://pay.chargily.net/test/checkouts/chk_fake_001/pay",
	}, nil
}

func (f *fakeChargilyProvider) VerifyWebhookSignature(rawBody []byte, sig string) bool {
	return integrations.VerifyChargilySignature(rawBody, sig, f.webhookSecret)
}

type fakeReceiptStorage struct {
	uploaded []storage.UploadReceiptRequest
}

func (f *fakeReceiptStorage) UploadReceiptImage(_ context.Context, req storage.UploadReceiptRequest) (storage.UploadedReceipt, error) {
	f.uploaded = append(f.uploaded, req)
	return storage.UploadedReceipt{
		ObjectKey:   "tenants/" + req.TenantID + "/receipts/test.png",
		PublicURL:   "https://cdn.storestore.dz/tenants/" + req.TenantID + "/receipts/test.png",
		ContentType: "image/png",
		SizeBytes:   int64(len(req.Data)),
	}, nil
}

type fakeTelegramNotifier struct {
	webhookSecret  string
	adminChatID    int64
	sentNotifs     []integrations.BaridiMobReceiptNotification
	answeredIDs    []string
	updatedStatus  []string
}

func (f *fakeTelegramNotifier) VerifyWebhookSecret(h string) bool {
	return integrations.VerifyTelegramWebhookSecret(h, f.webhookSecret)
}

func (f *fakeTelegramNotifier) IsAdminChat(chatID int64) bool {
	return chatID == f.adminChatID
}

func (f *fakeTelegramNotifier) SendBaridiMobReceiptNotification(_ context.Context, notif integrations.BaridiMobReceiptNotification) (int64, error) {
	f.sentNotifs = append(f.sentNotifs, notif)
	return 777, nil
}

func (f *fakeTelegramNotifier) AnswerCallbackQuery(_ context.Context, id, _ string, _ bool) error {
	f.answeredIDs = append(f.answeredIDs, id)
	return nil
}

func (f *fakeTelegramNotifier) UpdateReceiptReviewMessage(_ context.Context, _, _ int64, _ bool, _, statusLine string) error {
	f.updatedStatus = append(f.updatedStatus, statusLine)
	return nil
}

func withTestAuth(r *http.Request, tenantID, userID, email string) *http.Request {
	ctx := middleware.WithAuth(r.Context(), middleware.AuthClaims{
		UserID:   userID,
		TenantID: tenantID,
		Email:    email,
		Role:     "owner",
	})
	return r.WithContext(ctx)
}

func signChargilyPayload(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestBilling_ChargilyCheckoutAndIdempotentWebhook(t *testing.T) {
	fixedNow := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	store := newFakeBillingStore(fixedNow)
	chargily := &fakeChargilyProvider{webhookSecret: "whsec_test_123"}

	h := NewBillingHandler(BillingHandlerConfig{
		Store:    store,
		Chargily: chargily,
		BaseURL:  "https://app.storestore.dz",
		Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	r := chi.NewRouter()
	h.Mount(r)
	h.MountWebhooks(r)

	tenantID := "11111111-1111-1111-1111-111111111111"
	userID := "33333333-3333-3333-3333-333333333333"

	// 1. Create Chargily checkout (Edahabia)
	reqBody := `{"plan":"pro","payment_method":"edahabia","months":2,"locale":"fr"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/billing/chargily/checkout", strings.NewReader(reqBody))
	req = withTestAuth(req, tenantID, userID, "seller@shop.dz")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if chargily.lastReq.AmountDZD != 11800 || chargily.lastReq.PaymentMethod != "edahabia" {
		t.Fatalf("unexpected chargily request: %+v", chargily.lastReq)
	}

	// 2. Reject invalid HMAC signature
	webhookPayload := []byte(`{
		"id": "evt_1",
		"type": "checkout.paid",
		"data": {
			"id": "chk_fake_001",
			"amount": 11800,
			"currency": "dzd",
			"status": "paid",
			"metadata": {
				"tenant_id": "11111111-1111-1111-1111-111111111111",
				"receipt_id": "22222222-2222-2222-2222-222222222222",
				"plan": "pro",
				"months": 2
			}
		}
	}`)
	badReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/chargily", bytes.NewReader(webhookPayload))
	badReq.Header.Set("signature", "deadbeef")
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", badRec.Code)
	}

	// 3. Valid checkout.paid extends subscription_ends_at by 60 days
	validSig := signChargilyPayload(webhookPayload, "whsec_test_123")
	whReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/chargily", bytes.NewReader(webhookPayload))
	whReq.Header.Set("signature", validSig)
	whRec := httptest.NewRecorder()
	r.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", whRec.Code, whRec.Body.String())
	}

	expectedEnds := fixedNow.AddDate(0, 0, 60)
	if store.subscriptionEndsAt == nil || !store.subscriptionEndsAt.Equal(expectedEnds) {
		t.Fatalf("expected subscription_ends_at=%v, got %v", expectedEnds, store.subscriptionEndsAt)
	}

	// 4. Duplicate webhook delivery MUST be idempotent (no second extension!)
	dupReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/chargily", bytes.NewReader(webhookPayload))
	dupReq.Header.Set("signature", validSig)
	dupRec := httptest.NewRecorder()
	r.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on duplicate webhook, got %d", dupRec.Code)
	}
	var dupResp map[string]any
	_ = json.Unmarshal(dupRec.Body.Bytes(), &dupResp)
	if dupResp["already_processed"] != true {
		t.Fatalf("expected already_processed=true on duplicate webhook, got %v", dupResp)
	}
	if !store.subscriptionEndsAt.Equal(expectedEnds) {
		t.Fatalf("duplicate webhook must not extend subscription again: got %v, want %v", store.subscriptionEndsAt, expectedEnds)
	}
}

func TestBilling_BaridiMobUploadAndTelegramAdminWebhook(t *testing.T) {
	fixedNow := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	store := newFakeBillingStore(fixedNow)
	r2 := &fakeReceiptStorage{}
	tg := &fakeTelegramNotifier{
		webhookSecret: "tg_secret_999",
		adminChatID:   -100123456,
	}

	h := NewBillingHandler(BillingHandlerConfig{
		Store:    store,
		Storage:  r2,
		Telegram: tg,
		BaseURL:  "https://app.storestore.dz",
		Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	r := chi.NewRouter()
	h.Mount(r)
	h.MountWebhooks(r)

	tenantID := "11111111-1111-1111-1111-111111111111"
	userID := "33333333-3333-3333-3333-333333333333"

	// 1. Upload BaridiMob PNG receipt via multipart/form-data
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("plan", "starter")
	_ = mw.WriteField("months", "1")
	_ = mw.WriteField("reference", "BARIDI-2026-001")
	fw, err := mw.CreateFormFile("receipt", "recu.png")
	if err != nil {
		t.Fatalf("CreateFormFile failed: %v", err)
	}
	// Minimal PNG header
	_, _ = fw.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0})
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/api/v1/billing/baridimob/receipt", &buf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq = withTestAuth(upReq, tenantID, userID, "seller@shop.dz")
	upRec := httptest.NewRecorder()
	r.ServeHTTP(upRec, upReq)

	if upRec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", upRec.Code, upRec.Body.String())
	}
	if len(r2.uploaded) != 1 {
		t.Fatalf("expected 1 R2 upload, got %d", len(r2.uploaded))
	}
	if len(tg.sentNotifs) != 1 || tg.sentNotifs[0].Plan != "starter" {
		t.Fatalf("expected 1 telegram notification, got %+v", tg.sentNotifs)
	}

	receiptID := tg.sentNotifs[0].ReceiptID
	approveData, err := integrations.EncodeBaridiMobCallbackData(integrations.BaridiMobActionApprove, tenantID, receiptID)
	if err != nil {
		t.Fatalf("EncodeBaridiMobCallbackData failed: %v", err)
	}

	// 2. Reject Telegram webhook with invalid secret token
	cbPayload, _ := json.Marshal(integrations.TelegramUpdate{
		UpdateID: 1001,
		CallbackQuery: &integrations.TelegramCallbackQuery{
			ID:   "cbq_1",
			From: integrations.TelegramUser{ID: 55, Username: "admin_dz"},
			Message: &integrations.TelegramMessage{
				MessageID: 777,
				Chat:      integrations.TelegramChat{ID: -100123456},
				Caption:   "Nouveau reçu",
				Photo:     []any{map[string]any{"file_id": "abc"}},
			},
			Data: approveData,
		},
	})

	badSecretReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/telegram", bytes.NewReader(cbPayload))
	badSecretReq.Header.Set(integrations.TelegramWebhookSecretHeader, "wrong")
	badSecretRec := httptest.NewRecorder()
	r.ServeHTTP(badSecretRec, badSecretReq)
	if badSecretRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong telegram secret, got %d", badSecretRec.Code)
	}

	// 3. Reject Telegram webhook from unauthorized chat
	wrongChatPayload, _ := json.Marshal(integrations.TelegramUpdate{
		UpdateID: 1002,
		CallbackQuery: &integrations.TelegramCallbackQuery{
			ID:   "cbq_2",
			From: integrations.TelegramUser{ID: 99, Username: "intruder"},
			Message: &integrations.TelegramMessage{
				MessageID: 778,
				Chat:      integrations.TelegramChat{ID: 999999},
			},
			Data: approveData,
		},
	})
	wrongChatReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/telegram", bytes.NewReader(wrongChatPayload))
	wrongChatReq.Header.Set(integrations.TelegramWebhookSecretHeader, "tg_secret_999")
	wrongChatRec := httptest.NewRecorder()
	r.ServeHTTP(wrongChatRec, wrongChatReq)
	if wrongChatRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized chat, got %d", wrongChatRec.Code)
	}

	// 4. Valid admin click on « Valider » approves receipt and extends subscription_ends_at
	okReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/telegram", bytes.NewReader(cbPayload))
	okReq.Header.Set(integrations.TelegramWebhookSecretHeader, "tg_secret_999")
	okRec := httptest.NewRecorder()
	r.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", okRec.Code, okRec.Body.String())
	}
	expectedEnds := fixedNow.AddDate(0, 0, 30)
	if store.subscriptionEndsAt == nil || !store.subscriptionEndsAt.Equal(expectedEnds) {
		t.Fatalf("expected subscription_ends_at=%v, got %v", expectedEnds, store.subscriptionEndsAt)
	}
	if len(tg.answeredIDs) != 1 || len(tg.updatedStatus) != 1 || !strings.Contains(tg.updatedStatus[0], "Validé") {
		t.Fatalf("expected telegram callback answer and message update, got %v / %v", tg.answeredIDs, tg.updatedStatus)
	}

	// 5. Clicking « Valider » a second time is idempotent
	dupReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/telegram", bytes.NewReader(cbPayload))
	dupReq.Header.Set(integrations.TelegramWebhookSecretHeader, "tg_secret_999")
	dupRec := httptest.NewRecorder()
	r.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on duplicate click, got %d", dupRec.Code)
	}
	if !store.subscriptionEndsAt.Equal(expectedEnds) {
		t.Fatalf("duplicate approval must not extend subscription twice: got %v", store.subscriptionEndsAt)
	}
}
