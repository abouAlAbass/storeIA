package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/db"
	"storestore/internal/integrations"
	"storestore/internal/middleware"
	"storestore/internal/storage"
)

const (
	maxBillingWebhookBodyBytes = 256 << 10 // 256 KiB
	maxBillingJSONBodyBytes    = 16 << 10  // 16 KiB
	maxBaridiMobMultipartBytes = storage.MaxReceiptUploadSizeBytes + (64 << 10)
	maxBillingMonths           = 12
	maxReferenceNoteRunes      = 120
	defaultBillingReceiptsList = 20
)

// ErrReceiptAlreadyProcessed is returned when a receipt was already finalized (paid/approved/rejected).
var ErrReceiptAlreadyProcessed = errors.New("payment receipt already processed")

// PaymentReceiptRecord represents a tenant subscription payment receipt.
type PaymentReceiptRecord struct {
	ID                string     `json:"id"`
	TenantID          string     `json:"tenant_id"`
	Provider          string     `json:"provider"`
	Plan              string     `json:"plan"`
	AmountDZD         int        `json:"amount_dzd"`
	Currency          string     `json:"currency"`
	Status            string     `json:"status"`
	ExternalReference string     `json:"external_reference,omitempty"`
	ReceiptImageURL   string     `json:"receipt_image_url,omitempty"`
	RejectionReason   string     `json:"rejection_reason,omitempty"`
	PeriodStartsAt    *time.Time `json:"period_starts_at,omitempty"`
	PeriodEndsAt      *time.Time `json:"period_ends_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
}

// BillingStatusResponse is returned by GET /api/v1/billing/status.
type BillingStatusResponse struct {
	Plan               string                          `json:"plan"`
	Status             string                          `json:"status"`
	SubscriptionEndsAt *time.Time                      `json:"subscription_ends_at,omitempty"`
	Plans              []integrations.SubscriptionPlan `json:"plans"`
	Receipts           []PaymentReceiptRecord          `json:"receipts"`
}

// CreatePaymentReceiptParams defines parameters for inserting a pending payment receipt.
type CreatePaymentReceiptParams struct {
	TenantID          string
	Provider          string
	Plan              string
	AmountDZD         int
	ExternalReference string
	ReceiptImageURL   string
	SubmittedByUserID string
	Metadata          map[string]any
}

// CompleteChargilyPaymentParams defines parameters for idempotent Chargily checkout.paid settlement.
type CompleteChargilyPaymentParams struct {
	TenantID   string
	ReceiptID  string
	CheckoutID string
	Plan       string
	Months     int
	AmountDZD  int
}

// ReviewBaridiMobReceiptParams defines parameters for idempotent Telegram admin review.
type ReviewBaridiMobReceiptParams struct {
	TenantID        string
	ReceiptID       string
	Approve         bool
	RejectionReason string
	ReviewedByLabel string
}

// SubscriptionExtensionResult reports the outcome of an idempotent payment settlement or review.
type SubscriptionExtensionResult struct {
	ReceiptID        string     `json:"receipt_id"`
	Status           string     `json:"status"`
	Plan             string     `json:"plan"`
	AlreadyProcessed bool       `json:"already_processed"`
	PeriodStartsAt   *time.Time `json:"period_starts_at,omitempty"`
	PeriodEndsAt     *time.Time `json:"period_ends_at,omitempty"`
}

// BillingStore abstracts RLS-scoped PostgreSQL billing and subscription operations.
type BillingStore interface {
	GetBillingStatus(ctx context.Context, tenantID string) (BillingStatusResponse, error)
	GetTenantName(ctx context.Context, tenantID string) (string, error)
	CreatePendingReceipt(ctx context.Context, params CreatePaymentReceiptParams) (PaymentReceiptRecord, error)
	AttachExternalReference(ctx context.Context, tenantID, receiptID, externalRef string) error
	CompleteChargilyPayment(ctx context.Context, params CompleteChargilyPaymentParams) (SubscriptionExtensionResult, error)
	MarkChargilyReceiptFailed(ctx context.Context, tenantID, receiptID, checkoutID, targetStatus, reason string) error
	ReviewBaridiMobReceipt(ctx context.Context, params ReviewBaridiMobReceiptParams) (SubscriptionExtensionResult, error)
}

// ChargilyProvider abstracts Chargily Pay V2 checkout creation and webhook signature verification.
type ChargilyProvider interface {
	CreateCheckout(ctx context.Context, req integrations.ChargilyCheckoutRequest) (integrations.ChargilyCheckoutResponse, error)
	VerifyWebhookSignature(rawBody []byte, signatureHeader string) bool
}

// ReceiptStorage abstracts direct receipt screenshot uploads to Cloudflare R2.
type ReceiptStorage interface {
	UploadReceiptImage(ctx context.Context, req storage.UploadReceiptRequest) (storage.UploadedReceipt, error)
}

// TelegramAdminNotifier abstracts Telegram Bot admin notifications and webhook verification.
type TelegramAdminNotifier interface {
	VerifyWebhookSecret(headerValue string) bool
	IsAdminChat(chatID int64) bool
	SendBaridiMobReceiptNotification(ctx context.Context, notif integrations.BaridiMobReceiptNotification) (int64, error)
	AnswerCallbackQuery(ctx context.Context, callbackQueryID, text string, showAlert bool) error
	UpdateReceiptReviewMessage(ctx context.Context, chatID, messageID int64, hasPhoto bool, baseText, statusLine string) error
}

// PGXBillingStore implements BillingStore using pgxpool.Pool with strict RLS transactions.
type PGXBillingStore struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewPGXBillingStore constructs a PostgreSQL-backed BillingStore.
func NewPGXBillingStore(pool *pgxpool.Pool) *PGXBillingStore {
	return &PGXBillingStore{
		pool: pool,
		now:  time.Now,
	}
}

func (s *PGXBillingStore) GetBillingStatus(ctx context.Context, tenantID string) (BillingStatusResponse, error) {
	resp := BillingStatusResponse{
		Plans:    integrations.ListSubscriptionPlans(),
		Receipts: make([]PaymentReceiptRecord, 0),
	}

	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		const tenantSQL = `SELECT plan, status, subscription_ends_at FROM tenants WHERE id = $1`
		if err := tx.QueryRow(ctx, tenantSQL, tenantID).Scan(&resp.Plan, &resp.Status, &resp.SubscriptionEndsAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("load tenant billing status: %w", err)
		}

		const receiptsSQL = `
			SELECT id::text, tenant_id::text, provider, plan, amount_dzd, currency, status,
			       COALESCE(external_reference, ''), COALESCE(receipt_image_url, ''),
			       COALESCE(rejection_reason, ''), period_starts_at, period_ends_at, created_at
			FROM payment_receipts
			WHERE tenant_id = $1
			ORDER BY created_at DESC
			LIMIT $2`

		rows, err := tx.Query(ctx, receiptsSQL, tenantID, defaultBillingReceiptsList)
		if err != nil {
			return fmt.Errorf("list tenant payment receipts: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var rec PaymentReceiptRecord
			if err := rows.Scan(
				&rec.ID,
				&rec.TenantID,
				&rec.Provider,
				&rec.Plan,
				&rec.AmountDZD,
				&rec.Currency,
				&rec.Status,
				&rec.ExternalReference,
				&rec.ReceiptImageURL,
				&rec.RejectionReason,
				&rec.PeriodStartsAt,
				&rec.PeriodEndsAt,
				&rec.CreatedAt,
			); err != nil {
				return fmt.Errorf("scan payment receipt: %w", err)
			}
			resp.Receipts = append(resp.Receipts, rec)
		}
		return rows.Err()
	})
	if err != nil {
		return BillingStatusResponse{}, err
	}
	return resp, nil
}

func (s *PGXBillingStore) GetTenantName(ctx context.Context, tenantID string) (string, error) {
	var name string
	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT name FROM tenants WHERE id = $1`, tenantID).Scan(&name); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("load tenant name: %w", err)
		}
		return nil
	})
	return name, err
}

