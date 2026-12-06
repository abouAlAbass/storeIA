-- +goose Up
-- Subscription payment receipts (Chargily Pay v2 webhooks & manual CCP/BaridiMob uploads).
CREATE TABLE payment_receipts (
    id                   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id            UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    provider             TEXT NOT NULL
                         CHECK (provider IN ('chargily', 'ccp', 'baridimob', 'manual')),
    plan                 TEXT NOT NULL
                         CHECK (plan IN ('starter', 'pro', 'enterprise')),
    amount_dzd           INT NOT NULL CHECK (amount_dzd > 0),
    currency             TEXT NOT NULL DEFAULT 'DZD',
    status               TEXT NOT NULL DEFAULT 'pending'
                         CHECK (status IN ('pending', 'approved', 'rejected', 'paid', 'expired')),
    external_reference   TEXT,
    receipt_image_url    TEXT,
    submitted_by_user_id UUID REFERENCES users(id) ON DELETE SET NULL,
    reviewed_by_user_id  UUID REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at          TIMESTAMPTZ,
    rejection_reason     TEXT,
    period_starts_at     TIMESTAMPTZ,
    period_ends_at       TIMESTAMPTZ,
    metadata             JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_payment_receipts_tenant_status_created
    ON payment_receipts (tenant_id, status, created_at DESC);

CREATE INDEX idx_payment_receipts_tenant_external_ref
    ON payment_receipts (tenant_id, provider, external_reference)
    WHERE external_reference IS NOT NULL;

CREATE TRIGGER set_payment_receipts_updated_at
    BEFORE UPDATE ON payment_receipts
    FOR EACH ROW
    EXECUTE FUNCTION trigger_set_updated_at();

ALTER TABLE payment_receipts ENABLE ROW LEVEL SECURITY;
ALTER TABLE payment_receipts FORCE ROW LEVEL SECURITY;

CREATE POLICY payment_receipts_tenant_isolation ON payment_receipts
    USING (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid);

-- +goose Down
DROP POLICY IF EXISTS payment_receipts_tenant_isolation ON payment_receipts;
DROP TABLE IF EXISTS payment_receipts;
