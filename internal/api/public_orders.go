package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/data"
	"storestore/internal/db"
	"storestore/internal/integrations"
	"storestore/internal/middleware"
	"storestore/internal/sdui"
	"storestore/internal/tracking"
)

const (
	// MinOrderFillTimeMs enforces the > 2 seconds anti-bot fill-time threshold.
	MinOrderFillTimeMs int64 = 2000

	// MaxOrdersPerPhonePer24h enforces CGNAT-safe rate limiting per normalized phone per store.
	MaxOrdersPerPhonePer24h int64 = 2

	orderRateLimitWindow  = 24 * time.Hour
	maxPublicOrderBytes   = 64 << 10 // 64 KiB
	maxCustomerNameLen    = 120
	maxCommuneLen         = 120
	maxAddressLen         = 240
	maxNotesLen           = 500
	maxVariantLen         = 120
	maxOrderQuantity      = 50
	highRiskTotalDZD      = 25000
	fastFillRiskCeilingMs = 4000
)

var (
	// ErrOrderStoreNotFound is returned when the tenant has no active store.
	ErrOrderStoreNotFound = errors.New("active store not found")

	// ErrOrderRateLimited is returned when the phone exceeds max 2 orders / 24h / store.
	ErrOrderRateLimited = errors.New("order rate limit exceeded for phone number")

	// ErrOrderNotFound is returned when an order number cannot be found for the tenant.
	ErrOrderNotFound = errors.New("order not found")
)

// PublicOrderRequest is the JSON or form payload submitted by the 1-page COD checkout.
type PublicOrderRequest struct {
	CustomerName         string `json:"customer_name"`
	CustomerPhone        string `json:"customer_phone"`
	WilayaCode           int16  `json:"wilaya_code"`
	Commune              string `json:"commune"`
	Address              string `json:"address,omitempty"`
	DeliveryType         string `json:"delivery_type"`
	SelectedPackID       string `json:"selected_pack_id,omitempty"`
	Variant              string `json:"variant,omitempty"`
	Quantity             int    `json:"quantity"`
	Notes                string `json:"notes,omitempty"`
	EventID              string `json:"event_id,omitempty"`
	Website              string `json:"website,omitempty"` // Honeypot field
	FillTimeMs           int64  `json:"fill_time_ms,omitempty"`
	FormLoadedAt         int64  `json:"form_loaded_at,omitempty"`
	CFTurnstileResponse  string `json:"cf_turnstile_response,omitempty"`
	MetaFBP              string `json:"meta_fbp,omitempty"`
	MetaFBC              string `json:"meta_fbc,omitempty"`
	TikTokTTP            string `json:"tiktok_ttp,omitempty"`
	TikTokTTCLID         string `json:"tiktok_ttclid,omitempty"`
}

// OrderItem captures the line item persisted inside orders.items JSONB.
type OrderItem struct {
	PackID       string `json:"pack_id,omitempty"`
	Label        string `json:"label"`
	Variant      string `json:"variant,omitempty"`
	Quantity     int    `json:"quantity"`
	UnitPriceDZD int64  `json:"unit_price_dzd"`
	LineTotalDZD int64  `json:"line_total_dzd"`
}

// PublicOrderResponse is returned by POST /api/public/orders upon order creation.
type PublicOrderResponse struct {
	OrderID         string `json:"order_id"`
	OrderNumber     string `json:"order_number"`
	Status          string `json:"status"`
	SubtotalDZD     int64  `json:"subtotal_dzd"`
	ShippingDZD     int64  `json:"shipping_dzd"`
	TotalDZD        int64  `json:"total_dzd"`
	RiskScore       int16  `json:"risk_score"`
	TrackingEventID string `json:"tracking_event_id"`
	ThankYouURL     string `json:"thank_you_url"`
	WhatsAppURL     string `json:"whatsapp_url"`
}

// StoreOrderContext holds the active store, published page schema, and shipping rate
// loaded inside an RLS-scoped transaction to compute authoritative server-side totals.
type StoreOrderContext struct {
	StoreID        string
	StoreName      string
	Locale         string
	Currency       string
	WhatsAppPhone  string
	PageID         string
	RawSDUISchema  []byte
	HomeFeeDZD     int64
	StopDeskFeeDZD int64
	HasShippingRow bool
}

// PhoneRiskHistory holds prior order counts for a normalized phone within a store.
type PhoneRiskHistory struct {
	Recent24hCount           int64
	ReturnedOrCancelledCount int64
	FakeCount                int64
}

// CreateOrderInput carries the validated, server-computed order fields to persist.
type CreateOrderInput struct {
	TenantID        string
	StoreID         string
	PageID          string
	OrderNumber     string
	CustomerName    string
	CustomerPhone   string
	WilayaCode      int16
	Commune         string
	Address         string
	DeliveryType    string
	Items           []OrderItem
	SubtotalDZD     int64
	ShippingDZD     int64
	DiscountDZD     int64
	TotalDZD        int64
	Notes           string
	TrackingEventID string
	MetaFBP         string
	MetaFBC         string
	TikTokTTP       string
	TikTokTTCLID    string
	ClientIP        string
	ClientIPHash    string
	ClientUserAgent string
	EventSourceURL  string
	RiskScore       int16
	RiskFactors     []string
}

