-- +goose Up
-- Default and per-store Algerian 58-wilaya shipping rate table (grille tarifaire DZ).
CREATE TABLE shipping_rates (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    store_id          UUID NOT NULL REFERENCES stores(id) ON DELETE CASCADE,
    wilaya_code       SMALLINT NOT NULL CHECK (wilaya_code BETWEEN 1 AND 58),
    wilaya_name       TEXT NOT NULL,
    home_fee_dzd      INT NOT NULL CHECK (home_fee_dzd >= 0),
    stop_desk_fee_dzd INT NOT NULL CHECK (stop_desk_fee_dzd >= 0),
    is_active         BOOLEAN NOT NULL DEFAULT TRUE,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT uq_shipping_rates_tenant_store_wilaya UNIQUE (tenant_id, store_id, wilaya_code)
);

CREATE INDEX idx_shipping_rates_tenant_store_wilaya
    ON shipping_rates (tenant_id, store_id, wilaya_code);

CREATE TRIGGER set_shipping_rates_updated_at
    BEFORE UPDATE ON shipping_rates
    FOR EACH ROW
    EXECUTE FUNCTION trigger_set_updated_at();

ALTER TABLE shipping_rates ENABLE ROW LEVEL SECURITY;
ALTER TABLE shipping_rates FORCE ROW LEVEL SECURITY;

CREATE POLICY shipping_rates_tenant_isolation ON shipping_rates
    USING (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid);

-- +goose Down
DROP POLICY IF EXISTS shipping_rates_tenant_isolation ON shipping_rates;
DROP TABLE IF EXISTS shipping_rates;
