-- name: CreatePaymentReceipt :one
INSERT INTO payment_receipts (
    tenant_id,
    provider,
    plan,
    amount_dzd,
    external_reference,
    receipt_image_url,
    submitted_by_user_id,
    metadata
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetPaymentReceiptByID :one
SELECT *
FROM payment_receipts
WHERE tenant_id = $1 AND id = $2;

-- name: ListPaymentReceiptsByTenant :many
SELECT *
FROM payment_receipts
WHERE tenant_id = $1
ORDER BY created_at DESC
LIMIT $2 OFFSET $3;

-- name: ReviewPaymentReceipt :one
UPDATE payment_receipts
SET status = $3,
    reviewed_by_user_id = $4,
    reviewed_at = now(),
    rejection_reason = $5,
    period_starts_at = $6,
    period_ends_at = $7
WHERE tenant_id = $1 AND id = $2
RETURNING *;
