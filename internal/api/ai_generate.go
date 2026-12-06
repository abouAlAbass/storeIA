package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/ai"
	"storestore/internal/db"
	"storestore/internal/middleware"
	"storestore/internal/sdui"
)

const (
	maxAIGenerateBodyBytes = 32 << 10 // 32 KiB
	creditRefundTimeout    = 5 * time.Second
)

// ErrInsufficientAICredits is returned when a tenant has 0 remaining AI generation credits.
var ErrInsufficientAICredits = errors.New("insufficient ai credits")

// AICreditsStore atomically manages per-tenant AI generation credits in PostgreSQL.
type AICreditsStore interface {
	DecrementAICredits(ctx context.Context, tenantID string) (int, error)
	RefundAICredits(ctx context.Context, tenantID string) (int, error)
}

// PGXAICreditsStore implements AICreditsStore using pgxpool.Pool and RLS-scoped transactions.
type PGXAICreditsStore struct {
	pool *pgxpool.Pool
}

// NewPGXAICreditsStore constructs a PostgreSQL-backed AICreditsStore.
func NewPGXAICreditsStore(pool *pgxpool.Pool) *PGXAICreditsStore {
	return &PGXAICreditsStore{pool: pool}
}

// DecrementAICredits atomically verifies ai_credits_remaining > 0 and decrements it by 1.
func (s *PGXAICreditsStore) DecrementAICredits(ctx context.Context, tenantID string) (int, error) {
	var remaining int

	err := db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		const decSQL = `
			UPDATE tenants
			SET ai_credits_remaining = ai_credits_remaining - 1
			WHERE id = $1
			  AND ai_credits_remaining > 0
			RETURNING ai_credits_remaining`

		err := tx.QueryRow(ctx, decSQL, tenantID).Scan(&remaining)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("decrement tenant ai credits: %w", err)
		}

		// Distinguish missing tenant from exhausted credit balance.
		var current int
		checkErr := tx.QueryRow(ctx, `SELECT ai_credits_remaining FROM tenants WHERE id = $1`, tenantID).Scan(&current)
		if errors.Is(checkErr, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if checkErr != nil {
			return fmt.Errorf("check tenant ai credits: %w", checkErr)
		}
		return ErrInsufficientAICredits
	})
	if err != nil {
		return 0, err
	}

	return remaining, nil
}

// RefundAICredits restores 1 credit to the tenant if upstream AI generation fails.
func (s *PGXAICreditsStore) RefundAICredits(ctx context.Context, tenantID string) (int, error) {
	var remaining int

	err := db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		const refundSQL = `
			UPDATE tenants
			SET ai_credits_remaining = ai_credits_remaining + 1
			WHERE id = $1
			RETURNING ai_credits_remaining`

		if err := tx.QueryRow(ctx, refundSQL, tenantID).Scan(&remaining); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("refund tenant ai credits: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	return remaining, nil
}

// GeneratePageResponse is returned by POST /api/v1/ai/generate-page.
type GeneratePageResponse struct {
	Schema           sdui.PageSchema `json:"schema"`
	CreditsRemaining int             `json:"credits_remaining"`
	CachedPromptUsed bool            `json:"cached_prompt_used"`
}

// AIGenerateHandlerConfig configures AIGenerateHandler.
type AIGenerateHandlerConfig struct {
	Credits   AICreditsStore
	Generator ai.PageGenerator
	Logger    *slog.Logger
}

// AIGenerateHandler serves POST /api/v1/ai/generate-page for authenticated sellers.
type AIGenerateHandler struct {
	credits   AICreditsStore
	generator ai.PageGenerator
	logger    *slog.Logger
}

// NewAIGenerateHandler constructs an AIGenerateHandler.
func NewAIGenerateHandler(cfg AIGenerateHandlerConfig) *AIGenerateHandler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &AIGenerateHandler{
		credits:   cfg.Credits,
		generator: cfg.Generator,
		logger:    logger,
	}
}

// Mount registers the AI page generation route on an authenticated chi router group.
func (h *AIGenerateHandler) Mount(r chi.Router) {
	r.Post("/api/v1/ai/generate-page", h.HandleGeneratePage)
}

// HandleGeneratePage handles POST /api/v1/ai/generate-page:
// 1. Validates the seller's product input without consuming credits on bad requests.
// 2. Atomically checks and decrements tenants.ai_credits_remaining in PostgreSQL.
// 3. Calls Gemini 2.5 Flash in strict Structured Outputs mode with Context Caching.
// 4. Returns the sdui.ParseAndValidate-verified PageSchema (refunding the credit on upstream failure).
func (h *AIGenerateHandler) HandleGeneratePage(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}

	if h.credits == nil || h.generator == nil {
		h.logger.ErrorContext(r.Context(), "ai generate handler not configured")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ai page generation unavailable"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAIGenerateBodyBytes)
	var input ai.GeneratePageInput
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
		return
	}

	if err := ai.ValidateAndNormalizeInput(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	remaining, err := h.credits.DecrementAICredits(r.Context(), claims.TenantID)
	if err != nil {
		switch {
		case errors.Is(err, ErrInsufficientAICredits):
			writeJSON(w, http.StatusPaymentRequired, map[string]any{
				"error":             "insufficient ai credits",
				"credits_remaining": 0,
			})
		case errors.Is(err, ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		default:
			h.logger.ErrorContext(r.Context(), "failed to decrement ai credits",
				slog.String("tenant_id", claims.TenantID),
				slog.String("error", err.Error()),
			)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to reserve ai credit"})
		}
		return
	}

	result, err := h.generator.GeneratePage(r.Context(), input)
	if err != nil {
		h.refundCreditBestEffort(claims.TenantID, err)

		switch {
		case errors.Is(err, ai.ErrNotConfigured):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ai generator not configured"})
		case errors.Is(err, ai.ErrInvalidInput):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, ai.ErrTimeout):
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "ai generation timed out, please retry"})
		case errors.Is(err, ai.ErrInvalidGeneratedSchema):
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "generated page failed schema validation"})
		case errors.Is(err, ai.ErrUpstream):
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "ai service temporarily unavailable"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "ai generation failed"})
		}
		return
	}

	h.logger.InfoContext(r.Context(), "ai landing page generated",
		slog.String("tenant_id", claims.TenantID),
		slog.String("user_id", claims.UserID),
		slog.String("language", input.Language),
		slog.Bool("cached_prompt_used", result.CachedPromptUsed),
		slog.Int("credits_remaining", remaining),
	)

	writeJSON(w, http.StatusOK, GeneratePageResponse{
		Schema:           result.Schema,
		CreditsRemaining: remaining,
		CachedPromptUsed: result.CachedPromptUsed,
	})
}

func (h *AIGenerateHandler) refundCreditBestEffort(tenantID string, cause error) {
	refundCtx, cancel := context.WithTimeout(context.Background(), creditRefundTimeout)
	defer cancel()

	if _, refundErr := h.credits.RefundAICredits(refundCtx, tenantID); refundErr != nil {
		h.logger.ErrorContext(refundCtx, "failed to refund ai credit after generation failure",
			slog.String("tenant_id", tenantID),
			slog.String("generation_error", cause.Error()),
			slog.String("refund_error", refundErr.Error()),
		)
		return
	}

	h.logger.WarnContext(refundCtx, "refunded ai credit after generation failure",
		slog.String("tenant_id", tenantID),
		slog.String("generation_error", cause.Error()),
	)
}
