-- Tasks 31-32: undo (running a payment's reversal plan), the kill switch,
-- and the weekly refund drill.

-- +goose Up
-- How a plan's runs went. attempts counts refunds asked of the rail; each
-- attempt has its own refund_ref (the client_ref the rail dedupes on).
ALTER TABLE reversal_plans
    ADD COLUMN attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    ADD COLUMN requested_via   TEXT CHECK (requested_via IN ('user', 'contain')),
    ADD COLUMN refund_ref      TEXT,
    ADD COLUMN refund_id       TEXT,
    ADD COLUMN last_error      TEXT,
    ADD COLUMN next_attempt_at TIMESTAMPTZ,
    ADD CONSTRAINT reversal_plans_started CHECK ((attempts = 0) = (requested_via IS NULL)),
    ADD CONSTRAINT reversal_plans_ref CHECK ((attempts = 0) = (refund_ref IS NULL));
CREATE INDEX reversal_plans_open_idx ON reversal_plans (status, next_attempt_at)
    WHERE attempts > 0 AND status IN ('planned', 'executing');

-- Payments decided before plans were written get one now: a refund, open
-- for 7 days from when the payment was made.
INSERT INTO reversal_plans (intent_id, kind, steps, reversible_until)
SELECT p.id, 'refund',
       jsonb_build_object('action', 'upi.pay', 'inverse', 'upi.refund', 'amount_paise', p.amount_paise),
       p.created_at + interval '7 days'
FROM payment_intents p
WHERE p.state IN ('authorised', 'pending_approval', 'submitted', 'pending_check', 'settled')
  AND NOT EXISTS (SELECT 1 FROM reversal_plans r WHERE r.intent_id = p.id);

-- A finished plan stays finished, and what a plan undoes never changes.
-- +goose StatementBegin
CREATE FUNCTION reversal_plans_final() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status = 'done' THEN
        RAISE EXCEPTION 'reversal of % is done', OLD.intent_id;
    END IF;
    IF (NEW.intent_id, NEW.kind, NEW.steps, NEW.reversible_until) IS DISTINCT FROM
       (OLD.intent_id, OLD.kind, OLD.steps, OLD.reversible_until) THEN
        RAISE EXCEPTION 'reversal plan of % cannot be changed', OLD.intent_id;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER reversal_plans_final BEFORE UPDATE ON reversal_plans
    FOR EACH ROW EXECUTE FUNCTION reversal_plans_final();

-- The kill switch cancels pending approvals.
ALTER TABLE approvals DROP CONSTRAINT approvals_decided_via_check,
    ADD CONSTRAINT approvals_decided_via_check CHECK (decided_via IN ('inbox', 'push', 'expiry', 'contain'));

-- One row per drill: a ₹1 payment to the drill payee, then its inverse.
CREATE TABLE drills (
    id          BIGSERIAL PRIMARY KEY,
    inverse     TEXT        NOT NULL,
    ok          BOOLEAN     NOT NULL,
    detail      TEXT        NOT NULL DEFAULT '',
    rail_txn_id TEXT,
    refund_id   TEXT,
    started_at  TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ NOT NULL CHECK (finished_at >= started_at)
);
CREATE INDEX drills_inverse_started_idx ON drills (inverse, started_at DESC);

-- +goose Down
DROP TABLE drills;
-- Decided approvals can't be edited, so rows cancelled by the kill switch
-- keep 'contain'; the old check is restored for new rows only.
ALTER TABLE approvals DROP CONSTRAINT approvals_decided_via_check,
    ADD CONSTRAINT approvals_decided_via_check CHECK (decided_via IN ('inbox', 'push', 'expiry')) NOT VALID;
DROP TRIGGER reversal_plans_final ON reversal_plans;
DROP FUNCTION reversal_plans_final();
DROP INDEX reversal_plans_open_idx;
ALTER TABLE reversal_plans
    DROP CONSTRAINT reversal_plans_ref,
    DROP CONSTRAINT reversal_plans_started,
    DROP COLUMN next_attempt_at,
    DROP COLUMN last_error,
    DROP COLUMN refund_id,
    DROP COLUMN refund_ref,
    DROP COLUMN requested_via,
    DROP COLUMN attempts;
