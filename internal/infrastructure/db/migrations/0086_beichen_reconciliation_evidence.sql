-- Existing export rows are derived from the official Billed Cost (USD) column.
-- Manual day summaries retain the legacy Beichen balance-unit contract.
ALTER TABLE beichen_daily_usage
  ADD COLUMN currency text GENERATED ALWAYS AS (CASE WHEN source = 'export' THEN 'USD'::text END) STORED,
  DROP CONSTRAINT beichen_daily_usage_pkey,
  ADD PRIMARY KEY (credential_id, day, model, source);

ALTER TABLE beichen_key_usage_days
  DROP CONSTRAINT beichen_key_usage_days_pkey,
  ADD CONSTRAINT beichen_key_usage_days_identity UNIQUE NULLS NOT DISTINCT (credential_id, key_digest, day, website_key_id),
  DROP CONSTRAINT beichen_key_usage_days_credential_id_fkey,
  ADD CONSTRAINT beichen_key_usage_days_credential_id_fkey
    FOREIGN KEY (credential_id) REFERENCES provider_credentials(id) ON DELETE RESTRICT;

ALTER TABLE beichen_usage_checkpoints
  DROP CONSTRAINT beichen_usage_checkpoints_pkey,
  ADD PRIMARY KEY (credential_id, upstream_key_id, revision),
  DROP CONSTRAINT beichen_usage_checkpoints_credential_id_fkey,
  ADD CONSTRAINT beichen_usage_checkpoints_credential_id_fkey
    FOREIGN KEY (credential_id) REFERENCES provider_credentials(id) ON DELETE RESTRICT;

ALTER TABLE beichen_receipt_scan_progress
  DROP CONSTRAINT beichen_receipt_scan_progress_credential_id_fkey,
  ADD CONSTRAINT beichen_receipt_scan_progress_credential_id_fkey
    FOREIGN KEY (credential_id) REFERENCES provider_credentials(id) ON DELETE RESTRICT;

CREATE INDEX gateway_calls_beichen_receipt_response ON gateway_calls (beichen_receipt_response_id)
  WHERE beichen_receipt_response_id IS NOT NULL;
CREATE INDEX beichen_upstream_usage_receipt_candidates ON beichen_upstream_usage_rows
  (provider_id, upstream_key_id, request_id, lower(model), occurred_at) WHERE request_id IS NOT NULL;

ALTER TABLE billing_checks ADD COLUMN upstream_currency text, ADD COLUMN upstream_actual_cost numeric;

-- Clear derived comparisons that may have treated old export amounts as CNY.
UPDATE billing_checks b SET upstream_credits=NULL, diff_credits=NULL, status='missing',
    upstream_currency=u.currency, upstream_actual_cost=u.billed_upstream_micros * 0.000001::numeric
  FROM beichen_daily_usage u
  WHERE u.source='export' AND (b.provider_id,b.credential_id,b.model,b.day)=(u.provider_id,u.credential_id,u.model,u.day);
