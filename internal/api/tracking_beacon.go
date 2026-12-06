package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/db"
	"storestore/internal/middleware"
	"storestore/internal/tracking"
)

const (
	maxBeaconBodyBytes   = 8 << 10 // 8 KiB
	maxBeaconURLLen      = 1024
	maxBeaconTokenLen    = 256
	maxBeaconContentIDs  = 20
	maxBeaconContentName = 200
)

// ErrBeaconStoreNotFound is returned when the tenant has no active store.
var ErrBeaconStoreNotFound = errors.New("active store not found for beacon")

// BeaconEventRequest is the lightweight JSON payload sent via navigator.sendBeacon to POST /e.
type BeaconEventRequest struct {
	EventName      string   `json:"event_name"`
	EventID        string   `json:"event_id"`
	EventSourceURL string   `json:"event_source_url,omitempty"`
	URL            string   `json:"url,omitempty"`
	FBC            string   `json:"fbc,omitempty"`
	FBP            string   `json:"fbp,omitempty"`
	TTCLID         string   `json:"ttclid,omitempty"`
	TTP            string   `json:"ttp,omitempty"`
	ContentIDs     []string `json:"content_ids,omitempty"`
	ContentName    string   `json:"content_name,omitempty"`
	ValueDZD       int64    `json:"value_dzd,omitempty"`
}

// BeaconEventStore persists validated browser tracking beacons into outbox_events.
type BeaconEventStore interface {
	EnqueueBeaconEvent(ctx context.Context, tenantID string, payload tracking.EventPayload) error
}

// PGXBeaconEventStore implements BeaconEventStore using RLS-scoped PostgreSQL transactions.
type PGXBeaconEventStore struct {
	pool *pgxpool.Pool
}

// NewPGXBeaconEventStore creates a PostgreSQL-backed BeaconEventStore.
func NewPGXBeaconEventStore(pool *pgxpool.Pool) *PGXBeaconEventStore {
	return &PGXBeaconEventStore{pool: pool}
}

// EnqueueBeaconEvent resolves the tenant's active store and inserts a tracking.beacon
// row into outbox_events inside an RLS-scoped transaction.
func (s *PGXBeaconEventStore) EnqueueBeaconEvent(
	ctx context.Context,
	tenantID string,
	payload tracking.EventPayload,
) error {
	if s == nil || s.pool == nil {
		return errors.New("beacon store pool is nil")
	}

	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var storeID string
		err := tx.QueryRow(ctx, `
			SELECT id::text
			FROM stores
			WHERE tenant_id = $1 AND is_active = TRUE
			ORDER BY created_at ASC
			LIMIT 1
		`, tenantID).Scan(&storeID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrBeaconStoreNotFound
			}
			return fmt.Errorf("load active store for beacon: %w", err)
		}

		payload.StoreID = storeID
		rawPayload, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal beacon outbox payload: %w", err)
		}

		idempotencyKey := tracking.OutboxEventTrackingBeacon + ":" + payload.EventName + ":" + payload.EventID
		if _, err := tx.Exec(ctx, `
			INSERT INTO outbox_events (
				tenant_id,
				idempotency_key,
				event_type,
				aggregate_type,
				aggregate_id,
				payload
			)
			VALUES ($1, $2, $3, 'tracking_beacon', $4, $5)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
		`, tenantID, idempotencyKey, tracking.OutboxEventTrackingBeacon, payload.EventID, rawPayload); err != nil {
			return fmt.Errorf("insert beacon outbox event: %w", err)
		}

		return nil
	})
}

// TrackingBeaconHandlerConfig configures TrackingBeaconHandler.
type TrackingBeaconHandlerConfig struct {
	Store  BeaconEventStore
	Logger *slog.Logger
	Now    func() time.Time
}

// TrackingBeaconHandler serves the lightweight non-cached POST /e endpoint for browser sendBeacon events.
type TrackingBeaconHandler struct {
	store  BeaconEventStore
	logger *slog.Logger
	now    func() time.Time
}

// NewTrackingBeaconHandler creates a TrackingBeaconHandler.
func NewTrackingBeaconHandler(cfg TrackingBeaconHandlerConfig) *TrackingBeaconHandler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &TrackingBeaconHandler{
		store:  cfg.Store,
		logger: logger,
		now:    nowFn,
	}
}

