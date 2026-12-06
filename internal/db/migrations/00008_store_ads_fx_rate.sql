-- +goose Up
-- Seller ad-account currency & DZD exchange rate for Meta CAPI / TikTok Events value conversion.
-- Algerian sellers typically bill Meta/TikTok ads in USD or EUR while collecting COD orders in DZD.
ALTER TABLE stores
    ADD COLUMN ads_currency    TEXT           NOT NULL DEFAULT 'USD'
                               CHECK (ads_currency IN ('USD', 'EUR', 'DZD')),
    ADD COLUMN ads_fx_rate_dzd NUMERIC(10, 4) NOT NULL DEFAULT 220.0000
                               CHECK (ads_fx_rate_dzd > 0);

-- +goose Down
ALTER TABLE stores
    DROP COLUMN IF EXISTS ads_fx_rate_dzd,
    DROP COLUMN IF EXISTS ads_currency;
