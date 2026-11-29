-- The migration runner has already recorded checksums for the release's known
-- legacy entries under the migration lock. Require a digest on all new entries.
ALTER TABLE schema_migrations
    ALTER COLUMN checksum_sha256 SET NOT NULL,
    ADD CONSTRAINT schema_migrations_sha256_check CHECK (checksum_sha256 ~ '^[0-9a-f]{64}$');
