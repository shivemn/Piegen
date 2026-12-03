-- Idempotency needs to tell "the same request again" from "a different
-- request reusing the key". Each intent stores a hash of the request that
-- created it; a retry must match it.

-- +goose Up
ALTER TABLE payment_intents
    ADD COLUMN request_hash BYTEA CHECK (request_hash IS NULL OR octet_length(request_hash) = 32);

-- +goose Down
ALTER TABLE payment_intents DROP COLUMN request_hash;