func (s *PGXBillingStore) CreatePendingReceipt(ctx context.Context, params CreatePaymentReceiptParams) (PaymentReceiptRecord, error) {
	metaBytes, err := json.Marshal(params.Metadata)
	if err != nil || len(metaBytes) == 0 || string(metaBytes) == "null" {
		metaBytes = []byte("{}")
	}

	var rec PaymentReceiptRecord
	err = db.WithTenantTx(ctx, s.pool, params.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		const insertSQL = `
			INSERT INTO payment_receipts (
				tenant_id, provider, plan, amount_dzd, external_reference,
				receipt_image_url, submitted_by_user_id, metadata
			)
			VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''), NULLIF($7, '')::uuid, $8)
			RETURNING id::text, tenant_id::text, provider, plan, amount_dzd, currency, status,
			          COALESCE(external_reference, ''), COALESCE(receipt_image_url, ''),
			          COALESCE(rejection_reason, ''), period_starts_at, period_ends_at, created_at`

		if err := tx.QueryRow(
			ctx,
			insertSQL,
			params.TenantID,
			params.Provider,
			params.Plan,
			params.AmountDZD,
			strings.TrimSpace(params.ExternalReference),
			strings.TrimSpace(params.ReceiptImageURL),
			strings.TrimSpace(params.SubmittedByUserID),
			metaBytes,
		).Scan(
			&rec.ID,
			&rec.TenantID,
			&rec.Provider,
			&rec.Plan,
			&rec.AmountDZD,
			&rec.Currency,
			&rec.Status,
			&rec.ExternalReference,
			&rec.ReceiptImageURL,
			&rec.RejectionReason,
			&rec.PeriodStartsAt,
			&rec.PeriodEndsAt,
			&rec.CreatedAt,
		); err != nil {
			return fmt.Errorf("insert payment receipt: %w", err)
		}
		return nil
	})
	if err != nil {
		return PaymentReceiptRecord{}, err
	}
	return rec, nil
}