// CreatedOrderRecord is returned after persisting an order.
type CreatedOrderRecord struct {
	ID          string
	OrderNumber string
	Status      string
	CreatedAt   time.Time
}

// OrderThankYouRecord holds the data needed to render the order confirmation page.
type OrderThankYouRecord struct {
	StoreName     string
	LogoURL       string
	Locale        string
	Currency      string
	BrandPrimary  string
	BrandSurface  string
	WhatsAppPhone string
	OrderNumber   string
	CustomerName  string
	CustomerPhone string
	WilayaCode    int16
	WilayaNameFR  string
	WilayaNameAR  string
	Commune       string
	DeliveryType  string
	Items         []OrderItem
	SubtotalDZD   int64
	ShippingDZD   int64
	TotalDZD      int64
	CreatedAt     time.Time
}

// PublicOrderStore abstracts RLS-scoped order persistence for POST /api/public/orders.
type PublicOrderStore interface {
	CreatePublicOrder(
		ctx context.Context,
		tenantID string,
		wilayaCode int16,
		normalizedPhone string,
		since time.Time,
		build func(storeCtx StoreOrderContext, history PhoneRiskHistory) (CreateOrderInput, error),
	) (CreatedOrderRecord, StoreOrderContext, error)
}

// PGXPublicOrderStore implements PublicOrderStore using PostgreSQL RLS transactions.
type PGXPublicOrderStore struct {
	pool *pgxpool.Pool
}

// NewPGXPublicOrderStore creates a PostgreSQL-backed PublicOrderStore.
func NewPGXPublicOrderStore(pool *pgxpool.Pool) *PGXPublicOrderStore {
	return &PGXPublicOrderStore{pool: pool}
}

