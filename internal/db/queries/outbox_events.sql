-- name: InsertOutboxEvent :one
INSERT INTO outbox_events (
    tenant_id,
    idempotency_key,
    event_type,
    aggregate_type,
    aggregate_id,
    payload,
    max_attempts
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
RETURNING *;

-- name: ClaimPendingOutboxEvents :many
SELECT *
FROM claim_pending_outbox_events($1);

-- name: MarkOutboxEventCompleted :exec
UPDATE outbox_events
SET status = 'completed',
    processed_at = now(),
    last_error = NULL
WHERE tenant_id = $1 AND id = $2;

-- name: MarkOutboxEventRetry :exec
UPDATE outbox_events
SET status = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'pending' END,
    next_attempt_at = $3,
    last_error = $4,
    locked_at = NULL
WHERE tenant_id = $1 AND id = $2;
