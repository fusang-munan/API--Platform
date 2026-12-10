package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/beichensql"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

// The caller supplies k.credential_id and k.model_id.
const beichenCurrentPriceJoinsSQL = `
LEFT JOIN provider_credentials c ON c.id=k.credential_id
LEFT JOIN LATERAL (` + beichensql.KeyEvidenceSQL + ` WHERE c.id=k.credential_id) e ON true
` + beichensql.PanelQuoteJoinsSQL + `
CROSS JOIN LATERAL beichen_price_at(k.credential_id,k.model_id::text,statement_timestamp()) price
LEFT JOIN beichen_price_versions version ON version.id=price.upstream_version

`

// ErrBeichenRouteChanged means the selected Key, group, directory or quote was
// superseded before any request bytes were sent. The gateway may try another
// candidate; it must not send through the stale route.
var ErrBeichenRouteChanged = errors.New("北辰线路或报价在派发前已变化")

type confirmedBeichenQuote struct {
	raw          json.RawMessage
	mode, source string
	school       [4]sql.NullString
	terms        []byte
}

func (quote confirmedBeichenQuote) ready() bool {
	// A manual price covers input and output even when its optional cache
	// rates or another derived price row are present.
	if quote.mode == "manual" {
		return quote.school[0].Valid && quote.school[1].Valid
	}
	if quote.source == derivedPriceSource {
		return false
	}
	if len(quote.terms) != 0 && string(quote.terms) != "null" {
		if code, _ := BeichenPanelQuoteBlocker(quote.terms); code != "" {
			return false
		}
		return true
	}
	for _, value := range quote.school {
		if !value.Valid {
			return false
		}
	}
	return quote.mode == "follow"
}

func (s *Store) confirmBeichenQuote(ctx context.Context, tx *sql.Tx, route CallRoute) (confirmedBeichenQuote, error) {
	var quote confirmedBeichenQuote
	model := route.priceModel()
	if !route.Beichen || route.CredentialID == uuid.Nil || route.ProviderID == uuid.Nil || model == "" {
		return quote, nil
	}
	if route.CredentialRevision.IsZero() {
		return quote, nil
	}
	var revision time.Time
	if err := tx.QueryRowContext(ctx, `SELECT updated_at FROM provider_credentials
WHERE id=$1 AND provider_id=$2 AND status='active' FOR SHARE`, route.CredentialID, route.ProviderID).Scan(&revision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return quote, ErrBeichenRouteChanged
		}
		return quote, err
	}
	if !revision.Equal(route.CredentialRevision) {
		return quote, ErrBeichenRouteChanged
	}
	return readConfirmedBeichenQuote(ctx, tx, route)
}

// CheckBeichenDispatch validates an upstream socket handshake or a Realtime
// input frame without reserving a generation or altering the ledger.
func (s *Store) CheckBeichenDispatch(ctx context.Context, route CallRoute) error {
	if !route.Beichen || route.CredentialRevision.IsZero() {
		return nil
	}
	_, err := readConfirmedBeichenQuote(ctx, s.db, route)
	return err
}

func readConfirmedBeichenQuote(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, route CallRoute) (confirmedBeichenQuote, error) {
	var quote confirmedBeichenQuote
	err := db.QueryRowContext(ctx, `SELECT
  (CASE WHEN `+beichensql.FollowPriceCurrentSQL+` THEN q.snapshot ELSE q.snapshot -
     ARRAY['upstream_version','multiplier_version','upstream_source','upstream_input','upstream_output',
           'upstream_cache_read','upstream_cache_write'] END)
  - CASE WHEN `+beichensql.PanelQuoteCurrentSQL+` THEN ARRAY[]::text[]
      ELSE ARRAY['terms','condition_multiplier_version','condition_multiplier'] END,
  COALESCE(price.mode,''),COALESCE(version.source,''),
  price.school_input,price.school_output,price.school_cache_read,price.school_cache_write,
  CASE WHEN `+beichensql.PanelQuoteCurrentSQL+` AND quote_rate.id IS NOT NULL
    THEN NULLIF(`+beichensql.PanelTermsSQL+`,'null'::jsonb) END
FROM provider_model_catalog k
JOIN providers p ON p.id=$3 AND p.status='active'
`+beichenCurrentPriceJoinsSQL+`
CROSS JOIN LATERAL (SELECT `+beichensql.DispatchSnapshotSQL+` AS snapshot) q
WHERE k.provider_id=$3 AND k.credential_id=$1 AND k.status='active'
  AND lower(k.model_id::text)=lower($2)
  AND c.id=$1 AND c.provider_id=$3 AND c.status='active'
  AND e.revision=$4::timestamptz
  AND e.group_id IS NOT DISTINCT FROM $5::bigint
  AND snap.effective_at IS NOT DISTINCT FROM $6::timestamptz
  AND price.upstream_version IS NOT DISTINCT FROM $7::bigint
  AND `+beichensql.DispatchMultiplierVersionSQL+` IS NOT DISTINCT FROM $8::bigint
  AND price.school_version IS NOT DISTINCT FROM $9::bigint
  AND e.key_enabled AND `+beichensql.GroupAllowsRouteSQL+`
  AND `+beichensql.CatalogAuthReadySQL+`
  AND (`+beichensql.WebsiteCatalogBeforeKeySyncSQL+` OR `+beichensql.CatalogModelCurrentSQL+`)
  AND (price.mode='manual' OR version.source IS NULL OR `+beichensql.FollowPriceCurrentSQL+`)`,
		route.CredentialID, route.priceModel(), route.ProviderID, route.CredentialRevision,
		route.GroupID, route.PriceSnapshotAt, route.PriceUpstreamVersion, route.PriceMultiplierVersion, route.PriceSchoolVersion).
		Scan(&quote.raw, &quote.mode, &quote.source,
			&quote.school[0], &quote.school[1], &quote.school[2], &quote.school[3], &quote.terms)
	if errors.Is(err, sql.ErrNoRows) {
		return quote, ErrBeichenRouteChanged
	}
	if err != nil {
		return quote, err
	}
	if len(quote.raw) == 0 || !json.Valid(quote.raw) {
		return quote, ErrBeichenRouteChanged
	}
	if !quote.ready() {
		return quote, ErrBeichenRouteChanged
	}
	return quote, nil
}

