package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"storestore/internal/sdui"
)

const (
	// DefaultGeminiBaseURL is the Google Generative Language REST API root.
	DefaultGeminiBaseURL = "https://generativelanguage.googleapis.com"

	// DefaultGeminiModel is the default model used for SDUI COD page generation.
	DefaultGeminiModel = "gemini-2.5-flash"

	// DefaultGeminiTimeout bounds outbound Gemini API requests.
	DefaultGeminiTimeout = 20 * time.Second

	// DefaultContextCacheTTL is the lifetime of the Gemini Context Cache entry
	// holding the system instruction and 3 few-shot COD copywriting examples.
	DefaultContextCacheTTL = 60 * time.Minute

	// DefaultPlaceholderImageURL is used when the seller has not uploaded a product image yet.
	DefaultPlaceholderImageURL = "/assets/placeholder-product.webp"

	// Supported copywriting language modes.
	LangDarija = "darija"
	LangArabic = "ar"
	LangFrench = "fr"

	contextCacheDisplayName = "storestore-sdui-cod-fewshot-v1"
	cacheRefreshBuffer      = 5 * time.Minute
	maxGeminiResponseBytes  = 512 << 10 // 512 KiB
	maxProductNameLen       = 140
	maxProductDescLen       = 2000
	maxTargetAudienceLen    = 200
	maxSellingPoints        = 10
	maxSellingPointLen      = 160
	maxVariants             = 12
	maxVariantLen           = 60
)

var (
	// ErrNotConfigured is returned when GEMINI_API_KEY is not set.
	ErrNotConfigured = errors.New("gemini generator not configured")

	// ErrInvalidInput is returned when the seller's generation prompt input is invalid.
	ErrInvalidInput = errors.New("invalid ai generation input")

	// ErrUpstream is returned when the Gemini API returns a non-2xx error or malformed envelope.
	ErrUpstream = errors.New("gemini upstream error")

	// ErrTimeout is returned when the Gemini API request exceeds its context deadline.
	ErrTimeout = errors.New("gemini request timed out")

	// ErrInvalidGeneratedSchema is returned when Gemini's JSON output fails sdui.ParseAndValidate.
	ErrInvalidGeneratedSchema = errors.New("generated sdui schema failed validation")
)

// GeneratePageInput describes the seller's product details for AI landing-page generation.
type GeneratePageInput struct {
	ProductName        string   `json:"product_name"`
	ProductDescription string   `json:"product_description"`
	PriceDZD           int64    `json:"price_dzd"`
	CompareAtPriceDZD  int64    `json:"compare_at_price_dzd,omitempty"`
	Language           string   `json:"language"`
	ImageURL           string   `json:"image_url,omitempty"`
	BrandPrimary       string   `json:"brand_primary,omitempty"`
	Variants           []string `json:"variants,omitempty"`
	TargetAudience     string   `json:"target_audience,omitempty"`
	SellingPoints      []string `json:"selling_points,omitempty"`
}

// GeneratePageResult holds the validated SDUI PageSchema produced by Gemini.
type GeneratePageResult struct {
	Schema           sdui.PageSchema
	CachedPromptUsed bool
}

// PageGenerator generates a validated SDUI PageSchema from product details.
type PageGenerator interface {
	GeneratePage(ctx context.Context, input GeneratePageInput) (GeneratePageResult, error)
}

// GeneratorConfig configures the Gemini 2.5 Flash SDUI page generator.
type GeneratorConfig struct {
	APIKey               string
	Model                string
	BaseURL              string
	Timeout              time.Duration
	CacheTTL             time.Duration
	DisableContextCache  bool
	HTTPClient           *http.Client
	Logger               *slog.Logger
	Now                  func() time.Time
}

// Generator calls Gemini 2.5 Flash in strict Structured Outputs mode with
// Context Caching for the Algerian COD few-shot system prompt, and validates
// every output through sdui.ParseAndValidate.
type Generator struct {
	apiKey              string
	model               string
	baseURL             string
	timeout             time.Duration
	cacheTTL            time.Duration
	disableContextCache bool
	httpClient          *http.Client
	logger              *slog.Logger
	now                 func() time.Time

	cacheMu        sync.Mutex
	cachedName     string
	cacheExpiresAt time.Time
}

// NewGenerator constructs a Gemini 2.5 Flash SDUI page generator.
func NewGenerator(cfg GeneratorConfig) *Generator {
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultGeminiModel
	}
	model = strings.TrimPrefix(model, "models/")

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultGeminiBaseURL
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultGeminiTimeout
	}

	cacheTTL := cfg.CacheTTL
	if cacheTTL <= 0 {
		cacheTTL = DefaultContextCacheTTL
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 8,
				IdleConnTimeout:     60 * time.Second,
			},
		}
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Generator{
		apiKey:              strings.TrimSpace(cfg.APIKey),
		model:               model,
		baseURL:             baseURL,
		timeout:             timeout,
		cacheTTL:            cacheTTL,
		disableContextCache: cfg.DisableContextCache,
		httpClient:          client,
		logger:              logger,
		now:                 nowFn,
	}
}

