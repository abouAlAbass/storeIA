package integrations

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// ChargilyModeTest targets the Chargily Pay V2 sandbox environment.
	ChargilyModeTest = "test"
	// ChargilyModeLive targets the Chargily Pay V2 production environment.
	ChargilyModeLive = "live"

	// ChargilyTestBaseURL is the Chargily Pay V2 sandbox REST API base URL.
	ChargilyTestBaseURL = "https://pay.chargily.net/test/api/v2"
	// ChargilyLiveBaseURL is the Chargily Pay V2 production REST API base URL.
	ChargilyLiveBaseURL = "https://pay.chargily.net/api/v2"

	// ChargilyPaymentMethodEdahabia selects Algérie Poste Edahabia cards.
	ChargilyPaymentMethodEdahabia = "edahabia"
	// ChargilyPaymentMethodCIB selects Algerian CIB bank cards.
	ChargilyPaymentMethodCIB = "cib"

	// ChargilySignatureHeader is the HTTP header carrying the HMAC-SHA256 webhook signature.
	ChargilySignatureHeader = "signature"

	// Chargily webhook event types.
	ChargilyEventCheckoutPaid     = "checkout.paid"
	ChargilyEventCheckoutFailed   = "checkout.failed"
	ChargilyEventCheckoutCanceled = "checkout.canceled"
	ChargilyEventCheckoutExpired  = "checkout.expired"

	// DefaultChargilyTimeout bounds outbound HTTP requests to Chargily Pay V2.
	DefaultChargilyTimeout = 15 * time.Second

	// SubscriptionPeriodDays is the duration added per paid subscription month.
	SubscriptionPeriodDays = 30

	maxChargilyResponseBytes = 32 << 10 // 32 KiB
)

var (
	// ErrChargilyNotConfigured is returned when Chargily API credentials are missing.
	ErrChargilyNotConfigured = errors.New("chargily pay is not configured")

	// ErrChargilyInvalidSignature is returned when a Chargily webhook HMAC signature does not match.
	ErrChargilyInvalidSignature = errors.New("invalid chargily webhook signature")

	// ErrInvalidPlan is returned when a requested subscription plan is unknown.
	ErrInvalidPlan = errors.New("invalid subscription plan")

	// ErrInvalidPaymentMethod is returned when a Chargily payment method is neither edahabia nor cib.
	ErrInvalidPaymentMethod = errors.New("payment_method must be 'edahabia' or 'cib'")
)

// SubscriptionPlan describes a billable StoreStore SaaS subscription tier in DZD.
type SubscriptionPlan struct {
	Code            string `json:"code"`
	Name            string `json:"name"`
	MonthlyPriceDZD int    `json:"monthly_price_dzd"`
	DurationDays    int    `json:"duration_days"`
}

var defaultSubscriptionPlans = []SubscriptionPlan{
	{
		Code:            "starter",
		Name:            "Starter",
		MonthlyPriceDZD: 2500,
		DurationDays:    SubscriptionPeriodDays,
	},
	{
		Code:            "pro",
		Name:            "Pro",
		MonthlyPriceDZD: 5900,
		DurationDays:    SubscriptionPeriodDays,
	},
	{
		Code:            "enterprise",
		Name:            "Enterprise",
		MonthlyPriceDZD: 12900,
		DurationDays:    SubscriptionPeriodDays,
	},
}

// ListSubscriptionPlans returns a copy of all available paid subscription plans.
func ListSubscriptionPlans() []SubscriptionPlan {
	out := make([]SubscriptionPlan, len(defaultSubscriptionPlans))
	copy(out, defaultSubscriptionPlans)
	return out
}

// LookupSubscriptionPlan resolves a paid plan code ("starter", "pro", "enterprise").
func LookupSubscriptionPlan(code string) (SubscriptionPlan, bool) {
	normalized := strings.ToLower(strings.TrimSpace(code))
	for _, p := range defaultSubscriptionPlans {
		if p.Code == normalized {
			return p, true
		}
	}
	return SubscriptionPlan{}, false
}

// NormalizeChargilyPaymentMethod validates and normalizes "edahabia" or "cib".
func NormalizeChargilyPaymentMethod(raw string) (string, error) {
	method := strings.ToLower(strings.TrimSpace(raw))
	if method == "" {
		return ChargilyPaymentMethodEdahabia, nil
	}
	if method != ChargilyPaymentMethodEdahabia && method != ChargilyPaymentMethodCIB {
		return "", ErrInvalidPaymentMethod
	}
	return method, nil
}

