package usage

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage/pendingaudit"
)

const pendingTrialQueued = `c.beichen_state='reserved' AND c.billing_state='pending'`
const pendingTrialFilter = `(c.beichen_state='pending_review' OR (` + pendingTrialQueued + ` AND q.call_id IS NOT NULL))`

const (
	pendingTrialReady        = "quote_ready"
	pendingTrialReserveOnly  = "reserve_only"
	pendingTrialWaiting      = "await_evidence"
	pendingTrialConflict     = "evidence_conflict"
	pendingTrialFinalization = "finalization_queued"
	pendingTrialTerminal     = "terminal_policy"
)

// BeichenPendingTrial is evidence from one read snapshot. It conveys no
// authorization to book or change a reserve.
type BeichenPendingTrial struct {
	CallID               uuid.UUID
	ProviderID           uuid.NullUUID
	CreatedAt            time.Time
	ReviewReason         string
	Reason               string
	Class                string
	Disposition          string
	Wait                 bool
	CandidateCredits     string
	UpperCredits         string
	ReservedWholeCredits int64
	Quote                PendingTrialQuote
	Receipt              PendingTrialReceipt
	FinalizationRetryAt  *time.Time
	TerminalEligibleAt   *time.Time
	TerminalRetryAt      *time.Time
}

type PendingTrialQuote struct {
	Reference         string
	At                *time.Time
	CredentialID      uuid.NullUUID
	Mode              string
	UpstreamSource    string
	UpstreamVersion   *int64
	MultiplierVersion *int64
}

type PendingTrialReceipt struct {
	State      string
	ResponseID uuid.NullUUID
	RowID      *int64
}

// ReadBeichenPendingTrial rechecks a single call without a browser token or a
// row lock. A call that no longer qualifies returns sql.ErrNoRows.
func ReadBeichenPendingTrial(ctx context.Context, db *sql.DB, id uuid.UUID) (BeichenPendingTrial, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return BeichenPendingTrial{CallID: id}, err
	}
	defer tx.Rollback()
	call := pendingCallEvidence{id: id}
	result, err := readBeichenPendingTrial(ctx, tx, &call)
	if err == nil {
		err = tx.Commit()
	}
	return result, err
}