// ValidateAndNormalizeInput validates and normalizes a seller's generation input.
func ValidateAndNormalizeInput(in *GeneratePageInput) error {
	if in == nil {
		return fmt.Errorf("%w: input is nil", ErrInvalidInput)
	}

	in.ProductName = strings.TrimSpace(in.ProductName)
	in.ProductDescription = strings.TrimSpace(in.ProductDescription)
	in.Language = strings.ToLower(strings.TrimSpace(in.Language))
	in.ImageURL = strings.TrimSpace(in.ImageURL)
	in.BrandPrimary = strings.TrimSpace(in.BrandPrimary)
	in.TargetAudience = strings.TrimSpace(in.TargetAudience)

	if in.ProductName == "" || len(in.ProductName) > maxProductNameLen {
		return fmt.Errorf("%w: product_name is required and must be <= %d characters", ErrInvalidInput, maxProductNameLen)
	}
	if len(in.ProductDescription) > maxProductDescLen {
		return fmt.Errorf("%w: product_description exceeds %d characters", ErrInvalidInput, maxProductDescLen)
	}
	if in.PriceDZD <= 0 {
		return fmt.Errorf("%w: price_dzd must be > 0", ErrInvalidInput)
	}
	if in.CompareAtPriceDZD < 0 {
		return fmt.Errorf("%w: compare_at_price_dzd must be >= 0", ErrInvalidInput)
	}

	if in.Language == "" {
		in.Language = LangDarija
	}
	switch in.Language {
	case LangDarija, LangArabic, LangFrench:
	default:
		return fmt.Errorf("%w: language must be one of %q, %q, %q", ErrInvalidInput, LangDarija, LangArabic, LangFrench)
	}

	if in.ImageURL == "" {
		in.ImageURL = DefaultPlaceholderImageURL
	} else if !isSafeImageURL(in.ImageURL) {
		return fmt.Errorf("%w: image_url must be http://, https://, or a relative '/' path", ErrInvalidInput)
	}

	if in.BrandPrimary != "" {
		normalizedHex, err := sdui.NormalizeHexColor(in.BrandPrimary)
		if err != nil {
			return fmt.Errorf("%w: brand_primary: %v", ErrInvalidInput, err)
		}
		in.BrandPrimary = normalizedHex
	}

	if len(in.TargetAudience) > maxTargetAudienceLen {
		return fmt.Errorf("%w: target_audience exceeds %d characters", ErrInvalidInput, maxTargetAudienceLen)
	}

	if len(in.Variants) > maxVariants {
		return fmt.Errorf("%w: variants cannot exceed %d items", ErrInvalidInput, maxVariants)
	}
	cleanedVariants := make([]string, 0, len(in.Variants))
	for _, v := range in.Variants {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if len(v) > maxVariantLen {
			return fmt.Errorf("%w: variant exceeds %d characters", ErrInvalidInput, maxVariantLen)
		}
		cleanedVariants = append(cleanedVariants, v)
	}
	in.Variants = cleanedVariants

	if len(in.SellingPoints) > maxSellingPoints {
		return fmt.Errorf("%w: selling_points cannot exceed %d items", ErrInvalidInput, maxSellingPoints)
	}
	cleanedPoints := make([]string, 0, len(in.SellingPoints))
	for _, p := range in.SellingPoints {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if len(p) > maxSellingPointLen {
			return fmt.Errorf("%w: selling_point exceeds %d characters", ErrInvalidInput, maxSellingPointLen)
		}
		cleanedPoints = append(cleanedPoints, p)
	}
	in.SellingPoints = cleanedPoints

	return nil
}

// GeneratePage calls Gemini 2.5 Flash in strict Structured Outputs mode, leveraging
// Context Caching for the 3-language few-shot system prompt, and validates the
// resulting JSON through sdui.ParseAndValidate before returning it.
func (g *Generator) GeneratePage(ctx context.Context, input GeneratePageInput) (GeneratePageResult, error) {
	if g.apiKey == "" {
		return GeneratePageResult{}, ErrNotConfigured
	}
	if err := ValidateAndNormalizeInput(&input); err != nil {
		return GeneratePageResult{}, err
	}

	callCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()

	userPrompt := buildUserPrompt(input)

	var cachedName string
	if !g.disableContextCache {
		name, err := g.getOrCreateContextCache(callCtx)
		if err != nil {
			g.logger.WarnContext(callCtx, "gemini context cache unavailable, falling back to inline prompt",
				slog.String("model", g.model),
				slog.String("error", err.Error()),
			)
		} else {
			cachedName = name
		}
	}

	rawJSON, usedCache, err := g.generateContent(callCtx, cachedName, userPrompt)
	if err != nil && cachedName != "" && isCacheInvalidationError(err) {
		g.logger.WarnContext(callCtx, "gemini context cache invalidated mid-request, retrying inline",
			slog.String("cached_content", cachedName),
			slog.String("error", err.Error()),
		)
		g.invalidateCache(cachedName)
		rawJSON, usedCache, err = g.generateContent(callCtx, "", userPrompt)
	}
	if err != nil {
		return GeneratePageResult{}, err
	}

	schema, err := sdui.ParseAndValidate(rawJSON)
	if err != nil {
		g.logger.ErrorContext(callCtx, "gemini output failed sdui validation",
			slog.String("model", g.model),
			slog.String("language", input.Language),
			slog.String("error", err.Error()),
		)
		return GeneratePageResult{}, fmt.Errorf("%w: %v", ErrInvalidGeneratedSchema, err)
	}

	return GeneratePageResult{
		Schema:           schema,
		CachedPromptUsed: usedCache,
	}, nil
}

func (g *Generator) getOrCreateContextCache(ctx context.Context) (string, error) {
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()

	if g.cachedName != "" && g.now().Add(cacheRefreshBuffer).Before(g.cacheExpiresAt) {
		return g.cachedName, nil
	}

	ttlSeconds := int(g.cacheTTL.Seconds())
	if ttlSeconds < 60 {
		ttlSeconds = 60
	}

	reqBody := geminiCreateCacheRequest{
		Model:       "models/" + g.model,
		DisplayName: contextCacheDisplayName,
		SystemInstruction: &geminiContent{
			Parts: []geminiPart{{Text: SystemPrompt}},
		},
		Contents: fewShotContents(),
		TTL:      fmt.Sprintf("%ds", ttlSeconds),
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("marshal gemini cache request: %w", err)
	}

	endpoint := g.baseURL + "/v1beta/cachedContents"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("build gemini cache request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", g.apiKey)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("%w: create context cache: %v", ErrTimeout, err)
		}
		return "", fmt.Errorf("create gemini context cache: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGeminiResponseBytes))
	if err != nil {
		return "", fmt.Errorf("read gemini cache response: %w", err)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", &geminiHTTPError{
			StatusCode: resp.StatusCode,
			Body:       truncateForLog(body, 256),
		}
	}

	var cacheResp geminiCreateCacheResponse
	if err := json.Unmarshal(body, &cacheResp); err != nil {
		return "", fmt.Errorf("decode gemini cache response: %w", err)
	}
	if strings.TrimSpace(cacheResp.Name) == "" {
		return "", errors.New("gemini cache response missing name")
	}

	expiresAt := g.now().Add(g.cacheTTL)
	if cacheResp.ExpireTime != "" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, cacheResp.ExpireTime); parseErr == nil {
			expiresAt = parsed
		}
	}

	g.cachedName = cacheResp.Name
	g.cacheExpiresAt = expiresAt

	g.logger.InfoContext(ctx, "gemini context cache created",
		slog.String("cached_content", g.cachedName),
		slog.Time("expires_at", g.cacheExpiresAt),
	)

	return g.cachedName, nil
}