// ChargilyClientConfig configures the Chargily Pay V2 HTTP client.
type ChargilyClientConfig struct {
	APIKey        string
	SecretKey     string
	Mode          string // "test" or "live"
	WebhookSecret string // defaults to SecretKey when empty
	BaseURL       string // optional override for testing
	HTTPClient    *http.Client
	Timeout       time.Duration
}

// ChargilyCheckoutRequest defines the parameters for creating a Chargily Pay V2 checkout.
type ChargilyCheckoutRequest struct {
	AmountDZD       int            `json:"amount"`
	PaymentMethod   string         `json:"payment_method"`
	SuccessURL      string         `json:"success_url"`
	FailureURL      string         `json:"failure_url,omitempty"`
	WebhookEndpoint string         `json:"webhook_endpoint,omitempty"`
	Description     string         `json:"description,omitempty"`
	Locale          string         `json:"locale,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
}

type chargilyCreateCheckoutPayload struct {
	Amount          int            `json:"amount"`
	Currency        string         `json:"currency"`
	PaymentMethod   string         `json:"payment_method"`
	SuccessURL      string         `json:"success_url"`
	FailureURL      string         `json:"failure_url,omitempty"`
	WebhookEndpoint string         `json:"webhook_endpoint,omitempty"`
	Description     string         `json:"description,omitempty"`
	Locale          string         `json:"locale,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
}

// ChargilyCheckoutResponse represents the checkout object returned by Chargily Pay V2.
type ChargilyCheckoutResponse struct {
	ID            string         `json:"id"`
	Entity        string         `json:"entity"`
	Livemode      bool           `json:"livemode"`
	Amount        int            `json:"amount"`
	Currency      string         `json:"currency"`
	Status        string         `json:"status"`
	PaymentMethod string         `json:"payment_method"`
	CheckoutURL   string         `json:"checkout_url"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

// ChargilyWebhookEvent represents the JSON envelope delivered to POST /api/webhooks/chargily.
type ChargilyWebhookEvent struct {
	ID       string                  `json:"id"`
	Entity   string                  `json:"entity"`
	Livemode bool                    `json:"livemode"`
	Type     string                  `json:"type"`
	Data     ChargilyWebhookCheckout `json:"data"`
}

// ChargilyWebhookCheckout holds the checkout details nested inside a Chargily webhook event.
type ChargilyWebhookCheckout struct {
	ID            string         `json:"id"`
	Entity        string         `json:"entity"`
	Amount        int            `json:"amount"`
	Currency      string         `json:"currency"`
	Status        string         `json:"status"`
	PaymentMethod string         `json:"payment_method"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

// ChargilyClient interacts with the Chargily Pay V2 REST API and verifies webhook signatures.
type ChargilyClient struct {
	apiKey        string
	secretKey     string
	webhookSecret string
	baseURL       string
	httpClient    *http.Client
	timeout       time.Duration
}

// NewChargilyClient constructs a Chargily Pay V2 client with explicit timeouts and bounded transport.
func NewChargilyClient(cfg ChargilyClientConfig) (*ChargilyClient, error) {
	secretKey := strings.TrimSpace(cfg.SecretKey)
	apiKey := strings.TrimSpace(cfg.APIKey)
	if secretKey == "" && apiKey == "" {
		return nil, ErrChargilyNotConfigured
	}
	if secretKey == "" {
		secretKey = apiKey
	}

	webhookSecret := strings.TrimSpace(cfg.WebhookSecret)
	if webhookSecret == "" {
		webhookSecret = secretKey
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		if strings.EqualFold(strings.TrimSpace(cfg.Mode), ChargilyModeLive) {
			baseURL = ChargilyLiveBaseURL
		} else {
			baseURL = ChargilyTestBaseURL
		}
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultChargilyTimeout
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				MaxIdleConns:        8,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     60 * time.Second,
			},
		}
	}

	return &ChargilyClient{
		apiKey:        apiKey,
		secretKey:     secretKey,
		webhookSecret: webhookSecret,
		baseURL:       baseURL,
		httpClient:    httpClient,
		timeout:       timeout,
	}, nil
}

