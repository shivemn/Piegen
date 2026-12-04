-- Task 29: web push approvals.
--
-- push_pairings   one-time codes that let a browser join a user's account
--                 without signing in: the user (signed) asks for a link,
--                 opens it on their phone, and the phone subscribes.
-- push_subscriptions  each browser that will receive approval requests.
-- approval_tokens one-time tokens, one per notification sent; a token opens
--                 that approval's page and decides it, once.
--
-- Codes and tokens are stored only as SHA-256 hashes.

-- +goose Up
CREATE TABLE push_pairings (
    code_hash  BYTEA       PRIMARY KEY CHECK (octet_length(code_hash) = 32),
    user_id    TEXT        NOT NULL REFERENCES users (id),
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (expires_at > created_at)
);

CREATE TABLE push_subscriptions (
    id           TEXT        PRIMARY KEY,
    user_id      TEXT        NOT NULL REFERENCES users (id),
    endpoint     TEXT        NOT NULL UNIQUE CHECK (endpoint ~ '^https?://'),
    p256dh       BYTEA       NOT NULL CHECK (octet_length(p256dh) = 65),
    auth         BYTEA       NOT NULL CHECK (octet_length(auth) = 16),
    user_agent   TEXT        NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_sent_at TIMESTAMPTZ
);
CREATE INDEX push_subscriptions_by_user ON push_subscriptions (user_id);

CREATE TABLE approval_tokens (
    token_hash BYTEA       PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    intent_id  TEXT        NOT NULL REFERENCES approvals (intent_id),
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (expires_at > created_at)
);
CREATE INDEX approval_tokens_by_intent ON approval_tokens (intent_id);

-- A used token stays used.
CREATE FUNCTION approval_tokens_once() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.used_at IS NOT NULL THEN
        RAISE EXCEPTION 'approval token already used';
    END IF;
    IF NEW.token_hash <> OLD.token_hash OR NEW.intent_id <> OLD.intent_id OR NEW.expires_at <> OLD.expires_at THEN
        RAISE EXCEPTION 'only used_at of an approval token can change';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER approval_tokens_once BEFORE UPDATE ON approval_tokens FOR EACH ROW EXECUTE FUNCTION approval_tokens_once();
CREATE FUNCTION push_pairings_once() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.used_at IS NOT NULL THEN
        RAISE EXCEPTION 'pairing code already used';
    END IF;
    IF NEW.code_hash <> OLD.code_hash OR NEW.user_id <> OLD.user_id OR NEW.expires_at <> OLD.expires_at THEN
        RAISE EXCEPTION 'only used_at of a pairing code can change';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER push_pairings_once BEFORE UPDATE ON push_pairings FOR EACH ROW EXECUTE FUNCTION push_pairings_once();

-- +goose Down
DROP TABLE approval_tokens;
DROP TABLE push_subscriptions;
DROP TABLE push_pairings;
DROP FUNCTION approval_tokens_once();
DROP FUNCTION push_pairings_once();
