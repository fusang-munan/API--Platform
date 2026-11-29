package usage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage/pendingaudit"
)

type PendingBacklogRow struct {
	ID             uuid.UUID `json:"id"`
	Student        string    `json:"student"`
	Model          string    `json:"model"`
	Protocol       string    `json:"protocol"`
	Reason         string    `json:"reason"`
	Class          string    `json:"class"`
	Min            float64   `json:"min"`
	Max            float64   `json:"max"`
	Recommended    float64   `json:"recommended"`
	Note           string    `json:"note"`
	Auto           bool      `json:"can_auto_settle"`
	StudentCredits string    `json:"student_credits,omitempty"`
}

type PendingBacklogReport struct {
	ProviderID        uuid.UUID           `json:"provider_id"`
	GeneratedAt       time.Time           `json:"generated_at"`
	Total             int                 `json:"total"`
	BacklogTotal      int                 `json:"backlog_total"`
	TerminalMissing   int                 `json:"terminal_missing"`
	TerminalEnabled   bool                `json:"terminal_enabled"`
	NextOffset        *int                `json:"next_offset"`
	Exact             int                 `json:"exact"`
	Narrow            int                 `json:"narrow"`
	Wide              int                 `json:"wide"`
	Unknown           int                 `json:"unknown"`
	AutoSettle        int                 `json:"auto_settle"`
	MaxErrorYuan      float64             `json:"max_error_yuan"`
	EstimatedAutoYuan float64             `json:"estimated_auto_yuan"`
	PreviewToken      string              `json:"preview_token"`
	Rows              []PendingBacklogRow `json:"rows"`
	Charged           int                 `json:"charged"`
	StillPending      int                 `json:"still_pending"`
	Skipped           int                 `json:"skipped"`
	Errors            int                 `json:"errors"`
	CreditsCharged    string              `json:"credits_charged"`
	RemainingPending  int                 `json:"remaining_pending"`
}

const backlogFilter = `provider_id=$1 AND beichen_state='pending_review'`

