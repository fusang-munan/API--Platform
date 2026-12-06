package beichen

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// The school values are taken from the already-booked call. The supplier may
// correct its own debit after that booking.
type ArchivedReceipt struct {
	OccurredAt         time.Time `json:"occurred_at"`
	Model              string    `json:"model"`
	UpstreamUserID     string    `json:"upstream_user_id"`
	RowID              string    `json:"row_id"`
	WebsiteKeyID       int64     `json:"website_key_id"`
	StudentName        *string   `json:"student_name"`
	BaseCredits        *string   `json:"base_credits"`
	SchoolMultiplier   *string   `json:"school_multiplier"`
	ChargedCredits     *string   `json:"charged_credits"`
	ActualCost         *string   `json:"actual_cost"`
	DifferenceCredits  *string   `json:"difference_credits"`
	Matched            bool      `json:"matched"`
	Category           string    `json:"category,omitempty"`
	SchoolStatus       string    `json:"school_status,omitempty"`
	ReasonCodes        []string  `json:"reason_codes,omitempty"`
	SettlementReason   *string   `json:"settlement_reason"`
	ProbeID            *string   `json:"probe_id"`
	ProbeCostCorrected bool      `json:"probe_cost_corrected,omitempty"`
}

type ArchivedReceiptPage struct {
	Items      []ArchivedReceipt `json:"items"`
	NextCursor *string           `json:"next_cursor"`
}

// Row numbers are unique within one upstream account. All three sort keys
// are necessary when a page ends on a timestamp shared by multiple receipts.
type archivedReceiptCursor struct {
	Provider uuid.UUID `json:"provider"`
	Time     time.Time `json:"at"`
	Row      int64     `json:"row"`
	Owner    int64     `json:"owner"`
}

const archivedReceiptPageSize = 50

func archivedReceiptPosition(raw string, provider uuid.UUID, start, end time.Time) (archivedReceiptCursor, error) {
	if raw == "" {
		return archivedReceiptCursor{Provider: provider, Time: end}, nil
	}
	var pos archivedReceiptCursor
	if len(raw) <= 256 {
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err == nil && json.Unmarshal(data, &pos) == nil && pos.Provider == provider &&
			pos.Row > 0 && pos.Owner > 0 && !pos.Time.Before(start) && pos.Time.Before(end) {
			return pos, nil
		}
	}
	return archivedReceiptCursor{}, invalid("逐笔对账分页位置无效，请重新查询所选日期")
}

