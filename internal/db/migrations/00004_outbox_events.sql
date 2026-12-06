-- +goose Up
-- Transactional outbox for asynchronous external integrations
-- (Meta CAPI, TikTok Events API, Yalidine, Telegram, Cloudflare cache purge).
CREATE TABLE outbox_events (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    idempotency_key TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    aggregate_type  TEXT NOT NULL,
    aggregate_id    UUID NOT NULL,
    payload         JSONB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'processing', 'completed', 'failed', 'dead')),
    attempts        SMALLINT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts    SMALLINT NOT NULL DEFAULT 5 CHECK (max_attempts > 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    locked_at       TIMESTAMPTZ,
    processed_at    TIMESTAMPTZ,
    last_error      TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT uq_outbox_events_tenant_idempotency UNIQUE (tenant_id, idempotency_key)
);

-- Optimized partial index for worker polling (SELECT ... FOR UPDATE SKIP LOCKED).
CREATE INDEX idx_outbox_events_pending
    ON outbox_events (next_attempt_at, created_at)
    WHERE status = 'pending';

CREATE INDEX idx_outbox_events_tenant_status_next
    ON outbox_events (tenant_id, status, next_attempt_at);

CREATE INDEX idx_outbox_events_tenant_aggregate
    ON outbox_events (tenant_id, aggregate_type, aggregate_id);

CREATE TRIGGER set_outbox_events_updated_at
    BEFORE UPDATE ON outbox_events
    FOR EACH ROW
    EXECUTE FUNCTION trigger_set_updated_at();

ALTER TABLE outbox_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE outbox_events FORCE ROW LEVEL SECURITY;

CREATE POLICY outbox_events_tenant_isolation ON outbox_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant_id', true), '')::uuid);

-- +goose Down
DROP POLICY IF EXISTS outbox_events_tenant_isolation ON outbox_events;
DROP TABLE IF EXISTS outbox_events;
