package beichensql

// A regular quote keeps its original freshness rules. Grace additionally
// requires the same credential revision and exact active multiplier version.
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

// Replaying the original snapshot must stop at the first change of peak
// state. Check real minutes as panelExpiry does, including offset changes.
// For an unreadable schedule, the existing expiry is the only proven limit.
const peakGraceUntilSQL = `CASE
 WHEN quote_rate.peak_enabled=false THEN 'infinity'::timestamptz
 WHEN quote_rate.peak_enabled=true THEN COALESCE((
   SELECT min(t.at)
   FROM LATERAL (
     SELECT CASE WHEN quote_rate.timezone IN ('UTC','Asia/Shanghai') THEN quote_rate.timezone
       ELSE (SELECT name FROM pg_timezone_names WHERE name=quote_rate.timezone) END AS name
     OFFSET 0
   ) zone
   CROSS JOIN LATERAL (SELECT
     CASE WHEN quote_rate.peak_start ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$' THEN quote_rate.peak_start::time END AS starts,
     CASE WHEN quote_rate.peak_end ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$' THEN quote_rate.peak_end::time END AS ends,
     (snap.effective_at AT TIME ZONE zone.name)::time AS original
   ) peak
   CROSS JOIN generate_series(date_trunc('minute',snap.effective_at,'UTC')+interval '1 minute',
     snap.effective_at+interval '48 hours',interval '1 minute') t(at)
   CROSS JOIN LATERAL (SELECT (t.at AT TIME ZONE zone.name)::time AS current) local
   WHERE zone.name IS NOT NULL AND peak.starts<peak.ends
     AND (local.current>=peak.starts AND local.current<peak.ends)
       <> (peak.original>=peak.starts AND peak.original<peak.ends)
 ),snap.expires_at)
 ELSE snap.expires_at END`

// Before grace existed, a failure after expiry could leave the last snapshot
// in place. Retain the known hard failure checks for those stored messages.
// New definitive failures publish an invalidation snapshot even after expiry.
const legacyBillingDenialSQL = `e.billing_error ~
 '(HTTP[[:space:]]+(401|403)([^0-9]|$)|GROUP_NOT_ALLOWED|账号无(分组| group [0-9]+ )权限|Key 分组不存在|官网停用|倍率证据冲突|分组倍率或高峰规则不一致|未能唯一确认本渠道|无法核实北辰 Key 当前所属分组|网页会话遭到拒绝|仍拒绝网页会话|北辰渠道页要求登录)'`

// PanelQuoteJoinsSQL supplies the latest channel snapshot and its eligibility.
// Keep the grace deadline in one lateral result so the peak check is shared
// by all fields of a quote.
const PanelQuoteJoinsSQL = `
LEFT JOIN LATERAL (
 SELECT effective_at,expires_at,credential_revision,credential_ciphertext_sha256,group_id,multiplier_version,model_pricing
 FROM beichen_panel_snapshots WHERE credential_id=e.credential_id AND effective_at<=statement_timestamp()
 ORDER BY effective_at DESC LIMIT 1
) snap ON true
LEFT JOIN beichen_multiplier_versions quote_rate ON quote_rate.id=snap.multiplier_version
 AND quote_rate.credential_id=e.credential_id AND quote_rate.effective_at<=snap.effective_at
LEFT JOIN LATERAL (
 SELECT LEAST(snap.effective_at+` + GraceWindowSQL + `,e.billing_at+` + GraceWindowSQL + `,
   ` + peakGraceUntilSQL + `) AS until_at
 WHERE NOT COALESCE(` + panelQuoteFreshSQL + `,false)
   AND e.billing_error IS NOT NULL AND NOT (` + legacyBillingDenialSQL + `)
   AND e.billing_at BETWEEN snap.effective_at AND statement_timestamp()
   AND snap.effective_at>statement_timestamp()-` + GraceWindowSQL + ` AND snap.expires_at IS NOT NULL
   AND e.key_enabled AND e.group_status='assigned' AND ` + CatalogAuthReadySQL + `
   AND snap.group_id=e.group_id AND snap.effective_at>=e.evidence_since AND snap.credential_revision=e.revision
   AND COALESCE(snap.credential_ciphertext_sha256=sha256(c.credential_ciphertext),true)
   AND quote_rate.id=e.multiplier_version AND quote_rate.group_id=snap.group_id
   AND (quote_rate.stale_at IS NULL OR quote_rate.stale_at>snap.effective_at)
 OFFSET 0
) grace ON true
`

// PriceJoinsSQL uses alias c for the credential, e for KeyEvidenceSQL, and
// k.model_id for the model. The live lookup supplies current manual prices.
// During grace the historical lookup supplies only the original upstream rates.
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

const ModelPriceGraceAtSQL = `CASE WHEN ` + PriceGraceSQL + `
 AND (version.source='panel' OR NULLIF(` + PanelTermsSQL + `,'null'::jsonb) IS NOT NULL)
 THEN e.billing_at END`

const PanelValidUntilSQL = `CASE WHEN ` + PriceGraceSQL + ` THEN grace.until_at ELSE snap.expires_at END`

const GraceDispatchSnapshotSQL = `CASE WHEN ` + PriceGraceSQL + ` THEN to_jsonb(price) || jsonb_build_object(
   'upstream_source',version.source,'terms',NULLIF(` + PanelTermsSQL + `,'null'::jsonb),
   'condition_multiplier_version',quote_rate.id,'condition_multiplier',quote_rate.multiplier
 ) || COALESCE((SELECT jsonb_build_object('price_grace',true,'price_last_success_at',g.at)
   FROM (SELECT ` + ModelPriceGraceAtSQL + ` AS at) g WHERE g.at IS NOT NULL),'{}'::jsonb)
 END`

// The same selected rates feed the reference quote and the immutable dispatch
// record. Historical reads keep using the original database function.
const DispatchSnapshotSQL = `COALESCE(` + GraceDispatchSnapshotSQL + `,
 beichen_dispatch_quote_at(e.credential_id,k.model_id::text,statement_timestamp()))`
