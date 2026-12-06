package integrations

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/data"
	"storestore/internal/crypto"
	"storestore/internal/db"
	"storestore/internal/middleware"
	"storestore/internal/tracking"
	"storestore/internal/worker"
)

const (
	// OutboxEventGSheetsAppendOrder is the outbox event_type for syncing a new COD order to Google Sheets.
	OutboxEventGSheetsAppendOrder = "gsheets.append_order"

	// DefaultGSheetsBaseURL is the Google Sheets API v4 base URL.
	DefaultGSheetsBaseURL = "https://sheets.googleapis.com/v4"

	// DefaultGSheetsTimeout bounds outbound HTTP requests to Google Sheets API.
	DefaultGSheetsTimeout = 10 * time.Second

	// DefaultGSheetsSheetName is the fallback worksheet tab name.
	DefaultGSheetsSheetName = "Orders"

	// CSVFormatZRExpress exports orders formatted for ZR Express bulk import.
	CSVFormatZRExpress = "zr_express"

	// CSVFormatMaystro exports orders formatted for Maystro Delivery bulk import.
	CSVFormatMaystro = "maystro"

	// DefaultExportLimit caps a single CSV export request to protect low-memory hosts.
	DefaultExportLimit = 10000

	maxGSheetsResponseBytes = 16 << 10 // 16 KiB
)

var (
	// ErrGSheetsOrderNotFound is returned when the order to append does not exist for the tenant.
	ErrGSheetsOrderNotFound = errors.New("order not found for google sheets sync")

	utf8BOM = []byte{0xEF, 0xBB, 0xBF}
)

// GSheetsOutboxPayload is stored in outbox_events.payload for gsheets.append_order events.
type GSheetsOutboxPayload struct {
	OrderID string `json:"order_id"`
	StoreID string `json:"store_id,omitempty"`
}

// GSheetsStoreConfig holds decrypted Google Sheets settings for a seller store.
type GSheetsStoreConfig struct {
	StoreID       string
	SpreadsheetID string
	SheetName     string
	AccessToken   string
}

// ExportOrder holds the full order fields needed for Google Sheets sync and carrier CSV exports.
type ExportOrder struct {
	ID                 string
	TenantID           string
	StoreID            string
	OrderNumber        string
	Status             string
	CustomerName       string
	CustomerPhone      string
	WilayaCode         int16
	Commune            string
	Address            string
	DeliveryType       string
	Items              []OrderLineItem
	SubtotalDZD        int64
	ShippingDZD        int64
	DiscountDZD        int64
	TotalDZD           int64
	Notes              string
	YalidineTrackingID string
	CreatedAt          time.Time
}

// GSheetsAppender is satisfied by *GSheetsClient and test doubles.
type GSheetsAppender interface {
	AppendOrderRow(ctx context.Context, cfg GSheetsStoreConfig, order ExportOrder) error
}

// GSheetsStore abstracts RLS-scoped DB loading for Google Sheets outbox events.
type GSheetsStore interface {
	LoadOrderAndGSheetsConfig(ctx context.Context, tenantID, orderID string) (ExportOrder, GSheetsStoreConfig, error)
}

// GSheetsClientConfig configures GSheetsClient.
type GSheetsClientConfig struct {
	BaseURL    string
	HTTPClient *http.Client
	Timeout    time.Duration
}

// GSheetsClient appends order rows to a seller's Google Sheet using the Google Sheets API v4
// over standard net/http (zero external SDK dependencies).
type GSheetsClient struct {
	baseURL    string
	httpClient *http.Client
	timeout    time.Duration
}

// NewGSheetsClient constructs a GSheetsClient with explicit timeouts and bounded transport.
func NewGSheetsClient(cfg GSheetsClientConfig) *GSheetsClient {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultGSheetsBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultGSheetsTimeout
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
	return &GSheetsClient{
		baseURL:    baseURL,
		httpClient: httpClient,
		timeout:    timeout,
	}
}

type gsheetsValueRange struct {
	MajorDimension string  `json:"majorDimension"`
	Values         [][]any `json:"values"`
}

