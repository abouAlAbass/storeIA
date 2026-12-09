-- +goose Up
-- Cross-tenant outbox claim policy & function executed by the background OutboxWorker.
-- Because `outbox_events` enforces FORCE ROW LEVEL SECURITY, direct polling on the
-- application pool without `app.current_tenant_id` returns 0 rows. Pairing a scoped
-- worker RLS policy with `SET app.outbox_worker = 'on'` on the SECURITY DEFINER function
-- allows atomic cross-tenant claiming using FOR UPDATE SKIP LOCKED even when migrations
-- and the application pool run as a non-superuser NOBYPASSRLS role.
DROP POLICY IF EXISTS outbox_events_worker_claim ON outbox_events;
CREATE POLICY outbox_events_worker_claim ON outbox_events
    FOR ALL
    USING (current_setting('app.outbox_worker', true) = 'on')
    WITH CHECK (current_setting('app.outbox_worker', true) = 'on');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION claim_pending_outbox_events(p_limit INT)
RETURNS SETOF outbox_events
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
BEGIN
    PERFORM set_config('app.outbox_worker', 'on', true);
    RETURN QUERY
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
    PERFORM set_config('app.outbox_worker', 'off', true);
END;
$$;
-- +goose StatementEnd

COMMENT ON FUNCTION claim_pending_outbox_events(INT) IS
    'Atomically claims pending outbox_events across tenants using FOR UPDATE SKIP LOCKED with a function-scoped RLS worker setting so neither migrations nor the application pool require BYPASSRLS.';

-- +goose Down
DROP FUNCTION IF EXISTS claim_pending_outbox_events(INT);
DROP POLICY IF EXISTS outbox_events_worker_claim ON outbox_events;