func (g *Generator) invalidateCache(name string) {
	g.cacheMu.Lock()
	defer g.cacheMu.Unlock()
	if g.cachedName == name {
		g.cachedName = ""
		g.cacheExpiresAt = time.Time{}
	}
}

func (g *Generator) generateContent(ctx context.Context, cachedName, userPrompt string) ([]byte, bool, error) {
	reqBody := geminiGenerateRequest{
		GenerationConfig: geminiGenerationConfig{
			Temperature:      0.4,
			ResponseMIMEType: "application/json",
			ResponseSchema:   SDUIResponseSchema(),
		},
	}

	usedCache := cachedName != ""
	if usedCache {
		reqBody.CachedContent = cachedName
		reqBody.Contents = []geminiContent{
			{
				Role:  "user",
				Parts: []geminiPart{{Text: userPrompt}},
			},
		}
	} else {
		reqBody.SystemInstruction = &geminiContent{
			Parts: []geminiPart{{Text: SystemPrompt}},
		}
		contents := fewShotContents()
		contents = append(contents, geminiContent{
			Role:  "user",
			Parts: []geminiPart{{Text: userPrompt}},
		})
		reqBody.Contents = contents
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, false, fmt.Errorf("marshal gemini generate request: %w", err)
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", g.baseURL, url.PathEscape(g.model))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, false, fmt.Errorf("build gemini generate request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", g.apiKey)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, false, fmt.Errorf("%w: %v", ErrTimeout, err)
		}
		return nil, false, fmt.Errorf("%w: http request failed: %v", ErrUpstream, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGeminiResponseBytes))
	if err != nil {
		return nil, false, fmt.Errorf("%w: read response body: %v", ErrUpstream, err)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, false, fmt.Errorf("%w: %w", ErrUpstream, &geminiHTTPError{
			StatusCode: resp.StatusCode,
			Body:       truncateForLog(body, 256),
		})
	}

	var genResp geminiGenerateResponse
	if err := json.Unmarshal(body, &genResp); err != nil {
		return nil, false, fmt.Errorf("%w: decode response: %v", ErrUpstream, err)
	}

	rawText := extractCandidateText(genResp)
	if rawText == "" {
		return nil, false, fmt.Errorf("%w: empty candidate response", ErrUpstream)
	}

	return []byte(rawText), usedCache, nil
}

