-- +goose Up
-- Seller Google Sheets order synchronization settings.
-- The OAuth2 access/bearer token is stored exclusively as an AES-256-GCM encrypted BYTEA blob.
ALTER TABLE stores
    ADD COLUMN gsheets_spreadsheet_id   TEXT,
    ADD COLUMN gsheets_sheet_name       TEXT NOT NULL DEFAULT 'Orders',
    ADD COLUMN gsheets_access_token_enc BYTEA;

-- +goose Down
ALTER TABLE stores
    DROP COLUMN IF EXISTS gsheets_access_token_enc,
    DROP COLUMN IF EXISTS gsheets_sheet_name,
    DROP COLUMN IF EXISTS gsheets_spreadsheet_id;