// PendingAuditBacklog confirms one snapshot, then rechecks each confirmed row
// under the same student-before-call lock order used by gateway finalization.
func PendingAuditBacklog(ctx context.Context, db *sql.DB, providerID uuid.UUID, apply bool, limit, offset int, previewToken string) (PendingBacklogReport, error) {
	if offset < 0 {
		return PendingBacklogReport{}, domain.NewError(domain.CodeValidation, "offset must be non-negative")
	}
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, 500)
	report, err := previewBacklog(ctx, db, providerID, limit, offset)
	if err != nil || !apply {
		return report, err
	}
	if previewToken != report.PreviewToken {
		return PendingBacklogReport{}, domain.NewError(domain.CodePendingAuditChanged, "待核集合已变化，请重新回放")
	}
	var sum big.Rat
	for _, row := range report.Rows {
		status, debit, err := applyBacklogRow(ctx, db, providerID, row)
		if err != nil {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			slog.ErrorContext(ctx, "待核调用结算失败", "provider_id", providerID, "call_id", row.ID, "error", err)
			report.Errors++
			continue
		}
		switch status {
		case "charged":
			report.Charged++
			sum.Add(&sum, debit)
		case "pending":
			report.StillPending++
		default:
			report.Skipped++
		}
	}
	report.CreditsCharged = beichenDecimalString(&sum)
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls WHERE `+backlogFilter, providerID).Scan(&report.RemainingPending)
	return report, err
}

func previewBacklog(ctx context.Context, db *sql.DB, providerID uuid.UUID, limit, offset int) (PendingBacklogReport, error) {
	report := PendingBacklogReport{ProviderID: providerID, GeneratedAt: time.Now().UTC(), Rows: []PendingBacklogRow{}, CreditsCharged: "0"}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	// Stream all IDs into the token. An insertion beyond the batch boundary
	// must also invalidate confirmation. Only the selected batch needs pricing.
	report.TerminalEnabled = terminalPendingEnabled()
	rows, err := tx.QueryContext(ctx, `SELECT id,beichen_review_reason='missing_terminal_usage'
		AND COALESCE(usage_reason,'') NOT IN `+terminalBlockedUsageSQL+`,
		protocol,prompt_tokens,completion_tokens,total_tokens,cache_hit_tokens,cache_miss_tokens,cache_write_tokens,
		CASE WHEN COALESCE(pricing_detail->>'cache_write_5m_tokens','') ~ '^[0-9]+$'
			THEN (pricing_detail->>'cache_write_5m_tokens')::bigint END,
		CASE WHEN COALESCE(pricing_detail->>'cache_write_1h_tokens','') ~ '^[0-9]+$'
			THEN (pricing_detail->>'cache_write_1h_tokens')::bigint END
		FROM gateway_calls WHERE `+backlogFilter+` ORDER BY created_at,id`, providerID)
	if err != nil {
		return report, err
	}
	defer rows.Close()
	hash := sha256.New()
	hash.Write(providerID[:])
	fmt.Fprintf(hash, "/%d/%d/", offset, limit)
	ids := make([]uuid.UUID, 0, limit)
	for rows.Next() {
		var id uuid.UUID
		var terminalMissing bool
		var protocol string
		var m CallMetrics
		if err := rows.Scan(&id, &terminalMissing, &protocol, &m.PromptTokens, &m.CompletionTokens, &m.TotalTokens,
			&m.CacheHitTokens, &m.CacheMissTokens, &m.CacheWriteTokens, &m.cacheWrite5m, &m.cacheWrite1h); err != nil {
			return report, err
		}
		if terminalMissing {
			_, _, reason := knownTerminalMetrics(&m, protocol)
			if !terminalEvidenceBlocked(reason) {
				report.TerminalMissing++
			}
		}
		hash.Write(id[:])
		if report.BacklogTotal >= offset && len(ids) < limit {
			ids = append(ids, id)
		}
		report.BacklogTotal++
	}
	if err := rows.Err(); err != nil {
		return report, err
	}
	report.Total = len(ids)
	if report.BacklogTotal-offset > report.Total {
		next := offset + report.Total
		report.NextOffset = &next
	}
	report.RemainingPending = report.BacklogTotal
	for _, id := range ids {
		row, d, err := readBacklogRow(ctx, tx, providerID, id, false)
		if err != nil {
			return report, err
		}
		report.Rows = append(report.Rows, row)
		switch row.Class {
		case pendingaudit.ClassExact:
			report.Exact++
		case pendingaudit.ClassNarrow:
			report.Narrow++
		case pendingaudit.ClassWide:
			report.Wide++
		default:
			report.Unknown++
		}
		report.MaxErrorYuan = math.Max(report.MaxErrorYuan, d.result.MaxErrorYuan)
		if row.Auto {
			report.AutoSettle++
			report.EstimatedAutoYuan += row.Recommended
		}
	}
	// Bind the batch, classifications and actual quoted debit for each call.
	if err := json.NewEncoder(hash).Encode(report.Rows); err != nil {
		return report, err
	}
	fmt.Fprintf(hash, "/%d/%d/%d/%d", report.Exact, report.Narrow, report.Wide, report.Unknown)
	report.PreviewToken = hex.EncodeToString(hash.Sum(nil))
	return report, tx.Commit()
}

func readBacklogRow(ctx context.Context, tx *sql.Tx, providerID, id uuid.UUID, lock bool) (PendingBacklogRow, pendingDecision, error) {
	row := PendingBacklogRow{ID: id}
	var metrics CallMetrics
	var terminal, priced bool
	query := `SELECT user_name,COALESCE(beichen_dispatch_model,model_name),protocol,COALESCE(beichen_review_reason,''),
  outcome='succeeded' AND COALESCE(error_category,'')='',COALESCE(usage_state,''),COALESCE(usage_reason,''),
  prompt_tokens,completion_tokens,total_tokens,cache_hit_tokens,cache_miss_tokens,cache_write_tokens,reasoning_tokens,tool_prompt_tokens,
  CASE WHEN beichen_price_at IS NOT NULL THEN (pricing_detail->>'cache_write_5m_tokens')::bigint END,
  CASE WHEN beichen_price_at IS NOT NULL THEN (pricing_detail->>'cache_write_1h_tokens')::bigint END,
  beichen_price_at IS NOT NULL
  FROM gateway_calls WHERE ` + backlogFilter + ` AND id=$2`
	if lock {
		query += " FOR UPDATE"
	}
	err := tx.QueryRowContext(ctx, query, providerID, id).Scan(&row.Student, &row.Model, &row.Protocol, &row.Reason, &terminal, &metrics.State, &metrics.UsageReason,
		&metrics.PromptTokens, &metrics.CompletionTokens, &metrics.TotalTokens, &metrics.CacheHitTokens, &metrics.CacheMissTokens, &metrics.CacheWriteTokens,
		&metrics.ReasoningTokens, &metrics.ToolPromptTokens, &metrics.cacheWrite5m, &metrics.cacheWrite1h, &priced)
	var d pendingDecision
	if err != nil {
		return row, d, err
	}
	if row.Reason == "missing_terminal_usage" {
		row.Class = pendingaudit.ClassUnknown
		_, _, reason := knownTerminalMetrics(&metrics, row.Protocol)
		if terminalEvidenceBlocked(reason) {
			row.Note = "缓存或计数证据冲突，保留人工待核"
		} else {
			row.Note = "缺终态，由缺终态策略处理"
		}
		return row, d, nil
	}
	if !priced {
		row.Class, row.Note = pendingaudit.ClassUnknown, "缺少派发价格，保留待核"
		return row, d, nil
	}
	metrics = metrics.ClassifyBeichenUsage(row.Protocol)
	// The shared quote decides the amount first. When it can price the stored
	// evidence, the row is exact and the fixed-rate estimator must not replace
	// it with a different range.
	if unresolvedExposureEnabled() {
		exact, student, quoteReason, ok, err := exactPendingQuote(ctx, tx, id, metrics)
		if err != nil {
			return row, d, err
		}
		if ok {
			row.Class, row.Note = exact.result.Class, exact.result.Note
			row.Min, row.Max, row.Recommended = exact.result.MinYuan, exact.result.MaxYuan, exact.result.RecommendedYuan
			d = exact
			if !terminal {
				row.Class, row.Note, row.StudentCredits = pendingaudit.ClassUnknown, "调用终态不满足自动结算条件，保留待核", ""
				d.result.CanAutoSettle = false
				return row, d, nil
			}
			row.StudentCredits = student
			row.Auto = d.result.CanAutoSettle
			return row, d, nil
		}
		// The quote could not price the stored split. Only a plain fixed quote
		// may use the token-uncertainty estimator; conditional or manual quotes
		// would otherwise show a range computed from different rates.
		mode, conditional, err := pendingQuoteShape(ctx, tx, id)
		if err != nil {
			return row, d, err
		}
		if mode == "manual" || conditional {
			row.Class, row.Note = pendingaudit.ClassUnknown,
				"派发报价为条件价或手动价，当前证据无法精确补记："+quoteReason
			return row, d, nil
		}
	}
	// Historical rows may already have complete terminal counters. Recheck the
	// stored quote and the student's bound before admitting those rows too.
	complete := metrics.State == UsageReported && unresolvedExposureEnabled()
	if !complete && !metrics.CanAuditBeichenSplit() {
		row.Class, row.Note = pendingaudit.ClassUnknown, "缺少可用于自动结算的终态缓存分项证据，或待核估算已关闭"
		return row, d, nil
	}
	d, err = decidePendingReport(ctx, tx, id, row.Protocol, metrics)
	if err != nil {
		return row, d, err
	}
	row.Class, row.Note = d.result.Class, d.result.Note
	row.Min, row.Max, row.Recommended = d.result.MinYuan, d.result.MaxYuan, d.result.RecommendedYuan
	if !terminal {
		// A separate outcome/review issue rules out booking even when the
		// recorded counters and dispatch prices give a reserve bound.
		row.Class, row.Note = pendingaudit.ClassUnknown, "调用终态不满足自动结算条件，保留待核"
		return row, d, nil
	}
	if !d.result.CanAutoSettle {
		return row, d, nil
	}
	charge, reason, _, err := quoteBeichenReport(ctx, tx, id, d.adjusted)
	if err != nil {
		return row, d, err
	}
	if charge.base == "" {
		row.Note = "派发时的定价证据不足，保留待核 " + reason
		return row, d, nil
	}
	err = tx.QueryRowContext(ctx, beichenChargeAmountSQL+` SELECT trim_scale(student)::text FROM amount WHERE `+auditBoundPredicate,
		id, charge.base, d.booking.maxCredits).Scan(&row.StudentCredits)
	if errors.Is(err, sql.ErrNoRows) {
		row.Note = "实际学生扣款超过待核金额上界，保留待核"
		return row, d, nil
	}
	row.Auto = err == nil
	return row, d, err
}

func applyBacklogRow(ctx context.Context, db *sql.DB, providerID uuid.UUID, confirmed PendingBacklogRow) (string, *big.Rat, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `SELECT id FROM users WHERE id=(SELECT user_id FROM gateway_calls WHERE `+backlogFilter+` AND id=$2) FOR NO KEY UPDATE`, providerID, confirmed.ID)
	if err != nil {
		return "", nil, err
	}
	row, d, err := readBacklogRow(ctx, tx, providerID, confirmed.ID, true)
	if errors.Is(err, sql.ErrNoRows) {
		return "skipped", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if row != confirmed {
		return "skipped", nil, nil
	}
	if d.booking.maxCredits == "" {
		// No priced upper bound. Leave the historical reserve untouched.
		return "pending", nil, nil
	}
	headroom, err := pendingHeadroom(ctx, tx, row.ID)
	if err != nil {
		return "", nil, err
	}
	if !row.Auto {
		if err := writePendingReserve(ctx, tx, row.ID, d.booking.maxCredits, headroom); err != nil {
			return "", nil, err
		}
		return "pending", nil, tx.Commit()
	}
	if err := writePendingReport(ctx, tx, row.ID, d, headroom); err != nil {
		return "", nil, err
	}
	var state, debit string
	err = tx.QueryRowContext(ctx, `SELECT beichen_state,COALESCE(trim_scale(student_credits)::text,'') FROM gateway_calls WHERE id=$1`, row.ID).Scan(&state, &debit)
	if err != nil {
		return "", nil, err
	}
	if state != "charged" {
		return "pending", nil, tx.Commit()
	}
	// If pricing evidence changed during booking, roll back this row.
	if debit != confirmed.StudentCredits {
		return "skipped", nil, nil
	}
	amount, ok := new(big.Rat).SetString(debit)
	if !ok {
		return "", nil, fmt.Errorf("invalid student debit for call %s", row.ID)
	}
	return "charged", amount, tx.Commit()
}

// exactPendingQuote books the row only when the shared quote can price the
// stored counters outright. The exact student debit becomes the audit bound.
func exactPendingQuote(ctx context.Context, tx *sql.Tx, id uuid.UUID, metrics CallMetrics) (pendingDecision, string, string, bool, error) {
	var d pendingDecision
	charge, reason, _, err := quoteBeichenReport(ctx, tx, id, metrics)
	if err != nil {
		return d, "", reason, false, err
	}
	if charge.base == "" {
		return d, "", reason, false, nil
	}
	var student string
	err = tx.QueryRowContext(ctx, beichenChargeAmountSQL+` SELECT trim_scale(student)::text FROM amount`,
		id, charge.base, nil).Scan(&student)
	if errors.Is(err, sql.ErrNoRows) {
		return d, "", reason, false, nil
	}
	if err != nil {
		return d, "", reason, false, err
	}
	base, ok := new(big.Rat).SetString(charge.base)
	if !ok {
		return d, "", reason, false, nil
	}
	yuan, _ := new(big.Rat).Quo(base, big.NewRat(100, 1)).Float64()
	d.result = pendingaudit.Result{Class: pendingaudit.ClassExact, Note: "按派发报价可确定精确金额",
		MinYuan: yuan, MaxYuan: yuan, RecommendedYuan: yuan, CanAutoSettle: true}
	if strings.TrimSpace(os.Getenv("NEBULA_PENDING_AUTO_SETTLE")) == "0" {
		d.result.CanAutoSettle = false
		d.result.Note = "自动结算已关闭"
	}
	d.booking.maxCredits = student
	d.booking.detail, _ = json.Marshal(map[string]any{
		"auto_settled": true, "policy_version": "pending-audit-v2",
		"exact_quote": true, "base_credits": charge.base, "student_credits": student,
	})
	d.adjusted = metrics
	return d, student, "", true, nil
}

// pendingQuoteShape reports whether the dispatch quote is a plain fixed price.
func pendingQuoteShape(ctx context.Context, tx *sql.Tx, id uuid.UUID) (string, bool, error) {
	var mode string
	var terms []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(p.mode,''),p.terms
		FROM gateway_calls c`+beichenDispatchQuoteJoin+`
		WHERE c.id=$1`, id).Scan(&mode, &terms)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return mode, isBeichenConditional(json.RawMessage(terms)), nil
}
