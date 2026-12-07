package beichensql

// A regular quote keeps its original freshness rules. Grace requires durable
// temporary-failure evidence written by the billing sync, and applies only
// after the original quote has expired.
const PanelQuoteIdentitySQL = `(COALESCE(snap.credential_ciphertext_sha256=sha256(c.credential_ciphertext),snap.credential_revision=c.updated_at)
 AND (e.group_id IS NULL OR snap.group_id=e.group_id)
 AND (e.evidence_since=e.revision OR snap.effective_at>=e.evidence_since))`

const panelQuoteFreshSQL = `(snap.expires_at>statement_timestamp() AND ` + PanelQuoteIdentitySQL + `
 AND e.multiplier_at<=snap.effective_at
 AND (e.multiplier_stale_at IS NULL OR e.multiplier_stale_at>statement_timestamp()))`

const PriceGraceSQL = `COALESCE(grace.until_at>statement_timestamp(),false)`

const PanelQuoteCurrentSQL = `(` + panelQuoteFreshSQL + ` OR ` + PriceGraceSQL + `)`

const PanelTermsSQL = `(
 SELECT term.value FROM jsonb_each(snap.model_pricing) term
 WHERE lower(term.key)=lower(k.model_id::text)
 ORDER BY term.key COLLATE "C" LIMIT 1
)`

// PanelQuoteJoinsSQL supplies the latest channel snapshot. Grace is accepted
// only with the exact failure marker for this snapshot, group and multiplier
// version. A definitive failure marker keeps the same snapshot blocked through
// later transient errors until a new successful quote replaces it.
const PanelQuoteJoinsSQL = `
LEFT JOIN LATERAL (
 SELECT effective_at,expires_at,credential_revision,credential_ciphertext_sha256,group_id,multiplier_version,model_pricing
 FROM beichen_panel_snapshots WHERE credential_id=e.credential_id AND effective_at<=statement_timestamp()
 ORDER BY effective_at DESC LIMIT 1
) snap ON true
LEFT JOIN beichen_multiplier_versions quote_rate ON quote_rate.id=snap.multiplier_version
 AND quote_rate.credential_id=e.credential_id AND quote_rate.effective_at<=snap.effective_at
LEFT JOIN LATERAL (
 SELECT e.price_grace_valid_until AS until_at
 WHERE NOT COALESCE(` + panelQuoteFreshSQL + `,false)
   AND snap.expires_at<=statement_timestamp()
   AND e.price_grace_failure_at BETWEEN snap.expires_at AND statement_timestamp()
   AND e.price_grace_valid_until>statement_timestamp()
   AND e.price_grace_snapshot_at=snap.effective_at
   AND e.price_grace_group_id=snap.group_id
   AND e.price_grace_multiplier_version=snap.multiplier_version
   AND (e.price_invalidated_at IS NULL OR e.price_invalidated_at<snap.effective_at)
   AND snap.effective_at>statement_timestamp()-` + GraceWindowSQL + `
   AND e.billing_at>statement_timestamp()-` + GraceWindowSQL + `
   AND e.key_enabled AND ` + CatalogAuthReadySQL + `
   AND snap.group_id IS NOT NULL AND snap.effective_at>=e.evidence_since
   AND snap.credential_revision=e.revision
   AND COALESCE(snap.credential_ciphertext_sha256=sha256(c.credential_ciphertext),true)
   AND quote_rate.id=e.multiplier_version AND quote_rate.group_id=snap.group_id
 OFFSET 0
) grace ON true
`

// A complete manual price covers the usage without the saved follow quote.
const manualPriceCompleteSQL = `(price.mode='manual' AND
 price.school_input IS NOT NULL AND price.school_output IS NOT NULL AND
 price.school_cache_read IS NOT NULL AND price.school_cache_write IS NOT NULL)`

