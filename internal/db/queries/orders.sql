-- name: CreateOrder :one
INSERT INTO orders (
    tenant_id,
    store_id,
    page_id,
    order_number,
    customer_name,
    customer_phone,
    wilaya_code,
    commune,
    address,
    delivery_type,
    items,
    subtotal_dzd,
    shipping_dzd,
    discount_dzd,
    total_dzd,
    notes,
    tracking_event_id,
    meta_fbp,
    meta_fbc,
    tiktok_ttp,
    tiktok_ttclid,
    client_ip_hash,
    client_user_agent,
    risk_score,
    risk_factors
)
VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
    $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25
)
RETURNING *;

-- name: GetOrderByID :one
SELECT *
FROM orders
WHERE tenant_id = $1 AND id = $2;

-- name: GetOrderByNumber :one
SELECT *
FROM orders
WHERE tenant_id = $1 AND order_number = $2;

-- name: ListOrdersByStore :many
SELECT *
FROM orders
WHERE tenant_id = $1
  AND store_id = $2
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
ORDER BY created_at DESC
LIMIT $3 OFFSET $4;

-- name: UpdateOrderStatus :one
UPDATE orders
SET status = $3
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: SetOrderYalidineTracking :one
UPDATE orders
SET yalidine_tracking_id = $3,
    status = 'shipped'
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: CountRecentOrdersByPhone :one
SELECT COUNT(*)::bigint AS order_count
FROM orders
WHERE tenant_id = $1
  AND store_id = $2
  AND customer_phone = $3
  AND created_at >= $4;

-- name: CountRiskOrdersByPhone :one
SELECT
    COUNT(*) FILTER (WHERE status IN ('returned', 'cancelled'))::bigint AS returned_or_cancelled_count,
    COUNT(*) FILTER (WHERE status = 'fake')::bigint AS fake_count
FROM orders
WHERE tenant_id = $1
  AND store_id = $2
  AND customer_phone = $3;