// The automatic writer also uses this trial inside its locked transaction.
// The caller owns the transaction and must recheck any write prerequisites.
func readBeichenPendingTrial(ctx context.Context, tx *sql.Tx, call *pendingCallEvidence) (BeichenPendingTrial, error) {
	id := call.id
	result := BeichenPendingTrial{CallID: id, Class: pendingaudit.ClassUnknown, Disposition: pendingTrialWaiting, Wait: true}
	var terminalAt time.Time
	var terminalBlocked, hasSnapshot bool
	var retryEpoch string
	targets := append([]any{&result.ProviderID, &result.CreatedAt, &result.ReservedWholeCredits, &result.FinalizationRetryAt,
		&terminalAt, &terminalBlocked, &retryEpoch, &hasSnapshot, &result.Quote.CredentialID}, call.scanTargets()...)
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(c.provider_id,credential.provider_id),c.created_at,c.unresolved_credit_milli,q.retry_at,
		COALESCE(c.finalized_at,c.created_at),COALESCE(c.pricing_detail->>'terminal_blocked','')='true',
		COALESCE(c.pricing_detail->>'terminal_retry_epoch',''),c.beichen_dispatch_quote IS NOT NULL,
		COALESCE(c.beichen_dispatch_credential_id,c.provider_credential_id),`+pendingEvidenceColumns+`
		FROM gateway_calls c LEFT JOIN gateway_call_finalizations q ON q.call_id=c.id
		LEFT JOIN provider_credentials credential ON credential.id=COALESCE(c.beichen_dispatch_credential_id,c.provider_credential_id)
		WHERE c.id=$1 AND `+pendingTrialFilter, id).Scan(targets...)
	if err != nil {
		return result, err
	}
	result.ReviewReason = call.review
	result.Quote.At = call.priceAt
	switch {
	case hasSnapshot:
		result.Quote.Reference = "dispatch_snapshot"
	case call.priceAt != nil:
		result.Quote.Reference = "historical_dispatch_time"
	default:
		result.Quote.Reference = "missing"
	}
	if result.FinalizationRetryAt != nil {
		// Recovery already has the original terminal observation. The stored
		// counters can be older than that observation.
		result.Disposition, result.Reason = pendingTrialFinalization, "gateway_finalization_pending"
		result.Receipt.State = "finalization_pending"
		return result, nil
	}
	if call.priceAt != nil {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(p.mode,''),COALESCE(p.upstream_source,''),p.upstream_version,
			COALESCE(p.condition_multiplier_version,p.multiplier_version)
			FROM gateway_calls c`+beichenDispatchQuoteJoin+` WHERE c.id=$1`, id).Scan(
			&result.Quote.Mode, &result.Quote.UpstreamSource, &result.Quote.UpstreamVersion, &result.Quote.MultiplierVersion)
		if err != nil {
			return result, err
		}
	}
	result.Receipt, err = readPendingTrialReceipt(ctx, tx, id)
	if err != nil {
		return result, err
	}
	classified, err := classifyPendingCall(ctx, tx, *call)
	if err != nil {
		return result, err
	}
	result.Class = classified.class
	result.Reason = classified.reason
	if result.Reason == "" {
		result.Reason = "price_or_usage_unconfirmed"
	}
	switch {
	case terminalEvidenceBlocked(call.metrics.UsageReason):
		result.Class, result.Disposition, result.Reason = pendingaudit.ClassUnknown, pendingTrialConflict, call.metrics.UsageReason
	case terminalEvidenceBlocked(classified.reason):
		result.Class, result.Disposition = pendingaudit.ClassUnknown, pendingTrialConflict
	case call.review == "missing_terminal_usage":
		switch {
		case terminalBlocked:
			result.Disposition, result.Reason = pendingTrialConflict, "terminal_evidence_blocked"
		case !terminalPendingEnabled():
			result.Disposition, result.Reason = pendingTrialTerminal, "terminal_policy_disabled"
		default:
			result.Disposition = pendingTrialTerminal
			result.TerminalEligibleAt = pendingTrialEligibleAt(terminalAt, terminalPendingGraceSeconds())
			if epoch, err := strconv.ParseUint(retryEpoch, 10, 63); err == nil {
				result.TerminalRetryAt = pendingTrialEligibleAt(time.Unix(int64(epoch), 0), int(terminalPendingRetryDelay/time.Second))
			}
		}
	case classified.auto:
		result.Disposition, result.Wait = pendingTrialReady, false
		result.CandidateCredits = classified.studentCredits
		result.UpperCredits = classified.decision.booking.maxCredits
	case result.Quote.UpstreamSource == derivedPriceSource && classified.reason != "auto_settlement_disabled":
		result.Class, result.Reason = pendingaudit.ClassUnknown, "derived_price_requires_review"
	case classified.decision.booking.maxCredits != "":
		result.Disposition, result.UpperCredits = pendingTrialReserveOnly, classified.decision.booking.maxCredits
	}
	return result, nil
}

func pendingTrialEligibleAt(start time.Time, seconds int) *time.Time {
	// PostgreSQL and environment values may exceed the range supported by
	// operational timestamps. Avoid time.Duration overflow for those rows.
	maxTrialTime := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
	if start.Unix() > maxTrialTime-int64(seconds) {
		return nil
	}
	at := time.Unix(start.Unix()+int64(seconds), int64(start.Nanosecond())).UTC()
	return &at
}

