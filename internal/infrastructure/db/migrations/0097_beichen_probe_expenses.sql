-- Old attempts deliberately retain NULL evidence. Only new, observed dispatches
-- can establish a probe's identity.
ALTER TABLE beichen_probe_usage
  ADD COLUMN manual_diagnostic boolean NOT NULL DEFAULT false,
  ADD COLUMN receipt_upstream_user_id bigint CHECK (receipt_upstream_user_id > 0),
  ADD COLUMN receipt_upstream_key_id bigint CHECK (receipt_upstream_key_id > 0),
  ADD COLUMN receipt_response_id uuid,
  ADD COLUMN receipt_sent_at timestamptz,
  ADD COLUMN receipt_finished_at timestamptz,
  ADD CONSTRAINT beichen_probe_receipt_identity_pair
    CHECK ((receipt_upstream_user_id IS NULL) = (receipt_upstream_key_id IS NULL)),
  ADD CONSTRAINT beichen_probe_receipt_times
    CHECK (receipt_finished_at IS NULL OR (receipt_sent_at IS NOT NULL AND receipt_finished_at >= receipt_sent_at));

CREATE INDEX beichen_probe_usage_response ON beichen_probe_usage(receipt_response_id)
  WHERE receipt_response_id IS NOT NULL;
CREATE INDEX beichen_probe_usage_model_time ON beichen_probe_usage(credential_id, lower(model), checked_at);
CREATE INDEX gateway_calls_beichen_diagnosis_time
  ON gateway_calls(beichen_dispatch_credential_id, lower(beichen_dispatch_model), sent_at)
  WHERE beichen_dispatch_kind='beichen';

-- Receipts previously retained only the website row number. That value is
-- unique inside one website account, so later conflict checks need the account
-- beside the row. Backfill only unambiguous archive matches.
ALTER TABLE beichen_call_receipts
  ADD COLUMN upstream_user_id bigint CHECK (upstream_user_id > 0),
  ADD COLUMN upstream_user_ambiguous boolean NOT NULL DEFAULT false;
WITH candidates AS (
  SELECT r.row_id,r.credential_id,min(u.upstream_user_id) AS account,count(*) AS matches
  FROM beichen_call_receipts r
  JOIN beichen_upstream_usage_rows u ON u.row_id=r.row_id AND u.credential_id=r.credential_id
    AND u.upstream_key_id=r.api_key_id AND u.occurred_at=r.occurred_at
    AND lower(u.model)=lower(r.model) AND u.request_id='client:'||r.response_id::text
  WHERE r.upstream_user_id IS NULL
  GROUP BY r.row_id,r.credential_id
)
UPDATE beichen_call_receipts receipt
SET upstream_user_id=CASE WHEN candidate.matches=1 THEN candidate.account END,
  upstream_user_ambiguous=candidate.matches>1
FROM candidates candidate
WHERE receipt.row_id=candidate.row_id AND receipt.credential_id=candidate.credential_id;

CREATE TABLE beichen_probe_expenses (
  upstream_user_id bigint NOT NULL,
  row_id bigint NOT NULL,
  probe_id uuid NOT NULL UNIQUE REFERENCES beichen_probe_usage(id),
  match_source text NOT NULL DEFAULT 'response_uuid' CHECK (match_source='response_uuid'),
  match_version smallint NOT NULL DEFAULT 1 CHECK (match_version=1),
  confirmed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  confirmed_actual_cost numeric CHECK (confirmed_actual_cost >= 0),
  PRIMARY KEY (upstream_user_id,row_id),
  FOREIGN KEY (upstream_user_id,row_id) REFERENCES beichen_upstream_usage_rows(upstream_user_id,row_id)
);

-- A balance unit in the website archive is distinct from a CSV USD amount.
-- A malformed amount must not prevent other rows from participating.
CREATE VIEW beichen_probe_receipt_candidates AS
SELECT u.provider_id,u.credential_id,u.upstream_user_id,u.row_id,u.occurred_at,
       p.id AS probe_id,p.receipt_response_id AS response_id,
       CASE WHEN u.billing_type=0 AND u.subscription_id IS NULL AND COALESCE(u.currency,'USD')='USD'
          AND u.actual_cost>=0 AND u.actual_cost<1000000000000
          AND scale(trim_scale(u.actual_cost))<=64 THEN u.actual_cost END AS actual_cost
FROM beichen_probe_usage p
JOIN beichen_upstream_usage_rows u ON u.provider_id=p.provider_id AND u.credential_id=p.credential_id
  AND u.upstream_user_id=p.receipt_upstream_user_id AND u.upstream_key_id=p.receipt_upstream_key_id
  AND u.request_id='client:'||p.receipt_response_id::text AND lower(u.model)=lower(p.model)
  AND u.occurred_at BETWEEN p.receipt_sent_at-interval '2 seconds' AND p.receipt_finished_at+interval '2 minutes'
WHERE p.receipt_response_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM beichen_probe_usage other
    WHERE other.receipt_response_id=p.receipt_response_id AND other.id<>p.id)
  AND NOT EXISTS (SELECT 1 FROM beichen_receipt_response_claims c WHERE c.response_id=p.receipt_response_id)
  AND NOT EXISTS (SELECT 1 FROM gateway_calls c WHERE c.beichen_receipt_response_id=p.receipt_response_id)
  AND NOT EXISTS (SELECT 1 FROM beichen_call_receipts r
    WHERE r.response_id=p.receipt_response_id
      OR (r.row_id=u.row_id AND r.credential_id=u.credential_id AND r.upstream_user_id=u.upstream_user_id
        AND r.api_key_id=u.upstream_key_id AND lower(r.model)=lower(u.model)
        AND r.occurred_at=u.occurred_at))
  AND NOT EXISTS (SELECT 1 FROM beichen_call_receipts unresolved
    WHERE unresolved.upstream_user_id IS NULL AND unresolved.row_id=u.row_id
      AND unresolved.credential_id=u.credential_id AND unresolved.api_key_id=u.upstream_key_id
      AND lower(unresolved.model)=lower(u.model) AND unresolved.occurred_at=u.occurred_at)
  AND NOT EXISTS (SELECT 1 FROM beichen_upstream_usage_rows other
    WHERE other.provider_id=u.provider_id AND other.upstream_key_id=u.upstream_key_id
      AND other.request_id=u.request_id AND lower(other.model)=lower(u.model)
      AND other.occurred_at BETWEEN p.receipt_sent_at-interval '2 seconds' AND p.receipt_finished_at+interval '2 minutes'
      AND (other.upstream_user_id,other.row_id)<>(u.upstream_user_id,u.row_id));

-- Keep the original confirmation for audit and read the current archive price.
-- A later identity conflict withdraws the charge from the visible school total.
CREATE VIEW beichen_probe_expenses_current AS
SELECT candidate.*,e.match_source,e.confirmed_at,e.confirmed_actual_cost
FROM beichen_probe_expenses e JOIN beichen_probe_receipt_candidates candidate
  USING (upstream_user_id,row_id,probe_id);