// PrepareDispatch records intent before sending anything billable upstream.
// The gateway must stop sending if this write fails.
func (s *Store) PrepareDispatch(ctx context.Context, callID uuid.UUID, route CallRoute) error {
	kind := "legacy"
	if route.Beichen {
		kind = "beichen"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var quote json.RawMessage
	guarded := route.Beichen && !route.CredentialRevision.IsZero()
	if route.Beichen {
		confirmed, quoteErr := s.confirmBeichenQuote(ctx, tx, route)
		if quoteErr != nil {
			return quoteErr
		}
		quote = confirmed.raw
		if guarded && len(quote) == 0 {
			return ErrBeichenRouteChanged
		}
	}
	var quoteArg any
	if len(quote) != 0 {
		quoteArg = string(quote)
	}
	result, err := tx.ExecContext(ctx, `UPDATE gateway_calls SET
		beichen_state=CASE WHEN $2='beichen' THEN 'reserved' ELSE beichen_state END,
		beichen_school_multiplier=CASE WHEN $2='beichen' THEN CASE WHEN EXISTS (
			SELECT 1 FROM beichen_provision_channels school
			JOIN provider_credentials pc ON pc.id=school.credential_id
			WHERE school.credential_id=$3 AND pc.provider_id=$6
		) THEN 1.10 ELSE 1 END END,
		beichen_dispatch_kind=$2,beichen_dispatch_at=$5,
		beichen_dispatch_credential_id=$3,beichen_dispatch_model=NULLIF($4,''),
		beichen_dispatch_quote=CASE WHEN $2='beichen' THEN COALESCE(
			NULLIF($10::jsonb,'null'),
			CASE WHEN $11::boolean AND beichen_dispatch_credential_id=$3
			  AND beichen_dispatch_model=$4 THEN beichen_dispatch_quote END,
			beichen_dispatch_quote_at($3,$4,$5)) ELSE NULL END,
		upstream_model_name=COALESCE(NULLIF($9,''),upstream_model_name),
		reasoning_effort=CASE WHEN $2='beichen' THEN $7::text ELSE reasoning_effort END,
		cache_ttl=CASE WHEN $2='beichen' THEN NULLIF($8,'') ELSE cache_ttl END,
		lease_expires_at=clock_timestamp()+interval '15 minutes'
		WHERE id=$1 AND billing_state='pending'
		  AND ($11::boolean=false OR (provider_id=$6 AND provider_credential_id=$3
		    AND lower(upstream_model_name)=lower($4)))`,
		callID, kind, nullableUUID(route.CredentialID), route.priceModel(),
		time.Now().UTC().Truncate(time.Microsecond), nullableUUID(route.ProviderID), route.ReasoningEffort, route.CacheTTL,
		route.UpstreamModelName, quoteArg, guarded)
	if err := requireLedgerRow(result, err); err != nil {
		return err
	}
	return tx.Commit()
}

func requireLedgerRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return errors.New("usage ledger row no longer available or reservation is inconsistent")
	}
	return err
}