func (s *PGXBillingStore) AttachExternalReference(ctx context.Context, tenantID, receiptID, externalRef string) error {
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		const updateSQL = `
			UPDATE payment_receipts
			SET external_reference = $3
			WHERE tenant_id = $1 AND id = $2`
		tag, err := tx.Exec(ctx, updateSQL, tenantID, receiptID, strings.TrimSpace(externalRef))
		if err != nil {
			return fmt.Errorf("attach external reference to receipt: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// CompleteChargilyPayment settles a Chargily checkout.paid event idempotently using FOR UPDATE row locking.
// Repeated deliveries for the same receipt/checkout return AlreadyProcessed=true without extending twice.
func (s *PGXBillingStore) CompleteChargilyPayment(ctx context.Context, params CompleteChargilyPaymentParams) (SubscriptionExtensionResult, error) {
	var res SubscriptionExtensionResult
	now := s.now().UTC()

	err := db.WithTenantTx(ctx, s.pool, params.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		var (
			recID          string
			recPlan        string
			recStatus      string
			periodStartsAt *time.Time
			periodEndsAt   *time.Time
			metaRaw        []byte
		)

		const selectSQL = `
			SELECT id::text, plan, status, period_starts_at, period_ends_at, metadata
			FROM payment_receipts
			WHERE tenant_id = $1
			  AND (
				($2 <> '' AND id = $2::uuid)
				OR ($3 <> '' AND provider = 'chargily' AND external_reference = $3)
			  )
			ORDER BY created_at DESC
			LIMIT 1
			FOR UPDATE`

		err := tx.QueryRow(ctx, selectSQL, params.TenantID, strings.TrimSpace(params.ReceiptID), strings.TrimSpace(params.CheckoutID)).Scan(
			&recID, &recPlan, &recStatus, &periodStartsAt, &periodEndsAt, &metaRaw,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock chargily payment receipt: %w", err)
		}

		// Idempotency guard: if already paid or approved, never extend subscription_ends_at a second time.
		if recStatus == "paid" || recStatus == "approved" {
			res = SubscriptionExtensionResult{
				ReceiptID:        recID,
				Status:           recStatus,
				Plan:             recPlan,
				AlreadyProcessed: true,
				PeriodStartsAt:   periodStartsAt,
				PeriodEndsAt:     periodEndsAt,
			}
			return nil
		}

		months := resolveMonths(params.Months, metaRaw)
		planCode := recPlan
		if planCode == "" {
			planCode = params.Plan
		}

		startAt, endAt, err := extendTenantSubscriptionTx(ctx, tx, params.TenantID, planCode, months, now)
		if err != nil {
			return err
		}

		const finalizeSQL = `
			UPDATE payment_receipts
			SET status = 'paid',
			    external_reference = COALESCE(NULLIF($3, ''), external_reference),
			    reviewed_at = $4,
			    period_starts_at = $5,
			    period_ends_at = $6
			WHERE tenant_id = $1 AND id = $2`

		if _, err := tx.Exec(ctx, finalizeSQL, params.TenantID, recID, strings.TrimSpace(params.CheckoutID), now, startAt, endAt); err != nil {
			return fmt.Errorf("mark chargily receipt paid: %w", err)
		}

		res = SubscriptionExtensionResult{
			ReceiptID:        recID,
			Status:           "paid",
			Plan:             planCode,
			AlreadyProcessed: false,
			PeriodStartsAt:   &startAt,
			PeriodEndsAt:     &endAt,
		}
		return nil
	})
	if err != nil {
		return SubscriptionExtensionResult{}, err
	}
	return res, nil
}

func (s *PGXBillingStore) MarkChargilyReceiptFailed(ctx context.Context, tenantID, receiptID, checkoutID, targetStatus, reason string) error {
	if targetStatus != "expired" && targetStatus != "rejected" {
		targetStatus = "expired"
	}
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		const updateSQL = `
			UPDATE payment_receipts
			SET status = $4,
			    rejection_reason = NULLIF($5, ''),
			    reviewed_at = now()
			WHERE tenant_id = $1
			  AND status = 'pending'
			  AND (
				($2 <> '' AND id = $2::uuid)
				OR ($3 <> '' AND provider = 'chargily' AND external_reference = $3)
			  )`
		_, err := tx.Exec(ctx, updateSQL, tenantID, strings.TrimSpace(receiptID), strings.TrimSpace(checkoutID), targetStatus, strings.TrimSpace(reason))
		if err != nil {
			return fmt.Errorf("mark chargily receipt %s: %w", targetStatus, err)
		}
		return nil
	})
}

