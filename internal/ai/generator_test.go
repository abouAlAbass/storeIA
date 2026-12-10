package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"storestore/internal/sdui"
)

func TestFewShotExamplesPassSDUIValidation(t *testing.T) {
	examples := FewShotExamples()
	if len(examples) != 3 {
		t.Fatalf("expected 3 few-shot examples (fr, ar, darija), got %d", len(examples))
	}

	seenLangs := map[string]bool{}
	for _, ex := range examples {
		seenLangs[ex.Language] = true
		schema, err := sdui.ParseAndValidate([]byte(ex.Model))
		if err != nil {
			t.Fatalf("few-shot example %q failed sdui.ParseAndValidate: %v", ex.Language, err)
		}
		if len(schema.Blocks) != 6 {
			t.Errorf("few-shot example %q expected 6 MVP blocks, got %d", ex.Language, len(schema.Blocks))
		}
		if schema.Theme.BrandOnPrimary == "" {
			t.Errorf("few-shot example %q expected YIQ brand_on_primary to be computed", ex.Language)
		}
	}

	for _, lang := range []string{LangFrench, LangArabic, LangDarija} {
		if !seenLangs[lang] {
			t.Errorf("missing required few-shot language %q", lang)
		}
	}
}

func TestGeneratePageWithContextCaching(t *testing.T) {
	darijaExample := FewShotExamples()[2].Model

	var cacheCalls atomic.Int32
	var generateCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotKey := r.Header.Get("x-goog-api-key"); gotKey != "test-gemini-key" {
			t.Errorf("expected x-goog-api-key header, got %q", gotKey)
		}

		switch r.URL.Path {
		case "/v1beta/cachedContents":
			cacheCalls.Add(1)
			var req geminiCreateCacheRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode cache request: %v", err)
			}
			if req.Model != "models/gemini-2.5-flash" {
				t.Errorf("unexpected cache model: %q", req.Model)
			}
			if req.SystemInstruction == nil || len(req.SystemInstruction.Parts) == 0 {
				t.Errorf("expected systemInstruction in context cache request")
			}
			if len(req.Contents) != 6 {
				t.Errorf("expected 6 few-shot turns in context cache, got %d", len(req.Contents))
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(geminiCreateCacheResponse{
				Name:       "cachedContents/test-cache-1",
				ExpireTime: time.Now().Add(1 * time.Hour).UTC().Format(time.RFC3339),
			})

		case "/v1beta/models/gemini-2.5-flash:generateContent":
			generateCalls.Add(1)
			var req geminiGenerateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode generate request: %v", err)
			}
			if req.CachedContent != "cachedContents/test-cache-1" {
				t.Errorf("expected cachedContent name, got %q", req.CachedContent)
			}
			if req.SystemInstruction != nil {
				t.Errorf("systemInstruction must be omitted when cachedContent is set")
			}
			if len(req.Contents) != 1 {
				t.Errorf("expected only 1 user content turn when using cache, got %d", len(req.Contents))
			}
			if req.GenerationConfig.ResponseMIMEType != "application/json" {
				t.Errorf("expected responseMimeType application/json, got %q", req.GenerationConfig.ResponseMIMEType)
			}
			if req.GenerationConfig.ResponseSchema == nil {
				t.Errorf("expected strict responseSchema to be set")
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []map[string]any{
					{
						"content": map[string]any{
							"role":  "model",
							"parts": []map[string]string{{"text": darijaExample}},
						},
					},
				},
			})

		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gen := NewGenerator(GeneratorConfig{
		APIKey:  "test-gemini-key",
		Model:   DefaultGeminiModel,
		BaseURL: srv.URL,
		Timeout: 5 * time.Second,
		Logger:  slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	input := GeneratePageInput{
		ProductName:        "ميكسور بورتابل USB",
		ProductDescription: "6 شفرات اينوكس",
		PriceDZD:           2900,
		CompareAtPriceDZD:  4200,
		Language:           LangDarija,
	}

	res1, err := gen.GeneratePage(context.Background(), input)
	if err != nil {
		t.Fatalf("first GeneratePage failed: %v", err)
	}
	if !res1.CachedPromptUsed {
		t.Errorf("expected CachedPromptUsed=true on first call")
	}
	if res1.Schema.SchemaVersion != sdui.CurrentSchemaVersion || res1.Schema.Locale != "ar" {
		t.Errorf("unexpected schema metadata: version=%d locale=%q", res1.Schema.SchemaVersion, res1.Schema.Locale)
	}
	if res1.Schema.Theme.BrandOnPrimary != sdui.ContrastLightHex {
		t.Errorf("expected computed YIQ brand_on_primary=%s, got %s", sdui.ContrastLightHex, res1.Schema.Theme.BrandOnPrimary)
	}

	// Second call must reuse the cached content without creating a new cache entry.
	res2, err := gen.GeneratePage(context.Background(), input)
	if err != nil {
		t.Fatalf("second GeneratePage failed: %v", err)
	}
	if !res2.CachedPromptUsed {
		t.Errorf("expected CachedPromptUsed=true on second call")
	}
	if cacheCalls.Load() != 1 {
		t.Errorf("expected 1 context cache creation call, got %d", cacheCalls.Load())
	}
	if generateCalls.Load() != 2 {
		t.Errorf("expected 2 generateContent calls, got %d", generateCalls.Load())
	}
}

func TestGeneratePageFallbackWhenCacheUnavailable(t *testing.T) {
	frenchExample := FewShotExamples()[0].Model

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1beta/cachedContents":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"min token count not met"}}`))
		case "/v1beta/models/gemini-2.5-flash:generateContent":
			var req geminiGenerateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode generate request: %v", err)
			}
			if req.CachedContent != "" {
				t.Errorf("expected empty cachedContent on fallback, got %q", req.CachedContent)
			}
			if req.SystemInstruction == nil {
				t.Errorf("expected inline systemInstruction on fallback")
			}
			if len(req.Contents) != 7 {
				t.Errorf("expected 6 few-shot turns + 1 user turn on fallback, got %d", len(req.Contents))
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []map[string]any{
					{
						"content": map[string]any{
							"role":  "model",
							"parts": []map[string]string{{"text": frenchExample}},
						},
					},
				},
			})
		}
	}))
	defer srv.Close()

	gen := NewGenerator(GeneratorConfig{
		APIKey:  "test-gemini-key",
		BaseURL: srv.URL,
		Timeout: 5 * time.Second,
		Logger:  slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	res, err := gen.GeneratePage(context.Background(), GeneratePageInput{
		ProductName: "Écouteurs Pro ANC",
		PriceDZD:    4500,
		Language:    LangFrench,
	})
	if err != nil {
		t.Fatalf("expected inline fallback to succeed, got %v", err)
	}
	if res.CachedPromptUsed {
		t.Errorf("expected CachedPromptUsed=false on inline fallback")
	}
	if res.Schema.Locale != "fr" {
		t.Errorf("expected locale fr, got %q", res.Schema.Locale)
	}
}

func TestGeneratePageRejectsInvalidSDUIOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []map[string]any{
				{
					"content": map[string]any{
						"role": "model",
						"parts": []map[string]string{
							// Invalid schema_version and javascript: image_url
							{"text": `{"schema_version":99,"locale":"ar","currency":"DZD","blocks":[]}`},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	gen := NewGenerator(GeneratorConfig{
		APIKey:              "test-gemini-key",
		BaseURL:             srv.URL,
		DisableContextCache: true,
		Timeout:             5 * time.Second,
		Logger:              slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	_, err := gen.GeneratePage(context.Background(), GeneratePageInput{
		ProductName: "Produit Test",
		PriceDZD:    3000,
		Language:    LangDarija,
	})
	if !errors.Is(err, ErrInvalidGeneratedSchema) {
		t.Fatalf("expected ErrInvalidGeneratedSchema, got %v", err)
	}
}

func TestGeneratePageNotConfiguredAndTimeout(t *testing.T) {
	unconfigured := NewGenerator(GeneratorConfig{
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
	if _, err := unconfigured.GeneratePage(context.Background(), GeneratePageInput{
		ProductName: "Test",
		PriceDZD:    1000,
	}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured, got %v", err)
	}

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowSrv.Close()

	gen := NewGenerator(GeneratorConfig{
		APIKey:              "test-key",
		BaseURL:             slowSrv.URL,
		DisableContextCache: true,
		Timeout:             50 * time.Millisecond,
		Logger:              slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	_, err := gen.GeneratePage(context.Background(), GeneratePageInput{
		ProductName: "Test",
		PriceDZD:    1000,
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout, got %v", err)
	}
}

func TestContextCacheBackoffOn429(t *testing.T) {
	frenchExample := FewShotExamples()[0].Model
	var cacheCalls atomic.Int32
	var generateCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1beta/cachedContents":
			cacheCalls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"limit=0","status":"RESOURCE_EXHAUSTED"}}`))
		case "/v1beta/models/gemini-2.5-flash:generateContent":
			generateCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []map[string]any{
					{
						"content": map[string]any{
							"role":  "model",
							"parts": []map[string]string{{"text": frenchExample}},
						},
					},
				},
			})
		}
	}))
	defer srv.Close()

	gen := NewGenerator(GeneratorConfig{
		APIKey:  "test-gemini-key",
		BaseURL: srv.URL,
		Timeout: 5 * time.Second,
		Logger:  slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})

	for i := 0; i < 2; i++ {
		res, err := gen.GeneratePage(context.Background(), GeneratePageInput{
			ProductName: "Écouteurs Pro ANC",
			PriceDZD:    4500,
			Language:    LangFrench,
		})
		if err != nil {
			t.Fatalf("call %d failed: %v", i+1, err)
		}
		if res.CachedPromptUsed {
			t.Errorf("call %d expected CachedPromptUsed=false", i+1)
		}
	}

	if cacheCalls.Load() != 1 {
		t.Errorf("expected 1 context cache attempt before backoff, got %d", cacheCalls.Load())
	}
	if generateCalls.Load() != 2 {
		t.Errorf("expected 2 generateContent calls, got %d", generateCalls.Load())
	}
}
