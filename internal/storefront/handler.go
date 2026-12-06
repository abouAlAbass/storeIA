package storefront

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
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/data"
	"storestore/internal/api"
	"storestore/internal/db"
	"storestore/internal/middleware"
	"storestore/internal/sdui"
	"storestore/internal/storefront/templates"
)

const (
	// PublicCacheControlHeader enables Cloudflare edge caching with stale-while-revalidate.
	PublicCacheControlHeader = "public, s-maxage=3600, stale-while-revalidate=86400"

	maxPreviewBodyBytes = sdui.MaxSchemaBytes + (16 << 10) // 272 KiB
	maxPooledBufCap     = 512 << 10                        // 512 KiB ceiling for sync.Pool buffers
)

var (
	// ErrPageNotFound is returned when no published storefront page exists for a tenant.
	ErrPageNotFound = errors.New("published storefront page not found")

	htmlBufPool = sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 16<<10))
		},
	}

	defaultShippingOptions = buildDefaultShippingOptions()
)

func buildDefaultShippingOptions() []templates.WilayaShippingOption {
	raw := api.DefaultDZShippingRates()
	opts := make([]templates.WilayaShippingOption, len(raw))
	for i, r := range raw {
		opts[i] = templates.WilayaShippingOption{
			Code:           r.WilayaCode,
			Name:           r.WilayaName,
			HomeFeeDZD:     int64(r.HomeFeeDZD),
			StopDeskFeeDZD: int64(r.StopDeskFeeDZD),
		}
	}
	return opts
}

// PublishedPageRecord holds the store metadata, published SDUI JSONB, and shipping grid
// retrieved inside a read-only RLS-scoped tenant transaction.
type PublishedPageRecord struct {
	StoreID        string
	StoreName      string
	LogoURL        string
	DefaultLocale  string
	Currency       string
	BrandPrimary   string
	BrandSurface   string
	PageTitle      string
	SEOTitle       string
	SEODescription string
	OGImageURL     string
	MetaPixelID    string
	TikTokPixelID  string
	RawSDUISchema  []byte
	ShippingRates  []templates.WilayaShippingOption
}

// PageStore abstracts read-only storefront page loading for a tenant.
type PageStore interface {
	GetPublishedHomePage(ctx context.Context, tenantID string) (PublishedPageRecord, error)
}

// PGXPageStore loads published storefront pages from PostgreSQL with strict RLS isolation.
type PGXPageStore struct {
	pool *pgxpool.Pool
}

// NewPGXPageStore creates a PostgreSQL-backed PageStore.
func NewPGXPageStore(pool *pgxpool.Pool) *PGXPageStore {
	return &PGXPageStore{pool: pool}
}

