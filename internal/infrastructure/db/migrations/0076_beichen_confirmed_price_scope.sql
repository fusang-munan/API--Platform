CREATE TABLE IF NOT EXISTS beichen_model_price_defaults (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  provider_id uuid NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
  model citext NOT NULL,
  actor_id uuid NOT NULL REFERENCES users(id),
  effective_at timestamptz NOT NULL,
  mode text NOT NULL CHECK (mode IN ('manual', 'follow')),
  input_rate bigint CHECK (input_rate BETWEEN 0 AND 1000000000000),
  output_rate bigint CHECK (output_rate BETWEEN 0 AND 1000000000000),
  cache_read_rate bigint CHECK (cache_read_rate BETWEEN 0 AND 1000000000000),
  cache_write_rate bigint CHECK (cache_write_rate BETWEEN 0 AND 1000000000000),
  CHECK ((mode='manual' AND input_rate IS NOT NULL AND output_rate IS NOT NULL)
    OR (mode='follow' AND num_nonnulls(input_rate,output_rate,cache_read_rate,cache_write_rate)=0))
);

CREATE INDEX IF NOT EXISTS beichen_model_price_defaults_lookup
  ON beichen_model_price_defaults(provider_id,model,effective_at DESC,id DESC);

-- Keep the original quote and receipt resolution intact. Only the school
-- track can fall back to a case variant or an explicitly configured default.
CREATE INDEX IF NOT EXISTS beichen_school_price_case_lookup
  ON beichen_price_versions(credential_id, (model::citext), effective_at DESC, id DESC)
  WHERE track='school';

DO $$
BEGIN
  IF to_regprocedure('beichen_price_at_per_key(uuid,text,timestamp with time zone)') IS NULL THEN
    ALTER FUNCTION beichen_price_at(uuid,text,timestamptz) RENAME TO beichen_price_at_per_key;
  END IF;
END
$$;

CREATE OR REPLACE FUNCTION beichen_price_at(p_credential uuid, p_model text, p_time timestamptz)
RETURNS TABLE (
  mode text, upstream_version bigint, multiplier_version bigint, school_version bigint,
  upstream_input numeric, upstream_output numeric, upstream_cache_read numeric, upstream_cache_write numeric,
  school_input numeric, school_output numeric, school_cache_read numeric, school_cache_write numeric
)
LANGUAGE sql STABLE AS $$
  SELECT COALESCE(variant.basis, fallback.mode, exact.mode),
    exact.upstream_version, exact.multiplier_version, COALESCE(exact.school_version,variant.id),
    exact.upstream_input, exact.upstream_output, exact.upstream_cache_read, exact.upstream_cache_write,
    CASE WHEN variant.basis='manual' THEN variant.input_rate
         WHEN fallback.mode='manual' THEN fallback.input_rate ELSE exact.school_input END,
    CASE WHEN variant.basis='manual' THEN variant.output_rate
         WHEN fallback.mode='manual' THEN fallback.output_rate ELSE exact.school_output END,
    CASE WHEN variant.basis='manual' THEN variant.cache_read_rate
         WHEN fallback.mode='manual' THEN fallback.cache_read_rate ELSE exact.school_cache_read END,
    CASE WHEN variant.basis='manual' THEN variant.cache_write_rate
         WHEN fallback.mode='manual' THEN fallback.cache_write_rate ELSE exact.school_cache_write END
  FROM beichen_price_at_per_key(p_credential,p_model,p_time) exact
  LEFT JOIN LATERAL (
    SELECT id,basis,input_rate,output_rate,cache_read_rate,cache_write_rate
    FROM beichen_price_versions
    WHERE exact.school_version IS NULL AND credential_id=p_credential AND model::citext=p_model::citext
      AND track='school' AND effective_at<=p_time
    ORDER BY effective_at DESC,id DESC LIMIT 1
  ) variant ON true
  LEFT JOIN LATERAL (
    SELECT d.mode,d.input_rate,d.output_rate,d.cache_read_rate,d.cache_write_rate
    FROM provider_credentials c
    JOIN provider_model_catalog k ON k.credential_id=c.id AND k.provider_id=c.provider_id
      AND k.model_id=p_model::citext AND k.created_at<=p_time
    JOIN beichen_model_price_defaults d ON d.provider_id=c.provider_id AND d.model=k.model_id
      AND d.effective_at<=c.created_at AND d.effective_at<=p_time
    WHERE exact.school_version IS NULL AND variant.id IS NULL AND c.id=p_credential
    ORDER BY d.effective_at DESC,d.id DESC LIMIT 1
  ) fallback ON true;
$$;