// CreateCheckout creates a Chargily Pay V2 checkout session (Edahabia or CIB)
// and returns the checkout ID and hosted payment URL.
func (c *ChargilyClient) CreateCheckout(ctx context.Context, req ChargilyCheckoutRequest) (ChargilyCheckoutResponse, error) {
	if c == nil {
		return ChargilyCheckoutResponse{}, ErrChargilyNotConfigured
	}
	if req.AmountDZD <= 0 {
		return ChargilyCheckoutResponse{}, fmt.Errorf("chargily checkout amount must be positive, got %d", req.AmountDZD)
	}
	method, err := NormalizeChargilyPaymentMethod(req.PaymentMethod)
	if err != nil {
		return ChargilyCheckoutResponse{}, err
	}
	successURL := strings.TrimSpace(req.SuccessURL)
	if successURL == "" {
		return ChargilyCheckoutResponse{}, errors.New("chargily checkout success_url is required")
	}

	locale := strings.ToLower(strings.TrimSpace(req.Locale))
	if locale != "ar" && locale != "en" && locale != "fr" {
		locale = "fr"
	}

	payload := chargilyCreateCheckoutPayload{
		Amount:          req.AmountDZD,
		Currency:        "dzd",
		PaymentMethod:   method,
		SuccessURL:      successURL,
		FailureURL:      strings.TrimSpace(req.FailureURL),
		WebhookEndpoint: strings.TrimSpace(req.WebhookEndpoint),
		Description:     strings.TrimSpace(req.Description),
		Locale:          locale,
		Metadata:        req.Metadata,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return ChargilyCheckoutResponse{}, fmt.Errorf("marshal chargily checkout request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	endpoint := c.baseURL + "/checkouts"
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return ChargilyCheckoutResponse{}, fmt.Errorf("create chargily checkout request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.secretKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return ChargilyCheckoutResponse{}, fmt.Errorf("chargily create checkout request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxChargilyResponseBytes))
	if err != nil {
		return ChargilyCheckoutResponse{}, fmt.Errorf("read chargily checkout response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ChargilyCheckoutResponse{}, fmt.Errorf(
			"chargily api returned status %d: %s",
			resp.StatusCode,
			strings.TrimSpace(string(respBytes)),
		)
	}

	var parsed ChargilyCheckoutResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return ChargilyCheckoutResponse{}, fmt.Errorf("decode chargily checkout response: %w", err)
	}
	if strings.TrimSpace(parsed.ID) == "" || strings.TrimSpace(parsed.CheckoutURL) == "" {
		return ChargilyCheckoutResponse{}, errors.New("chargily checkout response missing id or checkout_url")
	}

	return parsed, nil
}

// VerifyWebhookSignature validates the Chargily Pay V2 `signature` header (HMAC-SHA256 hex)
// using the client's configured webhook secret.
func (c *ChargilyClient) VerifyWebhookSignature(rawBody []byte, signatureHeader string) bool {
	if c == nil {
		return false
	}
	return VerifyChargilySignature(rawBody, signatureHeader, c.webhookSecret)
}

// VerifyChargilySignature computes HMAC-SHA256(secret, rawBody) and compares it in constant time
// against the hex-encoded Chargily `signature` header.
func VerifyChargilySignature(rawBody []byte, signatureHeader, secret string) bool {
	secret = strings.TrimSpace(secret)
	sig := strings.ToLower(strings.TrimSpace(signatureHeader))
	if secret == "" || sig == "" {
		return false
	}

	provided, err := hex.DecodeString(sig)
	if err != nil || len(provided) != sha256.Size {
		return false
	}

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(rawBody)
	expected := mac.Sum(nil)

	return hmac.Equal(provided, expected)
}

// ExtractMetadataString safely reads a trimmed string value from a webhook metadata map.
func ExtractMetadataString(metadata map[string]any, key string) string {
	if len(metadata) == 0 {
		return ""
	}
	v, ok := metadata[key]
	if !ok || v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case float64:
		if math.Trunc(val) == val {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	default:
		return strings.TrimSpace(fmt.Sprint(val))
	}
}

// ExtractMetadataInt safely reads a positive integer value from a webhook metadata map.
func ExtractMetadataInt(metadata map[string]any, key string) int {
	if len(metadata) == 0 {
		return 0
	}
	v, ok := metadata[key]
	if !ok || v == nil {
		return 0
	}
	switch val := v.(type) {
	case float64:
		return int(val)
	case int:
		return val
	case int64:
		return int(val)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err == nil {
			return n
		}
	}
	return 0
}
