package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/data"
	"storestore/internal/crypto"
	"storestore/internal/db"
	"storestore/internal/integrations"
	"storestore/internal/middleware"
	"storestore/internal/sdui"
	"storestore/internal/storage"
)

const (
	maxDashboardBodyBytes = sdui.MaxSchemaBytes + (32 << 10)
	maxOrdersListLimit    = 200
)

// DashboardSessionInfo is returned by GET /api/v1/auth/me.
type DashboardSessionInfo struct {
	UserID             string `json:"user_id"`
	TenantID           string `json:"tenant_id"`
	Email              string `json:"email"`
	Role               string `json:"role"`
	StoreID            string `json:"store_id,omitempty"`
	StoreName          string `json:"store_name,omitempty"`
	Subdomain          string `json:"subdomain,omitempty"`
	AICreditsRemaining int    `json:"ai_credits_remaining"`
}

// DashboardPageRecord is returned by GET/PUT /api/v1/pages/current and POST /publish.
type DashboardPageRecord struct {
	ID           string          `json:"id"`
	Slug         string          `json:"slug"`
	Title        string          `json:"title"`
	Status       string          `json:"status"`
	Version      int             `json:"version"`
	StoreName    string          `json:"store_name"`
	Subdomain    string          `json:"subdomain,omitempty"`
	CustomDomain string          `json:"custom_domain,omitempty"`
	LogoURL      string          `json:"logo_url"`
	SDUISchema   sdui.PageSchema `json:"sdui_schema"`
}

// DashboardStoreIntegrations holds safe non-secret integration flags for the Dashboard.
type DashboardStoreIntegrations struct {
	StoreID                string  `json:"store_id"`
	StoreName              string  `json:"store_name"`
	Subdomain              string  `json:"subdomain"`
	LogoURL                string  `json:"logo_url"`
	WhatsAppPhone          string  `json:"whatsapp_phone"`
	MetaPixelID            string  `json:"meta_pixel_id"`
	HasMetaCAPIToken       bool    `json:"has_meta_capi_token"`
	TikTokPixelID          string  `json:"tiktok_pixel_id"`
	HasTikTokAccessToken   bool    `json:"has_tiktok_access_token"`
	AdsCurrency            string  `json:"ads_currency"`
	AdsFXRateDZD           float64 `json:"ads_fx_rate_dzd"`
	HasYalidineCredentials bool    `json:"has_yalidine_credentials"`
	YalidineFromWilayaID   int16   `json:"yalidine_from_wilaya_id"`
	GSheetsSpreadsheetID   string  `json:"gsheets_spreadsheet_id"`
	GSheetsSheetName       string  `json:"gsheets_sheet_name"`
	HasGSheetsAccessToken  bool    `json:"has_gsheets_access_token"`
	TelegramChatID         string  `json:"telegram_chat_id"`
}

// UpdateStoreIntegrationsParams carries optional plaintext secrets that will be
// AES-256-GCM encrypted before writing to PostgreSQL.
type UpdateStoreIntegrationsParams struct {
	StoreName            *string  `json:"store_name"`
	LogoURL              *string  `json:"logo_url"`
	WhatsAppPhone        *string  `json:"whatsapp_phone"`
	MetaPixelID          *string  `json:"meta_pixel_id"`
	MetaCAPIToken        *string  `json:"meta_capi_token"`
	TikTokPixelID        *string  `json:"tiktok_pixel_id"`
	TikTokAccessToken    *string  `json:"tiktok_access_token"`
	AdsCurrency          *string  `json:"ads_currency"`
	AdsFXRateDZD         *float64 `json:"ads_fx_rate_dzd"`
	YalidineAPIID        *string  `json:"yalidine_api_id"`
	YalidineAPIToken     *string  `json:"yalidine_api_token"`
	YalidineFromWilayaID *int16   `json:"yalidine_from_wilaya_id"`
	GSheetsSpreadsheetID *string  `json:"gsheets_spreadsheet_id"`
	GSheetsSheetName     *string  `json:"gsheets_sheet_name"`
	GSheetsAccessToken   *string  `json:"gsheets_access_token"`
	TelegramChatID       *string  `json:"telegram_chat_id"`
}