// CreatePublicOrder loads store context + phone rate-limit/risk history, validates & builds the order,
// inserts the order, and enqueues an outbox_events row atomically inside a single RLS transaction.
func (s *PGXPublicOrderStore) CreatePublicOrder(
	ctx context.Context,
	tenantID string,
	wilayaCode int16,
	normalizedPhone string,
	since time.Time,
	build func(storeCtx StoreOrderContext, history PhoneRiskHistory) (CreateOrderInput, error),
) (CreatedOrderRecord, StoreOrderContext, error) {
	if s == nil || s.pool == nil {
		return CreatedOrderRecord{}, StoreOrderContext{}, errors.New("order store pool is nil")
	}

	var created CreatedOrderRecord
	var storeCtx StoreOrderContext

	err := db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var whatsappPhone *string
		err := tx.QueryRow(ctx, `
			SELECT id::text, name, default_locale, currency, whatsapp_phone
			FROM stores
			WHERE tenant_id = $1 AND is_active = TRUE
			ORDER BY created_at ASC
			LIMIT 1
		`, tenantID).Scan(
			&storeCtx.StoreID,
			&storeCtx.StoreName,
			&storeCtx.Locale,
			&storeCtx.Currency,
			&whatsappPhone,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrOrderStoreNotFound
			}
			return fmt.Errorf("load active store: %w", err)
		}
		if whatsappPhone != nil {
			storeCtx.WhatsAppPhone = strings.TrimSpace(*whatsappPhone)
		}

		// Load published page (optional fallback if store has no published page yet).
		var pageID string
		var rawSchema []byte
		err = tx.QueryRow(ctx, `
			SELECT id::text, sdui_schema
			FROM pages
			WHERE tenant_id = $1 AND store_id = $2 AND status = 'published'
			ORDER BY (slug = 'home') DESC, (page_type = 'home') DESC, published_at DESC NULLS LAST, updated_at DESC
			LIMIT 1
		`, tenantID, storeCtx.StoreID).Scan(&pageID, &rawSchema)
		if err == nil {
			storeCtx.PageID = pageID
			storeCtx.RawSDUISchema = rawSchema
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load published page: %w", err)
		}

		// Load store shipping rate for the requested wilaya.
		var homeFee, stopDeskFee int64
		err = tx.QueryRow(ctx, `
			SELECT home_fee_dzd, stop_desk_fee_dzd
			FROM shipping_rates
			WHERE tenant_id = $1 AND store_id = $2 AND wilaya_code = $3 AND is_active = TRUE
			LIMIT 1
		`, tenantID, storeCtx.StoreID, wilayaCode).Scan(&homeFee, &stopDeskFee)
		if err == nil {
			storeCtx.HomeFeeDZD = homeFee
			storeCtx.StopDeskFeeDZD = stopDeskFee
			storeCtx.HasShippingRow = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load shipping rate: %w", err)
		}

		// Rate-limit & risk history by normalized phone per store (CGNAT-safe).
		var history PhoneRiskHistory
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*)::bigint
			FROM orders
			WHERE tenant_id = $1
			  AND store_id = $2
			  AND customer_phone = $3
			  AND created_at >= $4
		`, tenantID, storeCtx.StoreID, normalizedPhone, since).Scan(&history.Recent24hCount); err != nil {
			return fmt.Errorf("count recent orders by phone: %w", err)
		}

		if err := tx.QueryRow(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE status IN ('returned', 'cancelled'))::bigint,
				COUNT(*) FILTER (WHERE status = 'fake')::bigint
			FROM orders
			WHERE tenant_id = $1
			  AND store_id = $2
			  AND customer_phone = $3
		`, tenantID, storeCtx.StoreID, normalizedPhone).Scan(
			&history.ReturnedOrCancelledCount,
			&history.FakeCount,
		); err != nil {
			return fmt.Errorf("count risk history by phone: %w", err)
		}

		in, err := build(storeCtx, history)
		if err != nil {
			return err
		}

		itemsJSON, err := json.Marshal(in.Items)
		if err != nil {
			return fmt.Errorf("marshal order items: %w", err)
		}
		factorsJSON, err := json.Marshal(in.RiskFactors)
		if err != nil {
			return fmt.Errorf("marshal risk factors: %w", err)
		}

		var pageIDArg any
		if in.PageID != "" {
			pageIDArg = in.PageID
		}

		err = tx.QueryRow(ctx, `
			INSERT INTO orders (
				tenant_id, store_id, page_id, order_number,
				customer_name, customer_phone, wilaya_code, commune, address, delivery_type,
				items, subtotal_dzd, shipping_dzd, discount_dzd, total_dzd,
				notes, tracking_event_id,
				meta_fbp, meta_fbc, tiktok_ttp, tiktok_ttclid,
				client_ip_hash, client_user_agent,
				risk_score, risk_factors
			)
			VALUES (
				$1, $2, $3, $4,
				$5, $6, $7, $8, $9, $10,
				$11, $12, $13, $14, $15,
				$16, $17,
				$18, $19, $20, $21,
				$22, $23,
				$24, $25
			)
			RETURNING id::text, order_number, status, created_at
		`,
			in.TenantID, in.StoreID, pageIDArg, in.OrderNumber,
			in.CustomerName, in.CustomerPhone, in.WilayaCode, in.Commune, in.Address, in.DeliveryType,
			itemsJSON, in.SubtotalDZD, in.ShippingDZD, in.DiscountDZD, in.TotalDZD,
			nullableString(in.Notes), in.TrackingEventID,
			nullableString(in.MetaFBP), nullableString(in.MetaFBC), nullableString(in.TikTokTTP), nullableString(in.TikTokTTCLID),
			nullableString(in.ClientIPHash), nullableString(in.ClientUserAgent),
			in.RiskScore, factorsJSON,
		).Scan(&created.ID, &created.OrderNumber, &created.Status, &created.CreatedAt)
		if err != nil {
			return fmt.Errorf("insert order: %w", err)
		}

		// Enqueue outbox event for asynchronous downstream integrations (Meta CAPI, TikTok, Telegram, Yalidine).
		outboxPayload, err := json.Marshal(map[string]any{
			"order_id":          created.ID,
			"order_number":      created.OrderNumber,
			"store_id":          in.StoreID,
			"total_dzd":         in.TotalDZD,
			"currency":          storeCtx.Currency,
			"tracking_event_id": in.TrackingEventID,
			"phone_sha256_meta": HashPhoneForMetaCAPI(in.CustomerPhone),
			"phone_sha256_tt":   HashPhoneForTikTokEvents(in.CustomerPhone),
			"risk_score":        in.RiskScore,
		})
		if err != nil {
			return fmt.Errorf("marshal outbox payload: %w", err)
		}

		idempotencyKey := "order.created:" + created.ID
		if _, err := tx.Exec(ctx, `
			INSERT INTO outbox_events (tenant_id, aggregate_type, aggregate_id, event_type, idempotency_key, payload)
			VALUES ($1, 'order', $2, 'order.created', $3, $4)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
		`, in.TenantID, created.ID, idempotencyKey, outboxPayload); err != nil {
			return fmt.Errorf("enqueue order.created outbox event: %w", err)
		}

		// Enqueue Purchase tracking event atomically in the same SQL transaction for Meta CAPI & TikTok Events API.
		purchasePayload, err := json.Marshal(buildPurchaseTrackingPayload(in, created, storeCtx))
		if err != nil {
			return fmt.Errorf("marshal purchase tracking payload: %w", err)
		}
		purchaseIdempotencyKey := tracking.OutboxEventTrackingPurchase + ":" + in.TrackingEventID
		if _, err := tx.Exec(ctx, `
			INSERT INTO outbox_events (tenant_id, aggregate_type, aggregate_id, event_type, idempotency_key, payload)
			VALUES ($1, 'order', $2, $3, $4, $5)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
		`, in.TenantID, created.ID, tracking.OutboxEventTrackingPurchase, purchaseIdempotencyKey, purchasePayload); err != nil {
			return fmt.Errorf("enqueue tracking.purchase outbox event: %w", err)
		}

		// Enqueue Google Sheets order row sync atomically in the same SQL transaction.
		gsheetsPayload, err := json.Marshal(integrations.GSheetsOutboxPayload{
			OrderID: created.ID,
			StoreID: in.StoreID,
		})
		if err != nil {
			return fmt.Errorf("marshal gsheets outbox payload: %w", err)
		}
		gsheetsIdempotencyKey := integrations.GSheetsIdempotencyKey(created.ID)
		if _, err := tx.Exec(ctx, `
			INSERT INTO outbox_events (tenant_id, aggregate_type, aggregate_id, event_type, idempotency_key, payload)
			VALUES ($1, 'order', $2, $3, $4, $5)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
		`, in.TenantID, created.ID, integrations.OutboxEventGSheetsAppendOrder, gsheetsIdempotencyKey, gsheetsPayload); err != nil {
			return fmt.Errorf("enqueue gsheets.append_order outbox event: %w", err)
		}

		return nil
	})
	if err != nil {
		return CreatedOrderRecord{}, StoreOrderContext{}, err
	}

	return created, storeCtx, nil
}

