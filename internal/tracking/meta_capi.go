package tracking

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultMetaGraphBaseURL is the Meta Graph API base URL for Conversions API.
	DefaultMetaGraphBaseURL = "https://graph.facebook.com/v21.0"

	// DefaultMetaTimeout bounds outbound HTTP requests to Meta CAPI.
	DefaultMetaTimeout = 10 * time.Second

	maxMetaResponseBytes = 16 << 10 // 16 KiB
)

// MetaCAPIClient sends server-side conversion events to the Meta Conversions API.
type MetaCAPIClient struct {
	baseURL    string
	httpClient *http.Client
	timeout    time.Duration
}

// MetaCAPIClientConfig configures MetaCAPIClient.
type MetaCAPIClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Timeout    time.Duration
}

// NewMetaCAPIClient constructs a MetaCAPIClient with explicit timeouts and bounded transport.
func NewMetaCAPIClient(cfg MetaCAPIClientConfig) *MetaCAPIClient {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultMetaGraphBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultMetaTimeout
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 8,
				IdleConnTimeout:     60 * time.Second,
			},
		}
	}
	return &MetaCAPIClient{
		baseURL:    baseURL,
		httpClient: httpClient,
		timeout:    timeout,
	}
}

type metaCAPIRequest struct {
	Data []metaCAPIEvent `json:"data"`
}

type metaCAPIEvent struct {
	EventName      string              `json:"event_name"`
	EventTime      int64               `json:"event_time"`
	EventID        string              `json:"event_id,omitempty"`
	ActionSource   string              `json:"action_source"`
	EventSourceURL string              `json:"event_source_url,omitempty"`
	UserData       metaCAPIUserData    `json:"user_data"`
	CustomData     *metaCAPICustomData `json:"custom_data,omitempty"`
}

type metaCAPIUserData struct {
	PH              []string `json:"ph,omitempty"`
	Country         []string `json:"country,omitempty"`
	FBC             string   `json:"fbc,omitempty"`
	FBP             string   `json:"fbp,omitempty"`
	ClientIPAddress string   `json:"client_ip_address,omitempty"`
	ClientUserAgent string   `json:"client_user_agent,omitempty"`
}

type metaCAPICustomData struct {
	Value       float64  `json:"value,omitempty"`
	Currency    string   `json:"currency,omitempty"`
	ContentIDs  []string `json:"content_ids,omitempty"`
	ContentName string   `json:"content_name,omitempty"`
	ContentType string   `json:"content_type,omitempty"`
	NumItems    int      `json:"num_items,omitempty"`
	OrderID     string   `json:"order_id,omitempty"`
}

// SendEvent dispatches a single tracking event to Meta Conversions API.
// Phone numbers are SHA-256 hashed in E.164 format WITHOUT '+' (e.g. 213550123456),
// and DZD amounts are converted using storeCfg.AdsFXRateDZD into storeCfg.AdsCurrency.
func (c *MetaCAPIClient) SendEvent(ctx context.Context, storeCfg StoreTrackingConfig, ev EventPayload) error {
	pixelID := strings.TrimSpace(storeCfg.MetaPixelID)
	accessToken := strings.TrimSpace(storeCfg.MetaCAPIToken)
	if pixelID == "" || accessToken == "" {
		return nil
	}

	reqBody, err := buildMetaCAPIRequest(storeCfg, ev)
	if err != nil {
		return &PermanentError{Err: fmt.Errorf("build meta capi payload: %w", err)}
	}

	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		return &PermanentError{Err: fmt.Errorf("marshal meta capi payload: %w", err)}
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/%s/events", c.baseURL, url.PathEscape(pixelID))
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return &PermanentError{Err: fmt.Errorf("create meta capi request: %w", err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("meta capi request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxMetaResponseBytes))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	apiErr := fmt.Errorf("meta capi returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	// Retry on 429 Too Many Requests and 5xx server errors; treat other 4xx as permanent.
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
		return &PermanentError{Err: apiErr}
	}
	return apiErr
}

func buildMetaCAPIRequest(storeCfg StoreTrackingConfig, ev EventPayload) (metaCAPIRequest, error) {
	eventName := strings.TrimSpace(ev.EventName)
	if eventName == "" {
		return metaCAPIRequest{}, errors.New("event_name is required")
	}

	eventTime := ev.EventTime
	if eventTime <= 0 {
		eventTime = time.Now().UTC().Unix()
	}

	phoneHash := strings.TrimSpace(ev.PhoneSHA256Meta)
	if phoneHash == "" && strings.TrimSpace(ev.Phone) != "" {
		phoneHash = HashPhoneMeta(ev.Phone)
	}

	userData := metaCAPIUserData{
		Country:         []string{HashLowerSHA256("dz")},
		FBC:             strings.TrimSpace(ev.FBC),
		FBP:             strings.TrimSpace(ev.FBP),
		ClientIPAddress: strings.TrimSpace(ev.ClientIP),
		ClientUserAgent: strings.TrimSpace(ev.ClientUserAgent),
	}
	if phoneHash != "" {
		userData.PH = []string{strings.ToLower(phoneHash)}
	}

	var customData *metaCAPICustomData
	if ev.ValueDZD > 0 || len(ev.ContentIDs) > 0 || ev.ContentName != "" || ev.OrderNumber != "" || ev.OrderID != "" {
		cd := &metaCAPICustomData{
			ContentIDs:  ev.ContentIDs,
			ContentName: strings.TrimSpace(ev.ContentName),
			NumItems:    ev.NumItems,
			OrderID:     strings.TrimSpace(ev.OrderNumber),
		}
		if cd.OrderID == "" {
			cd.OrderID = strings.TrimSpace(ev.OrderID)
		}
		if len(cd.ContentIDs) > 0 {
			cd.ContentType = "product"
		}
		if ev.ValueDZD > 0 {
			convertedVal, convertedCurr := ConvertDZDForAds(ev.ValueDZD, storeCfg.AdsCurrency, storeCfg.AdsFXRateDZD)
			cd.Value = convertedVal
			cd.Currency = convertedCurr
		}
		customData = cd
	}

	return metaCAPIRequest{
		Data: []metaCAPIEvent{
			{
				EventName:      eventName,
				EventTime:      eventTime,
				EventID:        strings.TrimSpace(ev.EventID),
				ActionSource:   "website",
				EventSourceURL: strings.TrimSpace(ev.EventSourceURL),
				UserData:       userData,
				CustomData:     customData,
			},
		},
	}, nil
}