// finishRoutedCall runs with the gateway call locked. A review releases the
// temporary hold once; a later terminal report can settle that same call.
func finishRoutedCall(ctx context.Context, tx *sql.Tx, callID uuid.UUID, success bool, outcome, category, message string, route CallRoute, metrics CallMetrics) error {
	var state, kind, model, oldOutcome, protocol string
	var hold, multiplier int64
	var dispatchAt sql.NullTime
	var credential uuid.NullUUID
	err := tx.QueryRowContext(ctx, `SELECT beichen_state,credit_milli,multiplier_milli,
		COALESCE(beichen_dispatch_kind,''),beichen_dispatch_at,beichen_dispatch_credential_id,
		COALESCE(beichen_dispatch_model,''),outcome,protocol FROM gateway_calls WHERE id=$1`, callID).
		Scan(&state, &hold, &multiplier, &kind, &dispatchAt, &credential, &model, &oldOutcome, &protocol)
	if err != nil {
		return err
	}
	if route.Beichen {
		metrics = metrics.ClassifyBeichenUsage(protocol)
	}
	if state == "released" {
		return nil
	}
	if state == "charged" {
		// A recovery sweep may let a receipt settle before the terminal
		// response arrives. Preserve that observation without changing the debit
		// or replacing the counters used in an earlier gateway settlement.
		if !metrics.HasTokenUsage() {
			return nil
		}
		if route.Beichen && kind == "beichen" && credential.Valid && credential.UUID == route.CredentialID &&
			strings.EqualFold(model, route.priceModel()) && dispatchAt.Valid && !route.SentAt.Before(dispatchAt.Time) &&
			!terminalEvidenceBlocked(metrics.UsageReason) {
			result, err := tx.ExecContext(ctx, `UPDATE beichen_pending_settlements
				SET late_terminal_at=COALESCE(late_terminal_at,clock_timestamp())
				WHERE call_id=$1 AND state IN ('settled','insufficient_evidence','resolved_elsewhere')`, callID)
			if err != nil {
				return err
			}
			if captured, err := result.RowsAffected(); err != nil || captured > 0 {
				if err != nil {
					return err
				}
				return writeCallMetrics(ctx, tx, callID, metrics)
			}
		}
		var captureLate bool
		err := tx.QueryRowContext(ctx, `SELECT usage_state IS DISTINCT FROM 'reported' AND EXISTS(
			SELECT 1 FROM beichen_call_receipts WHERE call_id=$1 AND applied
		) FROM gateway_calls WHERE id=$1`, callID).Scan(&captureLate)
		if err != nil || !captureLate {
			return err
		}
		return writeCallMetrics(ctx, tx, callID, metrics)
	}
	if state == "pending_review" {
		hold = 0
		if category == "recovered_after_crash" || category == "deactivated_with_request_in_flight" || route.DefinitelyNotSent {
			return nil
		}
	}
	legacyCharge := success && outcome == "succeeded" && kind == "legacy" && !route.Beichen && route.ProviderID != uuid.Nil
	next, billing, reason := "pending_review", "failed", "unconfirmed_dispatch"
	recoveredBeforeDispatch := !dispatchAt.Valid && (category == "recovered_after_crash" || category == "deactivated_with_request_in_flight")
	if recoveredBeforeDispatch || (!success && route.DefinitelyNotSent) {
		next, reason = "released", ""
	}
	// A deterministic upstream 4xx rejects the request before billable work.
	// Keeping these calls in pending_review exhausts the student's review limit
	// and blocks unrelated models after a few bad client requests.
	upstreamRejected := !success && route.UpstreamStatus >= 400 && route.UpstreamStatus < 500 &&
		route.UpstreamStatus != 408
	if upstreamRejected && !route.DefinitelyNotSent {
		next, billing, reason = "released", "failed", ""
	}
	if legacyCharge {
		next, billing, reason = "released", "charged", ""
	}
	// A reservation that included a Beichen candidate but actually dispatched
	// through a legacy route never consumed Beichen balance. Its terminal
	// failure must release the hold instead of consuming the student's manual
	// review quota as unconfirmed dispatch.
	if kind == "legacy" && route.ProviderID != uuid.Nil && !route.Beichen && !legacyCharge {
		next, billing, reason = "released", "failed", ""
	}
	var priceAt sql.NullTime
	if route.Beichen && kind == "beichen" && credential.Valid && credential.UUID == route.CredentialID &&
		model != "" && strings.EqualFold(model, route.priceModel()) && dispatchAt.Valid &&
		!route.SentAt.Before(dispatchAt.Time) {
		priceAt = sql.NullTime{Time: route.SentAt, Valid: true}
		if next == "pending_review" {
			reason = "missing_terminal_usage"
			if billingReviewCategory(category) {
				// The response itself proved a pricing problem. Keep that
				// stronger evidence even when the stream also ended without a
				// terminal frame.
				reason = category
			} else if success && category != "" {
				reason = category
			} else if metrics.State == UsagePartial {
				reason = "incomplete_token_breakdown"
			}
		}
	}
	if state == "pending_review" && oldOutcome == "succeeded" && outcome != "succeeded" {
		outcome = oldOutcome
	}
	// Finalize holds the student lock before locking this call. Read the sum
	// in a later statement so it includes the preceding finalizer's commit.
	var headroom int64
	if next == "pending_review" {
		headroom, err = pendingHeadroom(ctx, tx, callID)
		if err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE gateway_calls SET
		beichen_state=$2,billing_state=$3,beichen_review_reason=NULLIF($4,''),credit_milli=$5,
		unresolved_credit_milli=CASE WHEN $2<>'pending_review' THEN 0
			ELSE LEAST($16::bigint,CASE WHEN beichen_state='pending_review' THEN unresolved_credit_milli ELSE $15::bigint END) END,
		outcome=$6,error_category=NULLIF($7,''),error_message=NULLIF($8,''),
		beichen_price_at=COALESCE($9,beichen_price_at),sent_at=COALESCE($9,sent_at),
		provider_id=COALESCE($10,provider_id),provider_name=COALESCE(NULLIF($11,''),provider_name),
		provider_credential_id=COALESCE($12,provider_credential_id),binding_id=COALESCE($13,binding_id),
		upstream_model_name=COALESCE(NULLIF($14,''),upstream_model_name),
		finalized_at=now(),lease_expires_at=NULL WHERE id=$1`, callID, next, billing, reason,
		int64(boolInt(legacyCharge))*multiplier, outcome, category, sanitize(message), priceAt,
		nullableUUID(route.ProviderID), route.ProviderName, nullableUUID(route.CredentialID),
		nullableUUID(route.BindingID), route.UpstreamModelName, pendingReserveCredits(), headroom); err != nil {
		return err
	}
	if err = postLedgerBuckets(ctx, tx, callID, hold, "0"); err != nil {
		return err
	}
	if err = writeCallMetrics(ctx, tx, callID, metrics); err != nil {
		return err
	}
	if legacyCharge {
		milli := fmt.Sprint(multiplier)
		if err := postLedgerCharge(ctx, tx, callID, milli); err != nil {
			return err
		}
		return refreshLedgerTurn(ctx, tx, callID, milli, true)
	}
	if next == "released" {
		_, err = tx.ExecContext(ctx, `DELETE FROM monitored_inputs WHERE call_id=$1`, callID)
		if err != nil {
			return err
		}
		return refreshLedgerTurn(ctx, tx, callID, "0", false)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE monitored_inputs SET visible=true WHERE call_id=$1`, callID); err != nil {
		return err
	}
	if priceAt.Valid && success && category == "" {
		if metrics.CanPriceBeichenUsage(protocol) {
			err := settleBeichenReport(ctx, tx, callID, metrics, nil)
			if !errors.Is(err, errAuditTokenSplit) {
				return err
			}
		}
		if metrics.CanAuditBeichenSplit() {
			return auditPendingReport(ctx, tx, callID, protocol, metrics, headroom)
		}
	}
	return refreshLedgerTurn(ctx, tx, callID, "0", false)
}

