-- name: CreateStore :one
INSERT INTO stores (
    tenant_id,
    name,
    subdomain,
    default_locale,
    brand_primary,
    brand_on_primary,
    brand_surface
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING
    id, tenant_id, name, subdomain, custom_domain, custom_domain_status,
    default_locale, currency, brand_primary, brand_on_primary, brand_surface,
    logo_url, meta_pixel_id,
    (meta_capi_token_enc IS NOT NULL) AS has_meta_capi_token,
    tiktok_pixel_id,
    (tiktok_access_token_enc IS NOT NULL) AS has_tiktok_access_token,
    (yalidine_api_id_enc IS NOT NULL AND yalidine_api_token_enc IS NOT NULL) AS has_yalidine_credentials,
    yalidine_from_wilaya_id, telegram_chat_id, is_active, created_at, updated_at;

-- name: GetStoreByID :one
SELECT
    id, tenant_id, name, subdomain, custom_domain, custom_domain_status,
    default_locale, currency, brand_primary, brand_on_primary, brand_surface,
    logo_url, meta_pixel_id,
    (meta_capi_token_enc IS NOT NULL) AS has_meta_capi_token,
    tiktok_pixel_id,
    (tiktok_access_token_enc IS NOT NULL) AS has_tiktok_access_token,
    (yalidine_api_id_enc IS NOT NULL AND yalidine_api_token_enc IS NOT NULL) AS has_yalidine_credentials,
    yalidine_from_wilaya_id, telegram_chat_id, is_active, created_at, updated_at
FROM stores
WHERE tenant_id = $1 AND id = $2;

-- name: ListStoresByTenant :many
SELECT
    id, tenant_id, name, subdomain, custom_domain, custom_domain_status,
    default_locale, currency, brand_primary, brand_on_primary, brand_surface,
    logo_url, meta_pixel_id,
    (meta_capi_token_enc IS NOT NULL) AS has_meta_capi_token,
    tiktok_pixel_id,
    (tiktok_access_token_enc IS NOT NULL) AS has_tiktok_access_token,
    (yalidine_api_id_enc IS NOT NULL AND yalidine_api_token_enc IS NOT NULL) AS has_yalidine_credentials,
    yalidine_from_wilaya_id, telegram_chat_id, is_active, created_at, updated_at
FROM stores
WHERE tenant_id = $1
ORDER BY created_at DESC;

-- name: GetStoreIntegrationSecrets :one
-- Internal use only (outbox workers / integrations). Never serialize to Dashboard JSON.
SELECT
    id,
    tenant_id,
    meta_pixel_id,
    meta_capi_token_enc,
    tiktok_pixel_id,
    tiktok_access_token_enc,
    ads_currency,
    ads_fx_rate_dzd::double precision AS ads_fx_rate_dzd,
    yalidine_api_id_enc,
    yalidine_api_token_enc,
    yalidine_from_wilaya_id,
    telegram_chat_id
FROM stores
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateStoreBranding :one
UPDATE stores
SET name = $3,
    default_locale = $4,
    brand_primary = $5,
    brand_on_primary = $6,
    brand_surface = $7,
    logo_url = $8
WHERE tenant_id = $1 AND id = $2
RETURNING
    id, tenant_id, name, subdomain, custom_domain, custom_domain_status,
    default_locale, currency, brand_primary, brand_on_primary, brand_surface,
    logo_url, is_active, updated_at;

-- name: UpdateStoreIntegrationSecrets :exec
UPDATE stores
SET meta_pixel_id = $3,
    meta_capi_token_enc = COALESCE($4, meta_capi_token_enc),
    tiktok_pixel_id = $5,
    tiktok_access_token_enc = COALESCE($6, tiktok_access_token_enc),
    yalidine_api_id_enc = COALESCE($7, yalidine_api_id_enc),
    yalidine_api_token_enc = COALESCE($8, yalidine_api_token_enc),
    yalidine_from_wilaya_id = $9,
    telegram_chat_id = $10
WHERE tenant_id = $1 AND id = $2;
