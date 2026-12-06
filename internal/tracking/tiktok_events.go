package tracking

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultTikTokEventsURL is the TikTok Events API v1.3 endpoint.
	DefaultTikTokEventsURL = "https://business-api.tiktok.com/open_api/v1.3/event/track/"

	// DefaultTikTokTimeout bounds outbound HTTP requests to TikTok Events API.
	DefaultTikTokTimeout = 10 * time.Second

	maxTikTokResponseBytes = 16 << 10 // 16 KiB
)

// TikTokEventsClient sends server-side conversion events to TikTok Events API v1.3.
type TikTokEventsClient struct {
	endpointURL string
	httpClient  *http.Client
	timeout     time.Duration
}

// TikTokEventsClientConfig configures TikTokEventsClient.
type TikTokEventsClientConfig struct {
	EndpointURL string
	HTTPClient  *http.Client
	Timeout     time.Duration
}

// NewTikTokEventsClient constructs a TikTokEventsClient with explicit timeouts and bounded transport.
func NewTikTokEventsClient(cfg TikTokEventsClientConfig) *TikTokEventsClient {
	endpoint := strings.TrimSpace(cfg.EndpointURL)
	if endpoint == "" {
		endpoint = DefaultTikTokEventsURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTikTokTimeout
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
	return &TikTokEventsClient{
		endpointURL: endpoint,
		httpClient:  httpClient,
		timeout:     timeout,
	}
}

type tikTokTrackRequest struct {
	EventSource   string             `json:"event_source"`
	EventSourceID string             `json:"event_source_id"`
	Data          []tikTokEventEntry `json:"data"`
}

type tikTokEventEntry struct {
	Event      string                  `json:"event"`
	EventTime  int64                   `json:"event_time"`
	EventID    string                  `json:"event_id,omitempty"`
	User       tikTokEventUser         `json:"user"`
	Page       *tikTokEventPage        `json:"page,omitempty"`
	Properties *tikTokEventProperties  `json:"properties,omitempty"`
}

type tikTokEventUser struct {
	Phone     string `json:"phone,omitempty"`
	TTCLID    string `json:"ttclid,omitempty"`
	TTP       string `json:"ttp,omitempty"`
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
}

type tikTokEventPage struct {
	URL string `json:"url,omitempty"`
}

type tikTokEventProperties struct {
	Value    float64               `json:"value,omitempty"`
	Currency string                `json:"currency,omitempty"`
	OrderID  string                `json:"order_id,omitempty"`
	Contents []tikTokEventContent  `json:"contents,omitempty"`
}

type tikTokEventContent struct {
	ContentID   string `json:"content_id,omitempty"`
	ContentName string `json:"content_name,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Quantity    int    `json:"quantity,omitempty"`
}

type tikTokAPIResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// SendEvent dispatches a single tracking event to TikTok Events API v1.3.
// Phone numbers are SHA-256 hashed in E.164 format WITH '+' (e.g. +213550123456),
// and DZD amounts are converted using storeCfg.AdsFXRateDZD into storeCfg.AdsCurrency.
func (c *TikTokEventsClient) SendEvent(ctx context.Context, storeCfg StoreTrackingConfig, ev EventPayload) error {
	pixelID := strings.TrimSpace(storeCfg.TikTokPixelID)
	accessToken := strings.TrimSpace(storeCfg.TikTokAccessToken)
	if pixelID == "" || accessToken == "" {
		return nil
	}

	reqBody, err := buildTikTokTrackRequest(storeCfg, ev)
	if err != nil {
		return &PermanentError{Err: fmt.Errorf("build tiktok events payload: %w", err)}
	}

	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		return &PermanentError{Err: fmt.Errorf("marshal tiktok events payload: %w", err)}
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.endpointURL, bytes.NewReader(rawBody))
	if err != nil {
		return &PermanentError{Err: fmt.Errorf("create tiktok events request: %w", err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Access-Token", accessToken)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("tiktok events request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxTikTokResponseBytes))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := fmt.Errorf("tiktok events returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return &PermanentError{Err: apiErr}
		}
		return apiErr
	}

	// TikTok Open API often returns HTTP 200 with a non-zero JSON "code" on error.
	if len(respBytes) > 0 {
		var apiResp tikTokAPIResponse
		if err := json.Unmarshal(respBytes, &apiResp); err == nil && apiResp.Code != 0 {
			apiErr := fmt.Errorf("tiktok events api error code %d: %s", apiResp.Code, apiResp.Message)
			// 40xxx errors in TikTok API are client/auth/validation errors (except 40100 rate limit).
			if apiResp.Code >= 40000 && apiResp.Code < 50000 && apiResp.Code != 40100 {
				return &PermanentError{Err: apiErr}
			}
			return apiErr
		}
	}

	return nil
}

func buildTikTokTrackRequest(storeCfg StoreTrackingConfig, ev EventPayload) (tikTokTrackRequest, error) {
	eventName := mapTikTokEventName(ev.EventName)
	if eventName == "" {
		return tikTokTrackRequest{}, errors.New("event_name is required")
	}

	eventTime := ev.EventTime
	if eventTime <= 0 {
		eventTime = time.Now().UTC().Unix()
	}

	phoneHash := strings.TrimSpace(ev.PhoneSHA256TikTok)
	if phoneHash == "" && strings.TrimSpace(ev.Phone) != "" {
		phoneHash = HashPhoneTikTok(ev.Phone)
	}

	user := tikTokEventUser{
		Phone:     strings.ToLower(phoneHash),
		TTCLID:    strings.TrimSpace(ev.TTCLID),
		TTP:       strings.TrimSpace(ev.TTP),
		IP:        strings.TrimSpace(ev.ClientIP),
		UserAgent: strings.TrimSpace(ev.ClientUserAgent),
	}

	var page *tikTokEventPage
	if u := strings.TrimSpace(ev.EventSourceURL); u != "" {
		page = &tikTokEventPage{URL: u}
	}

	var props *tikTokEventProperties
	if ev.ValueDZD > 0 || len(ev.ContentIDs) > 0 || ev.ContentName != "" || ev.OrderNumber != "" || ev.OrderID != "" {
		p := &tikTokEventProperties{
			OrderID: strings.TrimSpace(ev.OrderNumber),
		}
		if p.OrderID == "" {
			p.OrderID = strings.TrimSpace(ev.OrderID)
		}
		if ev.ValueDZD > 0 {
			convertedVal, convertedCurr := ConvertDZDForAds(ev.ValueDZD, storeCfg.AdsCurrency, storeCfg.AdsFXRateDZD)
			p.Value = convertedVal
			p.Currency = convertedCurr
		}
		if len(ev.ContentIDs) > 0 {
			contents := make([]tikTokEventContent, 0, len(ev.ContentIDs))
			for _, id := range ev.ContentIDs {
				contents = append(contents, tikTokEventContent{
					ContentID:   id,
					ContentName: strings.TrimSpace(ev.ContentName),
					ContentType: "product",
					Quantity:    ev.NumItems,
				})
			}
			p.Contents = contents
		}
		props = p
	}

	return tikTokTrackRequest{
		EventSource:   "web",
		EventSourceID: strings.TrimSpace(storeCfg.TikTokPixelID),
		Data: []tikTokEventEntry{
			{
				Event:      eventName,
				EventTime:  eventTime,
				EventID:    strings.TrimSpace(ev.EventID),
				User:       user,
				Page:       page,
				Properties: props,
			},
		},
	}, nil
}

func mapTikTokEventName(name string) string {
	switch strings.TrimSpace(name) {
	case EventPageView:
		return "Pageview"
	case EventViewContent:
		return "ViewContent"
	case EventPurchase:
		return "Purchase"
	default:
		return strings.TrimSpace(name)
	}
}