// DashboardOrderRecord represents a COD order displayed in the Seller Dashboard.
type DashboardOrderRecord struct {
	ID                 string                       `json:"id"`
	OrderNumber        string                       `json:"order_number"`
	Status             string                       `json:"status"`
	CustomerName       string                       `json:"customer_name"`
	CustomerPhone      string                       `json:"customer_phone"`
	WilayaCode         int16                        `json:"wilaya_code"`
	WilayaName         string                       `json:"wilaya_name"`
	Commune            string                       `json:"commune"`
	Address            string                       `json:"address"`
	DeliveryType       string                       `json:"delivery_type"`
	Items              []integrations.OrderLineItem `json:"items"`
	SubtotalDZD        int64                        `json:"subtotal_dzd"`
	ShippingDZD        int64                        `json:"shipping_dzd"`
	DiscountDZD        int64                        `json:"discount_dzd"`
	TotalDZD           int64                        `json:"total_dzd"`
	Notes              string                       `json:"notes"`
	YalidineTrackingID string                       `json:"yalidine_tracking_id"`
	RiskScore          int16                        `json:"risk_score"`
	RiskFactors        []string                     `json:"risk_factors"`
	CreatedAt          time.Time                    `json:"created_at"`
}

// DashboardStore abstracts RLS-scoped DB operations for the Seller Dashboard API.
type DashboardStore interface {
	GetSessionInfo(ctx context.Context, claims middleware.AuthClaims) (DashboardSessionInfo, error)
	GetCurrentPage(ctx context.Context, tenantID string) (DashboardPageRecord, error)
	SaveCurrentPage(ctx context.Context, tenantID, title string, schema sdui.PageSchema) (DashboardPageRecord, error)
	PublishCurrentPage(ctx context.Context, tenantID string) (DashboardPageRecord, error)
	GetStoreIntegrations(ctx context.Context, tenantID string) (DashboardStoreIntegrations, error)
	UpdateStoreIntegrations(ctx context.Context, tenantID string, params UpdateStoreIntegrationsParams) (DashboardStoreIntegrations, error)
	ListOrders(ctx context.Context, tenantID, statusFilter string, limit int) ([]DashboardOrderRecord, error)
	UpdateOrderStatus(ctx context.Context, tenantID, orderID, status string) (DashboardOrderRecord, error)
	EnqueueYalidineExport(ctx context.Context, tenantID, orderID string) error
}

// PGXDashboardStore implements DashboardStore with strict PostgreSQL RLS and AES-256-GCM encryption.
type PGXDashboardStore struct {
	pool   *pgxpool.Pool
	cipher *crypto.Cipher
}

// NewPGXDashboardStore constructs a PostgreSQL-backed DashboardStore.
func NewPGXDashboardStore(pool *pgxpool.Pool, cipher *crypto.Cipher) *PGXDashboardStore {
	return &PGXDashboardStore{
		pool:   pool,
		cipher: cipher,
	}
}