// GetPublishedHomePage fetches the active store, its published home/landing page,
// and active shipping rates inside a read-only RLS-scoped transaction.
func (s *PGXPageStore) GetPublishedHomePage(ctx context.Context, tenantID string) (PublishedPageRecord, error) {
	if s == nil || s.pool == nil {
		return PublishedPageRecord{}, errors.New("page store pool is nil")
	}

	var rec PublishedPageRecord
	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var logoURL, metaPixelID, tiktokPixelID, seoTitle, seoDesc, ogImage *string
		err := tx.QueryRow(ctx, `
			SELECT
				st.id::text,
				st.name,
				st.logo_url,
				st.default_locale,
				st.currency,
				st.brand_primary,
				st.brand_surface,
				st.meta_pixel_id,
				st.tiktok_pixel_id,
				p.title,
				p.seo_title,
				p.seo_description,
				p.og_image_url,
				p.sdui_schema
			FROM stores st
			JOIN pages p ON p.store_id = st.id AND p.tenant_id = st.tenant_id
			WHERE st.tenant_id = $1
			  AND st.is_active = TRUE
			  AND p.status = 'published'
			ORDER BY
				(p.slug = 'home') DESC,
				(p.page_type = 'home') DESC,
				p.published_at DESC NULLS LAST,
				p.updated_at DESC
			LIMIT 1
		`, tenantID).Scan(
			&rec.StoreID,
			&rec.StoreName,
			&logoURL,
			&rec.DefaultLocale,
			&rec.Currency,
			&rec.BrandPrimary,
			&rec.BrandSurface,
			&metaPixelID,
			&tiktokPixelID,
			&rec.PageTitle,
			&seoTitle,
			&seoDesc,
			&ogImage,
			&rec.RawSDUISchema,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrPageNotFound
			}
			return fmt.Errorf("query published storefront page: %w", err)
		}

		if logoURL != nil {
			rec.LogoURL = *logoURL
		}
		if metaPixelID != nil {
			rec.MetaPixelID = strings.TrimSpace(*metaPixelID)
		}
		if tiktokPixelID != nil {
			rec.TikTokPixelID = strings.TrimSpace(*tiktokPixelID)
		}
		if seoTitle != nil {
			rec.SEOTitle = *seoTitle
		}
		if seoDesc != nil {
			rec.SEODescription = *seoDesc
		}
		if ogImage != nil {
			rec.OGImageURL = *ogImage
		}

		rows, err := tx.Query(ctx, `
			SELECT wilaya_code, wilaya_name, home_fee_dzd, stop_desk_fee_dzd
			FROM shipping_rates
			WHERE tenant_id = $1
			  AND store_id = $2
			  AND is_active = TRUE
			ORDER BY wilaya_code ASC
		`, tenantID, rec.StoreID)
		if err != nil {
			return fmt.Errorf("query store shipping rates: %w", err)
		}
		defer rows.Close()

		rates := make([]templates.WilayaShippingOption, 0, 58)
		for rows.Next() {
			var opt templates.WilayaShippingOption
			if err := rows.Scan(&opt.Code, &opt.Name, &opt.HomeFeeDZD, &opt.StopDeskFeeDZD); err != nil {
				return fmt.Errorf("scan shipping rate: %w", err)
			}
			rates = append(rates, opt)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate shipping rates: %w", err)
		}
		rec.ShippingRates = rates
		return nil
	})
	if err != nil {
		return PublishedPageRecord{}, err
	}

	return rec, nil
}

// OrderThankYouStore abstracts read-only loading of an order for the confirmation page.
type OrderThankYouStore interface {
	GetOrderForThankYou(ctx context.Context, tenantID, orderNumber string) (api.OrderThankYouRecord, error)
}

// GetOrderForThankYou fetches the order and its store branding inside a read-only RLS transaction.
func (s *PGXPageStore) GetOrderForThankYou(ctx context.Context, tenantID, orderNumber string) (api.OrderThankYouRecord, error) {
	if s == nil || s.pool == nil {
		return api.OrderThankYouRecord{}, errors.New("page store pool is nil")
	}

	var rec api.OrderThankYouRecord
	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var logoURL, whatsappPhone *string
		var rawItems []byte
		err := tx.QueryRow(ctx, `
			SELECT
				st.name,
				st.logo_url,
				st.default_locale,
				st.currency,
				st.brand_primary,
				st.brand_surface,
				st.whatsapp_phone,
				o.order_number,
				o.customer_name,
				o.customer_phone,
				o.wilaya_code,
				o.commune,
				o.delivery_type,
				o.items,
				o.subtotal_dzd,
				o.shipping_dzd,
				o.total_dzd,
				o.created_at
			FROM orders o
			JOIN stores st ON st.id = o.store_id AND st.tenant_id = o.tenant_id
			WHERE o.tenant_id = $1 AND o.order_number = $2
			LIMIT 1
		`, tenantID, orderNumber).Scan(
			&rec.StoreName,
			&logoURL,
			&rec.Locale,
			&rec.Currency,
			&rec.BrandPrimary,
			&rec.BrandSurface,
			&whatsappPhone,
			&rec.OrderNumber,
			&rec.CustomerName,
			&rec.CustomerPhone,
			&rec.WilayaCode,
			&rec.Commune,
			&rec.DeliveryType,
			&rawItems,
			&rec.SubtotalDZD,
			&rec.ShippingDZD,
			&rec.TotalDZD,
			&rec.CreatedAt,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return api.ErrOrderNotFound
			}
			return fmt.Errorf("query thank-you order: %w", err)
		}
		if logoURL != nil {
			rec.LogoURL = *logoURL
		}
		if whatsappPhone != nil {
			rec.WhatsAppPhone = *whatsappPhone
		}
		if len(rawItems) > 0 {
			_ = json.Unmarshal(rawItems, &rec.Items)
		}
		if w, ok := data.LookupWilaya(rec.WilayaCode); ok {
			rec.WilayaNameFR = w.NameFR
			rec.WilayaNameAR = w.NameAR
		}
		return nil
	})
	if err != nil {
		return api.OrderThankYouRecord{}, err
	}
	return rec, nil
}

