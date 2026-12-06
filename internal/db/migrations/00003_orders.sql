-- +goose Up
-- Cash-On-Delivery (COD) orders for the Algerian market (58 wilayas).
CREATE TABLE orders (
    id                   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id            UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    store_id             UUID NOT NULL REFERENCES stores(id) ON DELETE CASCADE,
    page_id              UUID REFERENCES pages(id) ON DELETE SET NULL,
    order_number         TEXT NOT NULL,
    status               TEXT NOT NULL DEFAULT 'new'
                         CHECK (status IN ('new', 'confirmed', 'shipped', 'delivered', 'returned', 'cancelled', 'fake')),
    customer_name        TEXT NOT NULL,
    customer_phone       TEXT NOT NULL
                         CHECK (customer_phone ~ '^0[567][0-9]{8}$'),
    wilaya_code          SMALLINT NOT NULL
                         CHECK (wilaya_code BETWEEN 1 AND 58),
    commune              TEXT NOT NULL,
    address              TEXT NOT NULL DEFAULT '',
    delivery_type        TEXT NOT NULL DEFAULT 'home'
                         CHECK (delivery_type IN ('home', 'stop_desk')),
    items                JSONB NOT NULL DEFAULT '[]'::jsonb,
    subtotal_dzd         INT NOT NULL CHECK (subtotal_dzd >= 0),
    shipping_dzd         INT NOT NULL DEFAULT 0 CHECK (shipping_dzd >= 0),
    discount_dzd         INT NOT NULL DEFAULT 0 CHECK (discount_dzd >= 0),
    total_dzd            INT NOT NULL CHECK (total_dzd >= 0),
    notes                TEXT,
    tracking_event_id    UUID NOT NULL,
    yalidine_tracking_id TEXT,
    meta_fbp             TEXT,
    meta_fbc             TEXT,
    tiktok_ttp           TEXT,
    tiktok_ttclid        TEXT,
    client_ip_hash       TEXT,
    client_user_agent    TEXT,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT uq_orders_tenant_order_number UNIQUE (tenant_id, order_number),
    CONSTRAINT uq_orders_tenant_tracking_event UNIQUE (tenant_id, tracking_event_id)
);

CREATE INDEX idx_orders_tenant_store_created ON orders (tenant_id, store_id, created_at DESC);
CREATE INDEX idx_orders_tenant_status_created ON orders (tenant_id, status, created_at DESC);
CREATE INDEX idx_orders_tenant_phone_created ON orders (tenant_id, customer_phone, created_at DESC);
CREATE INDEX idx_orders_tenant_yalidine ON orders (tenant_id, yalidine_tracking_id)
    WHERE yalidine_tracking_id IS NOT NULL;

CREATE TRIGGER set_orders_updated_at
    BEFORE UPDATE ON orders
    FOR EACH ROW
    EXECUTE FUNCTION trigger_set_updated_at();

ALTER TABLE orders ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders FORCE ROW LEVEL SECURITY;

CREATE POLICY orders_tenant_isolation ON orders
    USING (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid);

-- +goose Down
DROP POLICY IF EXISTS orders_tenant_isolation ON orders;
DROP TABLE IF EXISTS orders;
