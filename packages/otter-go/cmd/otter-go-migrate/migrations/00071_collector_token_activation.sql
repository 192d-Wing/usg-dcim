-- +goose Up
-- Set when a collector first signs in with its enrollment token. A token
-- that is not used within an hour of enrollment never becomes valid, which
-- also keeps tokens issued before this column existed unusable.
ALTER TABLE collectors ADD COLUMN enrollment_activated_at TIMESTAMPTZ;
CREATE INDEX ix_collectors_enrollment_token_hash ON collectors (enrollment_token_hash);

-- +goose Down
DROP INDEX IF EXISTS ix_collectors_enrollment_token_hash;
ALTER TABLE collectors DROP COLUMN IF EXISTS enrollment_activated_at;
