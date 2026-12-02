-- Core schema: who may pay (users, agents, mandates), what was attempted
-- (payment_intents), why it was decided (decisions), how to undo it
-- (reversal_plans), the tamper-evident ledger, and the event outbox.
--
-- Money is always BIGINT paise. Enumerations are TEXT + CHECK rather than
-- Postgres ENUM types, so adding a value later is a one-line migration.

-- +goose Up

CREATE TABLE users (
    id                 TEXT PRIMARY KEY,
    name               TEXT        NOT NULL CHECK (name <> ''),
    public_key         BYTEA       NOT NULL CHECK (octet_length(public_key) = 32), -- Ed25519
    pin_hash           TEXT,                                                       -- step-up PIN, never plain
    push_subscriptions JSONB       NOT NULL DEFAULT '[]'::jsonb,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE agents (
    id         TEXT PRIMARY KEY,
    user_id    TEXT        NOT NULL REFERENCES users (id),
    name       TEXT        NOT NULL CHECK (name <> ''),
    public_key BYTEA       NOT NULL CHECK (octet_length(public_key) = 32),
    status     TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended', 'revoked')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX agents_user_id_idx ON agents (user_id);

CREATE TABLE mandates (
    id                       TEXT        NOT NULL,
    version                  INTEGER     NOT NULL CHECK (version >= 1),
    user_id                  TEXT        NOT NULL REFERENCES users (id),
    agent_id                 TEXT        NOT NULL REFERENCES agents (id),
    purpose                  TEXT        NOT NULL CHECK (btrim(purpose) <> ''),
    total_cap_paise          BIGINT      NOT NULL CHECK (total_cap_paise > 0),
    per_txn_cap_paise        BIGINT      NOT NULL CHECK (per_txn_cap_paise > 0),
    approval_threshold_paise BIGINT      NOT NULL CHECK (approval_threshold_paise > 0),
    allowed_payees           TEXT[]      NOT NULL DEFAULT '{}',
    allowed_categories       TEXT[]      NOT NULL DEFAULT '{}',
    valid_from               TIMESTAMPTZ NOT NULL,
    valid_until              TIMESTAMPTZ NOT NULL,
    signature                BYTEA       NOT NULL CHECK (octet_length(signature) = 64),
    status                   TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'revoked', 'exhausted')),
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (id, version),
    CHECK (per_txn_cap_paise <= total_cap_paise),
    CHECK (approval_threshold_paise <= per_txn_cap_paise),
    CHECK (cardinality(allowed_payees) + cardinality(allowed_categories) > 0),
    CHECK (valid_until > valid_from),
    CHECK (valid_until - valid_from <= INTERVAL '90 days')
);
CREATE INDEX mandates_agent_status_idx ON mandates (agent_id, status);

-- A signed mandate's terms never change; only its status may.
-- +goose StatementBegin
CREATE FUNCTION mandates_terms_are_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.id, NEW.version, NEW.user_id, NEW.agent_id, NEW.purpose, NEW.total_cap_paise,
        NEW.per_txn_cap_paise, NEW.approval_threshold_paise, NEW.allowed_payees,
        NEW.allowed_categories, NEW.valid_from, NEW.valid_until, NEW.signature, NEW.created_at)
       IS DISTINCT FROM
       (OLD.id, OLD.version, OLD.user_id, OLD.agent_id, OLD.purpose, OLD.total_cap_paise,
        OLD.per_txn_cap_paise, OLD.approval_threshold_paise, OLD.allowed_payees,
        OLD.allowed_categories, OLD.valid_from, OLD.valid_until, OLD.signature, OLD.created_at)
    THEN
        RAISE EXCEPTION 'mandate % v% is signed; create a new version instead of editing it', OLD.id, OLD.version
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER mandates_terms_are_immutable
    BEFORE UPDATE ON mandates
    FOR EACH ROW EXECUTE FUNCTION mandates_terms_are_immutable();

