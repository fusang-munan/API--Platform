package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

type BeichenReceipt struct {
	ResponseID uuid.UUID
	RowID      int64
	APIKeyID   int64
	Model      string
	ActualCost string
	OccurredAt time.Time

	// InputTokens counts uncached input only, independently of read/write.
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens int64
}

var beichenReceiptCost = regexp.MustCompile(`^[0-9]{1,12}(\.[0-9]{1,64})?$`)

// RecordBeichenReceiptID accepts a UUID observed in a trusted HTTP/SSE response.
// The gateway must call it before finalization, including on disconnects.
func (s *Store) RecordBeichenReceiptID(ctx context.Context, callID, credentialID, responseID uuid.UUID) error {
	if callID == uuid.Nil || credentialID == uuid.Nil || responseID == uuid.Nil {
		return errors.New("invalid Beichen receipt association")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockBeichenResponse(ctx, tx, responseID); err != nil {
		return err
	}
	var previous uuid.NullUUID
	var conflicted bool
	err = tx.QueryRowContext(ctx, `SELECT beichen_receipt_response_id,beichen_receipt_conflict
		FROM gateway_calls WHERE id=$1 AND beichen_dispatch_credential_id=$2
		AND beichen_dispatch_kind='beichen'
		AND (beichen_state='reserved' OR (beichen_state IN ('pending_review','charged')
			AND beichen_receipt_response_id=$3) OR (beichen_state='charged' AND beichen_receipt_response_id IS NULL AND EXISTS (
				SELECT 1 FROM beichen_pending_settlements t WHERE t.call_id=gateway_calls.id AND t.state='insufficient_evidence'
			))) FOR UPDATE`, callID, credentialID, responseID).Scan(&previous, &conflicted)
	if err != nil {
		return err
	}
	var collision bool
	err = tx.QueryRowContext(ctx, `INSERT INTO beichen_receipt_response_claims AS claims (response_id,first_call_id)
		VALUES ($1,$2) ON CONFLICT(response_id) DO UPDATE SET
		  conflicting_call_id=COALESCE(claims.conflicting_call_id,
		    CASE WHEN claims.first_call_id<>EXCLUDED.first_call_id THEN EXCLUDED.first_call_id END),
		  conflicted_at=COALESCE(claims.conflicted_at,
		    CASE WHEN claims.first_call_id<>EXCLUDED.first_call_id THEN clock_timestamp() END)
		RETURNING conflicting_call_id IS NOT NULL`, responseID, callID).Scan(&collision)
	if err != nil {
		return err
	}
	conflicted = conflicted || collision || (previous.Valid && previous.UUID != responseID)
	if _, err := tx.ExecContext(ctx, `UPDATE gateway_calls SET
		beichen_receipt_response_id=COALESCE(beichen_receipt_response_id,$2),
		beichen_receipt_conflict=$3 WHERE id=$1`, callID, responseID, conflicted); err != nil {
		return err
	}
	if !conflicted && !previous.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE beichen_pending_settlements SET late_recheck_at=statement_timestamp()
			WHERE call_id=$1 AND state='insufficient_evidence' AND late_receipt_row_id IS NULL`, callID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if conflicted {
		return errors.New("conflicting Beichen response UUID")
	}
	return nil
}

// BeichenResponseLockSQL serializes student and school evidence for one upstream response.
const BeichenResponseLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended($1,3491750035))`

func lockBeichenResponse(ctx context.Context, tx *sql.Tx, responseID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, BeichenResponseLockSQL, responseID.String())
	return err
}

// ApplyBeichenReceipt posts a verified upstream actual cost once. The upstream
// cost includes its multiplier already. Original protocol metrics stay intact.
func (s *Store) ApplyBeichenReceipt(ctx context.Context, credentialID uuid.UUID, receipt BeichenReceipt) (bool, error) {
	if credentialID == uuid.Nil || !validBeichenReceipt(receipt) {
		return false, errors.New("invalid Beichen receipt")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := lockBeichenResponse(ctx, tx, receipt.ResponseID); err != nil {
		return false, err
	}
	if err := lockBeichenReceiptBinding(ctx, tx, credentialID); err != nil {
		return false, err
	}
	callID, state, err := findBeichenReceiptCall(ctx, tx, credentialID, receipt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var taskState string
	// The gateway can finish an exact charge before a task is enrolled.
	// Its policy marker keeps the same late-receipt rule after a restart.
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(t.state,CASE WHEN c.beichen_state='charged'
		AND c.pricing_detail->>'settlement_policy'=$2 THEN 'settled' ELSE '' END)
		FROM gateway_calls c LEFT JOIN beichen_pending_settlements t ON t.call_id=c.id WHERE c.id=$1`, callID, pendingSettlementPolicy).Scan(&taskState)
	if err != nil {
		return false, err
	}
	window, _ := pendingSettlementWindow()
	if state == "pending_review" && (taskState != "" || window > 0) {
		// Keep verified evidence durable even if the bucket transaction later fails.
		if window > 0 {
			if err := enrollPendingSettlement(ctx, tx, callID, window); err != nil {
				return false, err
			}
		}
		if err := stageBeichenReceipt(ctx, tx, callID, receipt); err != nil {
			return false, err
		}
		return false, tx.Commit()
	}
	applied, err := applyVerifiedBeichenReceipt(ctx, tx, callID, state, taskState, credentialID, receipt)
	if err != nil {
		return false, err
	}
	return applied, tx.Commit()
}

func validBeichenReceipt(receipt BeichenReceipt) bool {
	return receipt.ResponseID != uuid.Nil && receipt.RowID > 0 && receipt.APIKeyID > 0 &&
		strings.TrimSpace(receipt.Model) != "" && len(receipt.Model) <= 256 && !strings.ContainsRune(receipt.Model, 0) &&
		!receipt.OccurredAt.IsZero() && beichenReceiptCost.MatchString(receipt.ActualCost) &&
		receipt.InputTokens >= 0 && receipt.OutputTokens >= 0 && receipt.CacheReadTokens >= 0 && receipt.CacheWriteTokens >= 0 &&
		receipt.InputTokens <= math.MaxInt64-receipt.CacheReadTokens &&
		receipt.InputTokens+receipt.CacheReadTokens <= math.MaxInt64-receipt.CacheWriteTokens
}

func lockBeichenReceiptBinding(ctx context.Context, tx *sql.Tx, credentialID uuid.UUID) error {
	// Recheck the mapping while holding the provider, credential, and panel
	// rows in the same order as configuration writes.
	_, err := tx.ExecContext(ctx, `SELECT c.id FROM providers p
		JOIN provider_credentials c ON c.provider_id=p.id WHERE c.id=$1 FOR SHARE OF p,c`, credentialID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `SELECT credential_id FROM beichen_panel_access WHERE credential_id=$1 FOR SHARE`, credentialID)
	return err
}

func findBeichenReceiptCall(ctx context.Context, tx *sql.Tx, credentialID uuid.UUID, receipt BeichenReceipt) (uuid.UUID, string, error) {
	var callID uuid.UUID
	var state string
	err := tx.QueryRowContext(ctx, `SELECT c.id,c.beichen_state
		FROM beichen_receipt_response_claims r
		JOIN gateway_calls c ON c.id=r.first_call_id
		JOIN beichen_receipt_active_bindings a ON a.credential_id=c.beichen_dispatch_credential_id
		WHERE r.response_id=$1 AND r.conflicted_at IS NULL
		  AND c.beichen_receipt_response_id=$1 AND NOT c.beichen_receipt_conflict
		  AND c.beichen_dispatch_kind='beichen' AND c.beichen_dispatch_credential_id=$2
		  AND c.beichen_receipt_api_key_id=$3 AND a.upstream_key_id=$3
		  AND a.updated_at=c.beichen_receipt_panel_revision
		  AND lower(c.beichen_dispatch_model)=lower($4) AND c.beichen_state IN ('pending_review','charged')
		  AND $5::timestamptz BETWEEN c.sent_at-interval '2 seconds' AND c.finalized_at+interval '2 minutes'
		  AND NOT EXISTS (SELECT 1 FROM beichen_probe_usage probe WHERE probe.receipt_response_id=$1)
		  AND NOT EXISTS (SELECT 1 FROM gateway_calls other
		    WHERE other.beichen_receipt_response_id=$1 AND other.id<>c.id)
		  AND (SELECT count(*)<=1 AND count(*)=count(*) FILTER (WHERE u.row_id=$6 AND u.occurred_at=$5)
		    FROM beichen_upstream_usage_rows u
		    WHERE u.provider_id=(SELECT pc.provider_id FROM provider_credentials pc WHERE pc.id=$2)
		      AND u.upstream_key_id=$3 AND u.request_id='client:'||r.response_id::text AND lower(u.model)=lower($4)
		      AND u.occurred_at BETWEEN c.sent_at-interval '2 seconds' AND c.finalized_at+interval '2 minutes')
		FOR UPDATE OF c`, receipt.ResponseID, credentialID, receipt.APIKeyID, receipt.Model, receipt.OccurredAt, receipt.RowID).
		Scan(&callID, &state)
	return callID, state, err
}

func stageBeichenReceipt(ctx context.Context, tx *sql.Tx, callID uuid.UUID, receipt BeichenReceipt) error {
	evidence, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE gateway_calls c SET beichen_receipt_conflict=true
		FROM beichen_pending_settlements t WHERE t.call_id=c.id AND c.id=$1
		AND (t.receipt_evidence->>'RowID')::bigint<>$2`, callID, receipt.RowID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE beichen_pending_settlements SET receipt_evidence=$2::jsonb,
		receipt_observed_at=clock_timestamp(),next_attempt_at=LEAST(next_attempt_at,statement_timestamp())
		WHERE call_id=$1 AND completed_at IS NULL AND receipt_evidence IS DISTINCT FROM $2::jsonb
		AND (receipt_evidence IS NULL OR receipt_evidence->>'RowID'=$2::jsonb->>'RowID')`, callID, string(evidence))
	return err
}

func applyVerifiedBeichenReceipt(ctx context.Context, tx *sql.Tx, callID uuid.UUID, state, taskState string, credentialID uuid.UUID, receipt BeichenReceipt) (bool, error) {
	var receiptRecorded bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM beichen_call_receipts WHERE call_id=$1 AND response_id=$2
	)`, callID, receipt.ResponseID).Scan(&receiptRecorded); err != nil {
		return false, err
	}
	if receiptRecorded {
		// A replay must not construct and validate another receipt row. In
		// particular, a capped supplement stores a base that differs from
		// actual_cost, and that row would violate the check before ON CONFLICT.
		return false, nil
	}
	applied := state == "pending_review"
	var charge beichenCharge
	if applied && taskState != "" {
		var protocol, review string
		if err := tx.QueryRowContext(ctx, `SELECT protocol,beichen_review_reason FROM gateway_calls WHERE id=$1`, callID).Scan(&protocol, &review); err != nil {
			return false, err
		}
		if review != "unsupported_text_pricing" {
			quote, _, _, err := quoteBeichenReport(ctx, tx, callID, receiptMetrics(protocol, receipt))
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return false, err
			}
			charge = quote
		}
		// Prefer the dispatch quote when the receipt proves all its inputs.
		// A verified balance debit can settle an otherwise unpriced call.
		if charge.base == "" || provisionalBeichenCharge(charge) {
			var base string
			if err := tx.QueryRowContext(ctx, `SELECT ($1::numeric*100)::text`, receipt.ActualCost).Scan(&base); err != nil {
				return false, err
			}
			charge = beichenCharge{base: base, source: "receipt_actual_cost"}
		}
		charge.annotation = json.RawMessage(`{"settlement_policy":"` + pendingSettlementPolicy + `"}`)
	} else if applied {
		// A verified balance debit is authoritative for pending follow-price
		// calls. The dispatch-time teacher price still applies when evaluable.
		err := tx.QueryRowContext(ctx, `SELECT coalesce(cost.manual,$2::numeric*100)::text,
			CASE WHEN cost.manual IS NOT NULL THEN 'teacher_manual_price' ELSE 'receipt_actual_cost' END,
			CASE WHEN cost.manual IS NOT NULL THEN p.upstream_version END,
			CASE WHEN cost.manual IS NOT NULL THEN p.multiplier_version END
			FROM gateway_calls c`+beichenDispatchQuoteJoin+`
			CROSS JOIN LATERAL (SELECT
			  CASE WHEN p.mode='manual' THEN coalesce(CASE WHEN c.usage_state='reported' AND c.usage_reason IS NULL
			    AND c.beichen_review_reason NOT IN ('unsupported_text_pricing','upstream_model_mismatch','upstream_model_unconfirmed') THEN
			    beichen_token_credits(c.protocol,c.prompt_tokens,c.completion_tokens,c.cache_hit_tokens,c.cache_miss_tokens,
			      c.cache_write_tokens,p.school_input,p.school_output,p.school_cache_read,p.school_cache_write)/100 END,
			    beichen_weighted_tokens($3,$4,$5,$6,p.school_input,p.school_output,p.school_cache_read,p.school_cache_write)
			      *0.000000000001::numeric) END AS manual) cost
			WHERE c.id=$1`, callID, receipt.ActualCost, receipt.InputTokens, receipt.OutputTokens, receipt.CacheReadTokens,
			receipt.CacheWriteTokens).Scan(
			&charge.base, &charge.source, &charge.upstreamVersion, &charge.multiplierVersion)
		if err != nil {
			return false, err
		}
	}
	// Record the receipt evidence before booking. The row starts unapplied so a
	// capped completion can be marked only after the call row and the receipt
	// row describe the same student debit.
	result, err := tx.ExecContext(ctx, `INSERT INTO beichen_call_receipts
		(row_id,call_id,credential_id,response_id,api_key_id,model,occurred_at,actual_cost,
		 input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,credits_booked,applied,upstream_user_id)
		SELECT $2,c.id,$3,$4::uuid,$5,CASE WHEN $13 THEN c.beichen_dispatch_model ELSE $6 END,$7,$8::numeric,$9,$10,$11,$12,
		  COALESCE(c.actual_credits,c.beichen_credit_exact,0),false,account.upstream_user_id
		FROM gateway_calls c
		LEFT JOIN LATERAL (
		  SELECT u.upstream_user_id FROM beichen_upstream_usage_rows u
		  WHERE u.row_id=$2 AND u.credential_id=$3 AND u.upstream_key_id=$5
		    AND u.request_id='client:'||$4::uuid::text AND u.occurred_at=$7
		    AND lower(u.model)=lower(CASE WHEN $13 THEN c.beichen_dispatch_model ELSE $6 END)
		  ORDER BY u.upstream_user_id LIMIT 1
		) account ON true
		WHERE c.id=$1 ON CONFLICT DO NOTHING`, callID, receipt.RowID, credentialID,
		receipt.ResponseID, receipt.APIKeyID, receipt.Model, receipt.OccurredAt, receipt.ActualCost,
		receipt.InputTokens, receipt.OutputTokens, receipt.CacheReadTokens, receipt.CacheWriteTokens, taskState != "")
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil || inserted == 0 {
		return false, err
	}
	if applied {
		if err := bookBeichenCharge(ctx, tx, callID, charge); err != nil {
			return false, err
		}
		if err := markReceiptBooking(ctx, tx, callID, charge.base); err != nil {
			return false, err
		}
	} else if taskState == "" {
		supplemented, base, err := applyReceiptSupplement(ctx, tx, callID, receipt)
		if err != nil {
			return false, err
		}
		if supplemented {
			if err := markReceiptBooking(ctx, tx, callID, base); err != nil {
				return false, err
			}
			applied = true
		}
	} else if taskState == "insufficient_evidence" {
		// Receipt cost is a school expense. The call's student debit and all
		// quota, usage-count and turn aggregates stay at their closed values.
		if _, err := tx.ExecContext(ctx, `UPDATE gateway_calls SET actual_credits=$2::numeric*100,
			school_absorbed_credits=$2::numeric*100 WHERE id=$1`, callID, receipt.ActualCost); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE beichen_pending_settlements SET late_receipt_row_id=$2,late_recheck_at=NULL WHERE call_id=$1`, callID, receipt.RowID); err != nil {
			return false, err
		}
	}
	return applied, nil
}

func settlePendingReceipt(ctx context.Context, tx *sql.Tx, callID uuid.UUID, state, taskState string, credential uuid.UUID, staged []byte, evidence PendingTrialReceipt) (bool, error) {
	var receipt BeichenReceipt
	switch {
	case evidence.State == "archive_candidate" && evidence.RowID != nil:
		receipt.ResponseID, receipt.RowID = evidence.ResponseID.UUID, *evidence.RowID
		err := tx.QueryRowContext(ctx, `SELECT u.upstream_key_id,u.model,u.occurred_at,trim_scale(u.actual_cost)::text,
			u.input_tokens,u.output_tokens,u.cache_read_tokens,u.cache_write_tokens
			FROM beichen_upstream_usage_rows u JOIN gateway_calls c ON c.id=$1
			WHERE u.row_id=$2 AND u.credential_id=$3 AND u.request_id='client:'||$4::text
			AND u.upstream_key_id=c.beichen_receipt_api_key_id AND u.billing_type=0 AND u.subscription_id IS NULL
			AND COALESCE(NULLIF(u.currency,''),'USD')='USD' AND u.actual_cost>=0 AND u.actual_cost<1000000000000
			AND scale(trim_scale(u.actual_cost))<=64 AND num_nonnulls(u.input_tokens,u.output_tokens,u.cache_read_tokens,u.cache_write_tokens)=4
			AND lower(u.model)=lower(c.beichen_dispatch_model)
			AND u.occurred_at BETWEEN c.sent_at-interval '2 seconds' AND c.finalized_at+interval '2 minutes' FOR SHARE OF u`,
			callID, receipt.RowID, credential, receipt.ResponseID).Scan(&receipt.APIKeyID, &receipt.Model, &receipt.OccurredAt, &receipt.ActualCost,
			&receipt.InputTokens, &receipt.OutputTokens, &receipt.CacheReadTokens, &receipt.CacheWriteTokens)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	case len(staged) > 0:
		if err := json.Unmarshal(staged, &receipt); err != nil || !validBeichenReceipt(receipt) {
			return false, errPendingEvidence
		}
	default:
		return false, nil
	}
	if credential == uuid.Nil || !validBeichenReceipt(receipt) {
		return false, nil
	}
	verified, _, err := findBeichenReceiptCall(ctx, tx, credential, receipt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && verified != callID) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return applyVerifiedBeichenReceipt(ctx, tx, callID, state, taskState, credential, receipt)
}

// markReceiptBooking ties the receipt row to the debit the call actually kept.
// The stored base is the pre-multiplier price; the cap keeps a partially
// charged student inside the dispatch limit even when the school adds 1.10.
func markReceiptBooking(ctx context.Context, tx *sql.Tx, callID uuid.UUID, base string) error {
	_, err := tx.ExecContext(ctx, `UPDATE beichen_call_receipts r SET
		applied=true,credits_booked=COALESCE(c.beichen_credit_exact,0),
		base_credits=NULLIF($2,'')::numeric,
		school_multiplier=CASE WHEN NULLIF($2,'') IS NULL THEN NULL ELSE COALESCE(c.beichen_school_multiplier,1) END,
		cap_credits=CASE WHEN c.student_cap_milli IS NOT NULL THEN GREATEST(c.student_cap_milli,0)*0.001::numeric END
		FROM gateway_calls c WHERE r.call_id=$1 AND c.id=r.call_id`, callID, base)
	return err
}

// applyReceiptSupplement adds only the amount left unknown by an earlier
// partial charge. The receipt row and response lock make this idempotent.
// A price that cannot be determined never falls back to the cap: charging the
// cap would invent a debit from a missing cache-write rate.
func applyReceiptSupplement(ctx context.Context, tx *sql.Tx, callID uuid.UUID, receipt BeichenReceipt) (bool, string, error) {
	var state, usageState, amountSource, protocol, oldStudent string
	var capMilli sql.NullInt64
	var hasPrice bool
	err := tx.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(usage_state,''),
		COALESCE(pricing_detail->>'amount_source',''),protocol,
		trim_scale(COALESCE(student_credits,0))::text,student_cap_milli,beichen_price_at IS NOT NULL
		FROM gateway_calls WHERE id=$1 FOR UPDATE`, callID).Scan(
		&state, &usageState, &amountSource, &protocol, &oldStudent, &capMilli, &hasPrice)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if state != "charged" || usageState != "partial" || !hasPrice {
		return false, "", nil
	}
	switch amountSource {
	case "confirmed_tokens_only", "estimated_unique_amount":
	default:
		return false, "", nil
	}
	charge, _, _, err := quoteBeichenCall(ctx, tx, callID, receiptMetrics(protocol, receipt), false)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	base := charge.base
	if base == "" {
		return false, "", nil
	}
	var deltaMilli string
	err = tx.QueryRowContext(ctx, `WITH amount AS (
		SELECT $2::numeric AS base,
		  CASE WHEN $3::bigint IS NOT NULL THEN GREATEST($3::bigint,0)*0.001::numeric END AS cap
	), priced AS (
		SELECT c.id,a.base,a.cap,a.base*COALESCE(c.beichen_school_multiplier,1) AS actual,
		  COALESCE(c.student_credits,0) AS old_student,COALESCE(c.actual_credits,0) AS old_actual
		FROM amount a CROSS JOIN gateway_calls c WHERE c.id=$1
	), booked AS (
		SELECT *,old_student+GREATEST(0,LEAST(actual,cap)-old_student) AS student FROM priced
	), updated AS (
		UPDATE gateway_calls c SET
			beichen_credit_exact=b.student,credit_milli=trunc(b.student*1000)::bigint,
			student_credits=b.student,actual_credits=GREATEST(b.old_actual,b.actual),
			school_absorbed_credits=GREATEST(b.old_actual,b.actual)-b.student,
			beichen_base_credits=CASE WHEN b.student=GREATEST(b.old_actual,b.actual) THEN b.base END,
			beichen_base_source=CASE WHEN b.student=GREATEST(b.old_actual,b.actual)
				THEN 'receipt_usage_price' END,
			pricing_detail=COALESCE(c.pricing_detail,'{}'::jsonb) || jsonb_build_object(
				'receipt_quote_source',$4::text,
				'receipt_supplement_credits',trim_scale(b.student-b.old_student)::text,
				'receipt_supplement_student_credits',trim_scale(b.student)::text)
		FROM booked b WHERE c.id=b.id AND c.beichen_state='charged' AND b.student>b.old_student
		RETURNING trim_scale((b.student-b.old_student)*1000)::text AS delta_milli
	)
	SELECT delta_milli FROM updated`, callID, base, capMilli, charge.source).Scan(&deltaMilli)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if err := postReceiptSupplement(ctx, tx, callID, deltaMilli, oldStudent); err != nil {
		return false, "", err
	}
	if err := refreshLedgerTurn(ctx, tx, callID, deltaMilli, true); err != nil {
		return false, "", err
	}
	return true, base, nil
}

// receiptMetrics rebuilds the protocol's native counters from the receipt's
// disjoint parts. OpenAI prompt counts include cache; Anthropic prompt counts
// exclude it; Gemini prompt counts include cache reads only.
func receiptMetrics(protocol string, receipt BeichenReceipt) CallMetrics {
	input, output, read, write := receipt.InputTokens, receipt.OutputTokens, receipt.CacheReadTokens, receipt.CacheWriteTokens
	prompt := input + read + write
	switch protocol {
	case "anthropic":
		prompt = input
	case "google_gemini_v1beta":
		prompt = input + read
	}
	return CallMetrics{State: UsageReported, PromptTokens: &prompt, CompletionTokens: &output,
		CacheHitTokens: &read, CacheMissTokens: &input, CacheWriteTokens: &write}
}

func postReceiptSupplement(ctx context.Context, tx *sql.Tx, callID uuid.UUID, milli, oldStudent string) error {
	if err := postLedgerBuckets(ctx, tx, callID, 0, milli); err != nil {
		return err
	}
	// A call first booked at zero was counted as a zero-cost call. Completing it
	// with a positive debit must move it out of the zero-cost reports, or the
	// monthly totals keep contradicting the call ledger.
	_, err := tx.ExecContext(ctx, `UPDATE monthly_usage_cube u SET
		charged_milli=u.charged_milli+trunc(u.charged_milli_remainder+$2::numeric)::bigint,
		charged_milli_remainder=mod(u.charged_milli_remainder+$2::numeric,1),
		charged_count=u.charged_count+CASE WHEN $3::numeric=0 THEN 1 ELSE 0 END,
		zero_cost_count=GREATEST(u.zero_cost_count-CASE WHEN $3::numeric=0 THEN 1 ELSE 0 END,0),
		updated_at=now()
		FROM gateway_calls c WHERE c.id=$1 AND u.month=c.month
		  AND u.project_id=c.project_id AND u.user_id=c.user_id
		  AND u.api_key_id=c.api_key_id AND u.model_id=c.model_id`, callID, milli, oldStudent)
	return err
}
