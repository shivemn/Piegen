-- A mandate is changed by signing a new version; the old version becomes
-- 'superseded' rather than 'revoked', so history shows which one replaced it.

-- +goose Up
ALTER TABLE mandates DROP CONSTRAINT mandates_status_check;
ALTER TABLE mandates ADD CONSTRAINT mandates_status_check
    CHECK (status IN ('active', 'revoked', 'exhausted', 'superseded'));

-- At most one active version per mandate.
CREATE UNIQUE INDEX mandates_one_active_version_idx ON mandates (id) WHERE status = 'active';

-- +goose Down
DROP INDEX mandates_one_active_version_idx;
UPDATE mandates SET status = 'revoked' WHERE status = 'superseded';
ALTER TABLE mandates DROP CONSTRAINT mandates_status_check;
ALTER TABLE mandates ADD CONSTRAINT mandates_status_check
    CHECK (status IN ('active', 'revoked', 'exhausted'));