CREATE TABLE payment_intents (
    id              TEXT PRIMARY KEY,
    agent_id        TEXT        NOT NULL REFERENCES agents (id),
    mandate_id      TEXT        NOT NULL,
    mandate_version INTEGER     NOT NULL,
    idempotency_key TEXT        NOT NULL CHECK (octet_length(idempotency_key) BETWEEN 1 AND 128),
    payee_vpa       TEXT        NOT NULL CHECK (payee_vpa LIKE '%_@_%'),
    category        TEXT        NOT NULL DEFAULT '',
    amount_paise    BIGINT      NOT NULL CHECK (amount_paise > 0),
    purpose         TEXT        NOT NULL DEFAULT '',
    state           TEXT        NOT NULL DEFAULT 'received' CHECK (state IN (
                        'received', 'authorised', 'pending_approval', 'submitted', 'pending_check',
                        'settled', 'denied', 'expired', 'failed', 'reversed')),
    rail_txn_id     TEXT UNIQUE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (mandate_id, mandate_version) REFERENCES mandates (id, version),
    UNIQUE (agent_id, idempotency_key) -- a retried call can never create a second payment
);
CREATE INDEX payment_intents_mandate_state_idx ON payment_intents (mandate_id, state);
CREATE INDEX payment_intents_open_idx ON payment_intents (state, updated_at)
    WHERE state IN ('pending_approval', 'submitted', 'pending_check');

CREATE TABLE decisions (
    intent_id      TEXT PRIMARY KEY REFERENCES payment_intents (id),
    verdict        TEXT        NOT NULL CHECK (verdict IN ('allow', 'require_approval', 'deny')),
    reasons        TEXT[]      NOT NULL DEFAULT '{}',
    policy_version TEXT        NOT NULL,
    risk_score     SMALLINT    NOT NULL CHECK (risk_score BETWEEN 0 AND 100),
    model_version  TEXT        NOT NULL,
    latency_us     INTEGER     NOT NULL CHECK (latency_us >= 0),
    decided_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (verdict = 'allow' OR cardinality(reasons) > 0) -- every refusal is explained
);

CREATE TABLE reversal_plans (
    intent_id        TEXT PRIMARY KEY REFERENCES payment_intents (id),
    kind             TEXT        NOT NULL CHECK (kind IN ('refund', 'none')),
    steps            JSONB       NOT NULL DEFAULT '{}'::jsonb,
    reversible_until TIMESTAMPTZ,
    status           TEXT        NOT NULL DEFAULT 'planned' CHECK (status IN ('planned', 'executing', 'done', 'failed')),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (kind = 'none' OR reversible_until IS NOT NULL)
);