// ArchivedReceipts reads the school's archive only. Opening a teacher page
// neither contacts the provider nor applies a charge.
func (s *Service) ArchivedReceipts(ctx context.Context, provider uuid.UUID, day, cursor string) (ArchivedReceiptPage, error) {
	if provider == uuid.Nil {
		return ArchivedReceiptPage{}, invalid("需要供应商 ID")
	}
	if day == "" {
		day = s.now().In(beijing).Format(dayLayout)
	}
	start, err := dayStart(day)
	if err != nil {
		return ArchivedReceiptPage{}, err
	}
	end := start.AddDate(0, 0, 1)
	pos, err := archivedReceiptPosition(cursor, provider, start, end)
	if err != nil {
		return ArchivedReceiptPage{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ArchivedReceiptPage{}, unavailable("开启北辰逐笔对账查询失败", err)
	}
	defer tx.Rollback()
	if err := checkProvider(ctx, tx, provider); err != nil {
		return ArchivedReceiptPage{}, err
	}

	var page ArchivedReceiptPage
	args := []any{provider, start, end, pos.Time, pos.Row, pos.Owner, archivedReceiptPageSize + 1}
	available, err := optionalLedgerRead(ctx, tx, func() error {
		var err error
		page, err = readArchivedReceiptPage(ctx, tx, archivedReceiptEvidenceSQL, args, pos)
		return err
	})
	if err == nil && !available {
		page, err = readArchivedReceiptPage(ctx, tx, archivedReceiptLegacySQL, args, pos)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return ArchivedReceiptPage{}, unavailable("读取北辰逐笔对账失败", err)
	}
	return page, nil
}

// Page before diagnosing. The extra row exists only to detect the next page.
const archivedReceiptEvidenceSQL = `
SELECT u.occurred_at,u.model,CASE WHEN student.id IS NOT NULL THEN school.user_name END,
       trim_scale(school.base)::text,school.multiplier::text,trim_scale(school.charged)::text,
       trim_scale(debit.actual)::text,
       CASE WHEN verdict.category='verified' THEN trim_scale(school.charged-debit.actual*100)::text END,
       verdict.category='verified',u.row_id,u.upstream_user_id,u.upstream_key_id,verdict.category,
       CASE WHEN verdict.category='school_probe' THEN 'school_probe'
            WHEN school.closed THEN 'closed_without_evidence'
            WHEN school.beichen_state='pending_review' THEN 'pending'
            WHEN school.charged IS NOT NULL THEN 'charged'
            ELSE 'unknown' END,
       to_jsonb(diagnostic.reasons || array_remove(ARRAY[
         CASE WHEN school.beichen_state='charged' AND school.charged IS NULL THEN 'missing_school_debit' END,
         CASE WHEN school.id IS NOT NULL AND NOT school.closed AND school.base IS NULL THEN 'missing_base_credits' END
       ],NULL)),school.settlement_reason,expense.probe_id::text,
       expense.probe_id IS NOT NULL AND expense.actual_cost IS DISTINCT FROM expense.confirmed_actual_cost
FROM (
 SELECT * FROM beichen_upstream_usage_rows u ` + archivedDaySQL + `
 AND (u.occurred_at,u.row_id,u.upstream_user_id)<($4,$5,$6)
 ORDER BY u.occurred_at DESC,u.row_id DESC,u.upstream_user_id DESC LIMIT $7
) u ` + archiveEvidenceSQL + `
LEFT JOIN LATERAL (
 SELECT c.id,c.user_id,c.user_name,c.beichen_state,COALESCE(c.beichen_school_multiplier,1) AS multiplier,
   c.pricing_detail->>'amount_source' IS NOT DISTINCT FROM 'insufficient_evidence_closed' AS closed,
   COALESCE(c.pricing_detail->>'closure_reason',c.beichen_review_reason) AS settlement_reason,
   CASE WHEN c.beichen_state='charged' THEN
     COALESCE(c.student_credits,c.beichen_credit_exact,CASE WHEN c.billing_state='charged' THEN c.credit_milli*0.001::numeric END)
   END AS charged,
   CASE WHEN c.pricing_detail->>'amount_source' IS DISTINCT FROM 'insufficient_evidence_closed' THEN
     COALESCE(c.beichen_base_credits,` + recordedDetailBaseSQL + `,
       CASE WHEN c.beichen_state='charged' THEN
         COALESCE(c.actual_credits,CASE WHEN c.student_cap_milli IS NULL THEN c.beichen_credit_exact END)
           / NULLIF(COALESCE(c.beichen_school_multiplier,1),0)
       END)
   END AS base
 FROM gateway_calls c WHERE c.id=claimed_call.id AND verdict.category IN ('verified','local_call')
) school ON true
LEFT JOIN users student ON student.id=school.user_id AND student.role='student'
ORDER BY u.occurred_at DESC,u.row_id DESC,u.upstream_user_id DESC`

const archivedReceiptLegacySQL = `
SELECT u.occurred_at,u.model,CASE WHEN student.id IS NOT NULL THEN local.user_name END,
       CASE WHEN local.pricing_detail->>'amount_source' IS DISTINCT FROM 'insufficient_evidence_closed'
         THEN trim_scale(coalesce(local.beichen_base_credits,` + recordedLocalDetailBaseSQL + `,
           CASE WHEN local.beichen_state='charged' THEN
             coalesce(local.actual_credits,CASE WHEN local.student_cap_milli IS NULL THEN local.beichen_credit_exact END)
               / NULLIF(coalesce(local.beichen_school_multiplier,1),0)
           END))::text END,
       CASE WHEN local.id IS NOT NULL THEN coalesce(local.beichen_school_multiplier,1)::text END,
       CASE WHEN local.beichen_state='charged' THEN
         trim_scale(coalesce(local.student_credits,local.beichen_credit_exact,
           CASE WHEN local.billing_state='charged' THEN local.credit_milli*0.001::numeric END))::text
       END,trim_scale(debit.actual)::text,
       NULL::text,false,
       u.row_id,u.upstream_user_id,u.upstream_key_id,''::text,
       CASE WHEN local.id IS NULL THEN ''
            WHEN local.pricing_detail->>'amount_source'='insufficient_evidence_closed' THEN 'closed_without_evidence'
            WHEN local.beichen_state='pending_review' THEN 'pending'
            WHEN local.beichen_state='charged' THEN 'charged'
            ELSE 'unknown' END,
       '[]'::jsonb,NULL::text,NULL::text,false` + archivedMatchesSQL + `
 LEFT JOIN gateway_calls local ON local.id=COALESCE(c.id,claimed_call.id)
 LEFT JOIN users student ON student.id=local.user_id AND student.role='student'
 CROSS JOIN LATERAL (SELECT ` + archivedDebitSQL + ` AS actual) debit` + archivedDaySQL + `
 AND (u.occurred_at,u.row_id,u.upstream_user_id) < ($4,$5,$6)
 ORDER BY u.occurred_at DESC,u.row_id DESC,u.upstream_user_id DESC LIMIT $7`

func readArchivedReceiptPage(ctx context.Context, tx *sql.Tx, query string, args []any, pos archivedReceiptCursor) (ArchivedReceiptPage, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return ArchivedReceiptPage{}, unavailable("查询北辰逐笔对账失败", err)
	}
	defer rows.Close()
	page := ArchivedReceiptPage{Items: []ArchivedReceipt{}}
	for rows.Next() {
		if len(page.Items) == archivedReceiptPageSize {
			data, err := json.Marshal(pos)
			if err != nil {
				return ArchivedReceiptPage{}, unavailable("生成北辰逐笔对账分页位置失败", err)
			}
			next := base64.RawURLEncoding.EncodeToString(data)
			page.NextCursor = &next
			break
		}
		var row ArchivedReceipt
		var reasons []byte
		err := rows.Scan(&row.OccurredAt, &row.Model, &row.StudentName, &row.BaseCredits, &row.SchoolMultiplier,
			&row.ChargedCredits, &row.ActualCost, &row.DifferenceCredits, &row.Matched, &pos.Row, &pos.Owner,
			&row.WebsiteKeyID, &row.Category, &row.SchoolStatus, &reasons, &row.SettlementReason, &row.ProbeID, &row.ProbeCostCorrected)
		if err != nil {
			return ArchivedReceiptPage{}, unavailable("读取北辰逐笔对账失败", err)
		}
		if err := json.Unmarshal(reasons, &row.ReasonCodes); err != nil {
			return ArchivedReceiptPage{}, err
		}
		row.RowID = strconv.FormatInt(pos.Row, 10)
		row.UpstreamUserID = strconv.FormatInt(pos.Owner, 10)
		pos.Time = row.OccurredAt.UTC()
		page.Items = append(page.Items, row)
	}
	if err := rows.Err(); err != nil {
		return ArchivedReceiptPage{}, unavailable("读取北辰逐笔对账失败", err)
	}
	if err := rows.Close(); err != nil {
		return ArchivedReceiptPage{}, unavailable("关闭北辰逐笔对账查询失败", err)
	}
	return page, nil
}