// ReviewBaridiMobReceipt idempotently approves or rejects a pending BaridiMob receipt.
func (s *PGXBillingStore) ReviewBaridiMobReceipt(ctx context.Context, params ReviewBaridiMobReceiptParams) (SubscriptionExtensionResult, error) {
	var res SubscriptionExtensionResult
	now := s.now().UTC()

	err := db.WithTenantTx(ctx, s.pool, params.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		var (
			recID          string
			recPlan        string
			recStatus      string
			periodStartsAt *time.Time
			periodEndsAt   *time.Time
			metaRaw        []byte
		)

		const selectSQL = `
			SELECT id::text, plan, status, period_starts_at, period_ends_at, metadata
			FROM payment_receipts
			WHERE tenant_id = $1 AND id = $2
			FOR UPDATE`

		err := tx.QueryRow(ctx, selectSQL, params.TenantID, params.ReceiptID).Scan(
			&recID, &recPlan, &recStatus, &periodStartsAt, &periodEndsAt, &metaRaw,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock baridimob payment receipt: %w", err)
		}

		// Idempotency guard: only pending receipts can be approved or rejected.
		if recStatus != "pending" {
			res = SubscriptionExtensionResult{
				ReceiptID:        recID,
				Status:           recStatus,
				Plan:             recPlan,
				AlreadyProcessed: true,
				PeriodStartsAt:   periodStartsAt,
				PeriodEndsAt:     periodEndsAt,
			}
			return nil
		}

		if !params.Approve {
			reason := strings.TrimSpace(params.RejectionReason)
			if reason == "" {
				reason = "Rejeté par administrateur via Telegram"
			}
			const rejectSQL = `
				UPDATE payment_receipts
				SET status = 'rejected',
				    reviewed_at = $3,
				    rejection_reason = $4
				WHERE tenant_id = $1 AND id = $2`
			if _, err := tx.Exec(ctx, rejectSQL, params.TenantID, recID, now, reason); err != nil {
				return fmt.Errorf("reject baridimob receipt: %w", err)
			}
			res = SubscriptionExtensionResult{
				ReceiptID:        recID,
				Status:           "rejected",
				Plan:             recPlan,
				AlreadyProcessed: false,
			}
			return nil
		}

		months := resolveMonths(0, metaRaw)
		startAt, endAt, err := extendTenantSubscriptionTx(ctx, tx, params.TenantID, recPlan, months, now)
		if err != nil {
			return err
		}

		const approveSQL = `
			UPDATE payment_receipts
			SET status = 'approved',
			    reviewed_at = $3,
			    period_starts_at = $4,
			    period_ends_at = $5
			WHERE tenant_id = $1 AND id = $2`
		if _, err := tx.Exec(ctx, approveSQL, params.TenantID, recID, now, startAt, endAt); err != nil {
			return fmt.Errorf("approve baridimob receipt: %w", err)
		}

		res = SubscriptionExtensionResult{
			ReceiptID:        recID,
			Status:           "approved",
			Plan:             recPlan,
			AlreadyProcessed: false,
			PeriodStartsAt:   &startAt,
			PeriodEndsAt:     &endAt,
		}
		return nil
	})
	if err != nil {
		return SubscriptionExtensionResult{}, err
	}
	return res, nil
}

