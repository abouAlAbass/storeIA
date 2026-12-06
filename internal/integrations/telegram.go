package integrations

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultTelegramAPIBaseURL is the Telegram Bot API endpoint.
	DefaultTelegramAPIBaseURL = "https://api.telegram.org"

	// DefaultTelegramTimeout bounds outbound HTTP calls to the Telegram Bot API.
	DefaultTelegramTimeout = 10 * time.Second

	// TelegramWebhookSecretHeader is sent by Telegram when setWebhook was configured with secret_token.
	TelegramWebhookSecretHeader = "X-Telegram-Bot-Api-Secret-Token"

	// BaridiMobActionApprove approves a pending BaridiMob payment receipt.
	BaridiMobActionApprove = "approve"
	// BaridiMobActionReject rejects a pending BaridiMob payment receipt.
	BaridiMobActionReject = "reject"

	baridiMobCallbackPrefix  = "bm:"
	maxTelegramResponseBytes = 32 << 10 // 32 KiB
)

var (
	// ErrTelegramNotConfigured is returned when Telegram bot token or admin chat ID is missing.
	ErrTelegramNotConfigured = errors.New("telegram admin bot is not configured")

	// ErrInvalidCallbackData is returned when a Telegram inline button callback_data payload is malformed.
	ErrInvalidCallbackData = errors.New("invalid baridimob telegram callback_data")
)

// TelegramBotConfig configures the Telegram admin notification bot.
type TelegramBotConfig struct {
	BotToken      string
	AdminChatID   string
	WebhookSecret string
	BaseURL       string // optional override for testing
	HTTPClient    *http.Client
	Timeout       time.Duration
}

// BaridiMobReceiptNotification carries the details sent to the admin Telegram chat
// when a tenant uploads a BaridiMob payment receipt screenshot.
type BaridiMobReceiptNotification struct {
	ReceiptID        string
	TenantID         string
	TenantName       string
	Plan             string
	Months           int
	AmountDZD        int
	ReceiptImageURL  string
	SubmittedByEmail string
	ReferenceNote    string
}

// TelegramUpdate represents the subset of a Telegram webhook update needed for inline buttons.
type TelegramUpdate struct {
	UpdateID      int64                  `json:"update_id"`
	CallbackQuery *TelegramCallbackQuery `json:"callback_query,omitempty"`
}

// TelegramCallbackQuery represents a button click on a Telegram inline keyboard.
type TelegramCallbackQuery struct {
	ID      string           `json:"id"`
	From    TelegramUser     `json:"from"`
	Message *TelegramMessage `json:"message,omitempty"`
	Data    string           `json:"data"`
}

// TelegramUser represents a Telegram account interacting with the bot.
type TelegramUser struct {
	ID        int64  `json:"id"`
	Username  string `json:"username,omitempty"`
	FirstName string `json:"first_name,omitempty"`
}

// TelegramMessage represents the message attached to a callback query.
type TelegramMessage struct {
	MessageID int64        `json:"message_id"`
	Chat      TelegramChat `json:"chat"`
	Caption   string       `json:"caption,omitempty"`
	Text      string       `json:"text,omitempty"`
	Photo     []any        `json:"photo,omitempty"`
}

// TelegramChat represents a Telegram chat or group.
type TelegramChat struct {
	ID int64 `json:"id"`
}

type telegramInlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type telegramInlineKeyboardMarkup struct {
	InlineKeyboard [][]telegramInlineKeyboardButton `json:"inline_keyboard"`
}

type telegramAPIResponse struct {
	OK          bool   `json:"ok"`
	Description string `json:"description,omitempty"`
	Result      struct {
		MessageID int64 `json:"message_id"`
	} `json:"result"`
}

// TelegramBotClient sends admin notifications with inline approve/reject buttons
// and handles Telegram Bot API webhook security.
type TelegramBotClient struct {
	botToken      string
	adminChatID   string
	webhookSecret string
	baseURL       string
	httpClient    *http.Client
	timeout       time.Duration
}

