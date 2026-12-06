-- +goose Up
-- Add COD anti-abuse risk scoring to orders and store WhatsApp contact number
-- for pre-filled order confirmation links on the thank-you page.
ALTER TABLE orders
    ADD COLUMN risk_score   SMALLINT NOT NULL DEFAULT 0 CHECK (risk_score BETWEEN 0 AND 100),
    ADD COLUMN risk_factors JSONB    NOT NULL DEFAULT '[]'::jsonb;

CREATE INDEX idx_orders_tenant_store_phone_created
    ON orders (tenant_id, store_id, customer_phone, created_at DESC);

ALTER TABLE stores
    ADD COLUMN whatsapp_phone TEXT;

-- +goose Down
ALTER TABLE stores
    DROP COLUMN IF EXISTS whatsapp_phone;

DROP INDEX IF EXISTS idx_orders_tenant_store_phone_created;

ALTER TABLE orders
    DROP COLUMN IF EXISTS risk_factors,
    DROP COLUMN IF EXISTS risk_score;
