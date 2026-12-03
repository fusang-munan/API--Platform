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
	call := pendingCallEvidence{id: id}
	query := `SELECT user_name,COALESCE(beichen_dispatch_model,model_name),` + pendingEvidenceColumns + `
		FROM gateway_calls WHERE ` + backlogFilter + ` AND id=$2`
	if lock {
		query += " FOR UPDATE"
	}
	targets := append([]any{&row.Student, &row.Model}, call.scanTargets()...)
	if err := tx.QueryRowContext(ctx, query, providerID, id).Scan(targets...); err != nil {
		return row, pendingDecision{}, err
	}
	row.Protocol, row.Reason = call.protocol, call.review
	classified, err := classifyPendingCall(ctx, tx, call)
	row.Class, row.Note, row.Auto, row.StudentCredits = classified.class, classified.note, classified.auto, classified.studentCredits
	d := classified.decision
	row.Min, row.Max, row.Recommended = d.result.MinYuan, d.result.MaxYuan, d.result.RecommendedYuan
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
