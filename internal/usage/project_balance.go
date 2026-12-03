package usage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

type ProjectPendingBreakdown struct {
	InFlightCredits      string  `json:"in_flight_credits"`
	PendingReviewCredits string  `json:"pending_review_credits"`
	PendingReviewCalls   int64   `json:"pending_review_calls"`
	PendingReviewTokens  *string `json:"pending_review_tokens"`
}

type ProjectBalance struct {
	ProjectPendingBreakdown
	Month         string `json:"month"`
	Quota         string `json:"quota"`
	Allocated     string `json:"allocated"`
	Available     string `json:"available"`
	Spendable     string `json:"spendable"`
	Charged       string `json:"charged"`
	Pending       string `json:"pending"`
	PendingReview bool   `json:"pending_review,omitempty"`
}

// Pending review is a ledger state. Receipt matching is independent of it.
// The project and member buckets already hold in-flight reservations.
// Despite its name, unresolved_credit_milli stores whole credits. sum(bigint)
// returns numeric, so converting to milli-credits here preserves exact totals.
// An empty old bucket cannot backdate a membership that started later.
const projectMonthMembersSQL = `
WITH reviews AS (
	SELECT user_id, sum(unresolved_credit_milli) * 1000 AS review_milli, count(*) AS calls,
	       CASE WHEN count(total_tokens)=count(*) THEN sum(total_tokens) END AS tokens
	FROM gateway_calls WHERE project_id=$1 AND month=$2 AND beichen_state='pending_review'
	GROUP BY user_id
), memberships AS (
	SELECT user_id,monthly_credit_quota_milli FROM project_members
	WHERE project_id=$1 AND created_at<$4
), member_buckets AS (
	SELECT b.user_id,b.quota_milli,b.charged_milli+b.charged_milli_remainder AS charged,b.pending_milli
	FROM project_member_month_credit_buckets b
	LEFT JOIN project_members pm ON pm.project_id=b.project_id AND pm.user_id=b.user_id
	WHERE b.project_id=$1 AND b.month=$2
	  AND (pm.created_at IS NULL OR pm.created_at<$4 OR b.charged_milli>0 OR b.charged_milli_remainder>0 OR b.pending_milli>0)
), member_ids AS (
	SELECT user_id FROM memberships UNION SELECT user_id FROM member_buckets
	UNION SELECT user_id FROM reviews
	UNION SELECT user_id FROM monthly_usage_cube WHERE project_id=$1 AND month=$2
), members AS (
	SELECT i.user_id,m.user_id IS NOT NULL AS is_member,
	       CASE WHEN $3 THEN COALESCE(m.monthly_credit_quota_milli,0) ELSE COALESCE(b.quota_milli,0) END AS quota,
	       COALESCE(b.charged,0) AS charged, COALESCE(b.pending_milli,0) AS inflight,
	       COALESCE(r.review_milli,0) AS review, COALESCE(r.calls,0) AS review_calls, r.tokens AS review_tokens
	FROM member_ids i LEFT JOIN memberships m USING(user_id)
	LEFT JOIN member_buckets b USING(user_id) LEFT JOIN reviews r USING(user_id)
)`

const projectBalanceSQL = projectMonthMembersSQL + `, totals AS (
	SELECT COALESCE(sum(quota),0) AS allocated,
	       COALESCE(sum(GREATEST(quota,charged+inflight+review)),0) AS committed,
	       COALESCE(sum(review),0) AS review, COALESCE(sum(review_calls),0) AS review_calls,
	       CASE WHEN count(*) FILTER (WHERE review_calls>0 AND review_tokens IS NULL)=0
	         THEN sum(review_tokens) END AS review_tokens
	FROM members
), balance AS (
	SELECT COALESCE(b.quota_milli,p.monthly_credit_quota_milli) AS quota,
	       COALESCE(b.allocated_milli,t.allocated) AS allocated,
	       COALESCE(b.charged_milli+b.charged_milli_remainder,0) AS charged,
	       COALESCE(b.pending_milli,0) AS inflight,t.review,t.review_calls,t.review_tokens,t.committed
	FROM projects p CROSS JOIN totals t
	LEFT JOIN project_month_credit_buckets b ON b.project_id=p.id AND b.month=$2
	WHERE p.id=$1 AND ($3 OR b.project_id IS NOT NULL)
)
SELECT trim_scale(quota*0.001)::text,trim_scale(allocated*0.001)::text,
       trim_scale(charged*0.001)::text,trim_scale((inflight+review)*0.001)::text,
       trim_scale(inflight*0.001)::text,trim_scale(review*0.001)::text,review_calls,review_tokens::text,
       trim_scale(GREATEST(0,quota-charged-inflight-review)*0.001)::text,
       trim_scale(GREATEST(0,quota-ceil(GREATEST(allocated,committed,charged+inflight+review)))*0.001)::text,
       LEAST(ceil(GREATEST(allocated,committed,charged+inflight+review)),9223372036854775807)::bigint
FROM balance`

