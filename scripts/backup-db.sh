#!/usr/bin/env bash
# ==============================================================================
# Automated PostgreSQL Backup -> zstd -> Cloudflare R2 (Dokploy / Cron)
#
# Required environment variables:
#   DATABASE_URL          PostgreSQL connection URI
#   R2_ACCOUNT_ID         Cloudflare Account ID
#   R2_ACCESS_KEY_ID      Cloudflare R2 Access Key ID
#   R2_SECRET_ACCESS_KEY  Cloudflare R2 Secret Access Key
#   R2_BACKUP_BUCKET      Target R2 bucket (falls back to R2_BUCKET)
#
# Optional environment variables:
#   R2_BACKUP_PREFIX      Key prefix in R2 (default: backups/postgres)
#   R2_ENDPOINT_URL       Override S3 endpoint (default: https://<R2_ACCOUNT_ID>.r2.cloudflarestorage.com)
#   BACKUP_NAME_PREFIX    Filename prefix (default: storestore)
#   ZSTD_LEVEL            zstd compression level 1-19 (default: 6)
#   ZSTD_THREADS          zstd worker threads (default: 2, low-RAM friendly)
#   RETENTION_DAYS        Delete R2 backups older than N days, 0 disables (default: 14)
#   BACKUP_TMP_DIR        Temporary directory for compressed dump (default: /tmp)
#
# Dependencies:
#   pg_dump (postgresql-client), zstd, aws (AWS CLI v2)
#
# Restore example:
#   aws s3 cp "s3://<bucket>/backups/postgres/<file>.sql.zst" - \
#     --endpoint-url "https://<account_id>.r2.cloudflarestorage.com" \
#     | zstd -dc | psql -v ON_ERROR_STOP=1 "$DATABASE_URL"
# ==============================================================================

set -euo pipefail
umask 077

log() {
  printf '%s [%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$1" "$2" >&2
}

require_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    log "ERROR" "Required command not found in PATH: $1"
    exit 1
  fi
}

require_env() {
  local name="$1"
  if [ -z "${!name:-}" ]; then
    log "ERROR" "Required environment variable is missing or empty: $name"
    exit 1
  fi
}

# 1. Validate dependencies & environment
require_cmd pg_dump
require_cmd zstd
require_cmd aws

require_env DATABASE_URL
require_env R2_ACCOUNT_ID
require_env R2_ACCESS_KEY_ID
require_env R2_SECRET_ACCESS_KEY

R2_BACKUP_BUCKET="${R2_BACKUP_BUCKET:-${R2_BUCKET:-}}"
if [ -z "${R2_BACKUP_BUCKET}" ]; then
  log "ERROR" "Required environment variable is missing: R2_BACKUP_BUCKET (or R2_BUCKET)"
  exit 1
fi

R2_BACKUP_PREFIX="${R2_BACKUP_PREFIX:-backups/postgres}"
R2_BACKUP_PREFIX="${R2_BACKUP_PREFIX#/}"
R2_BACKUP_PREFIX="${R2_BACKUP_PREFIX%/}"
R2_ENDPOINT_URL="${R2_ENDPOINT_URL:-https://${R2_ACCOUNT_ID}.r2.cloudflarestorage.com}"
BACKUP_NAME_PREFIX="${BACKUP_NAME_PREFIX:-storestore}"
ZSTD_LEVEL="${ZSTD_LEVEL:-6}"
ZSTD_THREADS="${ZSTD_THREADS:-2}"
RETENTION_DAYS="${RETENTION_DAYS:-14}"
BACKUP_TMP_DIR="${BACKUP_TMP_DIR:-/tmp}"

TIMESTAMP="$(date -u '+%Y%m%dT%H%M%SZ')"
FILENAME="${BACKUP_NAME_PREFIX}-${TIMESTAMP}.sql.zst"
TMP_FILE="$(mktemp "${BACKUP_TMP_DIR%/}/${BACKUP_NAME_PREFIX}-XXXXXX.sql.zst")"
S3_URI="s3://${R2_BACKUP_BUCKET}/${R2_BACKUP_PREFIX}/${FILENAME}"

cleanup() {
  rm -f "${TMP_FILE}"
}
trap cleanup EXIT

