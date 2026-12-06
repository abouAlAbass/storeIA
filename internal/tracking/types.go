package tracking

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strings"
)

const (
	// Outbox event_type values for tracking dispatches.
	OutboxEventTrackingBeacon   = "tracking.beacon"
	OutboxEventTrackingPurchase = "tracking.purchase"

	// Standard client/server tracking event names.
	EventPageView    = "PageView"
	EventViewContent = "ViewContent"
	EventPurchase    = "Purchase"

	// DefaultAdsFXRateDZD is used as a fallback if a store has no FX rate configured.
	DefaultAdsFXRateDZD = 220.0
)

// PermanentError marks an integration error as non-retryable (e.g. HTTP 400/401/403).
type PermanentError struct {
	Err error
}

func (e *PermanentError) Error() string {
	if e == nil || e.Err == nil {
		return "permanent tracking error"
	}
	return e.Err.Error()
}

func (e *PermanentError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsPermanentError reports whether err is a non-retryable PermanentError.
func IsPermanentError(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// EventPayload is the JSON payload stored in outbox_events for browser beacons
// (PageView/ViewContent) and server-side Purchase events.
type EventPayload struct {
	EventName         string   `json:"event_name"`
	EventID           string   `json:"event_id"`
	EventTime         int64    `json:"event_time"`
	StoreID           string   `json:"store_id"`
	OrderID           string   `json:"order_id,omitempty"`
	OrderNumber       string   `json:"order_number,omitempty"`
	EventSourceURL    string   `json:"event_source_url,omitempty"`
	ValueDZD          int64    `json:"value_dzd,omitempty"`
	Currency          string   `json:"currency,omitempty"`
	ContentIDs        []string `json:"content_ids,omitempty"`
	ContentName       string   `json:"content_name,omitempty"`
	NumItems          int      `json:"num_items,omitempty"`
	Phone             string   `json:"phone,omitempty"`
	PhoneSHA256Meta   string   `json:"phone_sha256_meta,omitempty"`
	PhoneSHA256TikTok string   `json:"phone_sha256_tiktok,omitempty"`
	FBC               string   `json:"fbc,omitempty"`
	FBP               string   `json:"fbp,omitempty"`
	TTCLID            string   `json:"ttclid,omitempty"`
	TTP               string   `json:"ttp,omitempty"`
	ClientIP          string   `json:"client_ip,omitempty"`
	ClientUserAgent   string   `json:"client_user_agent,omitempty"`
}

// StoreTrackingConfig holds the decrypted tracking credentials and FX settings for a store.
type StoreTrackingConfig struct {
	StoreID           string
	MetaPixelID       string
	MetaCAPIToken     string
	TikTokPixelID     string
	TikTokAccessToken string
	AdsCurrency       string
	AdsFXRateDZD      float64
}

// NormalizeDZPhoneToE164NoPlus normalizes an Algerian mobile number to E.164 without '+'
// (e.g. "0550123456", "+213 550 12 34 56", "00213550123456" -> "213550123456").
// Returns empty string if input is empty.
func NormalizeDZPhoneToE164NoPlus(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= '٠' && r <= '٩':
			b.WriteRune('0' + (r - '٠'))
		case r >= '۰' && r <= '۹':
			b.WriteRune('0' + (r - '۰'))
		}
	}
	digits := b.String()
	if digits == "" {
		return ""
	}

	switch {
	case strings.HasPrefix(digits, "00213"):
		digits = "213" + digits[5:]
	case strings.HasPrefix(digits, "213") && len(digits) == 12:
		// already E.164 without '+'
	case len(digits) == 10 && digits[0] == '0':
		digits = "213" + digits[1:]
	case len(digits) == 9 && (digits[0] == '5' || digits[0] == '6' || digits[0] == '7'):
		digits = "213" + digits
	}

	return digits
}

// HashPhoneMeta returns the lowercase SHA-256 hex digest of an Algerian phone number
// formatted in E.164 WITHOUT '+' (e.g. "213550123456"), as required by Meta CAPI.
func HashPhoneMeta(phone string) string {
	e164NoPlus := NormalizeDZPhoneToE164NoPlus(phone)
	if e164NoPlus == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(e164NoPlus))
	return hex.EncodeToString(sum[:])
}

// HashPhoneTikTok returns the lowercase SHA-256 hex digest of an Algerian phone number
// formatted in E.164 WITH '+' (e.g. "+213550123456"), as required by TikTok Events API.
func HashPhoneTikTok(phone string) string {
	e164NoPlus := NormalizeDZPhoneToE164NoPlus(phone)
	if e164NoPlus == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("+" + e164NoPlus))
	return hex.EncodeToString(sum[:])
}

// HashLowerSHA256 trims, lowercases, and returns the SHA-256 hex digest of value.
func HashLowerSHA256(value string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// ConvertDZDForAds converts a DZD integer amount to the seller's ad-account currency
// using adsFXRateDZD (number of DZD per 1 unit of adsCurrency, e.g. 220 DZD = 1 USD).
// If adsCurrency is "DZD" or adsFXRateDZD <= 0, the amount is returned as DZD without conversion.
func ConvertDZDForAds(amountDZD int64, adsCurrency string, adsFXRateDZD float64) (float64, string) {
	curr := strings.ToUpper(strings.TrimSpace(adsCurrency))
	if curr == "" {
		curr = "DZD"
	}
	if curr == "DZD" || adsFXRateDZD <= 0 {
		return float64(amountDZD), "DZD"
	}
	converted := float64(amountDZD) / adsFXRateDZD
	rounded := math.Round(converted*100) / 100
	return rounded, curr
}