// NewTelegramBotClient constructs a TelegramBotClient with explicit timeouts and bounded transport.
func NewTelegramBotClient(cfg TelegramBotConfig) (*TelegramBotClient, error) {
	botToken := strings.TrimSpace(cfg.BotToken)
	adminChatID := strings.TrimSpace(cfg.AdminChatID)
	if botToken == "" || adminChatID == "" {
		return nil, ErrTelegramNotConfigured
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultTelegramAPIBaseURL
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTelegramTimeout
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

	return &TelegramBotClient{
		botToken:      botToken,
		adminChatID:   adminChatID,
		webhookSecret: strings.TrimSpace(cfg.WebhookSecret),
		baseURL:       baseURL,
		httpClient:    httpClient,
		timeout:       timeout,
	}, nil
}

// AdminChatID returns the configured Telegram admin chat ID.
func (c *TelegramBotClient) AdminChatID() string {
	if c == nil {
		return ""
	}
	return c.adminChatID
}

// IsAdminChat reports whether chatID matches the configured TELEGRAM_ADMIN_CHAT_ID.
func (c *TelegramBotClient) IsAdminChat(chatID int64) bool {
	if c == nil || c.adminChatID == "" {
		return false
	}
	return strconv.FormatInt(chatID, 10) == c.adminChatID
}

// VerifyWebhookSecret compares the X-Telegram-Bot-Api-Secret-Token header against
// the configured secret in constant time.
func (c *TelegramBotClient) VerifyWebhookSecret(headerValue string) bool {
	if c == nil {
		return false
	}
	return VerifyTelegramWebhookSecret(headerValue, c.webhookSecret)
}

// VerifyTelegramWebhookSecret compares a Telegram secret token header in constant time.
func VerifyTelegramWebhookSecret(headerValue, secret string) bool {
	expected := strings.TrimSpace(secret)
	provided := strings.TrimSpace(headerValue)
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

// SendBaridiMobReceiptNotification sends the uploaded BaridiMob receipt screenshot and details
// to the admin Telegram chat with inline « Valider » and « Rejeter » buttons.
func (c *TelegramBotClient) SendBaridiMobReceiptNotification(ctx context.Context, notif BaridiMobReceiptNotification) (int64, error) {
	if c == nil {
		return 0, ErrTelegramNotConfigured
	}

	approveData, err := EncodeBaridiMobCallbackData(BaridiMobActionApprove, notif.TenantID, notif.ReceiptID)
	if err != nil {
		return 0, fmt.Errorf("encode approve callback data: %w", err)
	}
	rejectData, err := EncodeBaridiMobCallbackData(BaridiMobActionReject, notif.TenantID, notif.ReceiptID)
	if err != nil {
		return 0, fmt.Errorf("encode reject callback data: %w", err)
	}

	markup := telegramInlineKeyboardMarkup{
		InlineKeyboard: [][]telegramInlineKeyboardButton{
			{
				{Text: "✅ Valider", CallbackData: approveData},
				{Text: "❌ Rejeter", CallbackData: rejectData},
			},
		},
	}

	caption := formatBaridiMobReceiptCaption(notif)

	if isHTTPURL(notif.ReceiptImageURL) {
		msgID, photoErr := c.callMethod(ctx, "sendPhoto", map[string]any{
			"chat_id":      c.adminChatID,
			"photo":        notif.ReceiptImageURL,
			"caption":      caption,
			"reply_markup": markup,
		})
		if photoErr == nil {
			return msgID, nil
		}
		// Fall back to sendMessage if Telegram cannot fetch the photo URL directly.
		textWithURL := caption + "\nReçu : " + notif.ReceiptImageURL
		return c.callMethod(ctx, "sendMessage", map[string]any{
			"chat_id":      c.adminChatID,
			"text":         textWithURL,
			"reply_markup": markup,
		})
	}

	return c.callMethod(ctx, "sendMessage", map[string]any{
		"chat_id":      c.adminChatID,
		"text":         caption,
		"reply_markup": markup,
	})
}

// AnswerCallbackQuery acknowledges an inline button click in Telegram.
func (c *TelegramBotClient) AnswerCallbackQuery(ctx context.Context, callbackQueryID, text string, showAlert bool) error {
	if c == nil {
		return ErrTelegramNotConfigured
	}
	if strings.TrimSpace(callbackQueryID) == "" {
		return nil
	}
	_, err := c.callMethod(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackQueryID,
		"text":              text,
		"show_alert":        showAlert,
	})
	return err
}

// UpdateReceiptReviewMessage updates the original admin notification message after approval
// or rejection and clears the inline keyboard buttons.
func (c *TelegramBotClient) UpdateReceiptReviewMessage(ctx context.Context, chatID, messageID int64, hasPhoto bool, baseText, statusLine string) error {
	if c == nil {
		return ErrTelegramNotConfigured
	}
	if chatID == 0 || messageID == 0 {
		return nil
	}

	updated := strings.TrimSpace(baseText)
	if updated != "" {
		updated += "\n\n" + statusLine
	} else {
		updated = statusLine
	}

	emptyMarkup := telegramInlineKeyboardMarkup{InlineKeyboard: [][]telegramInlineKeyboardButton{}}

	if hasPhoto {
		_, err := c.callMethod(ctx, "editMessageCaption", map[string]any{
			"chat_id":      chatID,
			"message_id":   messageID,
			"caption":      updated,
			"reply_markup": emptyMarkup,
		})
		return err
	}

	_, err := c.callMethod(ctx, "editMessageText", map[string]any{
		"chat_id":      chatID,
		"message_id":   messageID,
		"text":         updated,
		"reply_markup": emptyMarkup,
	})
	return err
}

func (c *TelegramBotClient) callMethod(ctx context.Context, method string, payload map[string]any) (int64, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("marshal telegram %s request: %w", method, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/bot%s/%s", c.baseURL, url.PathEscape(c.botToken), method)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, fmt.Errorf("create telegram %s request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("telegram %s request failed: %w", method, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxTelegramResponseBytes))
	if err != nil {
		return 0, fmt.Errorf("read telegram %s response: %w", method, err)
	}

	var parsed telegramAPIResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return 0, fmt.Errorf("telegram %s returned status %d: %s", method, resp.StatusCode, strings.TrimSpace(string(respBytes)))
		}
		return 0, fmt.Errorf("decode telegram %s response: %w", method, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !parsed.OK {
		return 0, fmt.Errorf("telegram %s failed (status %d): %s", method, resp.StatusCode, parsed.Description)
	}

	return parsed.Result.MessageID, nil
}

func formatBaridiMobReceiptCaption(n BaridiMobReceiptNotification) string {
	months := n.Months
	if months <= 0 {
		months = 1
	}
	var b strings.Builder
	b.WriteString("💳 Nouveau reçu BaridiMob en attente\n")
	if strings.TrimSpace(n.TenantName) != "" {
		fmt.Fprintf(&b, "Boutique : %s\n", strings.TrimSpace(n.TenantName))
	}
	if strings.TrimSpace(n.SubmittedByEmail) != "" {
		fmt.Fprintf(&b, "Compte : %s\n", strings.TrimSpace(n.SubmittedByEmail))
	}
	fmt.Fprintf(&b, "Plan : %s (%d mois)\n", strings.ToUpper(strings.TrimSpace(n.Plan)), months)
	fmt.Fprintf(&b, "Montant : %d DZD\n", n.AmountDZD)
	if strings.TrimSpace(n.ReferenceNote) != "" {
		fmt.Fprintf(&b, "Réf. : %s\n", strings.TrimSpace(n.ReferenceNote))
	}
	fmt.Fprintf(&b, "ID reçu : %s", n.ReceiptID)
	return b.String()
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// EncodeBaridiMobCallbackData packs action + tenantUUID + receiptUUID into a 47-byte
// Telegram callback_data string (strictly under Telegram's 64-byte limit), allowing
// the webhook handler to open an RLS-scoped tenant transaction without bypassing RLS.
func EncodeBaridiMobCallbackData(action, tenantID, receiptID string) (string, error) {
	var actionByte byte
	switch action {
	case BaridiMobActionApprove:
		actionByte = 'a'
	case BaridiMobActionReject:
		actionByte = 'r'
	default:
		return "", fmt.Errorf("%w: unsupported action %q", ErrInvalidCallbackData, action)
	}

	tenantBytes, err := parseUUIDBytes(tenantID)
	if err != nil {
		return "", fmt.Errorf("%w: invalid tenant_id: %v", ErrInvalidCallbackData, err)
	}
	receiptBytes, err := parseUUIDBytes(receiptID)
	if err != nil {
		return "", fmt.Errorf("%w: invalid receipt_id: %v", ErrInvalidCallbackData, err)
	}

	var raw [33]byte
	raw[0] = actionByte
	copy(raw[1:17], tenantBytes[:])
	copy(raw[17:33], receiptBytes[:])

	return baridiMobCallbackPrefix + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// DecodeBaridiMobCallbackData unpacks a Telegram callback_data string created by EncodeBaridiMobCallbackData.
func DecodeBaridiMobCallbackData(data string) (action, tenantID, receiptID string, err error) {
	if !strings.HasPrefix(data, baridiMobCallbackPrefix) {
		return "", "", "", fmt.Errorf("%w: missing prefix", ErrInvalidCallbackData)
	}
	encoded := strings.TrimPrefix(data, baridiMobCallbackPrefix)
	raw, decErr := base64.RawURLEncoding.DecodeString(encoded)
	if decErr != nil || len(raw) != 33 {
		return "", "", "", fmt.Errorf("%w: invalid payload length", ErrInvalidCallbackData)
	}

	switch raw[0] {
	case 'a':
		action = BaridiMobActionApprove
	case 'r':
		action = BaridiMobActionReject
	default:
		return "", "", "", fmt.Errorf("%w: unknown action byte", ErrInvalidCallbackData)
	}

	tenantID = formatUUIDBytes(raw[1:17])
	receiptID = formatUUIDBytes(raw[17:33])
	return action, tenantID, receiptID, nil
}

func parseUUIDBytes(raw string) ([16]byte, error) {
	var out [16]byte
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return out, errors.New("must be a canonical 36-character UUID")
	}
	hexStr := s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36]
	decoded, err := hex.DecodeString(hexStr)
	if err != nil || len(decoded) != 16 {
		return out, errors.New("invalid UUID hex")
	}
	copy(out[:], decoded)
	return out, nil
}

func formatUUIDBytes(b []byte) string {
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
