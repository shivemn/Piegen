-- Task 30: PIN step-up for high-value approvals, and the approval-fatigue
-- guard's agent suspensions.

-- +goose Up
-- users.pin_hash exists since the first migration; add lockout tracking.
ALTER TABLE users
    ADD COLUMN pin_failures     INT         NOT NULL DEFAULT 0 CHECK (pin_failures >= 0),
    ADD COLUMN pin_locked_until TIMESTAMPTZ,
    ADD CONSTRAINT users_pin_hash_format CHECK (pin_hash IS NULL OR pin_hash LIKE 'pbkdf2-sha256$%');

-- Whether approving needs the PIN is fixed when the payment is parked, so a
-- later change to the threshold never changes a waiting approval.
ALTER TABLE approvals ADD COLUMN step_up BOOLEAN NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION approvals_final() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status <> 'pending' THEN
        RAISE EXCEPTION 'approval % is already %', OLD.intent_id, OLD.status;
    END IF;
    IF NEW.intent_id <> OLD.intent_id OR NEW.user_id <> OLD.user_id OR NEW.expires_at <> OLD.expires_at
       OR NEW.created_at <> OLD.created_at OR NEW.step_up <> OLD.step_up THEN
        RAISE EXCEPTION 'only the decision of approval % can change', OLD.intent_id;
    END IF;
    RETURN NEW;
END $$;

-- +goose Down
CREATE OR REPLACE FUNCTION approvals_final() RETURNS trigger LANGUAGE plpgsql AS $$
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
ALTER TABLE approvals DROP COLUMN step_up;
ALTER TABLE users DROP CONSTRAINT users_pin_hash_format, DROP COLUMN pin_locked_until, DROP COLUMN pin_failures;
