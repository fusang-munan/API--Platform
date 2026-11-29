ALTER TABLE beichen_datasets ADD COLUMN catalog_complete_at timestamptz;

ALTER TABLE beichen_probe_usage ADD COLUMN retry_at timestamptz;
CREATE INDEX beichen_probe_usage_retry ON beichen_probe_usage (credential_id, credential_revision, retry_at)
  WHERE retry_at IS NOT NULL;

ALTER TABLE beichen_usage_checkpoints
  ADD COLUMN confirmed_through timestamptz,
  ADD COLUMN lease_id uuid,
  ADD COLUMN lease_until timestamptz,
  ADD CHECK ((lease_id IS NULL) = (lease_until IS NULL));

UPDATE beichen_usage_checkpoints
SET confirmed_through=last_success
WHERE caught_up AND last_error IS NULL;