// PublicOrdersHandlerConfig configures PublicOrdersHandler.
type PublicOrdersHandlerConfig struct {
	Store            PublicOrderStore
	Turnstile        TurnstileVerifier
	EnforceTurnstile bool
	Logger           *slog.Logger
	Now              func() time.Time
}

// PublicOrdersHandler serves POST /api/public/orders for the public COD checkout.
type PublicOrdersHandler struct {
	store            PublicOrderStore
	turnstile        TurnstileVerifier
	enforceTurnstile bool
	logger           *slog.Logger
	now              func() time.Time
}

// NewPublicOrdersHandler creates a PublicOrdersHandler.
func NewPublicOrdersHandler(cfg PublicOrdersHandlerConfig) *PublicOrdersHandler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &PublicOrdersHandler{
		store:            cfg.Store,
		turnstile:        cfg.Turnstile,
		enforceTurnstile: cfg.EnforceTurnstile,
		logger:           logger,
		now:              nowFn,
	}
}

// Mount registers POST /api/public/orders on r (expected to be wrapped with TenantMiddleware).
func (h *PublicOrdersHandler) Mount(r chi.Router) {
	r.Post("/api/public/orders", h.HandleCreateOrder)
}

// HandleCreateOrder validates anti-abuse signals, normalizes the DZ phone, enforces the
// per-phone 24h rate limit, computes risk_score, persists the order, and returns the
// confirmation + pre-filled WhatsApp URL.
func (h *PublicOrdersHandler) HandleCreateOrder(w http.ResponseWriter, r *http.Request) {
	tenant, ok := middleware.TenantFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusNotFound, "store not found")
		return
	}
	if h.store == nil {
		h.logger.ErrorContext(r.Context(), "public orders store is nil")
		writeJSONError(w, http.StatusInternalServerError, "order service unavailable")
		return
	}

	req, isFormSubmission, err := decodePublicOrderRequest(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// 1. Honeypot check.
	if strings.TrimSpace(req.Website) != "" {
		h.logger.WarnContext(r.Context(), "rejected cod order: honeypot triggered",
			slog.String("tenant_id", tenant.TenantID),
		)
		writeJSONError(w, http.StatusBadRequest, "invalid order submission")
		return
	}

	// 2. Fill-time check (> 2 seconds).
	now := h.now().UTC()
	fillTimeMs := req.FillTimeMs
	if fillTimeMs <= 0 && req.FormLoadedAt > 0 {
		fillTimeMs = now.UnixMilli() - req.FormLoadedAt
	}
	if fillTimeMs < MinOrderFillTimeMs {
		h.logger.WarnContext(r.Context(), "rejected cod order: form submitted too fast",
			slog.String("tenant_id", tenant.TenantID),
			slog.Int64("fill_time_ms", fillTimeMs),
		)
		writeJSONError(w, http.StatusBadRequest, "please take a moment to review your order before submitting")
		return
	}

	// 3. Cloudflare Turnstile verification.
	turnstileVerified := false
	if h.enforceTurnstile {
		if h.turnstile == nil {
			h.logger.ErrorContext(r.Context(), "turnstile enforcement enabled without verifier")
			writeJSONError(w, http.StatusInternalServerError, "verification service unavailable")
			return
		}
		valid, verifyErr := h.turnstile.Verify(r.Context(), req.CFTurnstileResponse, clientIPFromRequest(r))
		if verifyErr != nil {
			h.logger.ErrorContext(r.Context(), "turnstile verification failed",
				slog.String("tenant_id", tenant.TenantID),
				slog.String("error", verifyErr.Error()),
			)
			writeJSONError(w, http.StatusBadGateway, "anti-bot verification unavailable, please retry")
			return
		}
		if !valid {
			h.logger.WarnContext(r.Context(), "rejected cod order: invalid turnstile token",
				slog.String("tenant_id", tenant.TenantID),
			)
			writeJSONError(w, http.StatusForbidden, "anti-bot verification failed")
			return
		}
		turnstileVerified = true
	}

	// 4. Normalize & validate Algerian phone + reject trivial sequences.
	normalizedPhone, err := NormalizeAndValidateDZPhone(req.CustomerPhone)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid algerian mobile phone number")
		return
	}

	// 5. Validate customer & geo fields.
	customerName := strings.TrimSpace(req.CustomerName)
	if customerName == "" || len(customerName) > maxCustomerNameLen {
		writeJSONError(w, http.StatusBadRequest, "customer_name is required and must be <= 120 characters")
		return
	}

	wilaya, ok := data.LookupWilaya(req.WilayaCode)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "wilaya_code must be between 1 and 58")
		return
	}

	commune := strings.TrimSpace(req.Commune)
	if commune == "" || len(commune) > maxCommuneLen {
		writeJSONError(w, http.StatusBadRequest, "commune is required")
		return
	}

	deliveryType := strings.ToLower(strings.TrimSpace(req.DeliveryType))
	if deliveryType == "" {
		deliveryType = "home"
	}
	if deliveryType != "home" && deliveryType != "stop_desk" {
		writeJSONError(w, http.StatusBadRequest, "delivery_type must be 'home' or 'stop_desk'")
		return
	}

	// Reject Stop-Desk if the selected commune does not support Stop-Desk in dz-geo-v1.json.
	if deliveryType == "stop_desk" {
		if geoCommune, found := data.LookupCommune(req.WilayaCode, commune); found && !geoCommune.HasStopDesk {
			writeJSONError(w, http.StatusBadRequest, "stop_desk delivery is not available in the selected commune")
			return
		}
	}

	address := strings.TrimSpace(req.Address)
	if len(address) > maxAddressLen {
		writeJSONError(w, http.StatusBadRequest, "address exceeds maximum length")
		return
	}

	variant := strings.TrimSpace(req.Variant)
	if len(variant) > maxVariantLen {
		writeJSONError(w, http.StatusBadRequest, "variant exceeds maximum length")
		return
	}

	notes := strings.TrimSpace(req.Notes)
	if len(notes) > maxNotesLen {
		writeJSONError(w, http.StatusBadRequest, "notes exceeds maximum length")
		return
	}

	qty := req.Quantity
	if qty <= 0 {
		qty = 1
	}
	if qty > maxOrderQuantity {
		writeJSONError(w, http.StatusBadRequest, "quantity exceeds maximum allowed")
		return
	}

	eventID := strings.TrimSpace(req.EventID)
	if !isCanonicalUUID(eventID) {
		eventID = newRandomUUIDv4()
	}

	clientIP := clientIPFromRequest(r)
	clientIPHash := hashClientIP(clientIP)
	userAgent := truncateString(strings.TrimSpace(r.UserAgent()), 300)
	eventSourceURL := truncateString(strings.TrimSpace(r.Referer()), maxBeaconURLLen)
	orderNumber := generateOrderNumber(now)

	var finalInput CreateOrderInput
	created, storeCtx, err := h.store.CreatePublicOrder(
		r.Context(),
		tenant.TenantID,
		req.WilayaCode,
		normalizedPhone,
		now.Add(-orderRateLimitWindow),
		func(storeCtx StoreOrderContext, history PhoneRiskHistory) (CreateOrderInput, error) {
			if history.Recent24hCount >= MaxOrdersPerPhonePer24h {
				return CreateOrderInput{}, ErrOrderRateLimited
			}

			pricing := resolveOrderPricing(storeCtx, req.SelectedPackID, variant, qty, req.WilayaCode, deliveryType)
			riskScore, riskFactors := ComputeRiskScore(RiskScoreInput{
				Recent24hCount:           history.Recent24hCount,
				ReturnedOrCancelledCount: history.ReturnedOrCancelledCount,
				FakeCount:                history.FakeCount,
				FillTimeMs:               fillTimeMs,
				TotalDZD:                 pricing.TotalDZD,
				Quantity:                 pricing.Quantity,
				CustomerName:             customerName,
				DeliveryType:             deliveryType,
				Address:                  address,
				TurnstileVerified:        turnstileVerified,
			})

			finalInput = CreateOrderInput{
				TenantID:        tenant.TenantID,
				StoreID:         storeCtx.StoreID,
				PageID:          storeCtx.PageID,
				OrderNumber:     orderNumber,
				CustomerName:    customerName,
				CustomerPhone:   normalizedPhone,
				WilayaCode:      req.WilayaCode,
				Commune:         commune,
				Address:         address,
				DeliveryType:    deliveryType,
				Items:           pricing.Items,
				SubtotalDZD:     pricing.SubtotalDZD,
				ShippingDZD:     pricing.ShippingDZD,
				DiscountDZD:     0,
				TotalDZD:        pricing.TotalDZD,
				Notes:           notes,
				TrackingEventID: eventID,
				MetaFBP:         firstNonEmpty(req.MetaFBP, cookieValue(r, "_fbp")),
				MetaFBC:         firstNonEmpty(req.MetaFBC, cookieValue(r, "_fbc")),
				TikTokTTP:       firstNonEmpty(req.TikTokTTP, cookieValue(r, "_ttp")),
				TikTokTTCLID:    strings.TrimSpace(req.TikTokTTCLID),
				ClientIP:        clientIP,
				ClientIPHash:    clientIPHash,
				ClientUserAgent: userAgent,
				EventSourceURL:  eventSourceURL,
				RiskScore:       riskScore,
				RiskFactors:     riskFactors,
			}
			return finalInput, nil
		},
	)
	if err != nil {
		switch {
		case errors.Is(err, ErrOrderRateLimited):
			h.logger.WarnContext(r.Context(), "cod order rate-limited by phone",
				slog.String("tenant_id", tenant.TenantID),
				slog.String("phone_hash", HashPhoneForMetaCAPI(normalizedPhone)),
			)
			writeJSONError(w, http.StatusTooManyRequests, "maximum 2 orders per 24 hours reached for this phone number")
		case errors.Is(err, ErrOrderStoreNotFound):
			writeJSONError(w, http.StatusNotFound, "store not found")
		default:
			h.logger.ErrorContext(r.Context(), "failed to create public cod order",
				slog.String("tenant_id", tenant.TenantID),
				slog.String("error", err.Error()),
			)
			writeJSONError(w, http.StatusInternalServerError, "failed to create order")
		}
		return
	}

	thankYouURL := "/orders/" + url.PathEscape(created.OrderNumber) + "/thank-you"
	wilayaName := wilaya.NameAR
	if storeCtx.Locale == "fr" {
		wilayaName = wilaya.NameFR
	}
	whatsappURL := BuildWhatsAppOrderURL(WhatsAppOrderParams{
		StoreWhatsAppPhone: storeCtx.WhatsAppPhone,
		StoreName:          storeCtx.StoreName,
		Locale:             storeCtx.Locale,
		OrderNumber:        created.OrderNumber,
		CustomerName:       customerName,
		WilayaName:         wilayaName,
		Commune:            commune,
		DeliveryType:       deliveryType,
		TotalDZD:           finalInput.TotalDZD,
		Currency:           storeCtx.Currency,
	})

	h.logger.InfoContext(r.Context(), "public cod order created",
		slog.String("tenant_id", tenant.TenantID),
		slog.String("store_id", storeCtx.StoreID),
		slog.String("order_id", created.ID),
		slog.String("order_number", created.OrderNumber),
		slog.Int("wilaya_code", int(req.WilayaCode)),
		slog.Int("risk_score", int(finalInput.RiskScore)),
	)

	if isFormSubmission && strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Redirect(w, r, thankYouURL, http.StatusSeeOther)
		return
	}

	writeJSON(w, http.StatusCreated, PublicOrderResponse{
		OrderID:         created.ID,
		OrderNumber:     created.OrderNumber,
		Status:          created.Status,
		SubtotalDZD:     finalInput.SubtotalDZD,
		ShippingDZD:     finalInput.ShippingDZD,
		TotalDZD:        finalInput.TotalDZD,
		RiskScore:       finalInput.RiskScore,
		TrackingEventID: finalInput.TrackingEventID,
		ThankYouURL:     thankYouURL,
		WhatsAppURL:     whatsappURL,
	})
}

