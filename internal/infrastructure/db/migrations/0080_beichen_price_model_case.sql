-- Upstream responses may echo the dispatched spelling while the catalog keeps
-- a different case for history. Compare and associate prices case-insensitively
-- without rewriting either stored spelling.
CREATE INDEX IF NOT EXISTS beichen_price_versions_model_case_lookup
  ON beichen_price_versions(credential_id, track, (lower(model)), effective_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS provider_model_catalog_active_model_case_lookup
  ON provider_model_catalog(provider_id, (lower(btrim(model_id::text))), credential_id)
  WHERE status='active';

CREATE OR REPLACE FUNCTION beichen_price_at_per_key(p_credential uuid, p_model text, p_time timestamptz)
RETURNS TABLE (
  mode text, upstream_version bigint, multiplier_version bigint, school_version bigint,
  upstream_input numeric, upstream_output numeric, upstream_cache_read numeric, upstream_cache_write numeric,
  school_input numeric, school_output numeric, school_cache_read numeric, school_cache_write numeric
)
LANGUAGE sql STABLE AS $$
  SELECT COALESCE(s.basis, 'follow'), u.id,
    CASE WHEN u.basis = 'base' AND (m.stale_at IS NULL OR p_time < m.stale_at) THEN m.id END,
    s.id, r.input, r.output, r.cache_read, r.cache_write,
    CASE WHEN s.basis = 'manual' THEN s.input_rate ELSE r.input END,
    CASE WHEN s.basis = 'manual' THEN s.output_rate ELSE r.output END,
    CASE WHEN s.basis = 'manual' THEN s.cache_read_rate ELSE r.cache_read END,
    CASE WHEN s.basis = 'manual' THEN s.cache_write_rate ELSE r.cache_write END
  FROM (VALUES (1)) AS seed(n)
  LEFT JOIN LATERAL (
    SELECT * FROM beichen_panel_snapshots
    WHERE credential_id = p_credential AND effective_at <= p_time
    ORDER BY effective_at DESC LIMIT 1
  ) panel ON true
  LEFT JOIN LATERAL (
    SELECT * FROM beichen_price_versions
    WHERE credential_id = p_credential AND lower(model) = lower(p_model)
      AND track = 'upstream' AND effective_at <= p_time
      AND (
        (panel.effective_at IS NULL AND source IN ('billing','csv') AND NOT EXISTS (
          SELECT 1 FROM beichen_multiplier_versions known
          WHERE known.credential_id = p_credential AND known.effective_at <= p_time AND known.group_id IS NOT NULL
        ))
        OR (source IN ('panel','derived_from_usage') AND effective_at = panel.effective_at AND p_time < panel.expires_at
          AND (source = 'panel' OR (group_id = panel.group_id AND NOT EXISTS (
            SELECT 1 FROM jsonb_each(panel.model_pricing) term
            WHERE lower(term.key) = lower(p_model)
          )))
          AND NOT EXISTS (
            SELECT 1 FROM provider_credentials c WHERE c.id = p_credential AND c.updated_at <= p_time
              AND NOT COALESCE(panel.credential_ciphertext_sha256 = sha256(c.credential_ciphertext),
                               panel.credential_revision = c.updated_at)
          ))
      )
    ORDER BY effective_at DESC, (source='panel') DESC, id DESC LIMIT 1
  ) u ON true
  LEFT JOIN LATERAL (
    SELECT * FROM beichen_price_versions
    WHERE credential_id = p_credential AND lower(model) = lower(p_model)
      AND track = 'school' AND effective_at <= p_time
    ORDER BY effective_at DESC, id DESC LIMIT 1
  ) s ON true
  LEFT JOIN LATERAL (
    SELECT id, multiplier, stale_at FROM beichen_multiplier_versions
    WHERE u.id IS NOT NULL AND credential_id = p_credential AND effective_at <= p_time
      AND (u.source IN ('billing','csv') OR id = panel.multiplier_version)
    ORDER BY effective_at DESC, id DESC LIMIT 1
  ) m ON true
  CROSS JOIN LATERAL (SELECT CASE
    WHEN m.stale_at <= p_time AND (u.basis = 'base' OR u.source = 'billing') THEN NULL
    WHEN u.basis = 'effective' THEN 1::numeric ELSE m.multiplier END AS factor) f
  CROSS JOIN LATERAL (SELECT
    u.input_rate * f.factor AS input,
    u.output_rate * f.factor AS output,
    u.cache_read_rate * f.factor AS cache_read,
    u.cache_write_rate * f.factor AS cache_write
  ) r;
$$;
