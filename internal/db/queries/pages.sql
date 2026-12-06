-- name: CreatePage :one
INSERT INTO pages (
    tenant_id,
    store_id,
    slug,
    title,
    page_type,
    status,
    sdui_schema,
    seo_title,
    seo_description,
    og_image_url
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetPageByID :one
SELECT *
FROM pages
WHERE tenant_id = $1 AND id = $2;

-- name: GetPublishedPageBySlug :one
SELECT *
FROM pages
WHERE tenant_id = $1
  AND store_id = $2
  AND slug = $3
  AND status = 'published';

-- name: ListPagesByStore :many
SELECT
    id, tenant_id, store_id, slug, title, page_type, status,
    version, published_at, created_at, updated_at
FROM pages
WHERE tenant_id = $1 AND store_id = $2
ORDER BY updated_at DESC;

-- name: UpdatePageDraft :one
UPDATE pages
SET title = $3,
    sdui_schema = $4,
    seo_title = $5,
    seo_description = $6,
    og_image_url = $7,
    version = version + 1
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: PublishPage :one
UPDATE pages
SET status = 'published',
    published_at = now(),
    version = version + 1
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: DeletePage :exec
DELETE FROM pages
WHERE tenant_id = $1 AND id = $2;
