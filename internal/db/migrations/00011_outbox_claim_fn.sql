-- +goose Up
-- +goose StatementBegin
-- Cross-tenant outbox claim function executed by the background OutboxWorker.
-- Because `outbox_events` enforces FORCE ROW LEVEL SECURITY, direct polling on the
-- application pool without `app.current_tenant_id` returns 0 rows. This SECURITY DEFINER
-- function (owned by the migration/privileged role) atomically claims due pending events
-- across tenants using FOR UPDATE SKIP LOCKED while keeping RLS enforced on all regular
-- application queries and subsequent tenant-scoped status updates.
CREATE OR REPLACE FUNCTION claim_pending_outbox_events(p_limit INT)
RETURNS SETOF outbox_events
LANGUAGE sql
SECURITY DEFINER
SET search_path = public, pg_temp
SET row_security = off
AS $$
    WITH claimed AS (
        SELECT id
        FROM public.outbox_events
        WHERE status = 'pending'
          AND next_attempt_at <= now()
        ORDER BY next_attempt_at ASC, created_at ASC
        LIMIT CASE WHEN p_limit IS NULL OR p_limit <= 0 THEN 20 ELSE p_limit END
        FOR UPDATE SKIP LOCKED
    )
    UPDATE public.outbox_events AS e
    SET status = 'processing',
        locked_at = now(),
        attempts = e.attempts + 1
    FROM claimed
    WHERE e.id = claimed.id
    RETURNING e.*;
$$;
-- +goose StatementEnd

COMMENT ON FUNCTION claim_pending_outbox_events(INT) IS
    'Atomically claims pending outbox_events across tenants using FOR UPDATE SKIP LOCKED under SECURITY DEFINER so the application pool does not require BYPASSRLS.';

-- +goose Down
DROP FUNCTION IF EXISTS claim_pending_outbox_events(INT);