// HandlerConfig configures the SSR Storefront and Dashboard Preview handlers.
type HandlerConfig struct {
	Store            PageStore
	OrderStore       OrderThankYouStore
	StylesheetURL    string
	TurnstileSiteKey string
	Logger           *slog.Logger
}

// Handler serves the public SSR storefront (GET /), static storefront assets
// (GET /data/dz-geo-v1.json, GET /assets/cod-checkout.js), thank-you confirmation page,
// and the Dashboard draft preview renderer (POST /api/v1/preview/render).
type Handler struct {
	store            PageStore
	orderStore       OrderThankYouStore
	stylesheetURL    string
	turnstileSiteKey string
	logger           *slog.Logger
}

// NewHandler creates a storefront Handler.
func NewHandler(cfg HandlerConfig) *Handler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	orderStore := cfg.OrderStore
	if orderStore == nil {
		if ots, ok := cfg.Store.(OrderThankYouStore); ok {
			orderStore = ots
		}
	}
	return &Handler{
		store:            cfg.Store,
		orderStore:       orderStore,
		stylesheetURL:    strings.TrimSpace(cfg.StylesheetURL),
		turnstileSiteKey: strings.TrimSpace(cfg.TurnstileSiteKey),
		logger:           logger,
	}
}

// MountAssets mounts global cacheable storefront assets (58-wilaya geo JSON, Alpine.js COD component & Tailwind CSS bundle).
func (h *Handler) MountAssets(r chi.Router) {
	r.Get("/data/dz-geo-v1.json", h.HandleDZGeoJSON)
	r.Get("/assets/cod-checkout.js", h.HandleCODCheckoutJS)
	r.Get("/assets/storefront.css", h.HandleStorefrontCSS)
}

// MountPublic mounts the public SSR storefront routes on r (expected to be wrapped with TenantMiddleware).
func (h *Handler) MountPublic(r chi.Router) {
	r.Get("/", h.HandlePublicHome)
	r.Get("/orders/{orderNumber}/thank-you", h.HandleThankYou)
}

// MountPreview mounts the Dashboard draft preview endpoint on r (expected to be wrapped with RequireAuth).
func (h *Handler) MountPreview(r chi.Router) {
	r.Post("/api/v1/preview/render", h.HandlePreviewRender)
}

// HandleDZGeoJSON serves the compact 58-wilaya/commune reference JSON with immutable edge caching.
func (h *Handler) HandleDZGeoJSON(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data.DZGeoV1JSON())
}

// HandleCODCheckoutJS serves the minimal Alpine.js COD checkout component (< 10 Ko).
func (h *Handler) HandleCODCheckoutJS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(CODCheckoutJS())
}

// HandleStorefrontCSS serves the embedded minified Tailwind CSS v4 storefront stylesheet.
func (h *Handler) HandleStorefrontCSS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(StorefrontCSS())
}

