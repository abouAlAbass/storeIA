package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultTurnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	defaultTurnstileTimeout   = 5 * time.Second
	maxTurnstileResponseBytes = 16 << 10 // 16 KiB
)

// TurnstileVerifier validates a Cloudflare Turnstile client token.
type TurnstileVerifier interface {
	Verify(ctx context.Context, token, remoteIP string) (bool, error)
}

// CloudflareTurnstileVerifier calls Cloudflare's siteverify endpoint with an explicit timeout.
type CloudflareTurnstileVerifier struct {
	secretKey  string
	verifyURL  string
	httpClient *http.Client
	timeout    time.Duration
}

// NewCloudflareTurnstileVerifier creates a TurnstileVerifier backed by Cloudflare's siteverify API.
func NewCloudflareTurnstileVerifier(secretKey string) *CloudflareTurnstileVerifier {
	return &CloudflareTurnstileVerifier{
		secretKey: strings.TrimSpace(secretKey),
		verifyURL: defaultTurnstileVerifyURL,
		httpClient: &http.Client{
			Timeout: defaultTurnstileTimeout,
		},
		timeout: defaultTurnstileTimeout,
	}
}

type turnstileVerifyResponse struct {
	Success    bool     `json:"success"`
	ErrorCodes []string `json:"error-codes,omitempty"`
}

// Verify checks token against Cloudflare Turnstile siteverify with an explicit context.WithTimeout.
func (v *CloudflareTurnstileVerifier) Verify(ctx context.Context, token, remoteIP string) (bool, error) {
	if v == nil || v.secretKey == "" {
		return false, fmt.Errorf("turnstile verifier secret key is empty")
	}
	tok := strings.TrimSpace(token)
	if tok == "" {
		return false, nil
	}

	timeout := v.timeout
	if timeout <= 0 {
		timeout = defaultTurnstileTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	form := url.Values{}
	form.Set("secret", v.secretKey)
	form.Set("response", tok)
	if ip := strings.TrimSpace(remoteIP); ip != "" {
		form.Set("remoteip", ip)
	}

	verifyURL := v.verifyURL
	if verifyURL == "" {
		verifyURL = defaultTurnstileVerifyURL
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, verifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return false, fmt.Errorf("build turnstile request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := v.httpClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}

	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("execute turnstile verify request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTurnstileResponseBytes))
	if err != nil {
		return false, fmt.Errorf("read turnstile response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("turnstile verify returned status %d", resp.StatusCode)
	}

	var parsed turnstileVerifyResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false, fmt.Errorf("decode turnstile response: %w", err)
	}

	return parsed.Success, nil
}
