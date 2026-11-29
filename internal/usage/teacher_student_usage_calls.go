package usage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

type TeacherStudentUsageCallsQuery struct {
	TeacherStudentUsageScope
	APIKeyID uuid.UUID
	ModelID  string
	Cursor   *Cursor
	Limit    int
}

type TeacherStudentUsageCall struct {
	ID               string        `json:"id"`
	RequestID        string        `json:"request_id"`
	ProjectName      string        `json:"project_name"`
	APIKeyName       string        `json:"api_key_name"`
	ModelID          string        `json:"model_id"`
	ModelName        string        `json:"model_name"`
	Outcome          string        `json:"outcome"`
	BillingState     string        `json:"billing_state"`
	CreatedAt        time.Time     `json:"created_at"`
	ChargedCredits   *string       `json:"charged_credits"`
	PendingCredits   *string       `json:"pending_credits"`
	BaseCredits      *string       `json:"base_credits"`
	BaseSource       *string       `json:"base_source"`
	SchoolMultiplier *string       `json:"school_multiplier"`
	ActualCost       *string       `json:"actual_cost"`
	AmountSource     *string       `json:"amount_source"`
	ReceiptApplied   *bool         `json:"receipt_applied"`
	SettlementState  string        `json:"settlement_state"`
	SettlementSource *string       `json:"settlement_source"`
	ReasonCode       *string       `json:"reason_code"`
	RecheckState     string        `json:"recheck_state"`
	UsageState       *string       `json:"usage_state"`
	UsageReason      *string       `json:"usage_reason"`
	Tokens           StudentTokens `json:"tokens"`
}

type TeacherStudentUsageCallsPage struct {
	Items      []TeacherStudentUsageCall `json:"items"`
	NextCursor *string                   `json:"next_cursor"`
}

const teacherStudentUsageCallChargedCreditsSQL = `CASE
 WHEN c.beichen_state='charged' THEN trim_scale(COALESCE(c.beichen_credit_exact,c.student_credits,c.credit_milli*0.001))::text
 WHEN c.beichen_state IS NULL AND c.billing_state='charged' THEN trim_scale(c.credit_milli*0.001)::text END`

const teacherStudentUsageCallPendingCreditsSQL = `CASE WHEN c.beichen_state='pending_review'
 THEN trim_scale(c.unresolved_credit_milli::numeric)::text END`

// settlement_state explains a missing amount: only a pending review keeps an
// automatic recheck; released and failed calls have no debit to recover.
const teacherStudentUsageCallSettlementStateSQL = `CASE
 WHEN c.beichen_state='charged' OR (c.beichen_state IS NULL AND c.billing_state='charged') THEN 'charged'
 WHEN c.beichen_state='pending_review' THEN 'pending_review'
 WHEN c.beichen_state='reserved' THEN 'pending'
 WHEN c.beichen_state='released' THEN 'released'
 ELSE c.billing_state END`

const teacherStudentUsageCallSettlementSourceSQL = `CASE
 WHEN c.beichen_state='charged' OR (c.beichen_state IS NULL AND c.billing_state='charged')
 THEN COALESCE(c.beichen_base_source,'legacy') END`

const teacherStudentUsageCallReasonSQL = `COALESCE(c.beichen_review_reason,c.usage_reason)`

const teacherStudentUsageCallRecheckSQL = `CASE
 WHEN c.beichen_state='charged' OR (c.beichen_state IS NULL AND c.billing_state='charged') THEN 'completed'
 WHEN c.beichen_state='pending_review' THEN 'automatic'
 ELSE 'none' END`

const teacherStudentUsageCallsSelectSQL = `
SELECT c.id,c.request_id,c.project_name,c.api_key_name,COALESCE(m.model_id,c.model_id::text,''),c.model_name,
 CASE WHEN c.beichen_state='pending_review' THEN 'pending_review' ELSE c.outcome END,
 CASE WHEN c.beichen_state='pending_review' THEN 'pending_review' ELSE c.billing_state END,
 c.created_at,` + teacherStudentUsageCallChargedCreditsSQL + `,` + teacherStudentUsageCallPendingCreditsSQL + `,
 trim_scale(` + beichenBaseCreditsSQL + `)::text,` + beichenBaseSourceSQL + `,
 c.beichen_school_multiplier::text,trim_scale(r.actual_cost)::text,c.pricing_detail->>'amount_source',r.applied,
 ` + teacherStudentUsageCallSettlementStateSQL + `,` + teacherStudentUsageCallSettlementSourceSQL + `,
 ` + teacherStudentUsageCallReasonSQL + `,` + teacherStudentUsageCallRecheckSQL + `,
 c.usage_state,c.usage_reason,parts.input_tokens::text,parts.output_tokens::text,
 parts.cache_read_tokens::text,parts.cache_write_tokens::text,token_evidence.known_total::text
FROM gateway_calls c
LEFT JOIN models m ON m.id=c.model_id
LEFT JOIN beichen_receipt_response_claims claim ON claim.response_id=c.beichen_receipt_response_id
 AND claim.first_call_id=c.id AND claim.conflicted_at IS NULL AND NOT c.beichen_receipt_conflict
LEFT JOIN beichen_call_receipts r ON r.call_id=c.id AND r.response_id=claim.response_id
` + studentTokenEvidenceSQL

