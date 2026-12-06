-- name: CreateShippingRate :one
INSERT INTO shipping_rates (
    tenant_id,
    store_id,
    wilaya_code,
    wilaya_name,
    home_fee_dzd,
    stop_desk_fee_dzd,
    is_active
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: ListShippingRatesByStore :many
SELECT *
FROM shipping_rates
WHERE tenant_id = $1 AND store_id = $2
ORDER BY wilaya_code ASC;

-- name: UpsertShippingRate :one
INSERT INTO shipping_rates (
    tenant_id,
    store_id,
    wilaya_code,
    wilaya_name,
    home_fee_dzd,
    stop_desk_fee_dzd,
    is_active
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (tenant_id, store_id, wilaya_code)
DO UPDATE SET
    wilaya_name = EXCLUDED.wilaya_name,
    home_fee_dzd = EXCLUDED.home_fee_dzd,
    stop_desk_fee_dzd = EXCLUDED.stop_desk_fee_dzd,
    is_active = EXCLUDED.is_active
RETURNING *;