func billingReviewCategory(category string) bool {
	switch category {
	case "upstream_model_mismatch", "upstream_model_unconfirmed", "unsupported_text_pricing", "incomplete_token_breakdown":
		return true
	}
	return false
}

func pendingHeadroom(ctx context.Context, tx *sql.Tx, callID uuid.UUID) (int64, error) {
	var headroom int64
	err := tx.QueryRowContext(ctx, `SELECT GREATEST(0,$2::bigint-COALESCE(sum(unresolved_credit_milli),0))
			FROM gateway_calls WHERE user_id=(SELECT user_id FROM gateway_calls WHERE id=$1)
			AND id<>$1 AND beichen_state='pending_review'`, callID, unresolvedCreditLimit()).Scan(&headroom)
	return headroom, err
}

// Only calls recorded before dispatch snapshots were introduced need a
// historical lookup. A saved snapshot with missing rates stays unpriced.
const beichenDispatchQuoteJoin = `
	CROSS JOIN LATERAL jsonb_to_record(COALESCE(c.beichen_dispatch_quote,beichen_dispatch_quote_at(
		COALESCE(c.beichen_dispatch_credential_id,c.provider_credential_id),
		COALESCE(c.beichen_dispatch_model,c.upstream_model_name),
		COALESCE(c.beichen_price_at,c.sent_at)))) p(
		mode text,upstream_version bigint,multiplier_version bigint,upstream_source text,
		upstream_input numeric,upstream_output numeric,upstream_cache_read numeric,upstream_cache_write numeric,
		school_input numeric,school_output numeric,school_cache_read numeric,school_cache_write numeric,
		terms jsonb,condition_multiplier_version bigint,condition_multiplier numeric)`

type beichenCharge struct {
	base, source      string // Base includes any channel multiplier and excludes the school multiplier.
	upstreamVersion   sql.NullInt64
	multiplierVersion sql.NullInt64
	quoteMultiplier   sql.NullString
	tier              string
	snapshot, detail  json.RawMessage
	audit             *pendingAuditBooking
	annotation        json.RawMessage
}

const beichenBaseCreditsSQL = `CASE WHEN c.pricing_detail->>'amount_source' IS DISTINCT FROM '` + insufficientEvidence + `'
	THEN coalesce(c.beichen_base_credits,(c.pricing_detail->>'base_credits')::numeric,c.beichen_credit_exact) END`
