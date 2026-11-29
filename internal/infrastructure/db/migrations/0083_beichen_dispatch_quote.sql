ALTER TABLE gateway_calls ADD COLUMN beichen_dispatch_quote jsonb
  CHECK (jsonb_typeof(beichen_dispatch_quote) = 'object');

-- Capture fixed prices and panel terms from one statement's committed view.
-- A quote with absent rates is still recorded so future prices cannot fill
-- gaps in the evidence for a request that has already been dispatched.
CREATE FUNCTION beichen_dispatch_quote_at(p_credential uuid, p_model text, p_time timestamptz)
RETURNS jsonb LANGUAGE sql STABLE AS $$
  SELECT to_jsonb(p) || jsonb_build_object(
    'upstream_source', version.source,
    'terms', quote.terms,
    'condition_multiplier_version', quote.multiplier_version,
    'condition_multiplier', quote.multiplier
  )
  FROM beichen_price_at(p_credential,p_model,p_time) p
  LEFT JOIN beichen_price_versions version ON version.id=p.upstream_version
  LEFT JOIN LATERAL (
    SELECT pricing.terms,m.id AS multiplier_version,m.multiplier
    FROM (
      SELECT * FROM beichen_panel_snapshots
      WHERE credential_id=p_credential AND effective_at<=p_time
      ORDER BY effective_at DESC LIMIT 1
    ) s
    LEFT JOIN LATERAL (
      SELECT NULLIF(term.value,'null'::jsonb) AS terms
      FROM jsonb_each(s.model_pricing) term
      WHERE lower(term.key)=lower(p_model)
      ORDER BY term.key COLLATE "C" LIMIT 1
    ) pricing ON true
    LEFT JOIN beichen_multiplier_versions m ON m.id=s.multiplier_version
      AND m.credential_id=s.credential_id AND m.effective_at<=s.effective_at
    WHERE p_time<s.expires_at AND NOT EXISTS (
      SELECT 1 FROM provider_credentials credential WHERE credential.id=s.credential_id
        AND credential.updated_at<=p_time
        AND NOT COALESCE(s.credential_ciphertext_sha256=sha256(credential.credential_ciphertext),
                         s.credential_revision=credential.updated_at)
    )
  ) quote ON true;
$$;