func extendTenantSubscriptionTx(ctx context.Context, tx pgx.Tx, tenantID, planCode string, months int, now time.Time) (time.Time, time.Time, error) {
	var currentEndsAt *time.Time
	if err := tx.QueryRow(ctx, `SELECT subscription_ends_at FROM tenants WHERE id = $1 FOR UPDATE`, tenantID).Scan(&currentEndsAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, time.Time{}, ErrNotFound
		}
		return time.Time{}, time.Time{}, fmt.Errorf("lock tenant for subscription extension: %w", err)
	}

	startAt := now
	if currentEndsAt != nil && currentEndsAt.After(now) {
		startAt = currentEndsAt.UTC()
	}
	endAt := startAt.AddDate(0, 0, months*integrations.SubscriptionPeriodDays)

	const updateTenantSQL = `
		UPDATE tenants
		SET plan = $2,
		    status = 'active',
		    subscription_ends_at = $3
		WHERE id = $1`
	if _, err := tx.Exec(ctx, updateTenantSQL, tenantID, planCode, endAt); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("extend tenant subscription: %w", err)
	}

	return startAt, endAt, nil
}

func resolveMonths(explicit int, metaRaw []byte) int {
	if explicit >= 1 && explicit <= maxBillingMonths {
		return explicit
	}
	if len(metaRaw) > 0 {
		var meta map[string]any
		if err := json.Unmarshal(metaRaw, &meta); err == nil {
			if m := integrations.ExtractMetadataInt(meta, "months"); m >= 1 && m <= maxBillingMonths {
				return m
			}
		}
	}
	return 1
}

// BillingHandlerConfig configures BillingHandler.
type BillingHandlerConfig struct {
	Store    BillingStore
	Chargily ChargilyProvider
	Storage  ReceiptStorage
	Telegram TelegramAdminNotifier
	BaseURL  string
	Logger   *slog.Logger
}

// BillingHandler serves authenticated billing endpoints and public Chargily/Telegram webhooks.
type BillingHandler struct {
	store    BillingStore
	chargily ChargilyProvider
	storage  ReceiptStorage
	telegram TelegramAdminNotifier
	baseURL  string
	logger   *slog.Logger
}

// NewBillingHandler creates a BillingHandler.
func NewBillingHandler(cfg BillingHandlerConfig) *BillingHandler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &BillingHandler{
		store:    cfg.Store,
		chargily: cfg.Chargily,
		storage:  cfg.Storage,
		telegram: cfg.Telegram,
		baseURL:  strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		logger:   logger,
	}
}

// Mount registers authenticated seller billing routes (/api/v1/billing/*).
func (h *BillingHandler) Mount(r chi.Router) {
	r.Get("/api/v1/billing/status", h.HandleGetBillingStatus)
	r.Post("/api/v1/billing/chargily/checkout", h.HandleCreateChargilyCheckout)
	r.Post("/api/v1/billing/baridimob/receipt", h.HandleUploadBaridiMobReceipt)
}

// MountWebhooks registers public signed webhook endpoints for Chargily Pay V2 and Telegram Admin Bot.
func (h *BillingHandler) MountWebhooks(r chi.Router) {
	r.Post("/api/webhooks/chargily", h.HandleChargilyWebhook)
	r.Post("/api/webhooks/telegram", h.HandleTelegramWebhook)
}

// HandleGetBillingStatus returns the tenant's active subscription plan, expiry, and recent receipts.
func (h *BillingHandler) HandleGetBillingStatus(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if h.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "billing store not configured"})
		return
	}

	status, err := h.store.GetBillingStatus(r.Context(), claims.TenantID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
			return
		}
		h.logger.ErrorContext(r.Context(), "load billing status failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load billing status"})
		return
	}

	writeJSON(w, http.StatusOK, status)
}

type createChargilyCheckoutRequest struct {
	Plan          string `json:"plan"`
	PaymentMethod string `json:"payment_method"`
	Months        int    `json:"months"`
	Locale        string `json:"locale"`
}