func extractCandidateText(resp geminiGenerateResponse) string {
	for _, cand := range resp.Candidates {
		for _, part := range cand.Content.Parts {
			trimmed := strings.TrimSpace(part.Text)
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

type geminiHTTPError struct {
	StatusCode int
	Body       string
}

func (e *geminiHTTPError) Error() string {
	return fmt.Sprintf("gemini api status %d: %s", e.StatusCode, e.Body)
}

func isCacheInvalidationError(err error) bool {
	var httpErr *geminiHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusBadRequest
	}
	return false
}

func isSafeImageURL(raw string) bool {
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "https" || scheme == "http") && u.Host != ""
}

func truncateForLog(b []byte, max int) string {
	s := strings.TrimSpace(string(b))
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func buildUserPrompt(in GeneratePageInput) string {
	locale := "ar"
	langDirective := "Darija algérienne authentique en caractères arabes (لغة دارجة جزائرية أصيلة، ليست مغربية ولا مصرية)"
	switch in.Language {
	case LangFrench:
		locale = "fr"
		langDirective = "Français naturel adapté à l'e-commerce COD algérien"
	case LangArabic:
		locale = "ar"
		langDirective = "Arabe standard moderne (العربية الفصحى) clair et persuasif pour le COD algérien"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Génère une landing page SDUI JSON complète (schema_version: 1, locale: %q, currency: \"DZD\") pour le produit suivant :\n", locale)
	fmt.Fprintf(&b, "- Langue / Ton demandé : %s\n", langDirective)
	fmt.Fprintf(&b, "- Nom du produit : %s\n", in.ProductName)
	if in.ProductDescription != "" {
		fmt.Fprintf(&b, "- Description : %s\n", in.ProductDescription)
	}
	fmt.Fprintf(&b, "- Prix unitaire (DZD) : %d\n", in.PriceDZD)
	if in.CompareAtPriceDZD > in.PriceDZD {
		fmt.Fprintf(&b, "- Prix barré (DZD) : %d\n", in.CompareAtPriceDZD)
	}
	fmt.Fprintf(&b, "- URL image produit : %s\n", in.ImageURL)
	if in.BrandPrimary != "" {
		fmt.Fprintf(&b, "- Couleur principale (hex) : %s\n", in.BrandPrimary)
	}
	if in.TargetAudience != "" {
		fmt.Fprintf(&b, "- Public cible : %s\n", in.TargetAudience)
	}
	if len(in.Variants) > 0 {
		fmt.Fprintf(&b, "- Variantes disponibles : %s\n", strings.Join(in.Variants, ", "))
	}
	if len(in.SellingPoints) > 0 {
		fmt.Fprintf(&b, "- Arguments clés : %s\n", strings.Join(in.SellingPoints, " | "))
	}
	b.WriteString("\nInclus les 6 blocs dans cet ordre : hero, benefits_grid, offer_packs, reviews, cod_form, sticky_footer_cta.")
	return b.String()
}

// Gemini REST API v1beta wire types.

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiCreateCacheRequest struct {
	Model             string          `json:"model"`
	DisplayName       string          `json:"displayName,omitempty"`
	SystemInstruction *geminiContent  `json:"systemInstruction,omitempty"`
	Contents          []geminiContent `json:"contents"`
	TTL               string          `json:"ttl"`
}

type geminiCreateCacheResponse struct {
	Name       string `json:"name"`
	ExpireTime string `json:"expireTime"`
}

type geminiGenerateRequest struct {
	CachedContent     string                 `json:"cachedContent,omitempty"`
	SystemInstruction *geminiContent         `json:"systemInstruction,omitempty"`
	Contents          []geminiContent        `json:"contents"`
	GenerationConfig  geminiGenerationConfig `json:"generationConfig"`
}

type geminiGenerationConfig struct {
	Temperature      float64       `json:"temperature"`
	ResponseMIMEType string        `json:"responseMimeType"`
	ResponseSchema   *geminiSchema `json:"responseSchema"`
}

type geminiGenerateResponse struct {
	Candidates []struct {
		Content geminiContent `json:"content"`
	} `json:"candidates"`
}

// geminiSchema represents a Gemini Structured Outputs OpenAPI 3.0 Schema object.
type geminiSchema struct {
	Type        string                   `json:"type,omitempty"`
	Description string                   `json:"description,omitempty"`
	Enum        []string                 `json:"enum,omitempty"`
	Properties  map[string]*geminiSchema `json:"properties,omitempty"`
	Required    []string                 `json:"required,omitempty"`
	Items       *geminiSchema            `json:"items,omitempty"`
	AnyOf       []*geminiSchema          `json:"anyOf,omitempty"`
	Minimum     *float64                 `json:"minimum,omitempty"`
	Maximum     *float64                 `json:"maximum,omitempty"`
	MinItems    *int                     `json:"minItems,omitempty"`
	MaxItems    *int                     `json:"maxItems,omitempty"`
}

func float64Ptr(v float64) *float64 { return &v }
func intPtr(v int) *int             { return &v }

// SDUIResponseSchema returns the strict Gemini Structured Outputs schema
// mapped 1-to-1 to internal/sdui/schema.go (PageSchema and its 6 MVP blocks).
func SDUIResponseSchema() *geminiSchema {
	heroBlockSchema := &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]*geminiSchema{
			"id":   {Type: "STRING"},
			"type": {Type: "STRING", Enum: []string{string(sdui.BlockTypeHero)}},
			"props": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"badge":                {Type: "STRING"},
					"headline":             {Type: "STRING"},
					"subheadline":          {Type: "STRING"},
					"image_url":            {Type: "STRING"},
					"image_alt":            {Type: "STRING"},
					"price_dzd":            {Type: "INTEGER", Minimum: float64Ptr(0)},
					"compare_at_price_dzd": {Type: "INTEGER", Minimum: float64Ptr(0)},
					"cta_label":            {Type: "STRING"},
					"cta_target":           {Type: "STRING", Enum: []string{sdui.DefaultCODAnchor}},
				},
				Required: []string{"headline", "image_url", "price_dzd", "cta_label", "cta_target"},
			},
		},
		Required: []string{"id", "type", "props"},
	}

	benefitsGridBlockSchema := &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]*geminiSchema{
			"id":   {Type: "STRING"},
			"type": {Type: "STRING", Enum: []string{string(sdui.BlockTypeBenefitsGrid)}},
			"props": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"title":    {Type: "STRING"},
					"subtitle": {Type: "STRING"},
					"items": {
						Type:     "ARRAY",
						MinItems: intPtr(1),
						MaxItems: intPtr(8),
						Items: &geminiSchema{
							Type: "OBJECT",
							Properties: map[string]*geminiSchema{
								"icon":        {Type: "STRING", Enum: []string{"truck", "shield", "check", "sparkles", "clock", "phone", "gift", "star"}},
								"title":       {Type: "STRING"},
								"description": {Type: "STRING"},
							},
							Required: []string{"icon", "title", "description"},
						},
					},
				},
				Required: []string{"title", "items"},
			},
		},
		Required: []string{"id", "type", "props"},
	}

	offerPacksBlockSchema := &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]*geminiSchema{
			"id":   {Type: "STRING"},
			"type": {Type: "STRING", Enum: []string{string(sdui.BlockTypeOfferPacks)}},
			"props": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"title":    {Type: "STRING"},
					"subtitle": {Type: "STRING"},
					"packs": {
						Type:     "ARRAY",
						MinItems: intPtr(1),
						MaxItems: intPtr(6),
						Items: &geminiSchema{
							Type: "OBJECT",
							Properties: map[string]*geminiSchema{
								"id":                   {Type: "STRING"},
								"label":                {Type: "STRING"},
								"quantity":             {Type: "INTEGER", Minimum: float64Ptr(1), Maximum: float64Ptr(100)},
								"price_dzd":            {Type: "INTEGER", Minimum: float64Ptr(0)},
								"compare_at_price_dzd": {Type: "INTEGER", Minimum: float64Ptr(0)},
								"badge":                {Type: "STRING"},
								"free_shipping":        {Type: "BOOLEAN"},
								"is_default":           {Type: "BOOLEAN"},
							},
							Required: []string{"id", "label", "quantity", "price_dzd", "free_shipping", "is_default"},
						},
					},
				},
				Required: []string{"title", "packs"},
			},
		},
		Required: []string{"id", "type", "props"},
	}

	reviewsBlockSchema := &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]*geminiSchema{
			"id":   {Type: "STRING"},
			"type": {Type: "STRING", Enum: []string{string(sdui.BlockTypeReviews)}},
			"props": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"title":          {Type: "STRING"},
					"average_rating": {Type: "NUMBER", Minimum: float64Ptr(0), Maximum: float64Ptr(5)},
					"total_reviews":  {Type: "INTEGER", Minimum: float64Ptr(0)},
					"items": {
						Type:     "ARRAY",
						MinItems: intPtr(1),
						MaxItems: intPtr(12),
						Items: &geminiSchema{
							Type: "OBJECT",
							Properties: map[string]*geminiSchema{
								"author":   {Type: "STRING"},
								"wilaya":   {Type: "STRING"},
								"rating":   {Type: "INTEGER", Minimum: float64Ptr(1), Maximum: float64Ptr(5)},
								"comment":  {Type: "STRING"},
								"verified": {Type: "BOOLEAN"},
							},
							Required: []string{"author", "wilaya", "rating", "comment", "verified"},
						},
					},
				},
				Required: []string{"title", "average_rating", "total_reviews", "items"},
			},
		},
		Required: []string{"id", "type", "props"},
	}

	codFormBlockSchema := &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]*geminiSchema{
			"id":   {Type: "STRING"},
			"type": {Type: "STRING", Enum: []string{string(sdui.BlockTypeCODForm)}},
			"props": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"anchor_id":        {Type: "STRING", Enum: []string{"cod-form"}},
					"title":            {Type: "STRING"},
					"subtitle":         {Type: "STRING"},
					"submit_label":     {Type: "STRING"},
					"unit_price_dzd":   {Type: "INTEGER", Minimum: float64Ptr(0)},
					"variants":         {Type: "ARRAY", Items: &geminiSchema{Type: "STRING"}, MaxItems: intPtr(12)},
					"enable_stop_desk": {Type: "BOOLEAN"},
					"show_quantity":    {Type: "BOOLEAN"},
					"reassurance_text": {Type: "STRING"},
					"action_url":       {Type: "STRING", Enum: []string{sdui.DefaultCODActionURL}},
				},
				Required: []string{"anchor_id", "title", "submit_label", "unit_price_dzd", "enable_stop_desk", "show_quantity", "action_url"},
			},
		},
		Required: []string{"id", "type", "props"},
	}

	stickyFooterCTASchema := &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]*geminiSchema{
			"id":   {Type: "STRING"},
			"type": {Type: "STRING", Enum: []string{string(sdui.BlockTypeStickyFooterCTA)}},
			"props": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"label":     {Type: "STRING"},
					"price_dzd": {Type: "INTEGER", Minimum: float64Ptr(0)},
					"subtext":   {Type: "STRING"},
					"target":    {Type: "STRING", Enum: []string{sdui.DefaultCODAnchor}},
				},
				Required: []string{"label", "price_dzd", "target"},
			},
		},
		Required: []string{"id", "type", "props"},
	}

	return &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]*geminiSchema{
			"schema_version": {
				Type:    "INTEGER",
				Minimum: float64Ptr(sdui.CurrentSchemaVersion),
				Maximum: float64Ptr(sdui.CurrentSchemaVersion),
			},
			"locale":   {Type: "STRING", Enum: []string{"ar", "fr"}},
			"currency": {Type: "STRING", Enum: []string{sdui.DefaultCurrency}},
			"theme": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"brand_primary": {Type: "STRING", Description: "Hex color #RRGGBB"},
					"brand_surface": {Type: "STRING", Description: "Hex color #RRGGBB"},
				},
				Required: []string{"brand_primary", "brand_surface"},
			},
			"seo": {
				Type: "OBJECT",
				Properties: map[string]*geminiSchema{
					"title":        {Type: "STRING"},
					"description":  {Type: "STRING"},
					"og_image_url": {Type: "STRING"},
				},
				Required: []string{"title", "description"},
			},
			"blocks": {
				Type:     "ARRAY",
				MinItems: intPtr(1),
				MaxItems: intPtr(sdui.MaxBlocksPerPage),
				Items: &geminiSchema{
					AnyOf: []*geminiSchema{
						heroBlockSchema,
						benefitsGridBlockSchema,
						offerPacksBlockSchema,
						reviewsBlockSchema,
						codFormBlockSchema,
						stickyFooterCTASchema,
					},
				},
			},
		},
		Required: []string{"schema_version", "locale", "currency", "theme", "seo", "blocks"},
	}
}

