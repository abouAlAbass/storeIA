-- +goose Up
-- Remaining AI landing-page generation credits per tenant.
-- Decremented atomically with `WHERE id = $1 AND ai_credits_remaining > 0`.
ALTER TABLE tenants
    ADD COLUMN ai_credits_remaining INT NOT NULL DEFAULT 10
                                    CHECK (ai_credits_remaining >= 0);

-- +goose Down
ALTER TABLE tenants
    DROP COLUMN IF EXISTS ai_credits_remaining;