func (s *PGXDashboardStore) GetSessionInfo(ctx context.Context, claims middleware.AuthClaims) (DashboardSessionInfo, error) {
	info := DashboardSessionInfo{
		UserID:   claims.UserID,
		TenantID: claims.TenantID,
		Email:    claims.Email,
		Role:     claims.Role,
	}

	err := db.WithReadOnlyTenantTx(ctx, s.pool, claims.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT ai_credits_remaining FROM tenants WHERE id = $1`, claims.TenantID).
			Scan(&info.AICreditsRemaining); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load tenant ai credits: %w", err)
		}

		err := tx.QueryRow(ctx, `
			SELECT id::text, name, subdomain
			FROM stores
			WHERE tenant_id = $1 AND is_active = TRUE
			ORDER BY created_at ASC
			LIMIT 1
		`, claims.TenantID).Scan(&info.StoreID, &info.StoreName, &info.Subdomain)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load active store for session: %w", err)
		}
		return nil
	})
	if err != nil {
		return DashboardSessionInfo{}, err
	}
	return info, nil
}

func (s *PGXDashboardStore) GetCurrentPage(ctx context.Context, tenantID string) (DashboardPageRecord, error) {
	var rec DashboardPageRecord
	var rawSchema []byte

	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var logoURL *string
		err := tx.QueryRow(ctx, `
			SELECT
				p.id::text, p.slug, p.title, p.status, p.version,
				st.name, st.logo_url, p.sdui_schema
			FROM pages p
			JOIN stores st ON st.id = p.store_id AND st.tenant_id = p.tenant_id
			WHERE p.tenant_id = $1 AND st.is_active = TRUE
			ORDER BY (p.slug = 'home') DESC, p.updated_at DESC
			LIMIT 1
		`, tenantID).Scan(
			&rec.ID, &rec.Slug, &rec.Title, &rec.Status, &rec.Version,
			&rec.StoreName, &logoURL, &rawSchema,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("query current page: %w", err)
		}
		if logoURL != nil {
			rec.LogoURL = *logoURL
		}
		return nil
	})
	if err != nil {
		return DashboardPageRecord{}, err
	}

	parsed, err := sdui.ParseAndValidate(rawSchema)
	if err != nil {
		return DashboardPageRecord{}, fmt.Errorf("decode stored sdui schema: %w", err)
	}
	rec.SDUISchema = parsed
	return rec, nil
}

func (s *PGXDashboardStore) SaveCurrentPage(ctx context.Context, tenantID, title string, schema sdui.PageSchema) (DashboardPageRecord, error) {
	rawSchema, err := json.Marshal(schema)
	if err != nil {
		return DashboardPageRecord{}, fmt.Errorf("marshal sdui schema: %w", err)
	}

	var rec DashboardPageRecord
	err = db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var storeID, storeName string
		var logoURL *string
		if err := tx.QueryRow(ctx, `
			SELECT id::text, name, logo_url
			FROM stores
			WHERE tenant_id = $1 AND is_active = TRUE
			ORDER BY created_at ASC
			LIMIT 1
		`, tenantID).Scan(&storeID, &storeName, &logoURL); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup active store: %w", err)
		}

		err := tx.QueryRow(ctx, `
			INSERT INTO pages (
				tenant_id, store_id, slug, title, page_type, status,
				sdui_schema, seo_title, seo_description, og_image_url
			)
			VALUES ($1, $2, 'home', $3, 'home', 'draft', $4, $5, $6, $7)
			ON CONFLICT (tenant_id, store_id, slug) DO UPDATE
			SET title = EXCLUDED.title,
			    sdui_schema = EXCLUDED.sdui_schema,
			    seo_title = EXCLUDED.seo_title,
			    seo_description = EXCLUDED.seo_description,
			    og_image_url = EXCLUDED.og_image_url,
			    version = pages.version + 1
			RETURNING id::text, slug, title, status, version
		`,
			tenantID, storeID, title, rawSchema,
			nullableText(schema.SEO.Title),
			nullableText(schema.SEO.Description),
			nullableText(schema.SEO.OGImageURL),
		).Scan(&rec.ID, &rec.Slug, &rec.Title, &rec.Status, &rec.Version)
		if err != nil {
			return fmt.Errorf("upsert home page: %w", err)
		}

		rec.StoreName = storeName
		if logoURL != nil {
			rec.LogoURL = *logoURL
		}
		rec.SDUISchema = schema
		return nil
	})
	if err != nil {
		return DashboardPageRecord{}, err
	}
	return rec, nil
}

func (s *PGXDashboardStore) PublishCurrentPage(ctx context.Context, tenantID string) (DashboardPageRecord, error) {
	var rec DashboardPageRecord
	var rawSchema []byte

	err := db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var logoURL, customDomain *string
		err := tx.QueryRow(ctx, `
			UPDATE pages p
			SET status = 'published',
			    published_at = now(),
			    version = p.version + 1
			FROM stores st
			WHERE p.tenant_id = $1
			  AND st.id = p.store_id
			  AND st.tenant_id = p.tenant_id
			  AND p.slug = 'home'
			RETURNING p.id::text, p.slug, p.title, p.status, p.version,
			          st.name, st.subdomain,
			          CASE WHEN st.custom_domain_status = 'active' THEN st.custom_domain ELSE NULL END,
			          st.logo_url, p.sdui_schema
		`, tenantID).Scan(
			&rec.ID, &rec.Slug, &rec.Title, &rec.Status, &rec.Version,
			&rec.StoreName, &rec.Subdomain, &customDomain, &logoURL, &rawSchema,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("publish home page: %w", err)
		}
		if customDomain != nil {
			rec.CustomDomain = strings.TrimSpace(*customDomain)
		}
		if logoURL != nil {
			rec.LogoURL = *logoURL
		}
		return nil
	})
	if err != nil {
		return DashboardPageRecord{}, err
	}

	parsed, err := sdui.ParseAndValidate(rawSchema)
	if err != nil {
		return DashboardPageRecord{}, fmt.Errorf("decode published schema: %w", err)
	}
	rec.SDUISchema = parsed
	return rec, nil
}

func (s *PGXDashboardStore) GetStoreIntegrations(ctx context.Context, tenantID string) (DashboardStoreIntegrations, error) {
	var out DashboardStoreIntegrations
	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var logoURL, wa, metaPixel, tiktokPixel, gsheetsSpreadsheetID, gsheetsSheetName, tgChat *string
		var fromWilaya *int16
		err := tx.QueryRow(ctx, `
			SELECT
				id::text, name, subdomain, logo_url, whatsapp_phone,
				meta_pixel_id, (meta_capi_token_enc IS NOT NULL),
				tiktok_pixel_id, (tiktok_access_token_enc IS NOT NULL),
				ads_currency, ads_fx_rate_dzd::double precision,
				(yalidine_api_id_enc IS NOT NULL AND yalidine_api_token_enc IS NOT NULL),
				yalidine_from_wilaya_id,
				gsheets_spreadsheet_id, gsheets_sheet_name, (gsheets_access_token_enc IS NOT NULL),
				telegram_chat_id
			FROM stores
			WHERE tenant_id = $1 AND is_active = TRUE
			ORDER BY created_at ASC
			LIMIT 1
		`, tenantID).Scan(
			&out.StoreID, &out.StoreName, &out.Subdomain, &logoURL, &wa,
			&metaPixel, &out.HasMetaCAPIToken,
			&tiktokPixel, &out.HasTikTokAccessToken,
			&out.AdsCurrency, &out.AdsFXRateDZD,
			&out.HasYalidineCredentials, &fromWilaya,
			&gsheetsSpreadsheetID, &gsheetsSheetName, &out.HasGSheetsAccessToken,
			&tgChat,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("load store integrations: %w", err)
		}
		if logoURL != nil {
			out.LogoURL = *logoURL
		}
		if wa != nil {
			out.WhatsAppPhone = *wa
		}
		if metaPixel != nil {
			out.MetaPixelID = *metaPixel
		}
		if tiktokPixel != nil {
			out.TikTokPixelID = *tiktokPixel
		}
		if fromWilaya != nil {
			out.YalidineFromWilayaID = *fromWilaya
		} else {
			out.YalidineFromWilayaID = 16
		}
		if gsheetsSpreadsheetID != nil {
			out.GSheetsSpreadsheetID = *gsheetsSpreadsheetID
		}
		if gsheetsSheetName != nil && strings.TrimSpace(*gsheetsSheetName) != "" {
			out.GSheetsSheetName = *gsheetsSheetName
		} else {
			out.GSheetsSheetName = integrations.DefaultGSheetsSheetName
		}
		if tgChat != nil {
			out.TelegramChatID = *tgChat
		}
		return nil
	})
	if err != nil {
		return DashboardStoreIntegrations{}, err
	}
	return out, nil
}

func (s *PGXDashboardStore) UpdateStoreIntegrations(ctx context.Context, tenantID string, p UpdateStoreIntegrationsParams) (DashboardStoreIntegrations, error) {
	encryptOpt := func(provider string, raw *string) ([]byte, error) {
		if raw == nil || strings.TrimSpace(*raw) == "" {
			return nil, nil
		}
		if s.cipher == nil {
			return nil, errors.New("encryption cipher not configured")
		}
		return s.cipher.EncryptToken(tenantID, provider, strings.TrimSpace(*raw))
	}

	metaEnc, err := encryptOpt(crypto.ProviderMetaCAPI, p.MetaCAPIToken)
	if err != nil {
		return DashboardStoreIntegrations{}, fmt.Errorf("encrypt meta capi token: %w", err)
	}
	tiktokEnc, err := encryptOpt(crypto.ProviderTikTokEvents, p.TikTokAccessToken)
	if err != nil {
		return DashboardStoreIntegrations{}, fmt.Errorf("encrypt tiktok token: %w", err)
	}
	yalIDEnc, err := encryptOpt(crypto.ProviderYalidineID, p.YalidineAPIID)
	if err != nil {
		return DashboardStoreIntegrations{}, fmt.Errorf("encrypt yalidine api id: %w", err)
	}
	yalTokEnc, err := encryptOpt(crypto.ProviderYalidineToken, p.YalidineAPIToken)
	if err != nil {
		return DashboardStoreIntegrations{}, fmt.Errorf("encrypt yalidine api token: %w", err)
	}
	gsheetsTokEnc, err := encryptOpt(crypto.ProviderGoogleSheets, p.GSheetsAccessToken)
	if err != nil {
		return DashboardStoreIntegrations{}, fmt.Errorf("encrypt gsheets access token: %w", err)
	}

	var adsCurrencyArg any
	if p.AdsCurrency != nil {
		if c := strings.ToUpper(strings.TrimSpace(*p.AdsCurrency)); c != "" {
			adsCurrencyArg = c
		}
	}
	var gsheetsSheetNameArg any
	if p.GSheetsSheetName != nil {
		if name := strings.TrimSpace(*p.GSheetsSheetName); name != "" {
			gsheetsSheetNameArg = name
		}
	}

	err = db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		cmd, err := tx.Exec(ctx, `
			UPDATE stores
			SET name = COALESCE($2, name),
			    logo_url = COALESCE($3, logo_url),
			    whatsapp_phone = COALESCE($4, whatsapp_phone),
			    meta_pixel_id = COALESCE($5, meta_pixel_id),
			    meta_capi_token_enc = COALESCE($6, meta_capi_token_enc),
			    tiktok_pixel_id = COALESCE($7, tiktok_pixel_id),
			    tiktok_access_token_enc = COALESCE($8, tiktok_access_token_enc),
			    ads_currency = COALESCE($9, ads_currency),
			    ads_fx_rate_dzd = COALESCE($10, ads_fx_rate_dzd),
			    yalidine_api_id_enc = COALESCE($11, yalidine_api_id_enc),
			    yalidine_api_token_enc = COALESCE($12, yalidine_api_token_enc),
			    yalidine_from_wilaya_id = COALESCE($13, yalidine_from_wilaya_id),
			    gsheets_spreadsheet_id = COALESCE($14, gsheets_spreadsheet_id),
			    gsheets_sheet_name = COALESCE($15, gsheets_sheet_name),
			    gsheets_access_token_enc = COALESCE($16, gsheets_access_token_enc),
			    telegram_chat_id = COALESCE($17, telegram_chat_id)
			WHERE id = (
				SELECT id FROM stores
				WHERE tenant_id = $1 AND is_active = TRUE
				ORDER BY created_at ASC
				LIMIT 1
			)
		`,
			tenantID,
			trimPtr(p.StoreName),
			trimPtr(p.LogoURL),
			trimPtr(p.WhatsAppPhone),
			trimPtr(p.MetaPixelID),
			metaEnc,
			trimPtr(p.TikTokPixelID),
			tiktokEnc,
			adsCurrencyArg,
			p.AdsFXRateDZD,
			yalIDEnc,
			yalTokEnc,
			p.YalidineFromWilayaID,
			trimPtr(p.GSheetsSpreadsheetID),
			gsheetsSheetNameArg,
			gsheetsTokEnc,
			trimPtr(p.TelegramChatID),
		)
		if err != nil {
			return fmt.Errorf("update store integrations: %w", err)
		}
		if cmd.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return DashboardStoreIntegrations{}, err
	}

	return s.GetStoreIntegrations(ctx, tenantID)
}

func (s *PGXDashboardStore) ListOrders(ctx context.Context, tenantID, statusFilter string, limit int) ([]DashboardOrderRecord, error) {
	if limit <= 0 || limit > maxOrdersListLimit {
		limit = maxOrdersListLimit
	}

	var statusArg any
	if statusFilter != "" {
		statusArg = statusFilter
	}

	orders := make([]DashboardOrderRecord, 0, 32)
	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT
				id::text, order_number, status, customer_name, customer_phone,
				wilaya_code, commune, address, delivery_type, items,
				subtotal_dzd, shipping_dzd, discount_dzd, total_dzd,
				notes, yalidine_tracking_id, risk_score, risk_factors, created_at
			FROM orders
			WHERE tenant_id = $1
			  AND ($2::text IS NULL OR status = $2)
			ORDER BY created_at DESC
			LIMIT $3
		`, tenantID, statusArg, limit)
		if err != nil {
			return fmt.Errorf("list tenant orders: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			rec, scanErr := scanDashboardOrder(rows)
			if scanErr != nil {
				return scanErr
			}
			orders = append(orders, rec)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return orders, nil
}

func (s *PGXDashboardStore) UpdateOrderStatus(ctx context.Context, tenantID, orderID, status string) (DashboardOrderRecord, error) {
	var rec DashboardOrderRecord
	err := db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			UPDATE orders
			SET status = $3
			WHERE tenant_id = $1 AND id = $2
			RETURNING
				id::text, order_number, status, customer_name, customer_phone,
				wilaya_code, commune, address, delivery_type, items,
				subtotal_dzd, shipping_dzd, discount_dzd, total_dzd,
				notes, yalidine_tracking_id, risk_score, risk_factors, created_at
		`, tenantID, orderID, status)
		var scanErr error
		rec, scanErr = scanDashboardOrder(row)
		if scanErr != nil {
			if errors.Is(scanErr, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("update order status: %w", scanErr)
		}
		return nil
	})
	if err != nil {
		return DashboardOrderRecord{}, err
	}
	return rec, nil
}

func (s *PGXDashboardStore) EnqueueYalidineExport(ctx context.Context, tenantID, orderID string) error {
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var storeID string
		var trackingID *string
		err := tx.QueryRow(ctx, `
			SELECT store_id::text, yalidine_tracking_id
			FROM orders
			WHERE tenant_id = $1 AND id = $2
		`, tenantID, orderID).Scan(&storeID, &trackingID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup order for yalidine export: %w", err)
		}
		if trackingID != nil && strings.TrimSpace(*trackingID) != "" {
			return integrations.ErrYalidineAlreadyShipped
		}

		payloadBytes, err := json.Marshal(integrations.YalidineOutboxPayload{
			OrderID: orderID,
			StoreID: storeID,
		})
		if err != nil {
			return fmt.Errorf("marshal yalidine outbox payload: %w", err)
		}

		idempotencyKey := "yalidine:create_parcel:" + orderID
		_, err = tx.Exec(ctx, `
			INSERT INTO outbox_events (
				tenant_id, idempotency_key, event_type, aggregate_type, aggregate_id, payload
			)
			VALUES ($1, $2, $3, 'order', $4, $5)
			ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
		`, tenantID, idempotencyKey, integrations.OutboxEventYalidineCreateParcel, orderID, payloadBytes)
		if err != nil {
			return fmt.Errorf("enqueue yalidine outbox event: %w", err)
		}
		return nil
	})
}

type orderRowScanner interface {
	Scan(dest ...any) error
}

func scanDashboardOrder(row orderRowScanner) (DashboardOrderRecord, error) {
	var rec DashboardOrderRecord
	var rawItems, rawFactors []byte
	var notes, trackingID *string
	err := row.Scan(
		&rec.ID, &rec.OrderNumber, &rec.Status, &rec.CustomerName, &rec.CustomerPhone,
		&rec.WilayaCode, &rec.Commune, &rec.Address, &rec.DeliveryType, &rawItems,
		&rec.SubtotalDZD, &rec.ShippingDZD, &rec.DiscountDZD, &rec.TotalDZD,
		&notes, &trackingID, &rec.RiskScore, &rawFactors, &rec.CreatedAt,
	)
	if err != nil {
		return DashboardOrderRecord{}, err
	}
	if notes != nil {
		rec.Notes = *notes
	}
	if trackingID != nil {
		rec.YalidineTrackingID = *trackingID
	}
	if w, ok := data.LookupWilaya(rec.WilayaCode); ok {
		rec.WilayaName = w.NameFR
	} else {
		rec.WilayaName = fmt.Sprintf("Wilaya %d", rec.WilayaCode)
	}
	rec.Items = []integrations.OrderLineItem{}
	if len(rawItems) > 0 {
		_ = json.Unmarshal(rawItems, &rec.Items)
	}
	rec.RiskFactors = []string{}
	if len(rawFactors) > 0 {
		_ = json.Unmarshal(rawFactors, &rec.RiskFactors)
	}
	return rec, nil
}

// UploadSigner abstracts presigned PUT URL generation (Cloudflare R2 in production, local disk in staging/dev).
type UploadSigner interface {
	GeneratePresignedPutURL(req storage.PresignPutRequest) (storage.PresignedUpload, error)
}

// PageCachePurger abstracts targeted Cloudflare Edge cache invalidation on page publish.
type PageCachePurger interface {
	PurgePageCache(ctx context.Context, target storage.PageCacheTarget) error
}

// DashboardHandlerConfig configures DashboardHandler.
type DashboardHandlerConfig struct {
	Store       DashboardStore
	R2Signer    UploadSigner
	CachePurger PageCachePurger
	BaseDomain  string
	Cookie      middleware.CookieConfig
	Logger      *slog.Logger
}

// DashboardHandler serves the authenticated Seller Dashboard REST API endpoints.
type DashboardHandler struct {
	store       DashboardStore
	r2Signer    UploadSigner
	cachePurger PageCachePurger
	baseDomain  string
	cookie      middleware.CookieConfig
	logger      *slog.Logger
}

// NewDashboardHandler creates a DashboardHandler.
func NewDashboardHandler(cfg DashboardHandlerConfig) *DashboardHandler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &DashboardHandler{
		store:       cfg.Store,
		r2Signer:    cfg.R2Signer,
		cachePurger: cfg.CachePurger,
		baseDomain:  strings.TrimSpace(cfg.BaseDomain),
		cookie:      cfg.Cookie,
		logger:      logger,
	}
}

// MountPublic registers logout (can be called even if session expired).
func (h *DashboardHandler) MountPublic(r chi.Router) {
	r.Post("/api/v1/auth/logout", h.HandleLogout)
}

// Mount registers all authenticated /api/v1/* seller dashboard routes.
func (h *DashboardHandler) Mount(r chi.Router) {
	r.Get("/api/v1/auth/me", h.HandleMe)
	r.Post("/api/v1/uploads/presign", h.HandlePresignUpload)
	r.Get("/api/v1/pages/current", h.HandleGetCurrentPage)
	r.Put("/api/v1/pages/current", h.HandleSaveCurrentPage)
	r.Post("/api/v1/pages/current/publish", h.HandlePublishCurrentPage)
	r.Get("/api/v1/store/integrations", h.HandleGetStoreIntegrations)
	r.Put("/api/v1/store/integrations", h.HandleUpdateStoreIntegrations)
	r.Get("/api/v1/orders", h.HandleListOrders)
	r.Patch("/api/v1/orders/{orderID}/status", h.HandleUpdateOrderStatus)
	r.Post("/api/v1/orders/{orderID}/yalidine", h.HandleExportYalidine)
}

func (h *DashboardHandler) HandleLogout(w http.ResponseWriter, _ *http.Request) {
	middleware.ClearSessionCookie(w, h.cookie)
	w.WriteHeader(http.StatusNoContent)
}

func (h *DashboardHandler) HandleMe(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if h.store == nil {
		writeJSON(w, http.StatusOK, DashboardSessionInfo{
			UserID:   claims.UserID,
			TenantID: claims.TenantID,
			Email:    claims.Email,
			Role:     claims.Role,
		})
		return
	}
	info, err := h.store.GetSessionInfo(r.Context(), claims)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "load session info failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load session"})
		return
	}
	writeJSON(w, http.StatusOK, info)
}

type presignUploadRequest struct {
	ContentType   string `json:"content_type"`
	ContentLength int64  `json:"content_length"`
	Variant       string `json:"variant"`
}

func (h *DashboardHandler) HandlePresignUpload(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if h.r2Signer == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media storage is not configured"})
		return
	}

	var req presignUploadRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	variant := strings.ToLower(strings.TrimSpace(req.Variant))
	if variant == "" {
		variant = "full"
	}
	if variant != "full" && variant != "thumb" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "variant must be 'full' or 'thumb'"})
		return
	}

	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		h.logger.ErrorContext(r.Context(), "generate random upload object key failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to generate upload key"})
		return
	}
	objectKey := fmt.Sprintf("%s-%s.webp", hex.EncodeToString(rnd[:]), variant)

	presigned, err := h.r2Signer.GeneratePresignedPutURL(storage.PresignPutRequest{
		TenantID:      claims.TenantID,
		ObjectKey:     objectKey,
		ContentType:   req.ContentType,
		ContentLength: req.ContentLength,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, presigned)
}

func (h *DashboardHandler) HandleGetCurrentPage(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	page, err := h.store.GetCurrentPage(r.Context(), claims.TenantID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no page found"})
			return
		}
		h.logger.ErrorContext(r.Context(), "get current page failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load page"})
		return
	}
	writeJSON(w, http.StatusOK, page)
}

type savePageRequest struct {
	Title      string          `json:"title"`
	SDUISchema json.RawMessage `json:"sdui_schema"`
}

func (h *DashboardHandler) HandleSaveCurrentPage(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxDashboardBodyBytes)
	var req savePageRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
		return
	}

	schema, err := sdui.ParseAndValidate(req.SDUISchema)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Page produit"
	}

	saved, err := h.store.SaveCurrentPage(r.Context(), claims.TenantID, title, schema)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "save page failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save page"})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *DashboardHandler) HandlePublishCurrentPage(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	published, err := h.store.PublishCurrentPage(r.Context(), claims.TenantID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "save a page draft before publishing"})
			return
		}
		h.logger.ErrorContext(r.Context(), "publish page failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to publish page"})
		return
	}
	if h.cachePurger != nil {
		target := storage.PageCacheTarget{
			Subdomain:    published.Subdomain,
			BaseDomain:   h.baseDomain,
			CustomDomain: published.CustomDomain,
			Slug:         published.Slug,
		}
		if len(storage.BuildPageCacheURLs(target)) > 0 {
			if purgeErr := h.cachePurger.PurgePageCache(r.Context(), target); purgeErr != nil {
				h.logger.WarnContext(r.Context(), "cloudflare cache purge failed after publish",
					slog.String("tenant_id", claims.TenantID),
					slog.String("subdomain", published.Subdomain),
					slog.String("slug", published.Slug),
					slog.String("error", purgeErr.Error()),
				)
			}
		}
	}

	writeJSON(w, http.StatusOK, published)
}

func (h *DashboardHandler) HandleGetStoreIntegrations(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	data, err := h.store.GetStoreIntegrations(r.Context(), claims.TenantID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "store not found"})
			return
		}
		h.logger.ErrorContext(r.Context(), "get store integrations failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load store settings"})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (h *DashboardHandler) HandleUpdateStoreIntegrations(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}

	var params UpdateStoreIntegrationsParams
	if err := decodeJSONBody(w, r, &params); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if params.YalidineFromWilayaID != nil && (*params.YalidineFromWilayaID < 1 || *params.YalidineFromWilayaID > 58) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "yalidine_from_wilaya_id must be between 1 and 58"})
		return
	}
	if params.AdsCurrency != nil {
		c := strings.ToUpper(strings.TrimSpace(*params.AdsCurrency))
		if c != "USD" && c != "EUR" && c != "DZD" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ads_currency must be 'USD', 'EUR', or 'DZD'"})
			return
		}
		*params.AdsCurrency = c
	}
	if params.AdsFXRateDZD != nil {
		rate := *params.AdsFXRateDZD
		if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 || rate >= 1000000 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ads_fx_rate_dzd must be a positive number"})
			return
		}
	}

	updated, err := h.store.UpdateStoreIntegrations(r.Context(), claims.TenantID, params)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "update store integrations failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update store settings"})
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h *DashboardHandler) HandleListOrders(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}

	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if status != "" && !isAllowedDashboardOrderStatus(status) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid status filter"})
		return
	}

	orders, err := h.store.ListOrders(r.Context(), claims.TenantID, status, maxOrdersListLimit)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list orders failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load orders"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": orders})
}

type updateOrderStatusRequest struct {
	Status string `json:"status"`
}

func (h *DashboardHandler) HandleUpdateOrderStatus(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}

	orderID := strings.TrimSpace(chi.URLParam(r, "orderID"))
	if orderID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "order id is required"})
		return
	}

	var req updateOrderStatusRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	status := strings.ToLower(strings.TrimSpace(req.Status))
	if !isAllowedDashboardOrderStatus(status) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid order status"})
		return
	}

	updated, err := h.store.UpdateOrderStatus(r.Context(), claims.TenantID, orderID, status)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "order not found"})
			return
		}
		h.logger.ErrorContext(r.Context(), "update order status failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update order status"})
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h *DashboardHandler) HandleExportYalidine(w http.ResponseWriter, r *http.Request) {
	claims, ok := middleware.AuthFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}

	orderID := strings.TrimSpace(chi.URLParam(r, "orderID"))
	if orderID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "order id is required"})
		return
	}

	if err := h.store.EnqueueYalidineExport(r.Context(), claims.TenantID, orderID); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "order not found"})
			return
		}
		if errors.Is(err, integrations.ErrYalidineAlreadyShipped) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "order already exported to yalidine"})
			return
		}
		h.logger.ErrorContext(r.Context(), "enqueue yalidine export failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to enqueue yalidine export"})
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]string{
		"status":   "queued",
		"order_id": orderID,
	})
}

func isAllowedDashboardOrderStatus(status string) bool {
	switch status {
	case "new", "confirmed", "shipped", "delivered", "returned", "cancelled", "fake":
		return true
	default:
		return false
	}
}

func nullableText(s string) any {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil
	}
	return trimmed
}

func trimPtr(p *string) any {
	if p == nil {
		return nil
	}
	return strings.TrimSpace(*p)
}