const beichenBaseSourceSQL = `coalesce(c.beichen_base_source,c.pricing_detail->>'base_source')`
const derivedPriceSource = "derived_from_usage"

func settleBeichenReport(ctx context.Context, tx *sql.Tx, callID uuid.UUID, metrics CallMetrics, audit *pendingAuditBooking) error {
	// Callers hold the call row lock through settlement.
	if metrics.CacheTTL == "" {
		metrics.CacheTTL = observedCacheTTL(metrics)
	}
	charge, reason, missingRate, err := quoteBeichenReport(ctx, tx, callID, metrics)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if metrics.CacheTTL == "min" || provisionalBeichenCharge(charge) {
		protected, err := pendingSettlementProtected(ctx, tx, callID)
		if err != nil {
			return err
		}
		if protected {
			charge.base, reason = "", "unconfirmed_billable_usage"
		}
	}
	if charge.base == "" {
		_, err := tx.ExecContext(ctx, `UPDATE gateway_calls SET beichen_review_reason=CASE
			WHEN $4<>'' THEN $4
			WHEN $2::bigint IS NULL THEN 'missing_upstream_price'
			WHEN $3::bigint IS NULL AND EXISTS (SELECT 1 FROM beichen_price_versions WHERE id=$2 AND basis='base')
				THEN 'missing_upstream_multiplier'
			ELSE $5 END,
			beichen_upstream_price_version=$2,beichen_multiplier_version=$3 WHERE id=$1`,
			callID, charge.upstreamVersion, charge.multiplierVersion, reason, missingRate)
		if err != nil {
			return err
		}
		if audit == nil && reason == "incomplete_token_breakdown" && metrics.CanAuditBeichenSplit() {
			return errAuditTokenSplit
		}
		return refreshLedgerTurn(ctx, tx, callID, "0", false)
	}
	charge.audit = audit
	return bookBeichenCharge(ctx, tx, callID, charge)
}

// quoteBeichenReport evaluates the same dispatch-time evidence for preview and booking.
func quoteBeichenReport(ctx context.Context, tx *sql.Tx, callID uuid.UUID, metrics CallMetrics) (beichenCharge, string, string, error) {
	return quoteBeichenCall(ctx, tx, callID, metrics, true)
}