func readProjectBalance(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, projectID uuid.UUID, month time.Time, current bool) (ProjectBalance, int64, error) {
	var v ProjectBalance
	var minimum int64
	err := q.QueryRowContext(ctx, projectBalanceSQL, projectID, month, current, MonthEnd(month)).
		Scan(&v.Quota, &v.Allocated, &v.Charged, &v.Pending, &v.InFlightCredits, &v.PendingReviewCredits,
			&v.PendingReviewCalls, &v.PendingReviewTokens, &v.Spendable, &v.Available, &minimum)
	if errors.Is(err, sql.ErrNoRows) {
		return v, 0, domain.NewError(domain.CodeNotFound, "该项目在所选账月没有可读账目")
	}
	if err != nil {
		return v, 0, err
	}
	v.Month = month.In(shanghai).Format("2006-01")
	v.PendingReview = v.PendingReviewCalls > 0
	v.Quota, v.Allocated, v.Charged = displayCredits(v.Quota), displayCredits(v.Allocated), displayCredits(v.Charged)
	v.Pending, v.Spendable, v.Available = displayCredits(v.Pending), displayCredits(v.Spendable), displayCredits(v.Available)
	v.InFlightCredits, v.PendingReviewCredits = displayCredits(v.InFlightCredits), displayCredits(v.PendingReviewCredits)
	return v, minimum, nil
}

func (s *Store) ProjectBalance(ctx context.Context, projectID uuid.UUID, month time.Time) (ProjectBalance, error) {
	month = Month(month)
	v, _, err := readProjectBalance(ctx, s.db, projectID, month, month.Equal(Month(time.Now())))
	return v, err
}

// MonthEnd is the exclusive end of the Shanghai account month containing t.
func MonthEnd(t time.Time) time.Time {
	return Month(t).In(shanghai).AddDate(0, 1, 0).UTC()
}

// Acquire this bucket after the project row and before member buckets. The
// explicit month stays bound to the edit even if acquiring the locks waits.
func lockProjectQuotaMonth(ctx context.Context, tx *sql.Tx, projectID uuid.UUID, month time.Time) error {
	if err := insertProjectMonthBucketTx(ctx, tx, projectID, month, time.Now().UTC()); err != nil {
		return err
	}
	var id uuid.UUID
	if err := tx.QueryRowContext(ctx, `SELECT id FROM project_month_credit_buckets
		WHERE project_id=$1 AND month=$2 FOR UPDATE`, projectID, month).Scan(&id); err != nil {
		return err
	}
	return requireCurrentQuotaMonth(ctx, tx, month)
}

func requireCurrentQuotaMonth(ctx context.Context, tx *sql.Tx, month time.Time) error {
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	if month.IsZero() || !month.Equal(Month(now)) {
		return domain.NewError(domain.CodeInvalidTransition, "账月已变化，请读取本月额度后重试")
	}
	return nil
}

// ChangeProjectBudgetTx updates the month bucket and audit. The caller holds
// the project row and writes the project's default quota in the same transaction.
func ChangeProjectBudgetTx(ctx context.Context, tx *sql.Tx, actorID, projectID uuid.UUID, month time.Time, oldQuota, quota int64, reason string) error {
	if quota < 0 || quota > domain.MaxCreditMilli || month.IsZero() {
		return domain.NewError(domain.CodeValidation, "月额度和账月必填")
	}
	if err := lockProjectQuotaMonth(ctx, tx, projectID, month); err != nil {
		return err
	}
	balance, minimum, err := readProjectBalance(ctx, tx, projectID, month, true)
	if err != nil {
		return err
	}
	if quota < minimum {
		appErr := domain.NewError(domain.CodeProjectQuotaAllocation, "项目额度低于已分配、已扣及预留承诺")
		appErr.Details = map[string]any{"minimum": domain.FormatCredits(minimum), "month": balance.Month}
		return appErr
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "update"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_month_credit_buckets SET quota_milli=$1,updated_at=clock_timestamp()
		WHERE project_id=$2 AND month=$3`, quota, projectID, month); err != nil {
		return err
	}
	if oldQuota == quota {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO quota_adjustment_audits
		(id,owner_type,owner_id,actor_user_id,old_quota_milli,new_quota_milli,reason,created_at)
		VALUES(gen_random_uuid(),'project',$1,$2,$3,$4,$5,clock_timestamp())`,
		projectID, actorID, oldQuota, quota, reason)
	return err
}

func ProjectBalanceTx(ctx context.Context, tx *sql.Tx, projectID uuid.UUID, month time.Time) (ProjectBalance, error) {
	balance, _, err := readProjectBalance(ctx, tx, projectID, month, true)
	return balance, err
}