// AppendOrderRow appends a single sanitized order row to the seller's Google Sheet.
func (c *GSheetsClient) AppendOrderRow(ctx context.Context, cfg GSheetsStoreConfig, order ExportOrder) error {
	spreadsheetID := strings.TrimSpace(cfg.SpreadsheetID)
	accessToken := strings.TrimSpace(cfg.AccessToken)
	if spreadsheetID == "" || accessToken == "" {
		return nil
	}

	sheetName := strings.TrimSpace(cfg.SheetName)
	if sheetName == "" {
		sheetName = DefaultGSheetsSheetName
	}

	row := BuildGSheetsOrderRow(order)
	bodyBytes, err := json.Marshal(gsheetsValueRange{
		MajorDimension: "ROWS",
		Values:         [][]any{row},
	})
	if err != nil {
		return &tracking.PermanentError{Err: fmt.Errorf("marshal gsheets append payload: %w", err)}
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	// Quote sheet name safely for A1 notation (escape single quotes by doubling them).
	escapedSheet := strings.ReplaceAll(sheetName, "'", "''")
	a1Range := fmt.Sprintf("'%s'!A:P", escapedSheet)
	endpoint := fmt.Sprintf(
		"%s/spreadsheets/%s/values/%s:append?valueInputOption=USER_ENTERED&insertDataOption=INSERT_ROWS",
		c.baseURL,
		url.PathEscape(spreadsheetID),
		url.PathEscape(a1Range),
	)

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return &tracking.PermanentError{Err: fmt.Errorf("create gsheets http request: %w", err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("gsheets append request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxGSheetsResponseBytes))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	apiErr := fmt.Errorf("gsheets api returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	// Retry on 408, 429, and 5xx; treat other 4xx (invalid token, missing sheet, forbidden) as permanent.
	if resp.StatusCode >= 400 && resp.StatusCode < 500 &&
		resp.StatusCode != http.StatusTooManyRequests &&
		resp.StatusCode != http.StatusRequestTimeout {
		return &tracking.PermanentError{Err: apiErr}
	}
	return apiErr
}

// BuildGSheetsOrderRow formats an order into the 16-column row appended to Google Sheets.
func BuildGSheetsOrderRow(order ExportOrder) []any {
	wilayaName := wilayaNameFR(order.WilayaCode)
	deliveryLabel := "Domicile"
	if strings.EqualFold(strings.TrimSpace(order.DeliveryType), "stop_desk") {
		deliveryLabel = "Stop Desk"
	}

	return []any{
		order.CreatedAt.UTC().Format(time.RFC3339),
		sanitizeSpreadsheetCell(order.OrderNumber),
		sanitizeSpreadsheetCell(order.Status),
		sanitizeSpreadsheetCell(order.CustomerName),
		sanitizeSpreadsheetCell(order.CustomerPhone),
		order.WilayaCode,
		sanitizeSpreadsheetCell(wilayaName),
		sanitizeSpreadsheetCell(order.Commune),
		sanitizeSpreadsheetCell(order.Address),
		deliveryLabel,
		sanitizeSpreadsheetCell(formatOrderProducts(order.Items)),
		order.SubtotalDZD,
		order.ShippingDZD,
		order.TotalDZD,
		sanitizeSpreadsheetCell(order.Notes),
		sanitizeSpreadsheetCell(order.YalidineTrackingID),
	}
}

// GSheetsIdempotencyKey returns the deterministic outbox idempotency key for syncing an order to Google Sheets.
func GSheetsIdempotencyKey(orderID string) string {
	return OutboxEventGSheetsAppendOrder + ":" + strings.TrimSpace(orderID)
}

// PGXGSheetsStore implements GSheetsStore using PostgreSQL RLS transactions and AES-256-GCM decryption.
type PGXGSheetsStore struct {
	pool   *pgxpool.Pool
	cipher *crypto.Cipher
}

// NewPGXGSheetsStore creates a PostgreSQL + AES-256-GCM GSheetsStore.
func NewPGXGSheetsStore(pool *pgxpool.Pool, cipher *crypto.Cipher) *PGXGSheetsStore {
	return &PGXGSheetsStore{
		pool:   pool,
		cipher: cipher,
	}
}

// LoadOrderAndGSheetsConfig loads the order and the store's decrypted Google Sheets credentials
// inside a single read-only RLS-scoped tenant transaction.
func (s *PGXGSheetsStore) LoadOrderAndGSheetsConfig(
	ctx context.Context,
	tenantID, orderID string,
) (ExportOrder, GSheetsStoreConfig, error) {
	if s == nil || s.pool == nil {
		return ExportOrder{}, GSheetsStoreConfig{}, errors.New("gsheets store pool is nil")
	}

	var (
		order         ExportOrder
		cfg           GSheetsStoreConfig
		itemsRaw      []byte
		notes         *string
		trackingID    *string
		spreadsheetID *string
		sheetName     *string
		tokenEnc      []byte
	)

	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT
				o.id::text,
				o.tenant_id::text,
				o.store_id::text,
				o.order_number,
				o.status,
				o.customer_name,
				o.customer_phone,
				o.wilaya_code,
				o.commune,
				o.address,
				o.delivery_type,
				o.items,
				o.subtotal_dzd,
				o.shipping_dzd,
				o.discount_dzd,
				o.total_dzd,
				o.notes,
				o.yalidine_tracking_id,
				o.created_at,
				st.gsheets_spreadsheet_id,
				st.gsheets_sheet_name,
				st.gsheets_access_token_enc
			FROM orders o
			INNER JOIN stores st
				ON st.tenant_id = o.tenant_id AND st.id = o.store_id
			WHERE o.tenant_id = $1 AND o.id = $2
		`, tenantID, orderID).Scan(
			&order.ID,
			&order.TenantID,
			&order.StoreID,
			&order.OrderNumber,
			&order.Status,
			&order.CustomerName,
			&order.CustomerPhone,
			&order.WilayaCode,
			&order.Commune,
			&order.Address,
			&order.DeliveryType,
			&itemsRaw,
			&order.SubtotalDZD,
			&order.ShippingDZD,
			&order.DiscountDZD,
			&order.TotalDZD,
			&notes,
			&trackingID,
			&order.CreatedAt,
			&spreadsheetID,
			&sheetName,
			&tokenEnc,
		)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ExportOrder{}, GSheetsStoreConfig{}, &tracking.PermanentError{Err: ErrGSheetsOrderNotFound}
		}
		return ExportOrder{}, GSheetsStoreConfig{}, fmt.Errorf("load order and gsheets config: %w", err)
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

	cfg.StoreID = order.StoreID
	if spreadsheetID != nil {
		cfg.SpreadsheetID = strings.TrimSpace(*spreadsheetID)
	}
	if sheetName != nil && strings.TrimSpace(*sheetName) != "" {
		cfg.SheetName = strings.TrimSpace(*sheetName)
	} else {
		cfg.SheetName = DefaultGSheetsSheetName
	}

	if len(tokenEnc) > 0 && cfg.SpreadsheetID != "" {
		if s.cipher == nil {
			return ExportOrder{}, GSheetsStoreConfig{}, &tracking.PermanentError{
				Err: errors.New("aes-256-gcm cipher is not configured"),
			}
		}
		tok, err := s.cipher.DecryptToken(tenantID, crypto.ProviderGoogleSheets, tokenEnc)
		if err != nil {
			return ExportOrder{}, GSheetsStoreConfig{}, &tracking.PermanentError{
				Err: fmt.Errorf("decrypt gsheets access token: %w", err),
			}
		}
		cfg.AccessToken = tok
	}

	return order, cfg, nil
}

// NewGSheetsOutboxHandler builds a worker.EventHandler that appends newly created COD orders
// to the seller's configured Google Sheet asynchronously.
func NewGSheetsOutboxHandler(
	store GSheetsStore,
	client GSheetsAppender,
	logger *slog.Logger,
) worker.EventHandler {
	if logger == nil {
		logger = slog.Default()
	}

	return func(ctx context.Context, ev worker.OutboxEvent) error {
		if store == nil || client == nil {
			return &tracking.PermanentError{Err: errors.New("gsheets handler dependencies are not configured")}
		}

		var payload GSheetsOutboxPayload
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			return &tracking.PermanentError{Err: fmt.Errorf("unmarshal gsheets payload: %w", err)}
		}
		orderID := strings.TrimSpace(payload.OrderID)
		if orderID == "" {
			orderID = strings.TrimSpace(ev.AggregateID)
		}
		if orderID == "" {
			return &tracking.PermanentError{Err: errors.New("gsheets outbox event missing order_id")}
		}

		order, cfg, err := store.LoadOrderAndGSheetsConfig(ctx, ev.TenantID, orderID)
		if err != nil {
			return err
		}

		if cfg.SpreadsheetID == "" || cfg.AccessToken == "" {
			logger.DebugContext(ctx, "skipping gsheets sync; store has no google sheets configured",
				slog.String("event_id", ev.ID),
				slog.String("tenant_id", ev.TenantID),
				slog.String("store_id", order.StoreID),
			)
			return nil
		}

		if err := client.AppendOrderRow(ctx, cfg, order); err != nil {
			return err
		}

		logger.InfoContext(ctx, "appended order row to google sheets via outbox",
			slog.String("event_id", ev.ID),
			slog.String("tenant_id", ev.TenantID),
			slog.String("order_id", order.ID),
			slog.String("order_number", order.OrderNumber),
		)
		return nil
	}
}

// ExportOrdersFilter scopes the CSV export query for a single tenant.
type ExportOrdersFilter struct {
	TenantID string
	StoreID  string
	Status   string
	From     *time.Time
	To       *time.Time
	Limit    int
}

// OrdersExportStore streams tenant-scoped orders without buffering the entire dataset in memory.
type OrdersExportStore interface {
	StreamOrders(ctx context.Context, filter ExportOrdersFilter, onOrder func(ExportOrder) error) error
}

// PGXOrdersExportStore implements OrdersExportStore over PostgreSQL with strict RLS isolation.
type PGXOrdersExportStore struct {
	pool *pgxpool.Pool
}

// NewPGXOrdersExportStore creates a PostgreSQL-backed OrdersExportStore.
func NewPGXOrdersExportStore(pool *pgxpool.Pool) *PGXOrdersExportStore {
	return &PGXOrdersExportStore{pool: pool}
}

// StreamOrders queries orders inside an RLS-scoped read-only transaction and streams each row to onOrder.
func (s *PGXOrdersExportStore) StreamOrders(
	ctx context.Context,
	filter ExportOrdersFilter,
	onOrder func(ExportOrder) error,
) error {
	if s == nil || s.pool == nil {
		return errors.New("orders export store pool is nil")
	}
	limit := filter.Limit
	if limit <= 0 || limit > DefaultExportLimit {
		limit = DefaultExportLimit
	}

	return db.WithReadOnlyTenantTx(ctx, s.pool, filter.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		var (
			storeArg  any
			statusArg any
			fromArg   any
			toArg     any
		)
		if filter.StoreID != "" {
			storeArg = filter.StoreID
		}
		if filter.Status != "" {
			statusArg = filter.Status
		}
		if filter.From != nil {
			fromArg = *filter.From
		}
		if filter.To != nil {
			toArg = *filter.To
		}

		rows, err := tx.Query(ctx, `
			SELECT
				id::text,
				tenant_id::text,
				store_id::text,
				order_number,
				status,
				customer_name,
				customer_phone,
				wilaya_code,
				commune,
				address,
				delivery_type,
				items,
				subtotal_dzd,
				shipping_dzd,
				discount_dzd,
				total_dzd,
				notes,
				yalidine_tracking_id,
				created_at
			FROM orders
			WHERE tenant_id = $1
			  AND ($2::uuid IS NULL OR store_id = $2::uuid)
			  AND ($3::text IS NULL OR status = $3::text)
			  AND ($4::timestamptz IS NULL OR created_at >= $4::timestamptz)
			  AND ($5::timestamptz IS NULL OR created_at <= $5::timestamptz)
			ORDER BY created_at DESC
			LIMIT $6
		`, filter.TenantID, storeArg, statusArg, fromArg, toArg, limit)
		if err != nil {
			return fmt.Errorf("query orders for csv export: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var (
				ord        ExportOrder
				itemsRaw   []byte
				notes      *string
				trackingID *string
			)
			if err := rows.Scan(
				&ord.ID,
				&ord.TenantID,
				&ord.StoreID,
				&ord.OrderNumber,
				&ord.Status,
				&ord.CustomerName,
				&ord.CustomerPhone,
				&ord.WilayaCode,
				&ord.Commune,
				&ord.Address,
				&ord.DeliveryType,
				&itemsRaw,
				&ord.SubtotalDZD,
				&ord.ShippingDZD,
				&ord.DiscountDZD,
				&ord.TotalDZD,
				&notes,
				&trackingID,
				&ord.CreatedAt,
			); err != nil {
				return fmt.Errorf("scan order for csv export: %w", err)
			}
			if notes != nil {
				ord.Notes = *notes
			}
			if trackingID != nil {
				ord.YalidineTrackingID = strings.TrimSpace(*trackingID)
			}
			if len(itemsRaw) > 0 {
				_ = json.Unmarshal(itemsRaw, &ord.Items)
			}
			if err := onOrder(ord); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate orders for csv export: %w", err)
		}
		return nil
	})
}

// OrdersCSVExportHandler serves GET /api/v1/orders/export.csv compatible with ZR Express and Maystro.
type OrdersCSVExportHandler struct {
	store  OrdersExportStore
	logger *slog.Logger
	now    func() time.Time
}

// NewOrdersCSVExportHandler constructs an OrdersCSVExportHandler.
func NewOrdersCSVExportHandler(store OrdersExportStore, logger *slog.Logger) *OrdersCSVExportHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &OrdersCSVExportHandler{
		store:  store,
		logger: logger,
		now:    time.Now,
	}
}

// Mount registers GET /api/v1/orders/export.csv on an authenticated chi router.
func (h *OrdersCSVExportHandler) Mount(r chi.Router) {
	r.Get("/api/v1/orders/export.csv", h.HandleExportCSV)
}

// HandleExportCSV streams tenant orders as a UTF-8 BOM CSV formatted for ZR Express or Maystro.
func (h *OrdersCSVExportHandler) HandleExportCSV(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeExportJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if h.store == nil {
		writeExportJSONError(w, http.StatusInternalServerError, "export store unavailable")
		return
	}

	format, err := normalizeCSVFormat(r.URL.Query().Get("format"))
	if err != nil {
		writeExportJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if status != "" && !isValidOrderStatus(status) {
		writeExportJSONError(w, http.StatusBadRequest, "invalid status filter")
		return
	}

	fromTime, err := parseOptionalDateFilter(r.URL.Query().Get("from"), false)
	if err != nil {
		writeExportJSONError(w, http.StatusBadRequest, "invalid from date (use YYYY-MM-DD or RFC3339)")
		return
	}
	toTime, err := parseOptionalDateFilter(r.URL.Query().Get("to"), true)
	if err != nil {
		writeExportJSONError(w, http.StatusBadRequest, "invalid to date (use YYYY-MM-DD or RFC3339)")
		return
	}

	filter := ExportOrdersFilter{
		TenantID: claims.TenantID,
		StoreID:  strings.TrimSpace(r.URL.Query().Get("store_id")),
		Status:   status,
		From:     fromTime,
		To:       toTime,
		Limit:    DefaultExportLimit,
	}

	filename := fmt.Sprintf("orders-%s-%s.csv", format, h.now().UTC().Format("20060102"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	// Write UTF-8 BOM so Excel and carrier portals decode Arabic & French accents properly.
	_, _ = w.Write(utf8BOM)

	cw := csv.NewWriter(w)
	if err := cw.Write(csvHeadersForFormat(format)); err != nil {
		h.logger.ErrorContext(r.Context(), "failed writing csv header", slog.String("error", err.Error()))
		return
	}

	if err := h.store.StreamOrders(r.Context(), filter, func(order ExportOrder) error {
		return cw.Write(FormatOrderCSVRow(format, order))
	}); err != nil {
		h.logger.ErrorContext(r.Context(), "failed streaming orders csv export",
			slog.String("tenant_id", claims.TenantID),
			slog.String("format", format),
			slog.String("error", err.Error()),
		)
	}

	cw.Flush()
	if err := cw.Error(); err != nil {
		h.logger.ErrorContext(r.Context(), "csv writer flush error", slog.String("error", err.Error()))
	}
}

// FormatOrderCSVRow converts a single order into a CSV row compatible with ZR Express or Maystro.
func FormatOrderCSVRow(format string, order ExportOrder) []string {
	totalQty := totalOrderQuantity(order.Items)
	productSummary := formatOrderProducts(order.Items)
	address := strings.TrimSpace(order.Address)
	if address == "" {
		address = strings.TrimSpace(order.Commune)
	}
	isStopDesk := strings.EqualFold(strings.TrimSpace(order.DeliveryType), "stop_desk")

	switch format {
	case CSVFormatMaystro:
		deliveryType := "home"
		if isStopDesk {
			deliveryType = "stop_desk"
		}
		return []string{
			sanitizeSpreadsheetCell(order.OrderNumber),
			sanitizeSpreadsheetCell(order.CustomerName),
			sanitizeSpreadsheetCell(order.CustomerPhone),
			strconv.Itoa(int(order.WilayaCode)),
			sanitizeSpreadsheetCell(order.Commune),
			sanitizeSpreadsheetCell(address),
			sanitizeSpreadsheetCell(productSummary),
			strconv.Itoa(totalQty),
			strconv.FormatInt(order.TotalDZD, 10),
			deliveryType,
			sanitizeSpreadsheetCell(order.Notes),
		}

	default: // CSVFormatZRExpress
		deliveryType := "Domicile"
		if isStopDesk {
			deliveryType = "Stop Desk"
		}
		return []string{
			sanitizeSpreadsheetCell(order.OrderNumber),
			sanitizeSpreadsheetCell(order.CustomerName),
			sanitizeSpreadsheetCell(order.CustomerPhone),
			"", // Telephone 2 (optional in ZR Express template)
			fmt.Sprintf("%02d - %s", order.WilayaCode, wilayaNameFR(order.WilayaCode)),
			sanitizeSpreadsheetCell(order.Commune),
			sanitizeSpreadsheetCell(address),
			sanitizeSpreadsheetCell(productSummary),
			strconv.Itoa(totalQty),
			strconv.FormatInt(order.TotalDZD, 10),
			deliveryType,
			sanitizeSpreadsheetCell(order.Notes),
		}
	}
}

func csvHeadersForFormat(format string) []string {
	if format == CSVFormatMaystro {
		return []string{
			"external_id",
			"customer_name",
			"customer_phone",
			"wilaya",
			"commune",
			"destination_text",
			"product_name",
			"quantity",
			"product_price",
			"delivery_type",
			"note_to_driver",
		}
	}
	return []string{
		"Reference",
		"Nom Complet",
		"Telephone",
		"Telephone 2",
		"Wilaya",
		"Commune",
		"Adresse",
		"Produit",
		"Quantite",
		"Total",
		"Type Livraison",
		"Remarque",
	}
}

func normalizeCSVFormat(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "zr_express", "zrexpress", "zr":
		return CSVFormatZRExpress, nil
	case "maystro", "maystro_delivery":
		return CSVFormatMaystro, nil
	default:
		return "", fmt.Errorf("unsupported export format %q (expected zr_express or maystro)", raw)
	}
}

func isValidOrderStatus(status string) bool {
	switch status {
	case "new", "confirmed", "shipped", "delivered", "returned", "cancelled", "fake":
		return true
	default:
		return false
	}
}

func parseOptionalDateFilter(raw string, endOfDay bool) (*time.Time, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		if endOfDay {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		u := t.UTC()
		return &u, nil
	}
	return nil, errors.New("invalid date format")
}

func totalOrderQuantity(items []OrderLineItem) int {
	total := 0
	for _, it := range items {
		if it.Quantity > 0 {
			total += it.Quantity
		} else {
			total++
		}
	}
	if total <= 0 {
		return 1
	}
	return total
}

func wilayaNameFR(code int16) string {
	if w, ok := data.LookupWilaya(code); ok {
		return w.NameFR
	}
	return strconv.Itoa(int(code))
}

// sanitizeSpreadsheetCell mitigates CSV/Google Sheets formula injection by prefixing
// values that begin with '=', '+', '-', '@', tab, or carriage return with a single quote.
func sanitizeSpreadsheetCell(s string) string {
	cleaned := strings.TrimSpace(s)
	if cleaned == "" {
		return ""
	}
	switch cleaned[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + cleaned
	default:
		return cleaned
	}
}

func writeExportJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
