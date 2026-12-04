package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage/pendingaudit"
)

// pendingCallEvidence is shared by the read-only trial and the worker's
// recheck under the existing write locks.
type pendingCallEvidence struct {
	id               uuid.UUID
	protocol, review string
	successful       bool
	metrics          CallMetrics
	cacheWrite5m     sql.NullString
	cacheWrite1h     sql.NullString
	priceAt          *time.Time
}

const pendingEvidenceColumns = `
	protocol,COALESCE(beichen_review_reason,''),
	outcome='succeeded' AND COALESCE(error_category,'')='',COALESCE(usage_state,''),COALESCE(usage_reason,''),
	prompt_tokens,completion_tokens,total_tokens,cache_hit_tokens,cache_miss_tokens,cache_write_tokens,reasoning_tokens,tool_prompt_tokens,
	CASE WHEN beichen_price_at IS NOT NULL THEN pricing_detail->>'cache_write_5m_tokens' END,
	CASE WHEN beichen_price_at IS NOT NULL THEN pricing_detail->>'cache_write_1h_tokens' END,
	beichen_price_at`

func (e *pendingCallEvidence) scanTargets() []any {
	m := &e.metrics
	return []any{&e.protocol, &e.review, &e.successful, &m.State, &m.UsageReason,
		&m.PromptTokens, &m.CompletionTokens, &m.TotalTokens, &m.CacheHitTokens, &m.CacheMissTokens, &m.CacheWriteTokens,
		&m.ReasoningTokens, &m.ToolPromptTokens, &e.cacheWrite5m, &e.cacheWrite1h, &e.priceAt}
}

var errPendingEvidence = errors.New("invalid stored pending evidence")

func (e pendingCallEvidence) readMetrics() (CallMetrics, error) {
	m := e.metrics
	for _, slot := range []struct {
		key   string
		raw   sql.NullString
		count **int64
	}{
		{"cache_write_5m_tokens", e.cacheWrite5m, &m.cacheWrite5m},
		{"cache_write_1h_tokens", e.cacheWrite1h, &m.cacheWrite1h},
	} {
		if slot.raw.Valid {
			value, err := strconv.ParseInt(strings.TrimSpace(slot.raw.String), 10, 64)
			if err != nil {
				return m, fmt.Errorf("%w: %s", errPendingEvidence, slot.key)
			}
			*slot.count = &value
		}
	}
	return m, nil
}

type pendingClassification struct {
	decision            pendingDecision
	class, reason, note string
	studentCredits      string
	auto                bool
}

// classifyPendingCall only reads evidence and pricing. The caller decides
// how to present the result; booking still requires a locked recheck.
func classifyPendingCall(ctx context.Context, tx *sql.Tx, call pendingCallEvidence) (pendingClassification, error) {
	c := pendingClassification{class: pendingaudit.ClassUnknown}
	metrics, err := call.readMetrics()
	if err != nil {
		return c, err
	}
	if call.review == "missing_terminal_usage" {
		_, _, reason := knownTerminalMetrics(&metrics, call.protocol)
		c.reason, c.note = call.review, "缺终态，由缺终态策略处理"
		if terminalEvidenceBlocked(reason) {
			c.reason, c.note = reason, "缓存或计数证据冲突，等待补充证据"
		}
		return c, nil
	}
	if call.priceAt == nil {
		c.reason, c.note = "missing_dispatch_price", "缺少派发价格，保留待核"
		return c, nil
	}
	metrics = metrics.ClassifyBeichenUsage(call.protocol)
	var quoteReason string
	if unresolvedExposureEnabled() {
		exact, student, reason, ok, err := exactPendingQuote(ctx, tx, call.id, metrics)
		if err != nil {
			return c, err
		}
		quoteReason = reason
		if ok {
			c.decision = exact
			if !call.successful {
				c.decision.result.CanAutoSettle = false
				c.reason, c.note = "ineligible_terminal_outcome", "调用终态不满足自动结算条件，保留待核"
				return c, nil
			}
			c.class, c.note, c.studentCredits, c.auto = exact.result.Class, exact.result.Note, student, exact.result.CanAutoSettle
			c.reason = "exact_amount"
			if !c.auto {
				c.reason = "auto_settlement_disabled"
			}
			return c, nil
		}
		// A different rate schedule would produce a range unrelated to the
		// manual or conditional quote actually in effect at dispatch.
		mode, conditional, err := pendingQuoteShape(ctx, tx, call.id)
		if err != nil {
			return c, err
		}
		if mode == "manual" || conditional {
			c.reason, c.note = quoteReason, "派发报价为条件价或手动价，当前证据无法精确补记："+quoteReason
			return c, nil
		}
	}
	complete := metrics.State == UsageReported && unresolvedExposureEnabled()
	if !complete && !metrics.CanAuditBeichenSplit() {
		c.reason = metrics.UsageReason
		if c.reason == "" {
			c.reason = "usage_unconfirmed"
		}
		c.note = "缺少可用于自动结算的终态缓存分项证据，或待核估算已关闭"
		return c, nil
	}
	c.decision, err = decidePendingReport(ctx, tx, call.id, call.protocol, metrics)
	if err != nil {
		return c, err
	}
	d := c.decision
	if !call.successful {
		c.reason, c.note = "ineligible_terminal_outcome", "调用终态不满足自动结算条件，保留待核"
		return c, nil
	}
	c.class, c.note = d.result.Class, d.result.Note
	if !d.result.CanAutoSettle {
		switch c.class {
		case pendingaudit.ClassNarrow:
			c.reason = "nonunique_amount"
		case pendingaudit.ClassWide:
			c.reason = "wide_amount_range"
		case pendingaudit.ClassUnknown:
			c.reason = quoteReason
		default:
			c.reason = "auto_candidate_unconfirmed"
		}
		return c, nil
	}
	charge, reason, _, err := quoteBeichenReport(ctx, tx, call.id, d.adjusted)
	if err != nil {
		return c, err
	}
	if charge.base == "" {
		c.reason, c.note = reason, "派发时的定价证据不足，保留待核 "+reason
		return c, nil
	}
	err = tx.QueryRowContext(ctx, beichenChargeAmountSQL+` SELECT trim_scale(student)::text FROM amount WHERE `+auditBoundPredicate,
		call.id, charge.base, d.booking.maxCredits).Scan(&c.studentCredits)
	if errors.Is(err, sql.ErrNoRows) {
		c.reason, c.note = "student_amount_exceeds_bound", "实际学生扣款超过待核金额上界，保留待核"
		return c, nil
	}
	c.auto, c.reason = err == nil, c.class+"_amount"
	return c, err
}

// exactPendingQuote approves a price only when the shared quote can price the
// stored counters outright. The exact student debit becomes the audit bound.
func exactPendingQuote(ctx context.Context, tx *sql.Tx, id uuid.UUID, metrics CallMetrics) (pendingDecision, string, string, bool, error) {
	var d pendingDecision
	metrics.CacheTTL = observedCacheTTL(metrics)
	charge, reason, _, err := quoteBeichenReport(ctx, tx, id, metrics)
	if err != nil {
		return d, "", reason, false, err
	}
	if charge.base == "" {
		return d, "", reason, false, nil
	}
	if metrics.CacheTTL == "min" || provisionalBeichenCharge(charge) {
		protected, err := pendingSettlementProtected(ctx, tx, id)
		if err != nil || protected {
			return d, "", "unconfirmed_billable_usage", false, err
		}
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
