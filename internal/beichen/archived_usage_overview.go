package beichen

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// ArchivedUsage groups only rows actually seen on the upstream website. A
// provider correction changes this comparison without editing a student ledger.
type ArchivedUsage struct {
	Model                 string    `json:"model"`
	CredentialID          uuid.UUID `json:"credential_id"`
	Rows                  int64     `json:"rows"`
	UnmatchedRows         int64     `json:"unmatched_rows"`
	UnpricedRows          int64     `json:"unpriced_rows"`
	ObservedCost          *string   `json:"observed_cost"`
	MatchedCost           *string   `json:"matched_cost"`
	MatchedBaseCredits    *string   `json:"matched_base_credits"`
	MatchedChargedCredits *string   `json:"matched_charged_credits"`
	MarginCredits         *string   `json:"margin_credits"`
}

// Both the daily totals and individual receipts must use the same proof of a
// match and the same definition of a balance debit.
const archivedDebitSQL = `CASE WHEN u.billing_type=0 AND u.subscription_id IS NULL
  AND coalesce(u.currency,'USD')='USD' AND u.actual_cost>=0 AND u.actual_cost<1000000000000
  AND scale(trim_scale(u.actual_cost))<=64 THEN u.actual_cost END`

const archivedMatchesSQL = ` FROM beichen_upstream_usage_rows u` + archivedMatchJoinsSQL

const archivedMatchJoinsSQL = `
 CROSS JOIN LATERAL (SELECT CASE
   WHEN u.request_id ~ '^client:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
   THEN NULLIF(substr(u.request_id,8)::uuid,'00000000-0000-0000-0000-000000000000'::uuid) END AS response_id) flow
 LEFT JOIN beichen_call_receipts r ON r.row_id=u.row_id AND r.credential_id=u.credential_id
   AND r.api_key_id=u.upstream_key_id AND u.request_id='client:'||r.response_id::text
   AND lower(r.model)=lower(u.model) AND r.occurred_at=u.occurred_at
 LEFT JOIN beichen_receipt_response_claims claim ON claim.response_id=flow.response_id
 LEFT JOIN gateway_calls claimed_call ON claimed_call.id=claim.first_call_id
   AND claim.conflicted_at IS NULL
   AND claimed_call.beichen_dispatch_kind='beichen'
   AND claimed_call.beichen_dispatch_credential_id=u.credential_id
   AND COALESCE(claimed_call.provider_id,(SELECT pc.provider_id FROM provider_credentials pc WHERE pc.id=u.credential_id))=u.provider_id
   AND claimed_call.beichen_receipt_response_id=claim.response_id AND NOT claimed_call.beichen_receipt_conflict
   AND claimed_call.beichen_receipt_api_key_id=u.upstream_key_id
   AND lower(claimed_call.beichen_dispatch_model)=lower(u.model)
   AND claimed_call.beichen_state IN ('pending_review','charged')
   AND u.occurred_at BETWEEN claimed_call.sent_at-interval '2 seconds' AND claimed_call.finalized_at+interval '2 minutes'
   AND NOT EXISTS (SELECT 1 FROM gateway_calls other_call
     WHERE other_call.beichen_receipt_response_id=claim.response_id AND other_call.id<>claimed_call.id)
   AND NOT EXISTS (SELECT 1 FROM beichen_upstream_usage_rows other
     WHERE other.provider_id=u.provider_id AND other.upstream_key_id=u.upstream_key_id AND other.request_id=u.request_id
       AND lower(other.model)=lower(u.model)
       AND other.occurred_at BETWEEN claimed_call.sent_at-interval '2 seconds' AND claimed_call.finalized_at+interval '2 minutes'
       AND (other.upstream_user_id,other.row_id)<>(u.upstream_user_id,u.row_id))
   AND NOT EXISTS (SELECT 1 FROM beichen_call_receipts booked
     WHERE (booked.response_id=claim.response_id OR booked.call_id=claimed_call.id)
       AND (booked.call_id IS DISTINCT FROM claimed_call.id OR booked.row_id IS DISTINCT FROM r.row_id))
 LEFT JOIN gateway_calls c ON c.id=claimed_call.id AND r.call_id=claimed_call.id AND claimed_call.beichen_state='charged'`

const archivedDaySQL = ` WHERE u.provider_id=$1 AND u.occurred_at >= $2 AND u.occurred_at < $3`

func readArchivedUsage(ctx context.Context, tx *sql.Tx, provider uuid.UUID, start time.Time) ([]ArchivedUsage, error) {
	rows, err := tx.QueryContext(ctx, `
WITH observed AS (
 SELECT u.model,u.credential_id,`+archivedDebitSQL+` AS cost,
   c.id AS call_id,CASE WHEN c.pricing_detail->>'amount_source' IS DISTINCT FROM 'insufficient_evidence_closed'
     THEN coalesce(c.beichen_base_credits,`+recordedDetailBaseSQL+`,c.beichen_credit_exact) END AS base,
   c.beichen_credit_exact AS charged`+archivedMatchesSQL+archivedDaySQL+`
)
SELECT model,credential_id,count(*),count(*) FILTER (WHERE call_id IS NULL),count(*)-count(cost),
  trim_scale(sum(cost))::text,
  trim_scale(sum(cost) FILTER (WHERE call_id IS NOT NULL))::text,
  trim_scale(sum(base) FILTER (WHERE cost IS NOT NULL AND call_id IS NOT NULL))::text,
  trim_scale(sum(charged) FILTER (WHERE cost IS NOT NULL AND call_id IS NOT NULL))::text,
  trim_scale(sum(charged-cost*100) FILTER (WHERE cost IS NOT NULL AND call_id IS NOT NULL))::text
FROM observed GROUP BY credential_id,model ORDER BY model,credential_id`, provider, start, start.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArchivedUsage{}
	for rows.Next() {
		var value ArchivedUsage
		err := rows.Scan(&value.Model, &value.CredentialID, &value.Rows, &value.UnmatchedRows, &value.UnpricedRows,
			&value.ObservedCost, &value.MatchedCost, &value.MatchedBaseCredits, &value.MatchedChargedCredits, &value.MarginCredits)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}
