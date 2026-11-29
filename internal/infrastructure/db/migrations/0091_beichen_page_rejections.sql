-- Preserve isolated malformed website rows for diagnostics and automatic retry.
CREATE TABLE beichen_page_rejections (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  stage text NOT NULL CHECK (stage IN ('archive','receipt')),
  provider_id uuid NOT NULL REFERENCES providers(id) ON DELETE RESTRICT,
  credential_id uuid NOT NULL REFERENCES provider_credentials(id) ON DELETE RESTRICT,
  upstream_user_id bigint CHECK (upstream_user_id >= 0),
  upstream_key_id bigint CHECK (upstream_key_id >= 0),
  row_id bigint CHECK (row_id > 0),
  page integer NOT NULL CHECK (page > 0),
  item_index integer NOT NULL CHECK (item_index >= 0),
  model text,
  occurred_at timestamptz,
  reason_code text NOT NULL CHECK (reason_code IN (
    'invalid_row_json',
    'invalid_row_identity',
    'invalid_row_field',
    'invalid_actual_cost',
    'conflicting_cache_creation'
  )),
  row_digest bytea NOT NULL CHECK (octet_length(row_digest)=32),
  attempts integer NOT NULL DEFAULT 1 CHECK (attempts > 0),
  first_seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  last_seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  next_attempt timestamptz NOT NULL DEFAULT clock_timestamp()+interval '1 minute',
  resolved_at timestamptz,
  UNIQUE (stage,credential_id,upstream_key_id,upstream_user_id,row_digest)
);

CREATE INDEX beichen_page_rejections_pending
  ON beichen_page_rejections (credential_id,stage,next_attempt)
  WHERE resolved_at IS NULL;