// Archive evidence may support a later receipts check. Neither an archive
// candidate nor a stored association is proof of an applied student debit.
func readPendingTrialReceipt(ctx context.Context, tx *sql.Tx, id uuid.UUID) (PendingTrialReceipt, error) {
	var receipt PendingTrialReceipt
	err := tx.QueryRowContext(ctx, `SELECT evidence.state,c.beichen_receipt_response_id,
		CASE evidence.state WHEN 'recorded' THEN linked.row_id WHEN 'archive_candidate' THEN archive.usable_id END
		FROM gateway_calls c
		LEFT JOIN provider_credentials credential ON credential.id=c.beichen_dispatch_credential_id
		LEFT JOIN beichen_receipt_response_claims claim ON claim.response_id=c.beichen_receipt_response_id
		LEFT JOIN beichen_receipt_active_bindings binding ON binding.credential_id=c.beichen_dispatch_credential_id
			AND binding.upstream_key_id=c.beichen_receipt_api_key_id AND binding.updated_at=c.beichen_receipt_panel_revision
		LEFT JOIN beichen_call_receipts linked ON linked.call_id=c.id AND linked.response_id=claim.response_id
			AND linked.credential_id=c.beichen_dispatch_credential_id AND linked.api_key_id=c.beichen_receipt_api_key_id
			AND lower(linked.model)=lower(c.beichen_dispatch_model)
			AND linked.occurred_at BETWEEN c.sent_at-interval '2 seconds' AND c.finalized_at+interval '2 minutes'
		LEFT JOIN LATERAL (
			SELECT count(*) AS candidates,max(u.row_id) FILTER (
				WHERE u.credential_id=c.beichen_dispatch_credential_id AND u.billing_type=0 AND u.subscription_id IS NULL AND length(btrim(u.model)) BETWEEN 1 AND 256
					AND COALESCE(NULLIF(u.currency,''),'USD')='USD' AND u.actual_cost>=0 AND u.actual_cost<1000000000000
					AND scale(trim_scale(u.actual_cost))<=64
					AND u.output_tokens IS NOT NULL AND u.input_tokens::numeric+u.cache_read_tokens+u.cache_write_tokens<=9223372036854775807
					AND NOT EXISTS (SELECT 1 FROM beichen_call_receipts booked WHERE booked.row_id=u.row_id
						OR booked.response_id=claim.response_id OR booked.call_id=c.id)
			) AS usable_id
			FROM beichen_upstream_usage_rows u
			WHERE u.provider_id=COALESCE(c.provider_id,credential.provider_id) AND u.upstream_key_id=c.beichen_receipt_api_key_id
				AND u.request_id='client:'||c.beichen_receipt_response_id::text AND lower(u.model)=lower(c.beichen_dispatch_model)
				AND u.occurred_at BETWEEN c.sent_at-interval '2 seconds' AND c.finalized_at+interval '2 minutes'
		) archive ON c.beichen_receipt_response_id IS NOT NULL
		CROSS JOIN LATERAL (SELECT CASE
			WHEN c.beichen_receipt_response_id IS NULL OR c.beichen_receipt_response_id='00000000-0000-0000-0000-000000000000' THEN 'no_response'
			WHEN c.beichen_receipt_conflict OR claim.conflicted_at IS NOT NULL OR EXISTS (
				SELECT 1 FROM gateway_calls other WHERE other.beichen_receipt_response_id=c.beichen_receipt_response_id AND other.id<>c.id
			) THEN 'response_conflict'
			WHEN claim.first_call_id IS DISTINCT FROM c.id THEN 'claim_unverified'
			WHEN archive.candidates>1 THEN 'archive_conflict'
			WHEN linked.row_id IS NOT NULL THEN 'recorded'
			WHEN binding.credential_id IS NULL THEN 'binding_unverified'
			WHEN archive.candidates=0 THEN 'no_archive_candidate'
			WHEN archive.usable_id IS NULL THEN 'archive_unverified'
			ELSE 'archive_candidate'
		END AS state) evidence
		WHERE c.id=$1 AND c.beichen_dispatch_kind='beichen'`, id).Scan(&receipt.State, &receipt.ResponseID, &receipt.RowID)
	if err == sql.ErrNoRows {
		return PendingTrialReceipt{State: "dispatch_unverified"}, nil
	}
	return receipt, err
}