// PriceJoinsSQL uses alias c for the credential, e for KeyEvidenceSQL, and
// k.model_id for the model. The live lookup supplies current manual prices.
// During grace the historical lookup supplies the original upstream rates.
const PriceJoinsSQL = PanelQuoteJoinsSQL + `
CROSS JOIN LATERAL beichen_price_at(e.credential_id,k.model_id::text,statement_timestamp()) live
` + SelectedPriceJoinsSQL

// SelectedPriceJoinsSQL combines the caller's live price with the saved
// upstream rates when the panel snapshot is eligible for grace.
const SelectedPriceJoinsSQL = `
LEFT JOIN LATERAL (
 SELECT * FROM beichen_price_at(e.credential_id,k.model_id::text,snap.effective_at) WHERE ` + PriceGraceSQL + `
) saved ON true
CROSS JOIN LATERAL (
 SELECT live.mode,live.school_version,
   CASE WHEN ` + PriceGraceSQL + ` THEN saved.upstream_version ELSE live.upstream_version END AS upstream_version,
   CASE WHEN ` + PriceGraceSQL + ` THEN saved.multiplier_version ELSE live.multiplier_version END AS multiplier_version,
   CASE WHEN ` + PriceGraceSQL + ` THEN saved.upstream_input ELSE live.upstream_input END AS upstream_input,
   CASE WHEN ` + PriceGraceSQL + ` THEN saved.upstream_output ELSE live.upstream_output END AS upstream_output,
   CASE WHEN ` + PriceGraceSQL + ` THEN saved.upstream_cache_read ELSE live.upstream_cache_read END AS upstream_cache_read,
   CASE WHEN ` + PriceGraceSQL + ` THEN saved.upstream_cache_write ELSE live.upstream_cache_write END AS upstream_cache_write,
   CASE WHEN ` + PriceGraceSQL + ` AND live.mode='follow' THEN saved.upstream_input ELSE live.school_input END AS school_input,
   CASE WHEN ` + PriceGraceSQL + ` AND live.mode='follow' THEN saved.upstream_output ELSE live.school_output END AS school_output,
   CASE WHEN ` + PriceGraceSQL + ` AND live.mode='follow' THEN saved.upstream_cache_read ELSE live.school_cache_read END AS school_cache_read,
   CASE WHEN ` + PriceGraceSQL + ` AND live.mode='follow' THEN saved.upstream_cache_write ELSE live.school_cache_write END AS school_cache_write
) price
LEFT JOIN beichen_price_versions version ON version.id=price.upstream_version
`

const priceGraceUsedSQL = `(` + PriceGraceSQL + ` AND NOT ` + manualPriceCompleteSQL + `)`

const ModelPriceGraceAtSQL = `CASE WHEN ` + priceGraceUsedSQL + `
 AND (version.source='panel' OR NULLIF(` + PanelTermsSQL + `,'null'::jsonb) IS NOT NULL)
 THEN e.billing_at END`

const PanelValidUntilSQL = `CASE WHEN ` + priceGraceUsedSQL + ` THEN grace.until_at ELSE snap.expires_at END`

const GraceDispatchSnapshotSQL = `CASE WHEN ` + priceGraceUsedSQL + ` THEN to_jsonb(price) || jsonb_build_object(
   'upstream_source',version.source,'terms',NULLIF(` + PanelTermsSQL + `,'null'::jsonb),
   'condition_multiplier_version',quote_rate.id,'condition_multiplier',quote_rate.multiplier,
   'credential_revision',e.revision,'group_id',snap.group_id,'price_snapshot_at',snap.effective_at,
   'price_grace',true,'price_last_success_at',e.billing_at
 ) END`

// The same selected rates feed the reference quote and the immutable dispatch
// record. Historical reads keep using the original database function.
const DispatchSnapshotSQL = `COALESCE(` + GraceDispatchSnapshotSQL + `,
 beichen_dispatch_quote_at(e.credential_id,k.model_id::text,statement_timestamp()))`