-- The ledger. Each row's hash covers the row before it:
--   hash = SHA-256(prev_hash || seq || len(intent_id) || intent_id || len(event) || event || payload_hash)
-- with seq as 8 big-endian bytes and lengths as 4 big-endian bytes, the same
-- bytes the Go code hashes (gateway/internal/domain/ledger.go).
CREATE TABLE ledger (
    seq          BIGINT PRIMARY KEY CHECK (seq >= 1),
    intent_id    TEXT        NOT NULL REFERENCES payment_intents (id),
    event        TEXT        NOT NULL CHECK (event IN ('denied', 'approved', 'settled', 'failed', 'reversed')),
    payload_hash BYTEA       NOT NULL CHECK (octet_length(payload_hash) = 32),
    prev_hash    BYTEA       NOT NULL CHECK (octet_length(prev_hash) = 32),
    hash         BYTEA       NOT NULL UNIQUE CHECK (octet_length(hash) = 32),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX ledger_intent_id_idx ON ledger (intent_id);

-- +goose StatementBegin
CREATE FUNCTION ledger_row_hash(prev BYTEA, seq BIGINT, intent_id TEXT, event TEXT, payload BYTEA)
RETURNS BYTEA LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT sha256(
        prev
        || int8send(seq)
        || int4send(octet_length(intent_id)) || convert_to(intent_id, 'UTF8')
        || int4send(octet_length(event))     || convert_to(event, 'UTF8')
        || payload)
$$;
-- +goose StatementEnd

-- New rows must extend the chain exactly: next seq, pointing at the last
-- hash, with a hash the database can recompute itself.
-- +goose StatementBegin
CREATE FUNCTION ledger_check_append() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    last_seq  BIGINT;
    last_hash BYTEA;
BEGIN
    SELECT l.seq, l.hash INTO last_seq, last_hash FROM ledger l ORDER BY l.seq DESC LIMIT 1;
    IF NEW.seq <> COALESCE(last_seq, 0) + 1 THEN
        RAISE EXCEPTION 'ledger: expected seq %, got %', COALESCE(last_seq, 0) + 1, NEW.seq
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF NEW.prev_hash <> COALESCE(last_hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea) THEN
        RAISE EXCEPTION 'ledger: seq % does not point at the previous row', NEW.seq
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF NEW.hash <> ledger_row_hash(NEW.prev_hash, NEW.seq, NEW.intent_id, NEW.event, NEW.payload_hash) THEN
        RAISE EXCEPTION 'ledger: seq % has a wrong hash', NEW.seq
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION ledger_is_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'ledger is append-only: % is not allowed', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER ledger_check_append
    BEFORE INSERT ON ledger
    FOR EACH ROW EXECUTE FUNCTION ledger_check_append();

CREATE TRIGGER ledger_no_update_or_delete
    BEFORE UPDATE OR DELETE ON ledger
    FOR EACH ROW EXECUTE FUNCTION ledger_is_append_only();

CREATE TRIGGER ledger_no_truncate
    BEFORE TRUNCATE ON ledger
    FOR EACH STATEMENT EXECUTE FUNCTION ledger_is_append_only();

-- Recomputes the whole chain; returns the first broken seq, or NULL if intact.
-- Used by GET /v1/ledger/verify and by the tamper tests.
-- +goose StatementBegin
CREATE FUNCTION ledger_first_broken_seq() RETURNS BIGINT
LANGUAGE plpgsql STABLE AS $$
DECLARE
    r        RECORD;
    expected BIGINT := 1;
    prev     BYTEA  := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
BEGIN
    FOR r IN SELECT seq, intent_id, event, payload_hash, prev_hash, hash FROM ledger ORDER BY seq LOOP
        IF r.seq <> expected OR r.prev_hash <> prev
           OR r.hash <> ledger_row_hash(r.prev_hash, r.seq, r.intent_id, r.event, r.payload_hash) THEN
            RETURN r.seq;
        END IF;
        prev := r.hash;
        expected := expected + 1;
    END LOOP;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- Transactional outbox: written in the same transaction as the state change,
-- then published to NATS by the drainer. published_at stays NULL until the
-- broker has acknowledged the event.
CREATE TABLE outbox (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    topic        TEXT        NOT NULL CHECK (topic ~ '^[a-z0-9_]+(\.[a-z0-9_]+)+$'),
    payload      JSONB       NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ,
    attempts     INTEGER     NOT NULL DEFAULT 0,
    last_error   TEXT
);
CREATE INDEX outbox_unpublished_idx ON outbox (id) WHERE published_at IS NULL;

-- Wake the drainer as soon as an event commits, instead of waiting for its next poll.
-- +goose StatementBegin
CREATE FUNCTION outbox_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('piegen_outbox', NEW.id::text);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER outbox_notify
    AFTER INSERT ON outbox
    FOR EACH ROW EXECUTE FUNCTION outbox_notify();

-- +goose Down

DROP TABLE outbox;
DROP FUNCTION outbox_notify();
DROP FUNCTION ledger_first_broken_seq();
DROP TABLE ledger;
DROP FUNCTION ledger_is_append_only();
DROP FUNCTION ledger_check_append();
DROP FUNCTION ledger_row_hash(BYTEA, BIGINT, TEXT, TEXT, BYTEA);
DROP TABLE reversal_plans;
DROP TABLE decisions;
DROP TABLE payment_intents;
DROP TABLE mandates;
DROP FUNCTION mandates_terms_are_immutable();
DROP TABLE agents;
DROP TABLE users;