// quoteBeichenCall is the single quote evaluator used by settlement, receipts
// and teacher previews. pendingOnly selects the settlement state.
func quoteBeichenCall(ctx context.Context, tx *sql.Tx, callID uuid.UUID, metrics CallMetrics, pendingOnly bool) (beichenCharge, string, string, error) {
	var charge beichenCharge
	var school, upstream, effort sql.NullString
	var protocolValue sql.NullString
	var mode, protocol, ttl, missingRate, upstreamSource, bookedSource string
	var terms, fixedRates, upstreamRates []byte
	var quoteVersion sql.NullInt64
	var quoteMultiplier sql.NullString
	var noFixedSchool, noFixedUpstream bool
	stateFilter := ""
	priceAt := "c.beichen_price_at"
	if pendingOnly {
		stateFilter = " AND c.beichen_state='pending_review'"
	} else {
		priceAt = "COALESCE(c.beichen_price_at,c.sent_at)"
	}

	// 0042 的跟随费率仍是上游余额单位；仅手动费率已换成积分，须除以 100，避免多扣。
	err := tx.QueryRowContext(ctx, `SELECT cost.school::text,cost.upstream::text,
		COALESCE(p.mode,''),p.upstream_version,p.multiplier_version,COALESCE(p.upstream_source,''),
		num_nonnulls(p.school_input,p.school_output,p.school_cache_read,p.school_cache_write)=0,
		num_nonnulls(p.upstream_input,p.upstream_output,p.upstream_cache_read,p.upstream_cache_write)=0,
		jsonb_build_array(p.school_input,p.school_output,p.school_cache_read,p.school_cache_write),
		jsonb_build_array(p.upstream_input,p.upstream_output,p.upstream_cache_read,p.upstream_cache_write),
		c.protocol,c.reasoning_effort,COALESCE(NULLIF($7,''),c.cache_ttl,''),
		p.terms,p.condition_multiplier_version,trim_scale(p.condition_multiplier)::text,
		COALESCE(c.beichen_base_source,c.pricing_detail->>'base_source',''),
		CASE
		  WHEN COALESCE($4::bigint,0)>0 AND p.upstream_cache_read IS NULL THEN 'missing_cache_read_price'
		  WHEN COALESCE($6::bigint,0)>0 AND p.upstream_cache_write IS NULL THEN 'missing_cache_write_price'
		  ELSE 'missing_price_or_token_breakdown' END
		FROM gateway_calls c`+beichenDispatchQuoteJoin+`
		CROSS JOIN LATERAL (SELECT
			beichen_token_credits(c.protocol,$2,$3,$4,$5,$6,
				p.school_input,p.school_output,p.school_cache_read,p.school_cache_write)
				/CASE WHEN p.mode='manual' THEN 100 ELSE 1 END AS school,
			beichen_token_credits(c.protocol,$2,$3,$4,$5,$6,
				p.upstream_input,p.upstream_output,p.upstream_cache_read,p.upstream_cache_write) AS upstream
		) cost
		WHERE c.id=$1`+stateFilter+` AND `+priceAt+` IS NOT NULL`, callID, metrics.PromptTokens, metrics.CompletionTokens,
		metrics.CacheHitTokens, metrics.CacheMissTokens, metrics.CacheWriteTokens, metrics.CacheTTL).Scan(
		&school, &upstream, &mode, &charge.upstreamVersion, &charge.multiplierVersion, &upstreamSource,
		&noFixedSchool, &noFixedUpstream, &fixedRates, &upstreamRates, &protocolValue, &effort, &ttl,
		&terms, &quoteVersion, &quoteMultiplier, &bookedSource, &missingRate)

	if err != nil {
		return charge, "", "", err
	}
	protocol = protocolValue.String
	// When the first booking already fell back to the official quote, the
	// receipt must keep using it even if the receipt split fits the manual rates.
	if mode == "manual" && bookedSource == "gateway_usage_price" {
		mode, school, fixedRates, noFixedSchool = "follow", upstream, upstreamRates, noFixedUpstream
	}
	charge.source = "gateway_usage_price"
	if mode == "manual" {
		charge.source = "teacher_manual_price"
	}
	base := school
	followFallback := false
	if !base.Valid {
		base = upstream
		// The teacher quote cannot price this usage, so the complete follow
		// quote supplies the amount. Do not keep the manual price label.
		followFallback = mode == "manual" && upstream.Valid
	}
	reason := ""
	metrics = metrics.ClassifyBeichenUsage(protocol)
	priceSplitInGo := metrics.State == UsagePartial || protocol == string(modelbinding.AdapterGoogleGeminiV1beta)
	manualPriced := mode == "manual" && (school.Valid || (priceSplitInGo && !noFixedSchool))
	anthropicWrite := protocol == "anthropic" && metrics.CacheWriteTokens != nil && *metrics.CacheWriteTokens > 0
	cacheDuration := beichenCacheTTL(ttl)
	useConditionalFollow := len(terms) != 0 && (noFixedUpstream || isBeichenConditional(terms) || anthropicWrite)
	switch {
	case upstreamSource == derivedPriceSource && !manualPriced:
		base = sql.NullString{}
		reason = "derived_price_requires_review"
	case !metrics.CanPriceBeichenUsage(protocol):
		base = sql.NullString{}
		reason = "incomplete_token_breakdown"
	// A complete teacher-set price has one fixed rate for all cache writes.
	case anthropicWrite && cacheDuration == "" && !manualPriced:
		base = sql.NullString{}
		reason = "unknown_cache_ttl"
	case !manualPriced && useConditionalFollow:
		charge, reason = quoteBeichenConditional(terms, metrics, effort, ttl, protocol, quoteVersion, quoteMultiplier)
		base = sql.NullString{String: charge.base, Valid: reason == ""}
	case priceSplitInGo:
		followFallback = false
		// Fixed school rates already include any upstream group multiplier.
		// Apply the same conversion as beichen_token_credits and the manual
		// school adjustment above, then book through the ordinary ledger.
		base = sql.NullString{}
		tokens, blocker := normalizeBeichenConditionalTokens(metrics, protocol)
		if blocker != "" {
			reason = blocker
			break
		}
		var rates [4]*json.Number
		if err := json.Unmarshal(fixedRates, &rates); err != nil {
			return charge, "", "", err
		}
		if noFixedSchool {
			break
		}
		scale := big.NewRat(1, 10_000_000_000)
		if mode == "manual" {
			scale = big.NewRat(1, 1_000_000_000_000)
		} else if protocol == "anthropic" && (tokens.Write == nil || *tokens.Write > 0) && cacheDuration != "5m" {
			reason = "unknown_cache_ttl"
			break
		}
		credits, prices, blocker := priceBeichenTokenParts(tokens, rates[0], rates[1], rates[2], rates[3], scale)
		if blocker != "" && mode == "manual" {
			// Price the entire split with the official quote if the manual
			// quote lacks a required rate.
			if upstreamSource == derivedPriceSource {
				reason = "derived_price_requires_review"
				break
			}
			if useConditionalFollow {
				charge, reason = quoteBeichenConditional(terms, metrics, effort, ttl, protocol, quoteVersion, quoteMultiplier)
				base = sql.NullString{String: charge.base, Valid: reason == ""}
				manualPriced = false
				break
			}
			var upstream [4]*json.Number
			if err := json.Unmarshal(upstreamRates, &upstream); err != nil {
				return charge, "", "", err
			}
			scale = big.NewRat(1, 10_000_000_000)
			credits, prices, blocker = priceBeichenTokenParts(tokens, upstream[0], upstream[1], upstream[2], upstream[3], scale)
			if blocker == "" {
				charge.source = "gateway_usage_price"
			}
		}
		if blocker != "" {
			reason = blocker
			break
		}
		charge.detail, err = json.Marshal(struct {
			beichenBillableTokens
			AmountSource string            `json:"amount_source"`
			Rates        map[string]string `json:"fixed_rates"`
			RateScale    string            `json:"credits_per_rate_unit"`
		}{tokens, tokens.amountSource(), prices, beichenDecimalString(scale)})
		if err != nil {
			return charge, "", "", err
		}
		base = sql.NullString{String: beichenDecimalString(credits), Valid: true}
	case anthropicWrite && cacheDuration != "5m" && !manualPriced:
		base = sql.NullString{}
		reason = "missing_cache_write_price"
	}
	if followFallback {
		charge.source = "gateway_usage_price"
	}
	if !base.Valid {
		return charge, reason, missingRate, nil
	}
	charge.base = base.String
	if !manualPriced && len(terms) != 0 {
		charge.detail = recordIgnoredBeichenPanelPrices(terms, charge.detail)
		if len(charge.detail) != 0 {
			charge.snapshot = terms
		}
	}
	return charge, "", "", nil
}