// HandleCreateChargilyCheckout creates a pending payment receipt and initiates a Chargily Pay V2
// Edahabia or CIB checkout session.
func (h *BillingHandler) HandleCreateChargilyCheckout(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if h.store == nil || h.chargily == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chargily billing is not configured"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBillingJSONBodyBytes)
	var req createChargilyCheckoutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json request body"})
		return
	}

	plan, ok := integrations.LookupSubscriptionPlan(req.Plan)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "plan must be 'starter', 'pro', or 'enterprise'"})
		return
	}
	method, err := integrations.NormalizeChargilyPaymentMethod(req.PaymentMethod)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	months := req.Months
	if months == 0 {
		months = 1
	}
	if months < 1 || months > maxBillingMonths {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "months must be between 1 and 12"})
		return
	}

	amountDZD := plan.MonthlyPriceDZD * months
	receipt, err := h.store.CreatePendingReceipt(r.Context(), CreatePaymentReceiptParams{
		TenantID:          claims.TenantID,
		Provider:          "chargily",
		Plan:              plan.Code,
		AmountDZD:         amountDZD,
		SubmittedByUserID: claims.UserID,
		Metadata: map[string]any{
			"months":         months,
			"payment_method": method,
		},
	})
	if err != nil {
		h.logger.ErrorContext(r.Context(), "create pending chargily receipt failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create payment receipt"})
		return
	}

	baseURL := h.resolveBaseURL(r)
	checkout, err := h.chargily.CreateCheckout(r.Context(), integrations.ChargilyCheckoutRequest{
		AmountDZD:       amountDZD,
		PaymentMethod:   method,
		SuccessURL:      fmt.Sprintf("%s/dashboard/billing?status=success&receipt_id=%s", baseURL, receipt.ID),
		FailureURL:      fmt.Sprintf("%s/dashboard/billing?status=failure&receipt_id=%s", baseURL, receipt.ID),
		WebhookEndpoint: fmt.Sprintf("%s/api/webhooks/chargily", baseURL),
		Description:     fmt.Sprintf("StoreStore %s (%d mois)", plan.Name, months),
		Locale:          req.Locale,
		Metadata: map[string]any{
			"tenant_id":  claims.TenantID,
			"receipt_id": receipt.ID,
			"plan":       plan.Code,
			"months":     months,
		},
	})
	if err != nil {
		h.logger.ErrorContext(r.Context(), "chargily create checkout failed",
			slog.String("tenant_id", claims.TenantID),
			slog.String("receipt_id", receipt.ID),
			slog.String("error", err.Error()),
		)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to initiate chargily checkout"})
		return
	}

	if err := h.store.AttachExternalReference(r.Context(), claims.TenantID, receipt.ID, checkout.ID); err != nil {
		h.logger.WarnContext(r.Context(), "attach chargily checkout id to receipt failed",
			slog.String("receipt_id", receipt.ID),
			slog.String("checkout_id", checkout.ID),
			slog.String("error", err.Error()),
		)
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"receipt_id":     receipt.ID,
		"checkout_id":    checkout.ID,
		"checkout_url":   checkout.CheckoutURL,
		"plan":           plan.Code,
		"months":         months,
		"amount_dzd":     amountDZD,
		"payment_method": method,
	})
}

// HandleChargilyWebhook verifies the HMAC-SHA256 `signature` header from Chargily Pay V2
// and idempotently extends the tenant's subscription_ends_at on checkout.paid.
func (h *BillingHandler) HandleChargilyWebhook(w http.ResponseWriter, r *http.Request) {
	if h.store == nil || h.chargily == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chargily webhook is not configured"})
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxBillingWebhookBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read webhook body"})
		return
	}
	if len(rawBody) > maxBillingWebhookBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "webhook payload too large"})
		return
	}

	sigHeader := r.Header.Get(integrations.ChargilySignatureHeader)
	if !h.chargily.VerifyWebhookSignature(rawBody, sigHeader) {
		h.logger.WarnContext(r.Context(), "chargily webhook signature verification failed")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
		return
	}

	var event integrations.ChargilyWebhookEvent
	if err := json.Unmarshal(rawBody, &event); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid chargily webhook json"})
		return
	}

	tenantID := integrations.ExtractMetadataString(event.Data.Metadata, "tenant_id")
	receiptID := integrations.ExtractMetadataString(event.Data.Metadata, "receipt_id")
	planCode := integrations.ExtractMetadataString(event.Data.Metadata, "plan")
	months := integrations.ExtractMetadataInt(event.Data.Metadata, "months")
	checkoutID := strings.TrimSpace(event.Data.ID)

	switch event.Type {
	case integrations.ChargilyEventCheckoutPaid:
		if tenantID == "" || (receiptID == "" && checkoutID == "") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing tenant_id or receipt reference in webhook metadata"})
			return
		}

		res, err := h.store.CompleteChargilyPayment(r.Context(), CompleteChargilyPaymentParams{
			TenantID:   tenantID,
			ReceiptID:  receiptID,
			CheckoutID: checkoutID,
			Plan:       planCode,
			Months:     months,
			AmountDZD:  event.Data.Amount,
		})
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "payment receipt not found"})
				return
			}
			h.logger.ErrorContext(r.Context(), "complete chargily payment failed",
				slog.String("tenant_id", tenantID),
				slog.String("checkout_id", checkoutID),
				slog.String("error", err.Error()),
			)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to process payment"})
			return
		}

		h.logger.InfoContext(r.Context(), "chargily checkout.paid processed",
			slog.String("tenant_id", tenantID),
			slog.String("receipt_id", res.ReceiptID),
			slog.Bool("already_processed", res.AlreadyProcessed),
		)

		writeJSON(w, http.StatusOK, map[string]any{
			"status":               "ok",
			"receipt_id":           res.ReceiptID,
			"already_processed":    res.AlreadyProcessed,
			"subscription_ends_at": res.PeriodEndsAt,
		})

	case integrations.ChargilyEventCheckoutFailed, integrations.ChargilyEventCheckoutCanceled, integrations.ChargilyEventCheckoutExpired:
		if tenantID != "" && (receiptID != "" || checkoutID != "") {
			targetStatus := "expired"
			if event.Type == integrations.ChargilyEventCheckoutFailed || event.Type == integrations.ChargilyEventCheckoutCanceled {
				targetStatus = "rejected"
			}
			if err := h.store.MarkChargilyReceiptFailed(r.Context(), tenantID, receiptID, checkoutID, targetStatus, event.Type); err != nil {
				h.logger.ErrorContext(r.Context(), "mark chargily receipt failed",
					slog.String("tenant_id", tenantID),
					slog.String("checkout_id", checkoutID),
					slog.String("error", err.Error()),
				)
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
	}
}