// RiskScoreInput holds signals used to compute a 0..100 COD fraud/return risk score.
type RiskScoreInput struct {
	Recent24hCount           int64
	ReturnedOrCancelledCount int64
	FakeCount                int64
	FillTimeMs               int64
	TotalDZD                 int64
	Quantity                 int
	CustomerName             string
	DeliveryType             string
	Address                  string
	TurnstileVerified        bool
}

// ComputeRiskScore calculates a deterministic COD risk score in [0..100] and explains active factors.
func ComputeRiskScore(in RiskScoreInput) (int16, []string) {
	score := 0
	factors := make([]string, 0, 6)

	if in.Recent24hCount >= 1 {
		score += 25
		factors = append(factors, "repeat_phone_24h")
	}
	if in.FakeCount > 0 {
		score += 50
		factors = append(factors, "previous_fake_order")
	} else if in.ReturnedOrCancelledCount > 0 {
		score += 30
		factors = append(factors, "previous_returned_order")
	}
	if in.FillTimeMs >= MinOrderFillTimeMs && in.FillTimeMs < fastFillRiskCeilingMs {
		score += 15
		factors = append(factors, "fast_fill_time")
	}
	if in.TotalDZD >= highRiskTotalDZD || in.Quantity >= 5 {
		score += 15
		factors = append(factors, "high_value_or_quantity")
	}
	if isSuspiciousCustomerName(in.CustomerName) {
		score += 15
		factors = append(factors, "suspicious_customer_name")
	}
	if in.DeliveryType == "home" && strings.TrimSpace(in.Address) == "" {
		score += 10
		factors = append(factors, "missing_home_address")
	}
	if !in.TurnstileVerified {
		score += 10
		factors = append(factors, "turnstile_not_verified")
	}

	if score > 100 {
		score = 100
	}
	if score < 0 {
		score = 0
	}
	return int16(score), factors
}