func quoteBeichenConditional(terms json.RawMessage, metrics CallMetrics, effort sql.NullString, ttl, protocol string,
	version sql.NullInt64, group sql.NullString) (beichenCharge, string) {
	var observedEffort *string
	if effort.Valid {
		observedEffort = &effort.String
	}
	evaluated, reason := evaluateBeichenConditional(terms, metrics, observedEffort, ttl, protocol, group.String == "0")
	charge := beichenCharge{
		source: "gateway_usage_price", multiplierVersion: version, quoteMultiplier: group,
		tier: evaluated.Tier, snapshot: terms, detail: evaluated.Detail,
	}
	if reason != "" {
		return charge, reason
	}
	multiplier, ok := new(big.Rat).SetString(group.String)
	if !ok {
		return charge, "missing_upstream_multiplier"
	}
	base, _ := new(big.Rat).SetString(evaluated.Credits)
	charge.base = beichenDecimalString(base.Mul(base, multiplier))
	return charge, ""
}

const beichenChargeAmountSQL = `WITH price AS (
		SELECT $2::numeric AS base,
			COALESCE(beichen_school_multiplier,1) AS school_multiplier,
			CASE WHEN student_cap_milli IS NOT NULL
				THEN GREATEST(student_cap_milli,0)*0.001::numeric END AS cap
		FROM gateway_calls WHERE id=$1 AND beichen_state='pending_review'
	), full_price AS (
		SELECT *,base*school_multiplier AS actual FROM price
	), amount AS (
		SELECT *,LEAST(actual,cap,$3::numeric) AS student FROM full_price
	)`
const auditBoundPredicate = `($3::numeric IS NULL OR LEAST(amount.actual,amount.cap) <= $3::numeric + 0.000000001)`

// Terminal usage and verified receipts both book the full amount once.
// Calls reserved under the previous policy retain their stored student cap
// and keep the full price and source in pricing_detail for audit.
func bookBeichenCharge(ctx context.Context, tx *sql.Tx, callID uuid.UUID, charge beichenCharge) error {
	var milli string
	var maxCredits, auditDetail any
	policyVersion := ""
	if window, _ := pendingSettlementWindow(); window > 0 {
		policyVersion = pendingSettlementPolicy
	}
	if len(charge.annotation) > 0 {
		auditDetail = string(charge.annotation)
	}
	if charge.audit != nil {
		maxCredits, auditDetail = charge.audit.maxCredits, string(charge.audit.detail)
	}
	err := tx.QueryRowContext(ctx, beichenChargeAmountSQL+`
	UPDATE gateway_calls c SET beichen_state='charged',billing_state='charged',unresolved_credit_milli=0,
		beichen_credit_exact=amount.student,credit_milli=trunc(amount.student*1000)::bigint,
		actual_credits=amount.actual,student_credits=amount.student,school_absorbed_credits=amount.actual-amount.student,
		beichen_base_credits=CASE WHEN amount.actual=amount.student THEN amount.base END,
		beichen_base_source=CASE WHEN amount.actual=amount.student THEN $4::text END,
		beichen_review_reason=NULL,beichen_upstream_price_version=$5,beichen_multiplier_version=$6,
		price_tier=COALESCE(NULLIF($7,''),c.price_tier),
		price_snapshot=COALESCE(NULLIF($8,'')::jsonb,c.price_snapshot),
		pricing_detail=(CASE WHEN $9<>'' OR amount.actual>amount.student OR $10::jsonb IS NOT NULL OR $12::text<>'' THEN
			CASE WHEN $10::jsonb IS NOT NULL OR $12<>'' THEN COALESCE(c.pricing_detail,'{}'::jsonb) ELSE '{}'::jsonb END ||
			COALESCE(NULLIF($9,'')::jsonb,c.pricing_detail,'{}'::jsonb) ||
			jsonb_build_object('base_credits',trim_scale(amount.base)::text,'base_source',$4::text,
				'school_multiplier',trim_scale(amount.school_multiplier)::text) ||
			CASE WHEN $11::numeric IS NOT NULL
				THEN jsonb_build_object('upstream_multiplier',trim_scale($11::numeric)::text)
				ELSE '{}'::jsonb END || COALESCE($10::jsonb,'{}'::jsonb) ||
			CASE WHEN $12<>'' THEN jsonb_build_object('settlement_policy',$12::text) ELSE '{}'::jsonb END
			ELSE c.pricing_detail END) - 'terminal_retry_epoch' - 'terminal_blocked'
	FROM amount WHERE c.id=$1 AND c.beichen_state='pending_review'
		AND `+auditBoundPredicate+`
	RETURNING (amount.student*1000)::text`, callID, charge.base, maxCredits, charge.source,
		charge.upstreamVersion, charge.multiplierVersion, charge.tier, string(charge.snapshot), string(charge.detail),
		auditDetail, charge.quoteMultiplier, policyVersion).Scan(&milli)
	if charge.audit != nil && errors.Is(err, sql.ErrNoRows) {
		// The caller holds the pending row lock. The exact student debit exceeded the bound.
		return refreshLedgerTurn(ctx, tx, callID, "0", false)
	}
	if err != nil {
		return err
	}
	if err := postLedgerCharge(ctx, tx, callID, milli); err != nil {
		return err
	}
	return refreshLedgerTurn(ctx, tx, callID, milli, true)
}