// HandleUploadBaridiMobReceipt accepts a multipart/form-data BaridiMob receipt screenshot,
// uploads it to Cloudflare R2, records a pending payment_receipts row, and notifies the
// admin Telegram bot with inline « Valider » / « Rejeter » buttons.
func (h *BillingHandler) HandleUploadBaridiMobReceipt(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if h.store == nil || h.storage == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "baridimob receipt upload is not configured"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBaridiMobMultipartBytes)
	if err := r.ParseMultipartForm(maxBaridiMobMultipartBytes); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid multipart form or file exceeds 2 MiB"})
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	plan, ok := integrations.LookupSubscriptionPlan(r.FormValue("plan"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "plan must be 'starter', 'pro', or 'enterprise'"})
		return
	}

	months := 1
	if rawMonths := strings.TrimSpace(r.FormValue("months")); rawMonths != "" {
		parsedMonths, err := strconv.Atoi(rawMonths)
		if err != nil || parsedMonths < 1 || parsedMonths > maxBillingMonths {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "months must be between 1 and 12"})
			return
		}
		months = parsedMonths
	}

	referenceNote := strings.TrimSpace(r.FormValue("reference"))
	if len([]rune(referenceNote)) > maxReferenceNoteRunes {
		referenceNote = string([]rune(referenceNote)[:maxReferenceNoteRunes])
	}

	file, _, err := r.FormFile("receipt")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "receipt image file field 'receipt' is required"})
		return
	}
	defer file.Close()

	imageBytes, err := io.ReadAll(io.LimitReader(file, storage.MaxReceiptUploadSizeBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read receipt image"})
		return
	}
	if int64(len(imageBytes)) > storage.MaxReceiptUploadSizeBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "receipt image exceeds maximum allowed 2 MiB"})
		return
	}

	uploaded, err := h.storage.UploadReceiptImage(r.Context(), storage.UploadReceiptRequest{
		TenantID: claims.TenantID,
		Data:     imageBytes,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	amountDZD := plan.MonthlyPriceDZD * months
	receipt, err := h.store.CreatePendingReceipt(r.Context(), CreatePaymentReceiptParams{
		TenantID:          claims.TenantID,
		Provider:          "baridimob",
		Plan:              plan.Code,
		AmountDZD:         amountDZD,
		ExternalReference: referenceNote,
		ReceiptImageURL:   uploaded.PublicURL,
		SubmittedByUserID: claims.UserID,
		Metadata: map[string]any{
			"months":         months,
			"r2_object_key":  uploaded.ObjectKey,
			"content_type":   uploaded.ContentType,
			"reference_note": referenceNote,
		},
	})
	if err != nil {
		h.logger.ErrorContext(r.Context(), "create baridimob receipt failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save payment receipt"})
		return
	}

	telegramNotified := false
	if h.telegram != nil {
		tenantName, _ := h.store.GetTenantName(r.Context(), claims.TenantID)
		if _, notifyErr := h.telegram.SendBaridiMobReceiptNotification(r.Context(), integrations.BaridiMobReceiptNotification{
			ReceiptID:        receipt.ID,
			TenantID:         claims.TenantID,
			TenantName:       tenantName,
			Plan:             plan.Code,
			Months:           months,
			AmountDZD:        amountDZD,
			ReceiptImageURL:  uploaded.PublicURL,
			SubmittedByEmail: claims.Email,
			ReferenceNote:    referenceNote,
		}); notifyErr != nil {
			h.logger.ErrorContext(r.Context(), "send telegram baridimob admin notification failed",
				slog.String("tenant_id", claims.TenantID),
				slog.String("receipt_id", receipt.ID),
				slog.String("error", notifyErr.Error()),
			)
		} else {
			telegramNotified = true
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"receipt":           receipt,
		"telegram_notified": telegramNotified,
	})
}