func isSuspiciousCustomerName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if len([]rune(trimmed)) < 4 {
		return true
	}
	for _, r := range trimmed {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// WhatsAppOrderParams configures the pre-filled WhatsApp confirmation button URL.
type WhatsAppOrderParams struct {
	StoreWhatsAppPhone string
	StoreName          string
	Locale             string
	OrderNumber        string
	CustomerName       string
	WilayaName         string
	Commune            string
	DeliveryType       string
	TotalDZD           int64
	Currency           string
}

// BuildWhatsAppOrderURL constructs a pre-filled WhatsApp link for instant order confirmation.
func BuildWhatsAppOrderURL(p WhatsAppOrderParams) string {
	currency := strings.TrimSpace(p.Currency)
	if currency == "" {
		currency = sdui.DefaultCurrency
	}

	var msg string
	if p.Locale == "fr" {
		mode := "À domicile"
		if p.DeliveryType == "stop_desk" {
			mode = "Stop-Desk"
		}
		msg = fmt.Sprintf(
			"Bonjour %s, je confirme ma commande %s (%s) — %s, %s (%s) — Total : %d %s.",
			fallbackText(p.StoreName, "la boutique"),
			p.OrderNumber,
			p.CustomerName,
			p.WilayaName,
			p.Commune,
			mode,
			p.TotalDZD,
			currency,
		)
	} else {
		mode := "توصيل للمنزل"
		if p.DeliveryType == "stop_desk" {
			mode = "استلام من المكتب (Stop-Desk)"
		}
		msg = fmt.Sprintf(
			"السلام عليكم %s، أؤكد طلبي رقم %s باسم %s — %s، %s (%s) — المجموع: %d %s.",
			fallbackText(p.StoreName, "المتجر"),
			p.OrderNumber,
			p.CustomerName,
			p.WilayaName,
			p.Commune,
			mode,
			p.TotalDZD,
			currency,
		)
	}

	encoded := url.QueryEscape(msg)
	if phone := normalizeWhatsAppTarget(p.StoreWhatsAppPhone); phone != "" {
		return "https://wa.me/" + phone + "?text=" + encoded
	}
	return "https://api.whatsapp.com/send?text=" + encoded
}

func normalizeWhatsAppTarget(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if dz, err := NormalizeAndValidateDZPhone(raw); err == nil {
		return ToE164NoPlus(dz)
	}
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type resolvedPricing struct {
	Items       []OrderItem
	Quantity    int
	SubtotalDZD int64
	ShippingDZD int64
	TotalDZD    int64
}

func resolveOrderPricing(
	storeCtx StoreOrderContext,
	selectedPackID string,
	variant string,
	qty int,
	wilayaCode int16,
	deliveryType string,
) resolvedPricing {
	var unitPrice int64
	var productLabel string
	var matchedPack *sdui.OfferPack

	if len(storeCtx.RawSDUISchema) > 0 {
		if schema, err := sdui.ParseAndValidate(storeCtx.RawSDUISchema); err == nil {
			for _, b := range schema.Blocks {
				if b.Type == sdui.BlockTypeHero && b.Hero != nil {
					if productLabel == "" {
						productLabel = b.Hero.Headline
					}
					if unitPrice == 0 && b.Hero.PriceDZD > 0 {
						unitPrice = b.Hero.PriceDZD
					}
				}
				if b.Type == sdui.BlockTypeCODForm && b.CODForm != nil && b.CODForm.UnitPriceDZD > 0 {
					unitPrice = b.CODForm.UnitPriceDZD
				}
				if b.Type == sdui.BlockTypeOfferPacks && b.OfferPacks != nil && selectedPackID != "" {
					for i := range b.OfferPacks.Packs {
						if b.OfferPacks.Packs[i].ID == selectedPackID {
							p := b.OfferPacks.Packs[i]
							matchedPack = &p
							break
						}
					}
				}
			}
		}
	}

	if productLabel == "" {
		productLabel = fallbackText(storeCtx.StoreName, "Product")
	}

	var subtotal int64
	var freeShipping bool
	var item OrderItem

	if matchedPack != nil {
		qty = matchedPack.Quantity
		subtotal = matchedPack.PriceDZD
		freeShipping = matchedPack.FreeShipping
		unit := matchedPack.PriceDZD
		if qty > 0 {
			unit = matchedPack.PriceDZD / int64(qty)
		}
		item = OrderItem{
			PackID:       matchedPack.ID,
			Label:        matchedPack.Label,
			Variant:      variant,
			Quantity:     qty,
			UnitPriceDZD: unit,
			LineTotalDZD: subtotal,
		}
	} else {
		subtotal = unitPrice * int64(qty)
		item = OrderItem{
			Label:        productLabel,
			Variant:      variant,
			Quantity:     qty,
			UnitPriceDZD: unitPrice,
			LineTotalDZD: subtotal,
		}
	}

	var shipping int64
	if !freeShipping {
		homeFee, stopDeskFee := storeCtx.HomeFeeDZD, storeCtx.StopDeskFeeDZD
		if !storeCtx.HasShippingRow {
			for _, def := range DefaultDZShippingRates() {
				if def.WilayaCode == wilayaCode {
					homeFee = int64(def.HomeFeeDZD)
					stopDeskFee = int64(def.StopDeskFeeDZD)
					break
				}
			}
		}
		if deliveryType == "stop_desk" {
			shipping = stopDeskFee
		} else {
			shipping = homeFee
		}
	}

	return resolvedPricing{
		Items:       []OrderItem{item},
		Quantity:    qty,
		SubtotalDZD: subtotal,
		ShippingDZD: shipping,
		TotalDZD:    subtotal + shipping,
	}
}

func decodePublicOrderRequest(w http.ResponseWriter, r *http.Request) (PublicOrderRequest, bool, error) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxPublicOrderBytes)
		if err := r.ParseForm(); err != nil {
			return PublicOrderRequest{}, true, errors.New("invalid form payload")
		}
		wilayaInt, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("wilaya_code")))
		qtyInt, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("quantity")))
		fillMs, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("fill_time_ms")), 10, 64)
		loadedAt, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("form_loaded_at")), 10, 64)
		turnstileTok := r.FormValue("cf-turnstile-response")
		if turnstileTok == "" {
			turnstileTok = r.FormValue("cf_turnstile_response")
		}
		return PublicOrderRequest{
			CustomerName:        r.FormValue("customer_name"),
			CustomerPhone:       r.FormValue("customer_phone"),
			WilayaCode:          int16(wilayaInt),
			Commune:             r.FormValue("commune"),
			Address:             r.FormValue("address"),
			DeliveryType:        r.FormValue("delivery_type"),
			SelectedPackID:      r.FormValue("selected_pack_id"),
			Variant:             r.FormValue("variant"),
			Quantity:            qtyInt,
			Notes:               r.FormValue("notes"),
			EventID:             r.FormValue("event_id"),
			Website:             r.FormValue("website"),
			FillTimeMs:          fillMs,
			FormLoadedAt:        loadedAt,
			CFTurnstileResponse: turnstileTok,
			MetaFBP:             r.FormValue("meta_fbp"),
			MetaFBC:             r.FormValue("meta_fbc"),
			TikTokTTP:           r.FormValue("tiktok_ttp"),
			TikTokTTCLID:        r.FormValue("tiktok_ttclid"),
		}, true, nil
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPublicOrderBytes))
	if err != nil {
		return PublicOrderRequest{}, false, errors.New("invalid or oversized order payload")
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return PublicOrderRequest{}, false, errors.New("order payload is empty")
	}

	var req PublicOrderRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return PublicOrderRequest{}, false, errors.New("invalid json payload")
	}
	return req, false, nil
}