func postLedgerBuckets(ctx context.Context, tx *sql.Tx, callID uuid.UUID, hold int64, milli string) error {
	for _, bucket := range []struct{ table, match string }{
		{"project_month_credit_buckets", "b.project_id=c.project_id"},
		{"project_member_month_credit_buckets", "b.project_id=c.project_id AND b.user_id=c.user_id"},
		{"api_key_month_credit_buckets", "b.api_key_id=c.api_key_id"},
	} {
		result, err := tx.ExecContext(ctx, `UPDATE `+bucket.table+` b SET
			pending_milli=b.pending_milli-$2,
			charged_milli=b.charged_milli+trunc(b.charged_milli_remainder+$3::numeric)::bigint,
			charged_milli_remainder=mod(b.charged_milli_remainder+$3::numeric,1),
			updated_at=now()
			FROM gateway_calls c WHERE c.id=$1 AND b.month=c.month AND `+bucket.match+` AND b.pending_milli >= $2`, callID, hold, milli)
		if err := requireLedgerRow(result, err); err != nil {
			return err
		}
	}
	return nil
}

func postLedgerCharge(ctx context.Context, tx *sql.Tx, callID uuid.UUID, milli string) error {
	if err := postLedgerBuckets(ctx, tx, callID, 0, milli); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO monthly_usage_cube(id,month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,charged_milli,charged_milli_remainder,
		charged_count,zero_cost_count,created_at,updated_at)
		SELECT gen_random_uuid(),month,organization_id,project_id,user_id,api_key_id,model_id,
		organization_name,project_name,user_name,api_key_name,model_name,trunc($2::numeric)::bigint,mod($2::numeric,1),
		($2::numeric>0)::int,($2::numeric=0)::int,now(),now() FROM gateway_calls WHERE id=$1
		ON CONFLICT(month,project_id,user_id,api_key_id,model_id) DO UPDATE SET
		charged_milli=monthly_usage_cube.charged_milli+EXCLUDED.charged_milli+
			trunc(monthly_usage_cube.charged_milli_remainder+EXCLUDED.charged_milli_remainder)::bigint,
		charged_milli_remainder=mod(monthly_usage_cube.charged_milli_remainder+EXCLUDED.charged_milli_remainder,1),
		charged_count=monthly_usage_cube.charged_count+EXCLUDED.charged_count,
		zero_cost_count=monthly_usage_cube.zero_cost_count+EXCLUDED.zero_cost_count,updated_at=now()`, callID, milli); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE monitored_inputs SET visible=true WHERE call_id=$1`, callID); err != nil {
		return err
	}
	return nil
}

func refreshLedgerTurn(ctx context.Context, tx *sql.Tx, callID uuid.UUID, milli string, charged bool) error {
	var turn uuid.NullUUID
	var index int
	err := tx.QueryRowContext(ctx, `SELECT turn_id,call_index FROM gateway_calls WHERE id=$1`, callID).Scan(&turn, &index)
	if err != nil || !turn.Valid {
		return err
	}
	if err = applyTurnBilling(ctx, tx, turn.UUID, index, charged, 0); err != nil {
		return err
	}
	if !charged {
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE gateway_call_turns SET
		credit_milli=credit_milli+trunc(charged_milli_remainder+$2::numeric)::bigint,
		charged_milli_remainder=mod(charged_milli_remainder+$2::numeric,1)
		WHERE id=$1`, turn.UUID, milli)
	return err
}