// HandleThankYou renders the order confirmation page with a pre-filled WhatsApp confirmation button.
func (h *Handler) HandleThankYou(w http.ResponseWriter, r *http.Request) {
	tenant, ok := middleware.TenantFromContext(r.Context())
	if !ok {
		writePlainError(w, http.StatusNotFound, "store not found")
		return
	}
	if h.orderStore == nil {
		writePlainError(w, http.StatusInternalServerError, "order lookup unavailable")
		return
	}

	orderNumber := strings.TrimSpace(chi.URLParam(r, "orderNumber"))
	if orderNumber == "" {
		writePlainError(w, http.StatusNotFound, "order not found")
		return
	}

	rec, err := h.orderStore.GetOrderForThankYou(r.Context(), tenant.TenantID, orderNumber)
	if err != nil {
		if errors.Is(err, api.ErrOrderNotFound) {
			writePlainError(w, http.StatusNotFound, "order not found")
			return
		}
		h.logger.ErrorContext(r.Context(), "failed to load thank-you order",
			slog.String("tenant_id", tenant.TenantID),
			slog.String("order_number", orderNumber),
			slog.String("error", err.Error()),
		)
		writePlainError(w, http.StatusInternalServerError, "failed to load order")
		return
	}

	wilayaName := rec.WilayaNameAR
	if rec.Locale == "fr" {
		wilayaName = rec.WilayaNameFR
	}
	if wilayaName == "" {
		wilayaName = fmt.Sprintf("%d", rec.WilayaCode)
	}

	items := make([]templates.ThankYouItem, len(rec.Items))
	for i, it := range rec.Items {
		items[i] = templates.ThankYouItem{
			Label:        it.Label,
			Variant:      it.Variant,
			Quantity:     it.Quantity,
			LineTotalDZD: it.LineTotalDZD,
		}
	}

	whatsappURL := api.BuildWhatsAppOrderURL(api.WhatsAppOrderParams{
		StoreWhatsAppPhone: rec.WhatsAppPhone,
		StoreName:          rec.StoreName,
		Locale:             rec.Locale,
		OrderNumber:        rec.OrderNumber,
		CustomerName:       rec.CustomerName,
		WilayaName:         wilayaName,
		Commune:            rec.Commune,
		DeliveryType:       rec.DeliveryType,
		TotalDZD:           rec.TotalDZD,
		Currency:           rec.Currency,
	})

	tyData := templates.ThankYouRenderData{
		StoreName:     rec.StoreName,
		LogoURL:       rec.LogoURL,
		StylesheetURL: h.stylesheetURL,
		Locale:        rec.Locale,
		Currency:      rec.Currency,
		BrandPrimary:  rec.BrandPrimary,
		BrandSurface:  rec.BrandSurface,
		OrderNumber:   rec.OrderNumber,
		CustomerName:  rec.CustomerName,
		CustomerPhone: rec.CustomerPhone,
		WilayaName:    wilayaName,
		Commune:       rec.Commune,
		DeliveryType:  rec.DeliveryType,
		Items:         items,
		SubtotalDZD:   rec.SubtotalDZD,
		ShippingDZD:   rec.ShippingDZD,
		TotalDZD:      rec.TotalDZD,
		WhatsAppURL:   whatsappURL,
	}

	buf := htmlBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledBufCap {
			buf.Reset()
			htmlBufPool.Put(buf)
		}
	}()

	if err := templates.ThankYouPage(tyData).Render(r.Context(), buf); err != nil {
		h.logger.ErrorContext(r.Context(), "failed to render thank-you template",
			slog.String("order_number", orderNumber),
			slog.String("error", err.Error()),
		)
		writePlainError(w, http.StatusInternalServerError, "failed to render page")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// HandlePublicHome renders the published SDUI storefront page for the resolved tenant
// with Cloudflare edge caching headers.
func (h *Handler) HandlePublicHome(w http.ResponseWriter, r *http.Request) {
	tenant, ok := middleware.TenantFromContext(r.Context())
	if !ok {
		writePlainError(w, http.StatusNotFound, "store not found")
		return
	}
	if h.store == nil {
		h.logger.ErrorContext(r.Context(), "storefront page store is nil")
		writePlainError(w, http.StatusInternalServerError, "storefront unavailable")
		return
	}

	rec, err := h.store.GetPublishedHomePage(r.Context(), tenant.TenantID)
	if err != nil {
		if errors.Is(err, ErrPageNotFound) {
			writePlainError(w, http.StatusNotFound, "page not found")
			return
		}
		h.logger.ErrorContext(r.Context(), "failed to load published storefront page",
			slog.String("tenant_id", tenant.TenantID),
			slog.String("error", err.Error()),
		)
		writePlainError(w, http.StatusInternalServerError, "failed to load storefront")
		return
	}

	schema, err := sdui.Parse(rec.RawSDUISchema)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "stored sdui schema is invalid",
			slog.String("tenant_id", tenant.TenantID),
			slog.String("error", err.Error()),
		)
		writePlainError(w, http.StatusInternalServerError, "invalid page configuration")
		return
	}

	applyStoreDefaults(&schema, rec)
	if err := sdui.Validate(&schema); err != nil {
		h.logger.ErrorContext(r.Context(), "merged sdui schema is invalid",
			slog.String("tenant_id", tenant.TenantID),
			slog.String("error", err.Error()),
		)
		writePlainError(w, http.StatusInternalServerError, "invalid page configuration")
		return
	}

	rates := rec.ShippingRates
	if len(rates) == 0 {
		rates = defaultShippingOptions
	}

	renderData := templates.RenderData{
		StoreName:        rec.StoreName,
		LogoURL:          rec.LogoURL,
		CanonicalURL:     buildCanonicalURL(r),
		StylesheetURL:    h.stylesheetURL,
		TurnstileSiteKey: h.turnstileSiteKey,
		MetaPixelID:      rec.MetaPixelID,
		TikTokPixelID:    rec.TikTokPixelID,
		IsPreview:        false,
		Schema:           schema,
		ShippingRates:    rates,
	}

	h.renderHTML(w, r, renderData, PublicCacheControlHeader, false)
}

