-- name: CreateTenant :one
INSERT INTO tenants (name, slug, plan, status)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetTenantByID :one
SELECT *
FROM tenants
WHERE id = $1;

-- name: GetTenantBySlug :one
SELECT *
FROM tenants
WHERE slug = $1;

-- name: UpdateTenantSubscription :one
UPDATE tenants
SET plan = $2,
    status = $3,
    subscription_ends_at = $4
WHERE id = $1
RETURNING *;

-- name: DecrementTenantAICredits :one
UPDATE tenants
SET ai_credits_remaining = ai_credits_remaining - 1
WHERE id = $1
  AND ai_credits_remaining > 0
RETURNING ai_credits_remaining;

-- name: RefundTenantAICredits :one
UPDATE tenants
SET ai_credits_remaining = ai_credits_remaining + 1
WHERE id = $1
RETURNING ai_credits_remaining;
