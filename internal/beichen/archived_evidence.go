package beichen

import (
	"context"
	"database/sql"
)

const (
	archiveConflict   = "conflict"
	archiveLocalCall  = "local_call"
	archiveIdentity   = "identity_incomplete"
	archiveCandidate  = "candidate"
	archiveNoEvidence = "missing_evidence"
)

func ValidUnmatchedCategory(category string) bool {
	switch category {
	case "", archiveConflict, archiveLocalCall, archiveIdentity, archiveCandidate, archiveNoEvidence:
		return true
	default:
		return false
	}
}

// Old JSON details can contain text that is not a price. Bound the decimal
// before casting so an invalid value affects only its own row.
const recordedDetailBaseSQL = `CASE WHEN c.pricing_detail->>'base_credits' ~ '^[0-9]{1,64}([.][0-9]{1,64})?$'
 THEN (c.pricing_detail->>'base_credits')::numeric END`

const recordedLocalDetailBaseSQL = `CASE WHEN local.pricing_detail->>'base_credits' ~ '^[0-9]{1,64}([.][0-9]{1,64})?$'
 THEN (local.pricing_detail->>'base_credits')::numeric END`

const archiveEvidenceSQL = archivedMatchJoinsSQL + `
 LEFT JOIN beichen_probe_expenses booked_probe ON (booked_probe.upstream_user_id,booked_probe.row_id)=(u.upstream_user_id,u.row_id)
 LEFT JOIN beichen_probe_expenses_current expense ON (expense.upstream_user_id,expense.row_id)=(u.upstream_user_id,u.row_id)
 LEFT JOIN LATERAL (
   SELECT x.id,count(*) OVER () AS hits,bool_or(x.beichen_receipt_conflict) OVER () AS conflicted
   FROM gateway_calls x WHERE x.beichen_receipt_response_id=flow.response_id
   ORDER BY (x.id=claim.first_call_id) DESC NULLS LAST,x.id LIMIT 1
 ) same_call ON true
 LEFT JOIN beichen_call_receipts id_receipt ON id_receipt.response_id=flow.response_id
 LEFT JOIN beichen_call_receipts row_receipt ON row_receipt.row_id=u.row_id
   AND row_receipt.upstream_user_id=u.upstream_user_id AND row_receipt.credential_id=u.credential_id
   AND row_receipt.api_key_id=u.upstream_key_id AND lower(row_receipt.model)=lower(u.model)
   AND row_receipt.occurred_at=u.occurred_at
 LEFT JOIN LATERAL (
   SELECT receipt.* FROM beichen_call_receipts receipt
   WHERE receipt.upstream_user_id IS NULL AND receipt.row_id=u.row_id
     AND receipt.credential_id=u.credential_id AND receipt.api_key_id=u.upstream_key_id
     AND lower(receipt.model)=lower(u.model) AND receipt.occurred_at=u.occurred_at
   ORDER BY receipt.upstream_user_ambiguous DESC,receipt.response_id LIMIT 1
 ) unresolved_receipt ON true
 LEFT JOIN gateway_calls candidate_call ON candidate_call.id=COALESCE(same_call.id,id_receipt.call_id,claim.first_call_id)
 LEFT JOIN beichen_call_receipts call_receipt ON call_receipt.call_id=candidate_call.id
 LEFT JOIN beichen_pending_settlements task ON task.call_id=claimed_call.id
 LEFT JOIN beichen_receipt_active_bindings binding ON binding.credential_id=claimed_call.beichen_dispatch_credential_id
 LEFT JOIN LATERAL (
   SELECT p.*,count(*) OVER () AS hits FROM beichen_probe_usage p WHERE p.receipt_response_id=flow.response_id
   ORDER BY p.id LIMIT 1
 ) exact_probe ON true
 CROSS JOIN LATERAL (SELECT ` + archivedDebitSQL + ` AS actual) debit
 CROSS JOIN LATERAL (SELECT
   COALESCE(candidate_call.sent_at,exact_probe.receipt_sent_at)-interval '2 seconds' AS earliest,
   COALESCE(candidate_call.finalized_at,exact_probe.receipt_finished_at)+interval '2 minutes' AS latest
 ) times
 CROSS JOIN LATERAL (SELECT
   claim.response_id IS NOT NULL OR same_call.id IS NOT NULL OR id_receipt.call_id IS NOT NULL
     OR r.call_id IS NOT NULL AS local_identity,
   EXISTS (SELECT 1 FROM beichen_upstream_usage_rows other
     WHERE other.provider_id=u.provider_id AND other.upstream_key_id=u.upstream_key_id
       AND other.request_id=u.request_id AND lower(other.model)=lower(u.model)
       AND (
        other.occurred_at BETWEEN candidate_call.sent_at-interval '2 seconds' AND candidate_call.finalized_at+interval '2 minutes'
        OR other.occurred_at BETWEEN exact_probe.receipt_sent_at-interval '2 seconds' AND exact_probe.receipt_finished_at+interval '2 minutes'
       ) AND (other.upstream_user_id,other.row_id)<>(u.upstream_user_id,u.row_id)
   ) AS duplicate_rows,
   (row_receipt.call_id IS NOT NULL AND (candidate_call.id IS NOT NULL OR row_receipt.credential_id=u.credential_id)
      AND row_receipt.call_id IS DISTINCT FROM COALESCE(candidate_call.id,id_receipt.call_id,claim.first_call_id))
     OR (call_receipt.row_id IS NOT NULL AND call_receipt.row_id<>u.row_id)
     OR (id_receipt.row_id IS NOT NULL AND id_receipt.row_id<>u.row_id) AS used_receipt,
   (candidate_call.id IS NOT NULL AND candidate_call.provider_id IS NOT NULL AND candidate_call.provider_id<>u.provider_id)
     OR (exact_probe.id IS NOT NULL AND exact_probe.provider_id<>u.provider_id) AS provider_mismatch,
   (candidate_call.beichen_dispatch_credential_id IS NOT NULL AND candidate_call.beichen_dispatch_credential_id<>u.credential_id)
     OR (id_receipt.credential_id IS NOT NULL AND id_receipt.credential_id<>u.credential_id)
     OR (exact_probe.credential_id IS NOT NULL AND exact_probe.credential_id<>u.credential_id) AS channel_mismatch,
   (candidate_call.beichen_receipt_api_key_id IS NOT NULL AND candidate_call.beichen_receipt_api_key_id<>u.upstream_key_id)
     OR (id_receipt.api_key_id IS NOT NULL AND id_receipt.api_key_id<>u.upstream_key_id)
     OR (exact_probe.receipt_upstream_key_id IS NOT NULL AND exact_probe.receipt_upstream_key_id<>u.upstream_key_id)
     OR (exact_probe.receipt_upstream_user_id IS NOT NULL AND exact_probe.receipt_upstream_user_id<>u.upstream_user_id) AS key_mismatch,
   (candidate_call.beichen_dispatch_model IS NOT NULL AND lower(candidate_call.beichen_dispatch_model)<>lower(u.model))
     OR (id_receipt.model IS NOT NULL AND lower(id_receipt.model)<>lower(u.model))
     OR (exact_probe.model IS NOT NULL AND lower(exact_probe.model)<>lower(u.model)) AS model_mismatch,
   (candidate_call.id IS NOT NULL AND (candidate_call.sent_at IS NULL OR candidate_call.finalized_at IS NULL))
     OR (exact_probe.id IS NOT NULL AND (exact_probe.receipt_sent_at IS NULL OR exact_probe.receipt_finished_at IS NULL)) AS missing_times
 ) flags
 CROSS JOIN LATERAL (SELECT
   claim.conflicted_at IS NOT NULL OR COALESCE(same_call.conflicted,false) AS declared_conflict,
   COALESCE(same_call.hits,0)>1 OR COALESCE(exact_probe.hits,0)>1
     OR (claim.first_call_id IS NOT NULL AND same_call.id IS NOT NULL AND claim.first_call_id<>same_call.id)
     OR (id_receipt.call_id IS NOT NULL AND same_call.id IS NOT NULL AND id_receipt.call_id<>same_call.id) AS duplicate_source,
   exact_probe.id IS NOT NULL AND (flags.local_identity OR flags.used_receipt) AS cross_source,
   (candidate_call.id IS NOT NULL AND (
     candidate_call.beichen_dispatch_kind IS DISTINCT FROM 'beichen' OR candidate_call.beichen_dispatch_credential_id IS NULL
     OR candidate_call.beichen_receipt_api_key_id IS NULL OR NULLIF(candidate_call.beichen_dispatch_model,'') IS NULL))
     OR (exact_probe.id IS NOT NULL AND exact_probe.receipt_upstream_user_id IS NULL) AS missing_snapshot,
   NOT (flags.provider_mismatch OR flags.channel_mismatch OR flags.key_mismatch OR flags.model_mismatch OR flags.missing_times)
     AND u.occurred_at NOT BETWEEN times.earliest AND times.latest AS outside_window
 ) identity
 LEFT JOIN LATERAL (
   SELECT (SELECT count(*) FROM (
     SELECT 1 FROM gateway_calls near
     WHERE (
         (near.beichen_dispatch_kind='beichen' AND near.beichen_dispatch_credential_id=u.credential_id
            AND lower(near.beichen_dispatch_model)=lower(u.model))
         OR (near.beichen_dispatch_kind IS DISTINCT FROM 'beichen' AND near.provider_credential_id=u.credential_id
            AND near.provider_id=u.provider_id AND near.sent_at>=u.occurred_at-interval '2 minutes'
            AND lower(near.upstream_model_name)=lower(u.model))
       ) AND (near.provider_id IS NULL OR near.provider_id=u.provider_id)
       AND (near.beichen_receipt_api_key_id IS NULL OR near.beichen_receipt_api_key_id=u.upstream_key_id)
       AND near.sent_at<=u.occurred_at+interval '2 seconds'
       AND COALESCE(near.finalized_at,near.sent_at)>=u.occurred_at-interval '2 minutes'
     LIMIT 2
   ) calls) AS calls,
   (SELECT count(*) FROM (
     SELECT 1 FROM beichen_probe_usage near
     WHERE near.provider_id=u.provider_id AND near.credential_id=u.credential_id AND lower(near.model)=lower(u.model)
       AND (near.receipt_upstream_key_id IS NULL OR near.receipt_upstream_key_id=u.upstream_key_id)
       AND (near.receipt_upstream_user_id IS NULL OR near.receipt_upstream_user_id=u.upstream_user_id)
       AND near.checked_at BETWEEN u.occurred_at-interval '2 minutes' AND u.occurred_at+interval '2 seconds'
     LIMIT 2
   ) probes) AS probes
   WHERE NOT flags.local_identity AND exact_probe.id IS NULL
     AND booked_probe.probe_id IS NULL AND NOT flags.used_receipt
 ) nearby ON true
 CROSS JOIN LATERAL (SELECT CASE
   WHEN identity.declared_conflict OR identity.duplicate_source OR identity.cross_source
      OR flags.duplicate_rows OR flags.used_receipt OR (booked_probe.probe_id IS NOT NULL AND expense.probe_id IS NULL)
     THEN 'conflict'
   WHEN expense.probe_id IS NOT NULL THEN 'school_probe'
   WHEN c.id IS NOT NULL THEN 'verified'
   WHEN claimed_call.id IS NOT NULL THEN 'local_call'
   WHEN flags.local_identity OR exact_probe.id IS NOT NULL THEN 'identity_incomplete'
   WHEN nearby.calls+nearby.probes>0 THEN 'candidate'
   ELSE 'missing_evidence'
 END AS category) verdict
 CROSS JOIN LATERAL (SELECT array_remove(ARRAY[
   CASE WHEN identity.declared_conflict THEN 'response_conflict' END,
   CASE WHEN identity.duplicate_source THEN 'duplicate_response' END,
   CASE WHEN identity.cross_source THEN 'student_probe_conflict' END,
   CASE WHEN flags.duplicate_rows THEN 'duplicate_archive_rows' END,
   CASE WHEN flags.used_receipt THEN 'receipt_row_conflict' END,
   CASE WHEN unresolved_receipt.upstream_user_ambiguous THEN 'receipt_account_ambiguous' END,
   CASE WHEN unresolved_receipt.call_id IS NOT NULL AND NOT unresolved_receipt.upstream_user_ambiguous
     THEN 'receipt_account_unresolved' END,
   CASE WHEN booked_probe.probe_id IS NOT NULL AND expense.probe_id IS NULL THEN 'probe_attribution_conflict' END,
   CASE WHEN flags.provider_mismatch THEN 'provider_mismatch' END,
   CASE WHEN flags.channel_mismatch THEN 'channel_mismatch' END,
   CASE WHEN flags.key_mismatch THEN 'website_identity_mismatch' END,
   CASE WHEN flags.model_mismatch THEN 'model_mismatch' END,
   CASE WHEN flags.missing_times THEN 'missing_local_times' END,
   CASE WHEN identity.missing_snapshot OR (flags.local_identity AND candidate_call.id IS NULL) THEN 'missing_dispatch_snapshot' END,
   CASE WHEN identity.outside_window AND NOT identity.missing_snapshot THEN 'outside_window' END,
   CASE WHEN same_call.id IS NOT NULL AND claim.first_call_id IS NULL THEN 'missing_claim' END,
   CASE WHEN claimed_call.pricing_detail->>'amount_source'='insufficient_evidence_closed' THEN 'closed_without_evidence' END,
   CASE WHEN claimed_call.beichen_state='pending_review' THEN 'local_pending'
        WHEN claimed_call.beichen_state='charged' AND verdict.category='local_call' THEN 'local_charged' END,
   CASE WHEN claimed_call.id IS NOT NULL AND r.call_id IS NULL THEN 'receipt_unverified' END,
   CASE WHEN task.receipt_evidence IS NOT NULL AND r.call_id IS NULL THEN 'receipt_staged' END,
   CASE WHEN claimed_call.id IS NOT NULL AND r.call_id IS NULL AND claimed_call.beichen_receipt_panel_revision IS NOT NULL
       AND (binding.updated_at IS DISTINCT FROM claimed_call.beichen_receipt_panel_revision
         OR binding.upstream_key_id IS DISTINCT FROM claimed_call.beichen_receipt_api_key_id)
     THEN 'binding_changed' END,
   CASE WHEN claimed_call.id IS NOT NULL AND r.call_id IS NULL AND NOT EXISTS (
       SELECT 1 FROM beichen_receipt_scan_progress sp WHERE sp.credential_id=u.credential_id
     ) THEN 'receipt_scan_missing' END,
   CASE WHEN exact_probe.id IS NOT NULL AND verdict.category='identity_incomplete'
       AND NOT (flags.provider_mismatch OR flags.channel_mismatch OR flags.key_mismatch OR flags.model_mismatch
         OR flags.missing_times OR identity.missing_snapshot OR identity.outside_window)
     THEN 'probe_expense_pending_scan' END,
   CASE WHEN verdict.category='candidate' AND nearby.calls+nearby.probes>1 THEN 'ambiguous_source'
        WHEN verdict.category='candidate' AND nearby.calls=1 THEN 'possible_local_call'
        WHEN verdict.category='candidate' AND nearby.probes=1 THEN 'possible_probe' END,
   CASE WHEN flow.response_id IS NULL AND NULLIF(btrim(u.request_id),'') IS NULL THEN 'missing_request_id'
        WHEN flow.response_id IS NULL THEN 'unsupported_request_id'
        WHEN verdict.category='missing_evidence' THEN 'no_local_evidence' END,
   CASE WHEN u.billing_type IS DISTINCT FROM 0 OR u.subscription_id IS NOT NULL
          OR COALESCE(u.currency,'USD')<>'USD' THEN 'unsupported_debit'
        WHEN u.actual_cost IS NULL THEN 'missing_actual_cost'
        WHEN debit.actual IS NULL THEN 'invalid_actual_cost' END,
   CASE WHEN num_nonnulls(u.input_tokens,u.output_tokens,u.cache_read_tokens,u.cache_write_tokens)<4 THEN 'missing_token_parts' END
 ],NULL) AS reasons) diagnostic
`

// Classifying a row is additive to the established reads. An unavailable
// classifier should leave the original report usable in the same snapshot.
func optionalLedgerRead(ctx context.Context, tx *sql.Tx, read func() error) (bool, error) {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT beichen_evidence"); err != nil {
		return false, err
	}
	_, err := tx.ExecContext(ctx, "SET LOCAL statement_timeout = '5s'")
	if err == nil {
		err = read()
	}
	if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT beichen_evidence"); rollbackErr != nil {
		return false, rollbackErr
	}
	_, releaseErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT beichen_evidence")
	return err == nil, releaseErr
}