type previewRenderEnvelope struct {
	StoreName  string          `json:"store_name,omitempty"`
	LogoURL    string          `json:"logo_url,omitempty"`
	SDUISchema json.RawMessage `json:"sdui_schema"`
}

// HandlePreviewRender validates a draft SDUI JSONB payload from the Dashboard and renders
// a complete HTML document suitable for iframe live preview.
func (h *Handler) HandlePreviewRender(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPreviewBodyBytes))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid or oversized preview payload")
		return
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		writeJSONError(w, http.StatusBadRequest, "preview payload is empty")
		return
	}

	var storeName, logoURL string
	rawSchema := trimmed

	// Support both {"store_name": "...", "sdui_schema": {...}} and direct PageSchema JSON.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	if _, hasWrappedSchema := probe["sdui_schema"]; hasWrappedSchema {
		var env previewRenderEnvelope
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid preview envelope")
			return
		}
		storeName = strings.TrimSpace(env.StoreName)
		logoURL = strings.TrimSpace(env.LogoURL)
		rawSchema = env.SDUISchema
	}

	schema, err := sdui.ParseAndValidate(rawSchema)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if storeName == "" {
		storeName = "Preview Store"
	}

	renderData := templates.RenderData{
		StoreName:     storeName,
		LogoURL:       logoURL,
		StylesheetURL: h.stylesheetURL,
		IsPreview:     true,
		Schema:        schema,
		ShippingRates: defaultShippingOptions,
	}

	h.renderHTML(w, r, renderData, "no-store", true)
}

func (h *Handler) renderHTML(w http.ResponseWriter, r *http.Request, data templates.RenderData, cacheControl string, isPreview bool) {
	buf := htmlBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledBufCap {
			buf.Reset()
			htmlBufPool.Put(buf)
		}
	}()

	if err := templates.Page(data).Render(r.Context(), buf); err != nil {
		h.logger.ErrorContext(r.Context(), "failed to render storefront template",
			slog.Bool("preview", isPreview),
			slog.String("error", err.Error()),
		)
		writePlainError(w, http.StatusInternalServerError, "failed to render page")
		return
	}

	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("Cache-Control", cacheControl)
	if isPreview {
		hdr.Set("X-Robots-Tag", "noindex, nofollow")
		hdr.Set("Content-Security-Policy", "frame-ancestors 'self'")
	} else {
		hdr.Set("Vary", "Host")
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func applyStoreDefaults(schema *sdui.PageSchema, rec PublishedPageRecord) {
	if strings.TrimSpace(schema.Locale) == "" && rec.DefaultLocale != "" {
		schema.Locale = rec.DefaultLocale
	}
	if strings.TrimSpace(schema.Currency) == "" && rec.Currency != "" {
		schema.Currency = rec.Currency
	}
	if strings.TrimSpace(schema.Theme.BrandPrimary) == "" && rec.BrandPrimary != "" {
		schema.Theme.BrandPrimary = rec.BrandPrimary
	}
	if strings.TrimSpace(schema.Theme.BrandSurface) == "" && rec.BrandSurface != "" {
		schema.Theme.BrandSurface = rec.BrandSurface
	}
	if strings.TrimSpace(schema.SEO.Title) == "" {
		if rec.SEOTitle != "" {
			schema.SEO.Title = rec.SEOTitle
		} else if rec.PageTitle != "" {
			schema.SEO.Title = rec.PageTitle
		}
	}
	if strings.TrimSpace(schema.SEO.Description) == "" && rec.SEODescription != "" {
		schema.SEO.Description = rec.SEODescription
	}
	if strings.TrimSpace(schema.SEO.OGImageURL) == "" && rec.OGImageURL != "" {
		schema.SEO.OGImageURL = rec.OGImageURL
	}
}

func buildCanonicalURL(r *http.Request) string {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return ""
	}
	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		if strings.HasPrefix(host, "localhost") || strings.HasPrefix(host, "127.0.0.1") {
			scheme = "http"
		}
	}
	return scheme + "://" + host + "/"
}

func writePlainError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg))
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