# Export S3 credentials for Cloudflare R2 (region must be "auto")
export AWS_ACCESS_KEY_ID="${R2_ACCESS_KEY_ID}"
export AWS_SECRET_ACCESS_KEY="${R2_SECRET_ACCESS_KEY}"
export AWS_DEFAULT_REGION="auto"
export AWS_EC2_METADATA_DISABLED="true"

# 2. Run pg_dump piped directly into zstd (no uncompressed SQL written to disk)
START_EPOCH="$(date -u +%s)"
log "INFO" "Starting PostgreSQL backup -> ${FILENAME} (zstd level=${ZSTD_LEVEL}, threads=${ZSTD_THREADS})"

pg_dump \
  --format=plain \
  --no-owner \
  --no-acl \
  --lock-wait-timeout=30000 \
  "${DATABASE_URL}" \
  | zstd "-${ZSTD_LEVEL}" --threads="${ZSTD_THREADS}" -q -f -o "${TMP_FILE}"

# 3. Verify archive is non-empty and passes zstd integrity check
if [ ! -s "${TMP_FILE}" ]; then
  log "ERROR" "Backup archive is empty: ${TMP_FILE}"
  exit 1
fi

zstd -t -q "${TMP_FILE}"

SIZE_BYTES="$(wc -c < "${TMP_FILE}" | tr -d ' ')"
if command -v sha256sum >/dev/null 2>&1; then
  SHA256="$(sha256sum "${TMP_FILE}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  SHA256="$(shasum -a 256 "${TMP_FILE}" | awk '{print $1}')"
else
  SHA256="unavailable"
fi

log "INFO" "Dump verified (size=${SIZE_BYTES} bytes, sha256=${SHA256}). Uploading to ${S3_URI}"

# 4. Upload compressed backup to Cloudflare R2
aws s3 cp "${TMP_FILE}" "${S3_URI}" \
  --endpoint-url "${R2_ENDPOINT_URL}" \
  --no-progress \
  --content-type "application/zstd" \
  --metadata "sha256=${SHA256},created_utc=${TIMESTAMP}"

END_EPOCH="$(date -u +%s)"
DURATION_SEC="$((END_EPOCH - START_EPOCH))"
log "INFO" "Upload completed in ${DURATION_SEC}s -> ${S3_URI}"

# 5. Optional retention pruning in R2
if [ "${RETENTION_DAYS}" -gt 0 ] 2>/dev/null; then
  CUTOFF_EPOCH="$((END_EPOCH - RETENTION_DAYS * 86400))"
  CUTOFF_STAMP="$(date -u -d "@${CUTOFF_EPOCH}" '+%Y%m%dT%H%M%SZ' 2>/dev/null || date -u -r "${CUTOFF_EPOCH}" '+%Y%m%dT%H%M%SZ')"
  log "INFO" "Pruning R2 backups older than ${RETENTION_DAYS} days (cutoff=${CUTOFF_STAMP})"

  PREFIX_REGEX="^${BACKUP_NAME_PREFIX}-([0-9]{8}T[0-9]{6}Z)\.sql\.zst$"
  DELETED_COUNT=0

  while IFS= read -r key; do
    [ -z "${key}" ] && continue
    base="$(basename "${key}")"
    if [[ "${base}" =~ ${PREFIX_REGEX} ]]; then
      file_stamp="${BASH_REMATCH[1]}"
      if [[ "${file_stamp}" < "${CUTOFF_STAMP}" ]]; then
        aws s3 rm "s3://${R2_BACKUP_BUCKET}/${key}" \
          --endpoint-url "${R2_ENDPOINT_URL}" \
          --only-show-errors
        DELETED_COUNT=$((DELETED_COUNT + 1))
      fi
    fi
  done < <(
    aws s3api list-objects-v2 \
      --bucket "${R2_BACKUP_BUCKET}" \
      --prefix "${R2_BACKUP_PREFIX}/" \
      --endpoint-url "${R2_ENDPOINT_URL}" \
      --query 'Contents[].Key' \
      --output text | tr '\t' '\n'
  )

  log "INFO" "Retention pruning finished (deleted=${DELETED_COUNT})"
fi