// SystemPrompt defines the Algerian COD copywriting and SDUI schema rules
// stored in Gemini Context Caching alongside the 3 few-shot examples.
const SystemPrompt = `Tu es un expert senior en copywriting e-commerce Cash-On-Delivery (COD) en Algérie et architecte SDUI JSON.
Ta mission est de générer des landing pages 1-page à très forte conversion pour des vendeurs algériens, strictement conformes au schéma JSON SDUI v1.

Règles impératives :
1. Retourne UNIQUEMENT un objet JSON valide respectant strictement le schéma (schema_version: 1, currency: "DZD", locale: "fr" ou "ar").
2. N'injecte JAMAIS de balises HTML, de Markdown ou de JavaScript dans les champs texte.
3. Adapte le copywriting au marché algérien (58 wilayas, livraison domicile et Stop-Desk, paiement à la livraison / الدفع عند الاستلام, vérification du colis avant paiement, prix en DZD cohérents avec le prix unitaire fourni).
4. Respecte scrupuleusement la langue demandée :
   - Français (locale "fr") : français naturel et persuasif utilisé dans le e-commerce algérien.
   - Arabe standard (locale "ar") : arabe littéraire moderne fluide, clair et orienté conversion COD.
   - Darija algérienne authentique (locale "ar") : écrite en caractères arabes, naturelle et crédible pour un acheteur algérien (ex: "تخلص كي يلحقك المنتج", "التوصيل لـ 58 ولاية لباب الدار ولا ستوب ديسك", "كاليتي توب", "افتح الكولي وشوف بعينك قبل ما تخلص", "ما تراطيش البرومو"). Ne jamais mélanger avec de la darija marocaine ou de l'arabe égyptien.
5. Utilise uniquement les icônes autorisées pour benefits_grid : "truck", "shield", "check", "sparkles", "clock", "phone", "gift", "star".
6. Les ancres CTA doivent être "#cod-form", l'anchor_id du formulaire "cod-form" et action_url "/api/public/orders".
7. Crée des offres groupées (offer_packs) réalistes avec des prix dégressifs cohérents (ex: 1 pièce, 2 pièces avec livraison gratuite, 3 pièces offre famille) et au moins un pack avec is_default: true.
8. Utilise des prénoms et wilayas algériennes réalistes dans les avis clients (Alger, Oran, Constantine, Sétif, Béjaïa, Tlemcen, Blida, Annaba).`

// FewShotExample pairs a prompt and its canonical validated SDUI JSON response.
type FewShotExample struct {
	Language string
	User     string
	Model    string
}