// HandleTelegramWebhook verifies the Telegram secret token header and processes
// admin inline button clicks (« Valider » / « Rejeter ») for BaridiMob receipts.
func (h *BillingHandler) HandleTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	if h.store == nil || h.telegram == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "telegram webhook is not configured"})
		return
	}

	secretHeader := r.Header.Get(integrations.TelegramWebhookSecretHeader)
	if !h.telegram.VerifyWebhookSecret(secretHeader) {
		h.logger.WarnContext(r.Context(), "telegram webhook secret verification failed")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid telegram webhook secret"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBillingWebhookBodyBytes)
	var update integrations.TelegramUpdate
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid telegram update json"})
		return
	}

	cq := update.CallbackQuery
	if cq == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	if cq.Message == nil || !h.telegram.IsAdminChat(cq.Message.Chat.ID) {
		h.logger.WarnContext(r.Context(), "telegram callback from unauthorized chat",
			slog.Int64("from_user_id", cq.From.ID),
		)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "unauthorized telegram chat"})
		return
	}

	action, tenantID, receiptID, err := integrations.DecodeBaridiMobCallbackData(cq.Data)
	if err != nil {
		_ = h.telegram.AnswerCallbackQuery(r.Context(), cq.ID, "Action invalide", true)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	approve := action == integrations.BaridiMobActionApprove
	reviewer := cq.From.Username
	if reviewer == "" {
		reviewer = cq.From.FirstName
	}
	if reviewer == "" {
		reviewer = strconv.FormatInt(cq.From.ID, 10)
	}

	res, err := h.store.ReviewBaridiMobReceipt(r.Context(), ReviewBaridiMobReceiptParams{
		TenantID:        tenantID,
		ReceiptID:       receiptID,
		Approve:         approve,
		RejectionReason: fmt.Sprintf("Rejeté par %s via Telegram", reviewer),
		ReviewedByLabel: reviewer,
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			_ = h.telegram.AnswerCallbackQuery(r.Context(), cq.ID, "Reçu introuvable", true)
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "payment receipt not found"})
			return
		}
		h.logger.ErrorContext(r.Context(), "review baridimob receipt failed",
			slog.String("tenant_id", tenantID),
			slog.String("receipt_id", receiptID),
			slog.String("error", err.Error()),
		)
		_ = h.telegram.AnswerCallbackQuery(r.Context(), cq.ID, "Erreur serveur", true)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to review payment receipt"})
		return
	}

	var toastText, statusLine string
	switch {
	case res.AlreadyProcessed:
		toastText = fmt.Sprintf("Déjà traité (%s)", res.Status)
		statusLine = fmt.Sprintf("ℹ️ Déjà traité (statut : %s)", res.Status)
	case approve:
		until := ""
		if res.PeriodEndsAt != nil {
			until = res.PeriodEndsAt.UTC().Format("2006-01-02")
		}
		toastText = "Reçu validé et abonnement prolongé"
		statusLine = fmt.Sprintf("✅ Validé par @%s — Plan %s actif jusqu'au %s", reviewer, strings.ToUpper(res.Plan), until)
	default:
		toastText = "Reçu rejeté"
		statusLine = fmt.Sprintf("❌ Rejeté par @%s", reviewer)
	}

	if err := h.telegram.AnswerCallbackQuery(r.Context(), cq.ID, toastText, false); err != nil {
		h.logger.WarnContext(r.Context(), "telegram answerCallbackQuery failed", slog.String("error", err.Error()))
	}

	hasPhoto := len(cq.Message.Photo) > 0
	baseText := cq.Message.Text
	if hasPhoto {
		baseText = cq.Message.Caption
	}
	if err := h.telegram.UpdateReceiptReviewMessage(r.Context(), cq.Message.Chat.ID, cq.Message.MessageID, hasPhoto, baseText, statusLine); err != nil {
		h.logger.WarnContext(r.Context(), "telegram edit message failed", slog.String("error", err.Error()))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"receipt_id":        res.ReceiptID,
		"status":            res.Status,
		"already_processed": res.AlreadyProcessed,
	})
}

func (h *BillingHandler) resolveBaseURL(r *http.Request) string {
	if h.baseURL != "" {
		return h.baseURL
	}
	scheme := "https"
	if r.TLS == nil && strings.HasPrefix(r.Host, "localhost") {
		scheme = "http"
	}
	return scheme + "://" + r.Host
}
