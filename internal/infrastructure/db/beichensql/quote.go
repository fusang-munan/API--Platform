package beichensql

// A quote is usable only while its original expires_at is in the future and
// the Key, group and multiplier evidence still match. There is no grace for
// an expired price.
const PanelQuoteIdentitySQL = `(COALESCE(snap.credential_ciphertext_sha256=sha256(c.credential_ciphertext),snap.credential_revision=c.updated_at)
 AND (e.group_id IS NULL OR snap.group_id=e.group_id)
 AND (e.evidence_since=e.revision OR snap.effective_at>=e.evidence_since))`

const panelQuoteFreshSQL = `(snap.expires_at>statement_timestamp() AND ` + PanelQuoteIdentitySQL + `
 AND e.multiplier_at<=snap.effective_at
 AND (e.multiplier_stale_at IS NULL OR e.multiplier_stale_at>statement_timestamp()))`

const PanelQuoteCurrentSQL = panelQuoteFreshSQL

const FollowPriceCurrentSQL = `((version.source NOT IN ('panel','derived_from_usage') OR ` + PanelQuoteCurrentSQL + `)
 AND (e.evidence_since=e.revision OR version.effective_at>=e.evidence_since))`

const PanelTermsSQL = `(
 SELECT term.value FROM jsonb_each(snap.model_pricing) term
 WHERE lower(term.key)=lower(k.model_id::text)
 ORDER BY term.key COLLATE "C" LIMIT 1
)`

const DispatchMultiplierVersionSQL = `COALESCE(price.multiplier_version,
 CASE WHEN ` + PanelQuoteCurrentSQL + ` AND NULLIF(` + PanelTermsSQL + `,'null'::jsonb) IS NOT NULL THEN quote_rate.id END)`

// PanelQuoteJoinsSQL supplies the latest channel snapshot. An expired or
// identity-mismatched snapshot stays unavailable until a new successful price
// refresh replaces it.
const PanelQuoteJoinsSQL = `
LEFT JOIN LATERAL (
 SELECT effective_at,expires_at,credential_revision,credential_ciphertext_sha256,group_id,multiplier_version,model_pricing
 FROM beichen_panel_snapshots WHERE credential_id=e.credential_id AND effective_at<=statement_timestamp()
 ORDER BY effective_at DESC LIMIT 1
) snap ON true
LEFT JOIN beichen_multiplier_versions quote_rate ON quote_rate.id=snap.multiplier_version
 AND quote_rate.credential_id=e.credential_id AND quote_rate.effective_at<=snap.effective_at
`

// PriceJoinsSQL uses alias c for the credential, e for KeyEvidenceSQL, and
// k.model_id for the model. It always reads the price effective at dispatch;
// historical grace rates are never revived.
const PriceJoinsSQL = PanelQuoteJoinsSQL + `
CROSS JOIN LATERAL beichen_price_at(e.credential_id,k.model_id::text,statement_timestamp()) price
LEFT JOIN beichen_price_versions version ON version.id=price.upstream_version
`

// Dispatch snapshots use the same strict current-price function as reference
// quotes. Historical reads keep using beichen_dispatch_quote_at.
const DispatchSnapshotSQL = `beichen_dispatch_quote_at(e.credential_id,k.model_id::text,statement_timestamp())`
