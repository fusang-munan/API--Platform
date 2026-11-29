ALTER TABLE beichen_panel_accounts
  ADD COLUMN session_generation uuid NOT NULL DEFAULT gen_random_uuid(),
  ADD COLUMN next_attempt timestamptz;

ALTER TABLE beichen_website_key_sync
  ADD COLUMN failure_count integer NOT NULL DEFAULT 0;

CREATE TABLE provider_catalog_retries (
  credential_id uuid PRIMARY KEY REFERENCES provider_credentials(id) ON DELETE CASCADE,
  last_started_at timestamptz NOT NULL,
  next_attempt timestamptz,
  failure_count integer NOT NULL DEFAULT 1 CHECK (failure_count BETWEEN 0 AND 7)
);

ALTER TABLE beichen_probe_usage ADD COLUMN credential_revision timestamptz;
CREATE INDEX beichen_probe_usage_job_route ON beichen_probe_usage
  (job_id, credential_id, model, protocol, checked_at);

ALTER TABLE beichen_probe_jobs ADD COLUMN next_attempt timestamptz;

ALTER TABLE beichen_usage_checkpoints ADD COLUMN retry_at timestamptz;

CREATE TABLE beichen_receipt_scan_progress (
  credential_id uuid PRIMARY KEY REFERENCES provider_credentials(id) ON DELETE CASCADE,
  checkpoint jsonb NOT NULL DEFAULT '{}',
  lease_id uuid,
  lease_until timestamptz,
  next_attempt timestamptz,
  updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
