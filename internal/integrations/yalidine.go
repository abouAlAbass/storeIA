package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/data"
	"storestore/internal/crypto"
	"storestore/internal/db"
	"storestore/internal/tracking"
	"storestore/internal/worker"
)

const (
	// OutboxEventYalidineCreateParcel is the outbox event_type for 1-click Yalidine parcel creation.
	OutboxEventYalidineCreateParcel = "yalidine.create_parcel"

	// DefaultYalidineBaseURL is the Yalidine v1 REST API base URL.
	DefaultYalidineBaseURL = "https://api.yalidine.app/v1"

	// DefaultYalidineTimeout bounds outbound HTTP requests to Yalidine.
	DefaultYalidineTimeout = 15 * time.Second

	// defaultYalidineFromWilayaCode falls back to Alger (16) when a store has not set a departure wilaya.
	defaultYalidineFromWilayaCode int16 = 16

	maxYalidineResponseBytes = 32 << 10 // 32 KiB
)

var (
	// ErrYalidineOrderNotFound is returned when the target order does not exist for the tenant.
	ErrYalidineOrderNotFound = errors.New("order not found for yalidine parcel creation")

	// ErrYalidineAlreadyShipped is returned when an order already has a Yalidine tracking ID.
	ErrYalidineAlreadyShipped = errors.New("order already has a yalidine tracking id")

	// ErrYalidineNotConfigured is returned when the store has no encrypted Yalidine API credentials.
	ErrYalidineNotConfigured = errors.New("store yalidine credentials not configured")
)

// YalidineOutboxPayload is stored in outbox_events.payload for yalidine.create_parcel events.
type YalidineOutboxPayload struct {
	OrderID    string `json:"order_id"`
	StoreID    string `json:"store_id,omitempty"`
	StopDeskID int    `json:"stopdesk_id,omitempty"`
}

// YalidineCredentials holds the decrypted Yalidine API credentials and departure wilaya for a store.
type YalidineCredentials struct {
	StoreID      string
	APIID        string
	APIToken     string
	FromWilayaID int16
}

// OrderLineItem represents one item stored in orders.items JSONB.
type OrderLineItem struct {
	PackID       string `json:"pack_id,omitempty"`
	Label        string `json:"label"`
	Variant      string `json:"variant,omitempty"`
	Quantity     int    `json:"quantity"`
	UnitPriceDZD int64  `json:"unit_price_dzd"`
	LineTotalDZD int64  `json:"line_total_dzd"`
}

// YalidineOrderRecord holds the order fields needed to create a Yalidine parcel.
type YalidineOrderRecord struct {
	ID                 string
	TenantID           string
	StoreID            string
	OrderNumber        string
	CustomerName       string
	CustomerPhone      string
	WilayaCode         int16
	Commune            string
	Address            string
	DeliveryType       string
	Items              []OrderLineItem
	TotalDZD           int64
	Notes              string
	YalidineTrackingID string
}

// YalidineParcelRequest matches the Yalidine POST /v1/parcels/ request object schema.
type YalidineParcelRequest struct {
	OrderID        string `json:"order_id"`
	FromWilayaName string `json:"from_wilaya_name"`
	FirstName      string `json:"firstname"`
	FamilyName     string `json:"familyname"`
	ContactPhone   string `json:"contact_phone"`
	Address        string `json:"address"`
	ToCommuneName  string `json:"to_commune_name"`
	ToWilayaName   string `json:"to_wilaya_name"`
	ProductList    string `json:"product_list"`
	Price          int64  `json:"price"`
	DoInsurance    bool   `json:"do_insurance"`
	DeclaredValue  int64  `json:"declared_value"`
	FreeShipping   bool   `json:"freeshipping"`
	IsStopDesk     bool   `json:"is_stopdesk"`
	StopDeskID     int    `json:"stopdesk_id,omitempty"`
	HasExchange    bool   `json:"has_exchange"`
}

// YalidineParcelResult captures the tracking ID and label URL returned by Yalidine.
type YalidineParcelResult struct {
	TrackingID string `json:"tracking"`
	LabelURL   string `json:"label,omitempty"`
	ImportID   int64  `json:"import_id,omitempty"`
}

type yalidineParcelAPIItem struct {
	Success  bool   `json:"success"`
	Tracking string `json:"tracking"`
	Label    string `json:"label"`
	ImportID int64  `json:"import_id"`
	Message  string `json:"message"`
}

