package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"storestore/internal/ai"
	"storestore/internal/middleware"
	"storestore/internal/sdui"
)

type memoryCreditsStore struct {
	mu      sync.Mutex
	credits map[string]int
}

func newMemoryCreditsStore(initial map[string]int) *memoryCreditsStore {
	cp := make(map[string]int, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	return &memoryCreditsStore{credits: cp}
}

func (s *memoryCreditsStore) DecrementAICredits(_ context.Context, tenantID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.credits[tenantID]
	if !ok {
		return 0, ErrNotFound
	}
	if cur <= 0 {
		return 0, ErrInsufficientAICredits
	}
	s.credits[tenantID] = cur - 1
	return cur - 1, nil
}

func (s *memoryCreditsStore) RefundAICredits(_ context.Context, tenantID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.credits[tenantID]
	if !ok {
		return 0, ErrNotFound
	}
	s.credits[tenantID] = cur + 1
	return cur + 1, nil
}

func (s *memoryCreditsStore) Balance(tenantID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credits[tenantID]
}

type stubPageGenerator struct {
	calls atomic.Int32
	fn    func(ctx context.Context, in ai.GeneratePageInput) (ai.GeneratePageResult, error)
}

func (g *stubPageGenerator) GeneratePage(ctx context.Context, in ai.GeneratePageInput) (ai.GeneratePageResult, error) {
	g.calls.Add(1)
	return g.fn(ctx, in)
}

func sampleValidSchema(t *testing.T) sdui.PageSchema {
	t.Helper()
	schema, err := sdui.ParseAndValidate([]byte(ai.FewShotExamples()[2].Model))
	if err != nil {
		t.Fatalf("parse sample schema: %v", err)
	}
	return schema
}

func authedAIRequest(method, path string, body []byte, tenantID string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if tenantID != "" {
		ctx := middleware.WithAuth(req.Context(), middleware.AuthClaims{
			UserID:   "user-1",
			TenantID: tenantID,
			Email:    "seller@example.dz",
			Role:     "owner",
		})
		req = req.WithContext(ctx)
	}
	return req
}

func TestAIGeneratePageSuccess(t *testing.T) {
	tenantID := "11111111-1111-1111-1111-111111111111"
	credits := newMemoryCreditsStore(map[string]int{tenantID: 3})
	expectedSchema := sampleValidSchema(t)

	gen := &stubPageGenerator{
		fn: func(_ context.Context, in ai.GeneratePageInput) (ai.GeneratePageResult, error) {
			if in.Language != ai.LangDarija {
				t.Errorf("expected language darija, got %q", in.Language)
			}
			return ai.GeneratePageResult{
				Schema:           expectedSchema,
				CachedPromptUsed: true,
			}, nil
		},
	}

	h := NewAIGenerateHandler(AIGenerateHandlerConfig{
		Credits:   credits,
		Generator: gen,
		Logger:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	r := chi.NewRouter()
	h.Mount(r)

	payload := []byte(`{"product_name":"ميكسور بورتابل","price_dzd":2900,"language":"darija"}`)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, authedAIRequest(http.MethodPost, "/api/v1/ai/generate-page", payload, tenantID))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp GeneratePageResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.CreditsRemaining != 2 {
		t.Errorf("expected credits_remaining=2, got %d", resp.CreditsRemaining)
	}
	if !resp.CachedPromptUsed {
		t.Errorf("expected cached_prompt_used=true")
	}
	if len(resp.Schema.Blocks) != 6 {
		t.Errorf("expected 6 blocks in returned schema, got %d", len(resp.Schema.Blocks))
	}
	if credits.Balance(tenantID) != 2 {
		t.Errorf("expected store balance=2, got %d", credits.Balance(tenantID))
	}
}

func TestAIGeneratePageInsufficientCredits(t *testing.T) {
	tenantID := "11111111-1111-1111-1111-111111111111"
	credits := newMemoryCreditsStore(map[string]int{tenantID: 0})
	gen := &stubPageGenerator{
		fn: func(_ context.Context, _ ai.GeneratePageInput) (ai.GeneratePageResult, error) {
			t.Error("generator should not be called when credits are exhausted")
			return ai.GeneratePageResult{}, nil
		},
	}

	h := NewAIGenerateHandler(AIGenerateHandlerConfig{
		Credits:   credits,
		Generator: gen,
		Logger:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	r := chi.NewRouter()
	h.Mount(r)

	payload := []byte(`{"product_name":"Montre Sport","price_dzd":3500,"language":"fr"}`)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, authedAIRequest(http.MethodPost, "/api/v1/ai/generate-page", payload, tenantID))

	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("expected 402 Payment Required, got %d: %s", rec.Code, rec.Body.String())
	}
	if gen.calls.Load() != 0 {
		t.Errorf("expected 0 generator calls, got %d", gen.calls.Load())
	}
}

func TestAIGeneratePageAtomicConcurrentCredits(t *testing.T) {
	tenantID := "22222222-2222-2222-2222-222222222222"
	credits := newMemoryCreditsStore(map[string]int{tenantID: 1})
	validSchema := sampleValidSchema(t)

	gen := &stubPageGenerator{
		fn: func(_ context.Context, _ ai.GeneratePageInput) (ai.GeneratePageResult, error) {
			return ai.GeneratePageResult{Schema: validSchema, CachedPromptUsed: true}, nil
		},
	}

	h := NewAIGenerateHandler(AIGenerateHandlerConfig{
		Credits:   credits,
		Generator: gen,
		Logger:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	r := chi.NewRouter()
	h.Mount(r)

	const workers = 5
	var okCount, paymentReqCount atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)

	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			payload := []byte(`{"product_name":"Produit","price_dzd":2500,"language":"fr"}`)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, authedAIRequest(http.MethodPost, "/api/v1/ai/generate-page", payload, tenantID))
			switch rec.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusPaymentRequired:
				paymentReqCount.Add(1)
			default:
				t.Errorf("unexpected status %d", rec.Code)
			}
		}()
	}
	wg.Wait()

	if okCount.Load() != 1 {
		t.Errorf("expected exactly 1 request to succeed, got %d", okCount.Load())
	}
	if paymentReqCount.Load() != workers-1 {
		t.Errorf("expected %d requests to get 402, got %d", workers-1, paymentReqCount.Load())
	}
	if credits.Balance(tenantID) != 0 {
		t.Errorf("expected final credit balance 0, got %d", credits.Balance(tenantID))
	}
}