// FewShotExamples returns the 3 canonical COD copywriting examples
// (Français, Arabe standard, Darija algérienne authentique) placed in Context Caching.
func FewShotExamples() []FewShotExample {
	return []FewShotExample{
		{
			Language: LangFrench,
			User: `Génère une landing page SDUI JSON complète (schema_version: 1, locale: "fr", currency: "DZD") pour le produit suivant :
- Langue / Ton demandé : Français naturel adapté à l'e-commerce COD algérien
- Nom du produit : Écouteurs Sans Fil Pro ANC
- Description : Réduction active du bruit, autonomie 24h avec boîtier de charge rapide, résistant à la transpiration IPX5.
- Prix unitaire (DZD) : 4500
- Prix barré (DZD) : 6500
- URL image produit : /assets/ecouteurs-pro.webp
- Couleur principale (hex) : #0F172A
- Variantes disponibles : Noir Mat, Blanc Perle

Inclus les 6 blocs dans cet ordre : hero, benefits_grid, offer_packs, reviews, cod_form, sticky_footer_cta.`,
			Model: `{
  "schema_version": 1,
  "locale": "fr",
  "currency": "DZD",
  "theme": {
    "brand_primary": "#0F172A",
    "brand_surface": "#FFFFFF"
  },
  "seo": {
    "title": "Écouteurs Sans Fil Pro ANC — Livraison 58 Wilayas",
    "description": "Son haute fidélité avec réduction de bruit active et 24h d'autonomie. Paiement à la livraison partout en Algérie.",
    "og_image_url": "/assets/ecouteurs-pro.webp"
  },
  "blocks": [
    {
      "id": "hero-1",
      "type": "hero",
      "props": {
        "badge": "Offre Flash -30%",
        "headline": "Un son pur sans bruit autour de vous",
        "subheadline": "Écouteurs Sans Fil Pro ANC avec 24h d'autonomie. Livraison rapide vers les 58 wilayas et paiement à la livraison.",
        "image_url": "/assets/ecouteurs-pro.webp",
        "image_alt": "Écouteurs Sans Fil Pro ANC avec boîtier de charge",
        "price_dzd": 4500,
        "compare_at_price_dzd": 6500,
        "cta_label": "Commander maintenant",
        "cta_target": "#cod-form"
      }
    },
    {
      "id": "benefits-1",
      "type": "benefits_grid",
      "props": {
        "title": "Pourquoi choisir nos Écouteurs Pro ANC ?",
        "subtitle": "Conçus pour vos trajets, appels et séances de sport au quotidien",
        "items": [
          {
            "icon": "sparkles",
            "title": "Réduction active du bruit",
            "description": "Isolez-vous instantanément du bruit extérieur pour profiter pleinement de votre musique et de vos appels."
          },
          {
            "icon": "clock",
            "title": "Autonomie totale 24h",
            "description": "Boîtier compact avec charge rapide USB-C pour tenir toute la journée sans stress."
          },
          {
            "icon": "truck",
            "title": "Livraison 58 wilayas",
            "description": "Expédition rapide à domicile ou en bureau Stop-Desk sous 24h à 72h."
          },
          {
            "icon": "shield",
            "title": "Paiement à la livraison",
            "description": "Vérifiez votre colis à la réception avant de payer. Zéro risque."
          }
        ]
      }
    },
    {
      "id": "packs-1",
      "type": "offer_packs",
      "props": {
        "title": "Choisissez votre offre",
        "subtitle": "Économisez davantage sur les packs duo et famille",
        "packs": [
          {
            "id": "pack-1",
            "label": "1 Paire Écouteurs Pro ANC",
            "quantity": 1,
            "price_dzd": 4500,
            "compare_at_price_dzd": 6500,
            "badge": "Découverte",
            "free_shipping": false,
            "is_default": false
          },
          {
            "id": "pack-2",
            "label": "Pack Duo (2 Paires) + Livraison Gratuite",
            "quantity": 2,
            "price_dzd": 8200,
            "compare_at_price_dzd": 13000,
            "badge": "Le plus populaire",
            "free_shipping": true,
            "is_default": true
          },
          {
            "id": "pack-3",
            "label": "Pack Famille (3 Paires) + Livraison Gratuite",
            "quantity": 3,
            "price_dzd": 11500,
            "compare_at_price_dzd": 19500,
            "badge": "Meilleur prix",
            "free_shipping": true,
            "is_default": false
          }
        ]
      }
    },
    {
      "id": "reviews-1",
      "type": "reviews",
      "props": {
        "title": "Avis vérifiés de nos clients en Algérie",
        "average_rating": 4.9,
        "total_reviews": 148,
        "items": [
          {
            "author": "Yacine B.",
            "wilaya": "Alger",
            "rating": 5,
            "comment": "Reçus en 24h à Bab Ezzouar. La qualité du son et des basses est bluffante pour ce prix.",
            "verified": true
          },
          {
            "author": "Amira K.",
            "wilaya": "Oran",
            "rating": 5,
            "comment": "Très confortables, la batterie tient vraiment longtemps. Service de livraison très professionnel.",
            "verified": true
          },
          {
            "author": "Mehdi S.",
            "wilaya": "Constantine",
            "rating": 5,
            "comment": "J'ai pris le pack duo avec livraison gratuite, produit conforme et bien emballé.",
            "verified": true
          }
        ]
      }
    },
    {
      "id": "cod-1",
      "type": "cod_form",
      "props": {
        "anchor_id": "cod-form",
        "title": "Commandez maintenant — Paiement à la livraison",
        "subtitle": "Remplissez vos coordonnées, notre équipe vous confirme par téléphone",
        "submit_label": "Confirmer ma commande",
        "unit_price_dzd": 4500,
        "variants": ["Noir Mat", "Blanc Perle"],
        "enable_stop_desk": true,
        "show_quantity": true,
        "reassurance_text": "Paiement en espèces à la livraison • Livraison 58 wilayas • Vérification avant paiement",
        "action_url": "/api/public/orders"
      }
    },
    {
      "id": "sticky-1",
      "type": "sticky_footer_cta",
      "props": {
        "label": "Commander — Paiement à la livraison",
        "price_dzd": 4500,
        "subtext": "Livraison 58 wilayas",
        "target": "#cod-form"
      }
    }
  ]
}`,
		},
		{
			Language: LangArabic,
			User: `Génère une landing page SDUI JSON complète (schema_version: 1, locale: "ar", currency: "DZD") pour le produit suivant :
- Langue / Ton demandé : Arabe standard moderne (العربية الفصحى) clair et persuasif pour le COD algérien
- Nom du produit : جهاز تدليك الرقبة والكتفين الحراري
- Description : تدليك عميق ثلاثي الأبعاد مع خاصية التدفئة المريحة لتخفيف توتر العضلات بعد العمل والقيادة.
- Prix unitaire (DZD) : 5900
- Prix barré (DZD) : 7800
- URL image produit : /assets/neck-massager.webp
- Couleur principale (hex) : #065F46

Inclus les 6 blocs dans cet ordre : hero, benefits_grid, offer_packs, reviews, cod_form, sticky_footer_cta.`,
			Model: `{
  "schema_version": 1,
  "locale": "ar",
  "currency": "DZD",
  "theme": {
    "brand_primary": "#065F46",
    "brand_surface": "#FFFFFF"
  },
  "seo": {
    "title": "جهاز تدليك الرقبة والكتفين الحراري — الدفع عند الاستلام",
    "description": "استمتع براحة فورية وتخلص من آلام الرقبة والكتفين في منزلك. توصيل سريع إلى 58 ولاية في الجزائر.",
    "og_image_url": "/assets/neck-massager.webp"
  },
  "blocks": [
    {
      "id": "hero-1",
      "type": "hero",
      "props": {
        "badge": "تخفيض حصري لفترة محدودة",
        "headline": "وداعاً لآلام الرقبة والكتفين في 15 دقيقة يومياً",
        "subheadline": "جهاز تدليك حراري بتقنية الشياتسو ثلاثية الأبعاد لتخفيف التوتر واستعادة النشاط. توصيل إلى 58 ولاية والدفع عند الاستلام.",
        "image_url": "/assets/neck-massager.webp",
        "image_alt": "جهاز تدليك الرقبة والكتفين الحراري",
        "price_dzd": 5900,
        "compare_at_price_dzd": 7800,
        "cta_label": "اطلب الآن — الدفع عند الاستلام",
        "cta_target": "#cod-form"
      }
    },
    {
      "id": "benefits-1",
      "type": "benefits_grid",
      "props": {
        "title": "مزايا تجعل راحتك اليومية أسهل",
        "subtitle": "تصميم عملي مناسب للمنزل والمكتب والسيارة",
        "items": [
          {
            "icon": "sparkles",
            "title": "تدليك عميق مع خاصية التدفئة",
            "description": "رؤوس تدليك مزدوجة تحاكي التدليك اليدوي وتساعد على إرخاء العضلات المتشنجة بسرعة."
          },
          {
            "icon": "clock",
            "title": "جلسة مريحة في 15 دقيقة",
            "description": "إيقاف تلقائي ذكي بعد 15 دقيقة لاستخدام آمن ومريح في أي وقت."
          },
          {
            "icon": "truck",
            "title": "توصيل سريع إلى 58 ولاية",
            "description": "شحن مضمون إلى باب المنزل أو مكتب الاستلام خلال 24 إلى 72 ساعة."
          },
          {
            "icon": "shield",
            "title": "الدفع عند الاستلام بكل أمان",
            "description": "افحص طلبك عند وصوله ولا تدفع إلا بعد التأكد من سلامة المنتج."
          }
        ]
      }
    },
    {
      "id": "packs-1",
      "type": "offer_packs",
      "props": {
        "title": "اختر العرض المناسب لك",
        "subtitle": "عروض خاصة مع توصيل مجاني عند طلب أكثر من قطعة",
        "packs": [
          {
            "id": "pack-1",
            "label": "جهاز واحد — العرض الأساسي",
            "quantity": 1,
            "price_dzd": 5900,
            "compare_at_price_dzd": 7800,
            "badge": "عرض خاص",
            "free_shipping": false,
            "is_default": false
          },
          {
            "id": "pack-2",
            "label": "جهازان (لك ولعائلتك) + توصيل مجاني",
            "quantity": 2,
            "price_dzd": 10800,
            "compare_at_price_dzd": 15600,
            "badge": "الأكثر طلباً",
            "free_shipping": true,
            "is_default": true
          }
        ]
      }
    },
    {
      "id": "reviews-1",
      "type": "reviews",
      "props": {
        "title": "آراء عملائنا في الجزائر",
        "average_rating": 4.8,
        "total_reviews": 94,
        "items": [
          {
            "author": "نادية م.",
            "wilaya": "الجزائر العاصمة",
            "rating": 5,
            "comment": "جهاز رائع جداً ومريح بعد يوم عمل طويل. التوصيل كان سريعاً والتغليف ممتاز.",
            "verified": true
          },
          {
            "author": "عبد الرحمن ق.",
            "wilaya": "سطيف",
            "rating": 5,
            "comment": "خاصية التدفئة فعالة للغاية، أنصح به بشدة لمن يعاني من تشنج الرقبة.",
            "verified": true
          },
          {
            "author": "سلمى ب.",
            "wilaya": "تلمسان",
            "rating": 5,
            "comment": "طلبت عرض الجهازين مع التوصيل المجاني، جودة ممتازة ومعاملة راقية.",
            "verified": true
          }
        ]
      }
    },
    {
      "id": "cod-1",
      "type": "cod_form",
      "props": {
        "anchor_id": "cod-form",
        "title": "سجل طلبك الآن في أقل من دقيقة",
        "subtitle": "أدخل معلوماتك وسيتصل بك فريقنا لتأكيد الطلب",
        "submit_label": "تأكيد الطلب الآن",
        "unit_price_dzd": 5900,
        "enable_stop_desk": true,
        "show_quantity": true,
        "reassurance_text": "الدفع نقداً عند الاستلام • توصيل لـ 58 ولاية • إمكانية المعاينة قبل الدفع",
        "action_url": "/api/public/orders"
      }
    },
    {
      "id": "sticky-1",
      "type": "sticky_footer_cta",
      "props": {
        "label": "اطلب الآن — الدفع عند الاستلام",
        "price_dzd": 5900,
        "subtext": "توصيل سريع لـ 58 ولاية",
        "target": "#cod-form"
      }
    }
  ]
}`,
		},
		{
			Language: LangDarija,
			User: `Génère une landing page SDUI JSON complète (schema_version: 1, locale: "ar", currency: "DZD") pour le produit suivant :
- Langue / Ton demandé : Darija algérienne authentique en caractères arabes (لغة دارجة جزائرية أصيلة، ليست مغربية ولا مصرية)
- Nom du produit : خلاط عصائر محمول USB (ميكسور بورتابل)
- Description : 6 شفرات اينوكس قوية ترحي الفواكه والثلج في ثواني، يتشارجا بـ USB ويدوم حتى 15 عصير، ساهل للغسيل وتديه معاك للخدمة ولا للسبور.
- Prix unitaire (DZD) : 2900
- Prix barré (DZD) : 4200
- URL image produit : /assets/portable-blender.webp
- Couleur principale (hex) : #DC2626
- Variantes disponibles : أزرق، وردي، أبيض

Inclus les 6 blocs dans cet ordre : hero, benefits_grid, offer_packs, reviews, cod_form, sticky_footer_cta.`,
			Model: `{
  "schema_version": 1,
  "locale": "ar",
  "currency": "DZD",
  "theme": {
    "brand_primary": "#DC2626",
    "brand_surface": "#FFFFFF"
  },
  "seo": {
    "title": "ميكسور بورتابل USB أصلي — التوصيل لـ 58 ولاية",
    "description": "وجد الجي تاعك فريش وين ما كنت في 30 ثانية! كاليتي توب، التوصيل لـ 58 ولاية وتخلص كي يلحقك المنتج.",
    "og_image_url": "/assets/portable-blender.webp"
  },
  "blocks": [
    {
      "id": "hero-1",
      "type": "hero",
      "props": {
        "badge": "برومو هايلة — الكمية محدودة",
        "headline": "وجد العصير تاعك فريش وين ما كنت في 30 ثانية برك!",
        "subheadline": "ميكسور بورتابل بـ 6 شفرات اينوكس قوية، تديه معاك للخدمة، للجامعة ولا للسبور. التوصيل لـ 58 ولاية وتخلص كي يلحقك الكولي.",
        "image_url": "/assets/portable-blender.webp",
        "image_alt": "خلاط عصائر محمول USB بست شفرات اينوكس",
        "price_dzd": 2900,
        "compare_at_price_dzd": 4200,
        "cta_label": "كوموندي درك — تخلص كي يلحقك",
        "cta_target": "#cod-form"
      }
    },
    {
      "id": "benefits-1",
      "type": "benefits_grid",
      "props": {
        "title": "علاش كامل الناس راهم يشريو هاد الميكسور؟",
        "subtitle": "كاليتي توب وبراتيك بزاف في الاستعمال اليومي",
        "items": [
          {
            "icon": "sparkles",
            "title": "6 شفرات اينوكس ترحي كلش",
            "description": "يرحي الفواكه، التمر وحتى الثلج في ثواني ويعطيك عصير صافي وبنين."
          },
          {
            "icon": "clock",
            "title": "يتشارجا بـ USB ويدوملك",
            "description": "تشارجيه مرة وحدة يخدمك حتى 15 عصير، وتقدر تغسلو في 10 ثواني بالماء برك."
          },
          {
            "icon": "truck",
            "title": "التوصيل لـ 58 ولاية",
            "description": "يلحقك لباب الدار ولا للستوب ديسك في 24 حتى 72 ساعة وين ما كنت في الجزائر."
          },
          {
            "icon": "shield",
            "title": "افتح وشوف قبل ما تخلص",
            "description": "تخلص كاش كي يلحقك المنتج ليدك، افتح الكولي وتأكد من الكاليتي بعينك."
          }
        ]
      }
    },
    {
      "id": "packs-1",
      "type": "offer_packs",
      "props": {
        "title": "خير العرض لي يساعدك وما تراطيش البرومو",
        "subtitle": "كي تدي زوج ولا ثلاثة تربح في السومة والتوصيل باطل!",
        "packs": [
          {
            "id": "pack-1",
            "label": "واحد ميكسور بورتابل",
            "quantity": 1,
            "price_dzd": 2900,
            "compare_at_price_dzd": 4200,
            "badge": "سعر البرومو",
            "free_shipping": false,
            "is_default": false
          },
          {
            "id": "pack-2",
            "label": "زوج ميكسورات + التوصيل باطل",
            "quantity": 2,
            "price_dzd": 5400,
            "compare_at_price_dzd": 8400,
            "badge": "الأكثر مبيعاً",
            "free_shipping": true,
            "is_default": true
          },
          {
            "id": "pack-3",
            "label": "باك العائلة (3 حبات) + التوصيل باطل",
            "quantity": 3,
            "price_dzd": 7600,
            "compare_at_price_dzd": 12600,
            "badge": "أحسن أفار",
            "free_shipping": true,
            "is_default": false
          }
        ]
      }
    },
    {
      "id": "reviews-1",
      "type": "reviews",
      "props": {
        "title": "واش قالو الزبائن تاعنا لي جربوه",
        "average_rating": 4.9,
        "total_reviews": 215,
        "items": [
          {
            "author": "أمين د.",
            "wilaya": "الجزائر العاصمة",
            "rating": 5,
            "comment": "يعطيكم الصحة وصلتني في 24 ساعة، والله غير كاليتي توب ويرحي هايل للسبور.",
            "verified": true
          },
          {
            "author": "سارة ب.",
            "wilaya": "وهران",
            "rating": 5,
            "comment": "عجبني بزاف وساهل في الغسيل، ديت زوج مع التوصيل باطل واحد ليا وواحد لختي.",
            "verified": true
          },
          {
            "author": "وليد ز.",
            "wilaya": "بجاية",
            "rating": 5,
            "comment": "فتحت الكولي قبل ما نخلص ولقيتو كيما في التصويرة بالضبط، يستاهل كل دينار.",
            "verified": true
          }
        ]
      }
    },
    {
      "id": "cod-1",
      "type": "cod_form",
      "props": {
        "anchor_id": "cod-form",
        "title": "عمر معلوماتك درك واطلب قبل ما يكمل الستوك",
        "subtitle": "نعيطولك في التليفون نكونفيرميو معاك قبل ما نبعثو الكولي",
        "submit_label": "تأكيد الطلب — الدفع عند الاستلام",
        "unit_price_dzd": 2900,
        "variants": ["أزرق", "وردي", "أبيض"],
        "enable_stop_desk": true,
        "show_quantity": true,
        "reassurance_text": "تخلص كي يلحقك المنتج • التوصيل لـ 58 ولاية • افتح الكولي وشوف بعينك قبل ما تخلص",
        "action_url": "/api/public/orders"
      }
    },
    {
      "id": "sticky-1",
      "type": "sticky_footer_cta",
      "props": {
        "label": "كوموندي درك — تخلص كي يلحقك",
        "price_dzd": 2900,
        "subtext": "التوصيل لـ 58 ولاية",
        "target": "#cod-form"
      }
    }
  ]
}`,
		},
	}
}

func fewShotContents() []geminiContent {
	examples := FewShotExamples()
	contents := make([]geminiContent, 0, len(examples)*2)
	for _, ex := range examples {
		contents = append(contents,
			geminiContent{
				Role:  "user",
				Parts: []geminiPart{{Text: ex.User}},
			},
			geminiContent{
				Role:  "model",
				Parts: []geminiPart{{Text: ex.Model}},
			},
		)
	}
	return contents
}
