-- name: CreateUser :one
INSERT INTO users (tenant_id, email, password_hash, full_name, phone, role)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, tenant_id, email, full_name, phone, role, is_active, last_login_at, created_at, updated_at;

-- name: GetUserByID :one
SELECT id, tenant_id, email, full_name, phone, role, is_active, last_login_at, created_at, updated_at
FROM users
WHERE tenant_id = $1 AND id = $2;

-- name: GetUserAuthByEmail :one
SELECT id, tenant_id, email, password_hash, full_name, role, is_active
FROM users
WHERE tenant_id = $1 AND LOWER(email) = LOWER($2);

-- name: ListUsersByTenant :many
SELECT id, tenant_id, email, full_name, phone, role, is_active, last_login_at, created_at, updated_at
FROM users
WHERE tenant_id = $1
ORDER BY created_at DESC;

-- name: UpdateUserLastLogin :exec
UPDATE users
SET last_login_at = now()
WHERE tenant_id = $1 AND id = $2;