// Mount registers POST /e on r (expected to be wrapped with TenantMiddleware).
func (h *TrackingBeaconHandler) Mount(r chi.Router) {
	r.Post("/e", h.HandleBeacon)
}

// HandleBeacon receives navigator.sendBeacon payloads (PageView/ViewContent + event_id + fbc/fbp/ttclid)
// and enqueues them into outbox_events for asynchronous Meta CAPI / TikTok Events delivery.
func (h *TrackingBeaconHandler) HandleBeacon(w http.ResponseWriter, r *http.Request) {
	// Never cache tracking beacon responses at Cloudflare or browser level.
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")

	tenant, ok := middleware.TenantFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusNotFound, "store not found")
		return
	}
	if h.store == nil {
		h.logger.ErrorContext(r.Context(), "tracking beacon store is nil")
		writeJSONError(w, http.StatusInternalServerError, "tracking service unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBeaconBodyBytes)
	defer r.Body.Close()

	var req BeaconEventRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		if errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "empty beacon payload")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid beacon json payload")
		return
	}

	eventName, valid := normalizeBeaconEventName(req.EventName)
	if !valid {
		writeJSONError(w, http.StatusBadRequest, "event_name must be PageView or ViewContent")
		return
	}

	eventID := strings.ToLower(strings.TrimSpace(req.EventID))
	if !isCanonicalUUID(eventID) {
		writeJSONError(w, http.StatusBadRequest, "event_id must be a valid UUID")
		return
	}

	sourceURL := strings.TrimSpace(req.EventSourceURL)
	if sourceURL == "" {
		sourceURL = strings.TrimSpace(req.URL)
	}
	if sourceURL == "" {
		sourceURL = strings.TrimSpace(r.Referer())
	}
	sourceURL = truncateString(sourceURL, maxBeaconURLLen)

	fbc := firstNonEmpty(req.FBC, cookieValue(r, "_fbc"))
	fbp := firstNonEmpty(req.FBP, cookieValue(r, "_fbp"))
	ttp := firstNonEmpty(req.TTP, cookieValue(r, "_ttp"))
	ttclid := strings.TrimSpace(req.TTCLID)

	contentIDs := req.ContentIDs
	if len(contentIDs) > maxBeaconContentIDs {
		contentIDs = contentIDs[:maxBeaconContentIDs]
	}

	valueDZD := req.ValueDZD
	if valueDZD < 0 {
		valueDZD = 0
	}

	payload := tracking.EventPayload{
		EventName:       eventName,
		EventID:         eventID,
		EventTime:       h.now().UTC().Unix(),
		EventSourceURL:  sourceURL,
		ValueDZD:        valueDZD,
		Currency:        "DZD",
		ContentIDs:      contentIDs,
		ContentName:     truncateString(strings.TrimSpace(req.ContentName), maxBeaconContentName),
		FBC:             truncateString(fbc, maxBeaconTokenLen),
		FBP:             truncateString(fbp, maxBeaconTokenLen),
		TTCLID:          truncateString(ttclid, maxBeaconTokenLen),
		TTP:             truncateString(ttp, maxBeaconTokenLen),
		ClientIP:        clientIPFromRequest(r),
		ClientUserAgent: truncateString(strings.TrimSpace(r.UserAgent()), 300),
	}

	if err := h.store.EnqueueBeaconEvent(r.Context(), tenant.TenantID, payload); err != nil {
		if errors.Is(err, ErrBeaconStoreNotFound) {
			writeJSONError(w, http.StatusNotFound, "store not found")
			return
		}
		h.logger.ErrorContext(r.Context(), "failed to enqueue tracking beacon",
			slog.String("tenant_id", tenant.TenantID),
			slog.String("event_name", eventName),
			slog.String("error", err.Error()),
		)
		writeJSONError(w, http.StatusInternalServerError, "failed to record event")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func normalizeBeaconEventName(raw string) (string, bool) {
	switch strings.TrimSpace(raw) {
	case tracking.EventPageView:
		return tracking.EventPageView, true
	case tracking.EventViewContent:
		return tracking.EventViewContent, true
	default:
		return "", false
	}
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil || c == nil {
		return ""
	}
	return strings.TrimSpace(c.Value)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