func TestAIGeneratePageRefundsCreditOnFailure(t *testing.T) {
	tenantID := "33333333-3333-3333-3333-333333333333"

	tests := []struct {
		name       string
		genErr     error
		wantStatus int
	}{
		{
			name:       "invalid generated sdui schema refunds credit",
			genErr:     ai.ErrInvalidGeneratedSchema,
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "gemini timeout refunds credit",
			genErr:     ai.ErrTimeout,
			wantStatus: http.StatusGatewayTimeout,
		},
		{
			name:       "gemini not configured refunds credit",
			genErr:     ai.ErrNotConfigured,
			wantStatus: http.StatusServiceUnavailable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			credits := newMemoryCreditsStore(map[string]int{tenantID: 2})
			gen := &stubPageGenerator{
				fn: func(_ context.Context, _ ai.GeneratePageInput) (ai.GeneratePageResult, error) {
					return ai.GeneratePageResult{}, tc.genErr
				},
			}

			h := NewAIGenerateHandler(AIGenerateHandlerConfig{
				Credits:   credits,
				Generator: gen,
				Logger:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
			})

			r := chi.NewRouter()
			h.Mount(r)

			payload := []byte(`{"product_name":"Produit","price_dzd":3000,"language":"ar"}`)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, authedAIRequest(http.MethodPost, "/api/v1/ai/generate-page", payload, tenantID))

			if rec.Code != tc.wantStatus {
				t.Fatalf("expected status %d, got %d: %s", tc.wantStatus, rec.Code, rec.Body.String())
			}
			if credits.Balance(tenantID) != 2 {
				t.Errorf("expected credit to be refunded to 2, got %d", credits.Balance(tenantID))
			}
		})
	}
}

func TestAIGeneratePageBadInputAndUnauthenticated(t *testing.T) {
	tenantID := "44444444-4444-4444-4444-444444444444"
	credits := newMemoryCreditsStore(map[string]int{tenantID: 5})
	gen := &stubPageGenerator{
		fn: func(_ context.Context, _ ai.GeneratePageInput) (ai.GeneratePageResult, error) {
			t.Error("generator should not be called on invalid input or missing auth")
			return ai.GeneratePageResult{}, nil
		},
	}

	h := NewAIGenerateHandler(AIGenerateHandlerConfig{
		Credits:   credits,
		Generator: gen,
		Logger:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	r := chi.NewRouter()
	h.Mount(r)

	// Unauthenticated request -> 401
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, authedAIRequest(http.MethodPost, "/api/v1/ai/generate-page", []byte(`{"product_name":"Test","price_dzd":1000}`), ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", rec.Code)
	}

	// Invalid language -> 400 without consuming credits
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, authedAIRequest(http.MethodPost, "/api/v1/ai/generate-page", []byte(`{"product_name":"Test","price_dzd":1000,"language":"es"}`), tenantID))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request, got %d", rec.Code)
	}
	if credits.Balance(tenantID) != 5 {
		t.Errorf("expected credits untouched (5), got %d", credits.Balance(tenantID))
	}
}