func generateOrderNumber(now time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("DZ-%s-%s", now.UTC().Format("060102"), strings.ToUpper(hex.EncodeToString(b[:])))
}

func newRandomUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16],
	)
}

func isCanonicalUUID(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func clientIPFromRequest(r *http.Request) string {
	if cfIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfIP != "" {
		return cfIP
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		if len(parts) > 0 {
			return strings.TrimSpace(parts[0])
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func hashClientIP(ip string) string {
	if ip == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(ip))
	return hex.EncodeToString(sum[:])
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func nullableString(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func fallbackText(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return strings.TrimSpace(s)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func buildPurchaseTrackingPayload(
	in CreateOrderInput,
	created CreatedOrderRecord,
	storeCtx StoreOrderContext,
) tracking.EventPayload {
	contentIDs := make([]string, 0, len(in.Items))
	numItems := 0
	var contentName string
	for _, item := range in.Items {
		if item.PackID != "" {
			contentIDs = append(contentIDs, item.PackID)
		}
		if contentName == "" && item.Label != "" {
			contentName = item.Label
		}
		if item.Quantity > 0 {
			numItems += item.Quantity
		}
	}
	if numItems == 0 {
		numItems = 1
	}

	eventTime := created.CreatedAt.UTC().Unix()
	if eventTime <= 0 {
		eventTime = time.Now().UTC().Unix()
	}

	return tracking.EventPayload{
		EventName:         tracking.EventPurchase,
		EventID:           in.TrackingEventID,
		EventTime:         eventTime,
		StoreID:           in.StoreID,
		OrderID:           created.ID,
		OrderNumber:       created.OrderNumber,
		EventSourceURL:    in.EventSourceURL,
		ValueDZD:          in.TotalDZD,
		Currency:          storeCtx.Currency,
		ContentIDs:        contentIDs,
		ContentName:       contentName,
		NumItems:          numItems,
		PhoneSHA256Meta:   tracking.HashPhoneMeta(in.CustomerPhone),
		PhoneSHA256TikTok: tracking.HashPhoneTikTok(in.CustomerPhone),
		FBC:               in.MetaFBC,
		FBP:               in.MetaFBP,
		TTCLID:            in.TikTokTTCLID,
		TTP:               in.TikTokTTP,
		ClientIP:          in.ClientIP,
		ClientUserAgent:   in.ClientUserAgent,
	}
}
