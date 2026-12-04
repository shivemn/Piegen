-- Task 28: a payment parked for approval gets an approval record with its
-- own expiry. One per payment. The user who owns the mandate decides; if
-- nobody does by expires_at, it expires and its budget hold is released.

-- +goose Up
CREATE TABLE approvals (
    intent_id   TEXT        PRIMARY KEY REFERENCES payment_intents (id),
    user_id     TEXT        NOT NULL REFERENCES users (id),
    status      TEXT        NOT NULL DEFAULT 'pending'
                            CHECK (status IN ('pending', 'approved', 'denied', 'expired')),
    expires_at  TIMESTAMPTZ NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    decided_at  TIMESTAMPTZ,
    decided_via TEXT        CHECK (decided_via IN ('inbox', 'push', 'expiry')),
    CHECK (expires_at > created_at),
    -- decided exactly when no longer pending, and by something
    CHECK ((status = 'pending') = (decided_at IS NULL)),
    CHECK ((status = 'pending') = (decided_via IS NULL)),
    CHECK (status <> 'expired' OR decided_via = 'expiry')
);

-- The inbox and the reconciler both look for pending approvals by time.
CREATE INDEX approvals_pending_by_user ON approvals (user_id, expires_at) WHERE status = 'pending';
CREATE INDEX approvals_pending_by_expiry ON approvals (expires_at) WHERE status = 'pending';

-- A decided approval is final.
CREATE FUNCTION approvals_final() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status <> 'pending' THEN
        RAISE EXCEPTION 'approval % is already %', OLD.intent_id, OLD.status;
    END IF;
    IF NEW.intent_id <> OLD.intent_id OR NEW.user_id <> OLD.user_id OR NEW.expires_at <> OLD.expires_at
       OR NEW.created_at <> OLD.created_at THEN
        RAISE EXCEPTION 'only the decision of approval % can change', OLD.intent_id;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER approvals_final BEFORE UPDATE ON approvals FOR EACH ROW EXECUTE FUNCTION approvals_final();
CREATE FUNCTION approvals_no_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'approvals are kept: % cannot be deleted', OLD.intent_id;
END $$;
CREATE TRIGGER approvals_no_delete BEFORE DELETE ON approvals FOR EACH ROW EXECUTE FUNCTION approvals_no_delete();

-- +goose Down
DROP TABLE approvals;
DROP FUNCTION approvals_final();
DROP FUNCTION approvals_no_delete();
