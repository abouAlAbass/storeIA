-- +goose Up
-- Stores belonging to a tenant.
-- Third-party API secrets (Meta CAPI, TikTok Events API, Yalidine) are stored
-- exclusively as AES-256-GCM encrypted BYTEA blobs and must never be exposed in plaintext.
CREATE TABLE stores (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id               UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    name                    TEXT NOT NULL,
    subdomain               TEXT NOT NULL UNIQUE,
    custom_domain           TEXT UNIQUE,
    custom_domain_status    TEXT NOT NULL DEFAULT 'none'
                            CHECK (custom_domain_status IN ('none', 'pending', 'active', 'failed')),
    default_locale          TEXT NOT NULL DEFAULT 'ar'
                            CHECK (default_locale IN ('ar', 'fr')),
    currency                TEXT NOT NULL DEFAULT 'DZD',
    brand_primary           TEXT NOT NULL DEFAULT '#111827',
    brand_on_primary        TEXT NOT NULL DEFAULT '#FFFFFF',
    brand_surface           TEXT NOT NULL DEFAULT '#FFFFFF',
    logo_url                TEXT,
    meta_pixel_id           TEXT,
    meta_capi_token_enc     BYTEA,
    tiktok_pixel_id         TEXT,
    tiktok_access_token_enc BYTEA,
    yalidine_api_id_enc     BYTEA,
    yalidine_api_token_enc  BYTEA,
    yalidine_from_wilaya_id SMALLINT
                            CHECK (yalidine_from_wilaya_id IS NULL OR yalidine_from_wilaya_id BETWEEN 1 AND 58),
    telegram_chat_id        TEXT,
    is_active               BOOLEAN NOT NULL DEFAULT TRUE,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_stores_tenant_id ON stores (tenant_id, id);
CREATE INDEX idx_stores_tenant_subdomain ON stores (tenant_id, subdomain);
CREATE INDEX idx_stores_custom_domain_active ON stores (custom_domain)
    WHERE custom_domain IS NOT NULL;

CREATE TRIGGER set_stores_updated_at
    BEFORE UPDATE ON stores
    FOR EACH ROW
    EXECUTE FUNCTION trigger_set_updated_at();

ALTER TABLE stores ENABLE ROW LEVEL SECURITY;
ALTER TABLE stores FORCE ROW LEVEL SECURITY;

CREATE POLICY stores_tenant_isolation ON stores
    USING (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid);

-- SDUI storefront pages.
CREATE TABLE pages (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    store_id        UUID NOT NULL REFERENCES stores(id) ON DELETE CASCADE,
    slug            TEXT NOT NULL,
    title           TEXT NOT NULL,
    page_type       TEXT NOT NULL DEFAULT 'landing'
                    CHECK (page_type IN ('home', 'product', 'landing', 'custom')),
    status          TEXT NOT NULL DEFAULT 'draft'
                    CHECK (status IN ('draft', 'published', 'archived')),
    sdui_schema     JSONB NOT NULL DEFAULT '{}'::jsonb,
    seo_title       TEXT,
    seo_description TEXT,
    og_image_url    TEXT,
    version         INT NOT NULL DEFAULT 1 CHECK (version >= 1),
    published_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT uq_pages_tenant_store_slug UNIQUE (tenant_id, store_id, slug)
);

CREATE INDEX idx_pages_tenant_store_status ON pages (tenant_id, store_id, status);
CREATE INDEX idx_pages_tenant_updated ON pages (tenant_id, updated_at DESC);

CREATE TRIGGER set_pages_updated_at
    BEFORE UPDATE ON pages
    FOR EACH ROW
    EXECUTE FUNCTION trigger_set_updated_at();

ALTER TABLE pages ENABLE ROW LEVEL SECURITY;
ALTER TABLE pages FORCE ROW LEVEL SECURITY;

CREATE POLICY pages_tenant_isolation ON pages
    USING (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid);

-- +goose Down
DROP POLICY IF EXISTS pages_tenant_isolation ON pages;
DROP TABLE IF EXISTS pages;
DROP POLICY IF EXISTS stores_tenant_isolation ON stores;
DROP TABLE IF EXISTS stores;