// YalidineParcelCreator is satisfied by *YalidineClient and test doubles.
type YalidineParcelCreator interface {
	CreateParcel(ctx context.Context, creds YalidineCredentials, req YalidineParcelRequest, idempotencyKey string) (YalidineParcelResult, error)
}

// YalidineStore abstracts RLS-scoped DB operations for Yalidine outbox processing.
type YalidineStore interface {
	LoadOrderAndCredentials(ctx context.Context, tenantID, orderID string) (YalidineOrderRecord, YalidineCredentials, error)
	SaveTrackingID(ctx context.Context, tenantID, orderID, trackingID string) error
}

// YalidineClientConfig configures YalidineClient.
type YalidineClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Timeout    time.Duration
}

// YalidineClient sends 1-click parcel creation requests to Yalidine API v1.
type YalidineClient struct {
	baseURL    string
	httpClient *http.Client
	timeout    time.Duration
}

// NewYalidineClient constructs a YalidineClient with explicit timeouts and bounded transport.
func NewYalidineClient(cfg YalidineClientConfig) *YalidineClient {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultYalidineBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultYalidineTimeout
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
	return &YalidineClient{
		baseURL:    baseURL,
		httpClient: httpClient,
		timeout:    timeout,
	}
}

// CreateParcel calls POST /v1/parcels/ with an explicit context.WithTimeout and Idempotency-Key.
// 4xx client/auth/validation errors (except 408 and 429) are wrapped as *tracking.PermanentError
// so the outbox worker marks them dead instead of retrying indefinitely.
func (c *YalidineClient) CreateParcel(
	ctx context.Context,
	creds YalidineCredentials,
	parcel YalidineParcelRequest,
	idempotencyKey string,
) (YalidineParcelResult, error) {
	apiID := strings.TrimSpace(creds.APIID)
	apiToken := strings.TrimSpace(creds.APIToken)
	if apiID == "" || apiToken == "" {
		return YalidineParcelResult{}, &tracking.PermanentError{Err: ErrYalidineNotConfigured}
	}
	if strings.TrimSpace(parcel.OrderID) == "" {
		return YalidineParcelResult{}, &tracking.PermanentError{Err: errors.New("yalidine parcel order_id is required")}
	}

	rawBody, err := json.Marshal([]YalidineParcelRequest{parcel})
	if err != nil {
		return YalidineParcelResult{}, &tracking.PermanentError{Err: fmt.Errorf("marshal yalidine parcel request: %w", err)}
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	endpoint := c.baseURL + "/parcels/"
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return YalidineParcelResult{}, &tracking.PermanentError{Err: fmt.Errorf("create yalidine http request: %w", err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("X-API-ID", apiID)
	httpReq.Header.Set("X-API-TOKEN", apiToken)
	if key := strings.TrimSpace(idempotencyKey); key != "" {
		httpReq.Header.Set("Idempotency-Key", key)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return YalidineParcelResult{}, fmt.Errorf("yalidine request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxYalidineResponseBytes))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := fmt.Errorf("yalidine returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		// Retry on 408 Request Timeout, 429 Too Many Requests, and 5xx server errors; treat other 4xx as permanent.
		if resp.StatusCode >= 400 && resp.StatusCode < 500 &&
			resp.StatusCode != http.StatusTooManyRequests &&
			resp.StatusCode != http.StatusRequestTimeout {
			return YalidineParcelResult{}, &tracking.PermanentError{Err: apiErr}
		}
		return YalidineParcelResult{}, apiErr
	}

	var parsed map[string]yalidineParcelAPIItem
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return YalidineParcelResult{}, fmt.Errorf("decode yalidine response: %w", err)
	}

	item, ok := parsed[parcel.OrderID]
	if !ok {
		// Fallback if Yalidine keyed by a normalized variant of order_id.
		for _, v := range parsed {
			item = v
			ok = true
			break
		}
	}
	if !ok {
		return YalidineParcelResult{}, fmt.Errorf("yalidine response missing entry for order %s", parcel.OrderID)
	}
	if !item.Success {
		msg := strings.TrimSpace(item.Message)
		if msg == "" {
			msg = "parcel creation rejected by yalidine"
		}
		return YalidineParcelResult{}, &tracking.PermanentError{
			Err: fmt.Errorf("yalidine rejected order %s: %s", parcel.OrderID, msg),
		}
	}
	trackingID := strings.TrimSpace(item.Tracking)
	if trackingID == "" {
		return YalidineParcelResult{}, fmt.Errorf("yalidine succeeded without tracking id for order %s", parcel.OrderID)
	}

	return YalidineParcelResult{
		TrackingID: trackingID,
		LabelURL:   strings.TrimSpace(item.Label),
		ImportID:   item.ImportID,
	}, nil
}

// YalidineIdempotencyKey builds the deterministic outbox idempotency key for an order's parcel creation.
func YalidineIdempotencyKey(orderID string) string {
	return OutboxEventYalidineCreateParcel + ":" + strings.TrimSpace(orderID)
}

// EnqueueYalidineParcel enqueues a 1-click Yalidine parcel creation job in outbox_events
// inside an RLS-scoped tenant transaction. It is safe to call repeatedly for the same order
// thanks to the unique (tenant_id, idempotency_key) constraint.
func EnqueueYalidineParcel(
	ctx context.Context,
	pool *pgxpool.Pool,
	tenantID, orderID string,
	stopDeskID int,
) (string, error) {
	if pool == nil {
		return "", errors.New("database pool is nil")
	}
	tid := strings.TrimSpace(tenantID)
	oid := strings.TrimSpace(orderID)
	if tid == "" || oid == "" {
		return "", errors.New("tenant_id and order_id are required")
	}

	idempotencyKey := YalidineIdempotencyKey(oid)

	err := db.WithTenantTx(ctx, pool, tid, func(ctx context.Context, tx pgx.Tx) error {
		var (
			storeID    string
			trackingID *string
		)
		err := tx.QueryRow(ctx, `
			SELECT store_id::text, yalidine_tracking_id
			FROM orders
			WHERE tenant_id = $1 AND id = $2
		`, tid, oid).Scan(&storeID, &trackingID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrYalidineOrderNotFound
			}
			return fmt.Errorf("load order for yalidine enqueue: %w", err)
		}
		if trackingID != nil && strings.TrimSpace(*trackingID) != "" {
			return ErrYalidineAlreadyShipped
		}

		payloadBytes, err := json.Marshal(YalidineOutboxPayload{
			OrderID:    oid,
			StoreID:    storeID,
			StopDeskID: stopDeskID,
		})
		if err != nil {
			return fmt.Errorf("marshal yalidine outbox payload: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO outbox_events (tenant_id, aggregate_type, aggregate_id, event_type, idempotency_key, payload)
			VALUES ($1, 'order', $2, $3, $4, $5)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
		`, tid, oid, OutboxEventYalidineCreateParcel, idempotencyKey, payloadBytes); err != nil {
			return fmt.Errorf("insert yalidine outbox event: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}

	return idempotencyKey, nil
}

// PGXYalidineStore implements YalidineStore using PostgreSQL RLS transactions and AES-256-GCM decryption.
type PGXYalidineStore struct {
	pool   *pgxpool.Pool
	cipher *crypto.Cipher
}

// NewPGXYalidineStore constructs a PostgreSQL + AES-256-GCM YalidineStore.
func NewPGXYalidineStore(pool *pgxpool.Pool, cipher *crypto.Cipher) *PGXYalidineStore {
	return &PGXYalidineStore{
		pool:   pool,
		cipher: cipher,
	}
}

// LoadOrderAndCredentials fetches the order and decrypts the store's Yalidine API secrets
// inside a single read-only RLS-scoped tenant transaction.
func (s *PGXYalidineStore) LoadOrderAndCredentials(
	ctx context.Context,
	tenantID, orderID string,
) (YalidineOrderRecord, YalidineCredentials, error) {
	if s == nil || s.pool == nil {
		return YalidineOrderRecord{}, YalidineCredentials{}, errors.New("yalidine store pool is nil")
	}

	var (
		order            YalidineOrderRecord
		creds            YalidineCredentials
		itemsRaw         []byte
		notes            *string
		trackingID       *string
		apiIDEnc         []byte
		apiTokenEnc      []byte
		fromWilayaID     *int16
	)

	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT
				o.id::text,
				o.tenant_id::text,
				o.store_id::text,
				o.order_number,
				o.customer_name,
				o.customer_phone,
				o.wilaya_code,
				o.commune,
				o.address,
				o.delivery_type,
				o.items,
				o.total_dzd,
				o.notes,
				o.yalidine_tracking_id,
				st.yalidine_api_id_enc,
				st.yalidine_api_token_enc,
				st.yalidine_from_wilaya_id
			FROM orders o
			INNER JOIN stores st
				ON st.tenant_id = o.tenant_id AND st.id = o.store_id
			WHERE o.tenant_id = $1 AND o.id = $2
		`, tenantID, orderID).Scan(
			&order.ID,
			&order.TenantID,
			&order.StoreID,
			&order.OrderNumber,
			&order.CustomerName,
			&order.CustomerPhone,
			&order.WilayaCode,
			&order.Commune,
			&order.Address,
			&order.DeliveryType,
			&itemsRaw,
			&order.TotalDZD,
			&notes,
			&trackingID,
			&apiIDEnc,
			&apiTokenEnc,
			&fromWilayaID,
		)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return YalidineOrderRecord{}, YalidineCredentials{}, &tracking.PermanentError{Err: ErrYalidineOrderNotFound}
		}
		return YalidineOrderRecord{}, YalidineCredentials{}, fmt.Errorf("load yalidine order and credentials: %w", err)
	}

	if notes != nil {
		order.Notes = *notes
	}
	if trackingID != nil {
		order.YalidineTrackingID = strings.TrimSpace(*trackingID)
	}
	if len(itemsRaw) > 0 {
		_ = json.Unmarshal(itemsRaw, &order.Items)
	}

	creds.StoreID = order.StoreID
	if fromWilayaID != nil && *fromWilayaID >= 1 && *fromWilayaID <= 58 {
		creds.FromWilayaID = *fromWilayaID
	} else {
		creds.FromWilayaID = defaultYalidineFromWilayaCode
	}

	if len(apiIDEnc) == 0 || len(apiTokenEnc) == 0 {
		return order, creds, nil
	}
	if s.cipher == nil {
		return YalidineOrderRecord{}, YalidineCredentials{}, &tracking.PermanentError{
			Err: errors.New("aes-256-gcm cipher is not configured"),
		}
	}

	apiID, err := s.cipher.DecryptToken(tenantID, crypto.ProviderYalidineID, apiIDEnc)
	if err != nil {
		return YalidineOrderRecord{}, YalidineCredentials{}, &tracking.PermanentError{
			Err: fmt.Errorf("decrypt yalidine api id: %w", err),
		}
	}
	apiToken, err := s.cipher.DecryptToken(tenantID, crypto.ProviderYalidineToken, apiTokenEnc)
	if err != nil {
		return YalidineOrderRecord{}, YalidineCredentials{}, &tracking.PermanentError{
			Err: fmt.Errorf("decrypt yalidine api token: %w", err),
		}
	}

	creds.APIID = apiID
	creds.APIToken = apiToken
	return order, creds, nil
}

// SaveTrackingID persists the Yalidine tracking ID and transitions the order to 'shipped'
// inside an RLS-scoped tenant transaction.
func (s *PGXYalidineStore) SaveTrackingID(ctx context.Context, tenantID, orderID, trackingID string) error {
	if s == nil || s.pool == nil {
		return errors.New("yalidine store pool is nil")
	}
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE orders
			SET yalidine_tracking_id = $3,
			    status = 'shipped'
			WHERE tenant_id = $1 AND id = $2
		`, tenantID, orderID, trackingID); err != nil {
			return fmt.Errorf("save yalidine tracking id: %w", err)
		}
		return nil
	})
}

// NewYalidineOutboxHandler returns a worker.EventHandler that processes yalidine.create_parcel
// outbox events idempotently with timeout and retry/permanent error classification.
func NewYalidineOutboxHandler(
	store YalidineStore,
	client YalidineParcelCreator,
	logger *slog.Logger,
) worker.EventHandler {
	if logger == nil {
		logger = slog.Default()
	}

	return func(ctx context.Context, ev worker.OutboxEvent) error {
		if store == nil || client == nil {
			return &tracking.PermanentError{Err: errors.New("yalidine handler dependencies are not configured")}
		}

		var payload YalidineOutboxPayload
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			return &tracking.PermanentError{Err: fmt.Errorf("unmarshal yalidine payload: %w", err)}
		}
		orderID := strings.TrimSpace(payload.OrderID)
		if orderID == "" {
			orderID = strings.TrimSpace(ev.AggregateID)
		}
		if orderID == "" {
			return &tracking.PermanentError{Err: errors.New("yalidine outbox event missing order_id")}
		}

		order, creds, err := store.LoadOrderAndCredentials(ctx, ev.TenantID, orderID)
		if err != nil {
			return err
		}

		// Idempotency guard: if a previous attempt already persisted the tracking ID, do not re-create.
		if order.YalidineTrackingID != "" {
			logger.InfoContext(ctx, "skipping yalidine parcel creation; order already has tracking id",
				slog.String("event_id", ev.ID),
				slog.String("tenant_id", ev.TenantID),
				slog.String("order_id", order.ID),
				slog.String("tracking_id", order.YalidineTrackingID),
			)
			return nil
		}

		if strings.TrimSpace(creds.APIID) == "" || strings.TrimSpace(creds.APIToken) == "" {
			return &tracking.PermanentError{Err: ErrYalidineNotConfigured}
		}

		parcelReq, err := BuildYalidineParcelRequest(order, creds.FromWilayaID, payload.StopDeskID)
		if err != nil {
			return &tracking.PermanentError{Err: err}
		}

		idemKey := strings.TrimSpace(ev.IdempotencyKey)
		if idemKey == "" {
			idemKey = YalidineIdempotencyKey(order.ID)
		}

		res, err := client.CreateParcel(ctx, creds, parcelReq, idemKey)
		if err != nil {
			return err
		}

		if err := store.SaveTrackingID(ctx, ev.TenantID, order.ID, res.TrackingID); err != nil {
			return fmt.Errorf("persist yalidine tracking id %s: %w", res.TrackingID, err)
		}

		logger.InfoContext(ctx, "created yalidine parcel via outbox",
			slog.String("event_id", ev.ID),
			slog.String("tenant_id", ev.TenantID),
			slog.String("order_id", order.ID),
			slog.String("order_number", order.OrderNumber),
			slog.String("tracking_id", res.TrackingID),
		)
		return nil
	}
}

// BuildYalidineParcelRequest maps an internal COD order into a Yalidine API v1 parcel payload.
func BuildYalidineParcelRequest(order YalidineOrderRecord, fromWilayaID int16, stopDeskID int) (YalidineParcelRequest, error) {
	if fromWilayaID < 1 || fromWilayaID > 58 {
		fromWilayaID = defaultYalidineFromWilayaCode
	}
	fromWilaya, ok := data.LookupWilaya(fromWilayaID)
	if !ok {
		return YalidineParcelRequest{}, fmt.Errorf("unknown departure wilaya code %d", fromWilayaID)
	}
	toWilaya, ok := data.LookupWilaya(order.WilayaCode)
	if !ok {
		return YalidineParcelRequest{}, fmt.Errorf("unknown destination wilaya code %d", order.WilayaCode)
	}

	firstName, familyName := splitCustomerName(order.CustomerName)
	address := strings.TrimSpace(order.Address)
	if address == "" {
		address = strings.TrimSpace(order.Commune)
	}

	isStopDesk := strings.EqualFold(strings.TrimSpace(order.DeliveryType), "stop_desk")
	req := YalidineParcelRequest{
		OrderID:        strings.TrimSpace(order.OrderNumber),
		FromWilayaName: fromWilaya.NameFR,
		FirstName:      firstName,
		FamilyName:     familyName,
		ContactPhone:   strings.TrimSpace(order.CustomerPhone),
		Address:        address,
		ToCommuneName:  strings.TrimSpace(order.Commune),
		ToWilayaName:   toWilaya.NameFR,
		ProductList:    formatOrderProducts(order.Items),
		Price:          order.TotalDZD,
		DoInsurance:    false,
		DeclaredValue:  order.TotalDZD,
		FreeShipping:   true,
		IsStopDesk:     isStopDesk,
		HasExchange:    false,
	}
	if isStopDesk && stopDeskID > 0 {
		req.StopDeskID = stopDeskID
	}
	return req, nil
}

func splitCustomerName(fullName string) (string, string) {
	parts := strings.Fields(strings.TrimSpace(fullName))
	switch len(parts) {
	case 0:
		return "Client", "Client"
	case 1:
		return parts[0], parts[0]
	default:
		return parts[0], strings.Join(parts[1:], " ")
	}
}

func formatOrderProducts(items []OrderLineItem) string {
	if len(items) == 0 {
		return "Commande COD"
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		label := strings.TrimSpace(item.Label)
		if label == "" {
			label = "Article"
		}
		if v := strings.TrimSpace(item.Variant); v != "" {
			label += " (" + v + ")"
		}
		qty := item.Quantity
		if qty <= 0 {
			qty = 1
		}
		parts = append(parts, fmt.Sprintf("%dx %s", qty, label))
	}
	return strings.Join(parts, ", ")
}