// TeacherStudentUsageCalls reads a bounded, independently filtered call page.
// A missing model, key, or receipt therefore cannot fail the student's report
// or another model's call list.
func (s *Store) TeacherStudentUsageCalls(ctx context.Context, userID uuid.UUID, q TeacherStudentUsageCallsQuery) (TeacherStudentUsageCallsPage, error) {
	if q.APIKeyID == uuid.Nil || strings.TrimSpace(q.ModelID) == "" || len(q.ModelID) > 128 {
		return TeacherStudentUsageCallsPage{}, domain.NewError(domain.CodeValidation, "请提供有效的 Key 和模型")
	}
	if q.Limit < 1 || q.Limit > 100 {
		return TeacherStudentUsageCallsPage{}, domain.NewError(domain.CodeValidation, "limit 须为 1 到 100 之间的整数")
	}
	month := Month(q.Month)
	args := []any{month, userID, q.APIKeyID, strings.TrimSpace(q.ModelID)}
	where := []string{"c.month=$1", "c.user_id=$2", "c.api_key_id=$3", "COALESCE(m.model_id,c.model_id::text)=$4"}
	if q.ProjectID.Valid {
		args = append(args, q.ProjectID.UUID)
		where = append(where, fmt.Sprintf("c.project_id=$%d", len(args)))
	}
	if q.Cursor != nil {
		args = append(args, q.Cursor.CreatedAt, q.Cursor.ID)
		where = append(where, fmt.Sprintf("(c.created_at,c.id)<($%d,$%d)", len(args)-1, len(args)))
	}
	args = append(args, q.Limit+1)
	query := teacherStudentUsageCallsSelectSQL + " WHERE " + strings.Join(where, " AND ") +
		fmt.Sprintf(" ORDER BY c.created_at DESC,c.id DESC LIMIT $%d", len(args))
	ctx, cancel := context.WithTimeout(ctx, teacherUsageQueryTimeout)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return TeacherStudentUsageCallsPage{}, err
	}
	defer rows.Close()
	page := TeacherStudentUsageCallsPage{Items: []TeacherStudentUsageCall{}}
	for rows.Next() {
		var call TeacherStudentUsageCall
		tokens := &call.Tokens
		if err := rows.Scan(&call.ID, &call.RequestID, &call.ProjectName, &call.APIKeyName,
			&call.ModelID, &call.ModelName, &call.Outcome, &call.BillingState, &call.CreatedAt,
			&call.ChargedCredits, &call.PendingCredits, &call.BaseCredits, &call.BaseSource,
			&call.SchoolMultiplier, &call.ActualCost, &call.AmountSource, &call.ReceiptApplied,
			&call.SettlementState, &call.SettlementSource, &call.ReasonCode, &call.RecheckState,
			&call.UsageState, &call.UsageReason, &tokens.Input, &tokens.Output,
			&tokens.CacheRead, &tokens.CacheWrite, &tokens.Total); err != nil {
			return TeacherStudentUsageCallsPage{}, err
		}
		if call.PendingCredits != nil {
			formatted := displayCredits(*call.PendingCredits)
			call.PendingCredits = &formatted
		}
		call.CreatedAt = call.CreatedAt.UTC()
		page.Items = append(page.Items, call)
	}
	if err := rows.Err(); err != nil {
		return TeacherStudentUsageCallsPage{}, err
	}
	if len(page.Items) > q.Limit {
		last := page.Items[q.Limit-1]
		id, err := uuid.Parse(last.ID)
		if err != nil {
			return TeacherStudentUsageCallsPage{}, fmt.Errorf("invalid call id in usage report: %w", err)
		}
		cursor := EncodeCursor(Cursor{CreatedAt: last.CreatedAt, ID: id})
		page.NextCursor = &cursor
		page.Items = page.Items[:q.Limit]
	}
	return page, nil
}
