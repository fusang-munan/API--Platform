package usage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

type MemberQuotaChange struct {
	Month                  time.Time
	Expected               int64
	Quota                  int64
	Reason                 string
	IncreaseOnly           bool
	ExpectedTeacherCeiling *int64
	CheckTeacherCeiling    bool
}

func (s *Store) MemberQuotaMilli(ctx context.Context, projectID, userID uuid.UUID) (int64, error) {
	var quota int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(monthly_credit_quota_milli,0) FROM project_members WHERE project_id=$1 AND user_id=$2`, projectID, userID).Scan(&quota)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return quota, err
}

func ensureMemberMonthBucketTx(ctx context.Context, tx *sql.Tx, projectID, userID uuid.UUID, month, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO project_member_month_credit_buckets(id,project_id,user_id,month,quota_milli,charged_milli,pending_milli,created_at,updated_at)
SELECT gen_random_uuid(),pm.project_id,pm.user_id,$3,pm.monthly_credit_quota_milli,0,0,$4,$4
FROM project_members pm
WHERE pm.project_id=$1 AND pm.user_id=$2
ON CONFLICT(project_id,user_id,month) DO UPDATE
SET quota_milli=EXCLUDED.quota_milli,updated_at=EXCLUDED.updated_at`, projectID, userID, month, now)
	return err
}

func syncProjectAllocatedTx(ctx context.Context, tx *sql.Tx, projectID uuid.UUID, month, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
UPDATE project_month_credit_buckets pb
SET allocated_milli=COALESCE(sub.total,0),updated_at=$3
FROM (SELECT COALESCE(sum(monthly_credit_quota_milli),0) AS total FROM project_members WHERE project_id=$1) sub
WHERE pb.project_id=$1 AND pb.month=$2`, projectID, month, now)
	return err
}

func insertProjectMonthBucketTx(ctx context.Context, tx *sql.Tx, projectID uuid.UUID, month, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO project_month_credit_buckets(id,project_id,month,quota_milli,allocated_milli,charged_milli,pending_milli,created_at,updated_at)
SELECT gen_random_uuid(),p.id,$2,p.monthly_credit_quota_milli,COALESCE((SELECT sum(monthly_credit_quota_milli) FROM project_members WHERE project_id=p.id),0),0,0,$3,$3
FROM projects p WHERE p.id=$1
ON CONFLICT(project_id,month) DO NOTHING`, projectID, month, now)
	return err
}

func (s *Store) UpdateMemberQuota(ctx context.Context, mentorID, projectID, userID uuid.UUID, change MemberQuotaChange) error {
	return s.updateMemberQuota(ctx, mentorID, projectID, userID, change, false)
}

func (s *Store) UpdateStudentQuotaAsTeacher(ctx context.Context, teacherID, projectID, userID uuid.UUID, change MemberQuotaChange) error {
	return s.updateMemberQuota(ctx, teacherID, projectID, userID, change, true)
}

func (s *Store) updateMemberQuota(ctx context.Context, actorID, projectID, userID uuid.UUID, change MemberQuotaChange, asTeacher bool) error {
	quota, month := change.Quota, change.Month
	if quota < 0 || quota > domain.MaxCreditMilli || change.Expected < 0 || change.Expected > domain.MaxCreditMilli || month.IsZero() {
		return domain.NewError(domain.CodeValidation, "monthly credits are out of range")
	}
	reason := strings.TrimSpace(change.Reason)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if actorID == userID {
		return domain.NewError(domain.CodeForbidden, "不能调整自己的项目额度，请由其他项目导师处理")
	}
	if _, err := access.LockActiveProject(ctx, tx, projectID); err != nil {
		return err
	}
	if asTeacher {
		if err := access.LockTeacher(ctx, tx, actorID); err != nil {
			return err
		}
	} else {
		if err := access.LockReviewer(ctx, tx, projectID, userID, actorID, uuid.Nil, false); err != nil {
			return err
		}
	}
	if err := access.LockActiveStudent(ctx, tx, userID); err != nil {
		return err
	}
	if err := lockProjectQuotaMonth(ctx, tx, projectID, month); err != nil {
		return err
	}
	var oldQuota int64
	var ceiling sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT monthly_credit_quota_milli,teacher_quota_ceiling_milli
		FROM project_members WHERE project_id=$1 AND user_id=$2 FOR UPDATE`, projectID, userID).Scan(&oldQuota, &ceiling); errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeNotFound, "project member not found")
	} else if err != nil {
		return err
	}
	if oldQuota != change.Expected {
		conflict := domain.NewError(domain.CodeInvalidTransition, "成员额度已变化，请核对最新额度后重试")
		conflict.Details = map[string]any{"current_monthly_credits": domain.FormatCredits(oldQuota)}
		return conflict
	}
	if change.IncreaseOnly && quota < oldQuota {
		return domain.NewError(domain.CodeInvalidTransition, "member quota is already higher")
	}
	newCeiling := ceiling
	var ceilingToCheck sql.NullInt64
	if asTeacher {
		if change.CheckTeacherCeiling && !quotaCeilingMatches(ceiling, change.ExpectedTeacherCeiling) {
			conflict := domain.NewError(domain.CodeInvalidTransition, "学校导师设置的额度上限已变化，请核对最新值后重试")
			var current any
			if ceiling.Valid {
				current = domain.FormatCredits(ceiling.Int64)
			}
			conflict.Details = map[string]any{"teacher_quota_ceiling": current}
			return conflict
		}
		newCeiling = sql.NullInt64{Int64: quota, Valid: true}
		ceilingToCheck = newCeiling
		hasMentor, err := access.IndependentMentorExists(ctx, tx, projectID, userID)
		if err != nil {
			return err
		}
		if hasMentor {
			quota = min(oldQuota, quota)
		}
	} else {
		if err := checkTeacherQuotaCeiling(ceiling, quota); err != nil {
			return err
		}
	}
	if err := requireCurrentQuotaMonth(ctx, tx, month); err != nil {
		return err
	}
	minimumCoverage := quota
	if asTeacher && quota == oldQuota && newCeiling.Int64 >= quota {
		// A cap-only increase can give the mentor room to repair an existing
		// under-allocation without assigning any additional project budget.
		minimumCoverage = newCeiling.Int64
	}
	if err := checkMemberQuotaCommitment(ctx, tx, projectID, userID, month, quota, minimumCoverage, ceilingToCheck); err != nil {
		return err
	}
	now := time.Now().UTC()
	if _, err = tx.ExecContext(ctx, `UPDATE project_members SET monthly_credit_quota_milli=$1,
		teacher_quota_assigned=(teacher_quota_assigned OR $4),
		teacher_quota_ceiling_milli=$6
		WHERE project_id=$2 AND user_id=$3 AND monthly_credit_quota_milli=$5`, quota, projectID, userID, asTeacher, change.Expected, newCeiling); err != nil {
		return err
	}
	if err = ensureMemberMonthBucketTx(ctx, tx, projectID, userID, month, now); err != nil {
		return err
	}
	if err = syncProjectAllocatedTx(ctx, tx, projectID, month, now); err != nil {
		return err
	}
	if oldQuota == quota && newCeiling == ceiling {
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO quota_adjustment_audits(id,owner_type,owner_id,actor_user_id,old_quota_milli,new_quota_milli,reason,created_at,project_id,old_teacher_ceiling_milli,new_teacher_ceiling_milli)
		VALUES(gen_random_uuid(),'member',$1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,$9)`,
		userID, actorID, oldQuota, quota, reason, now, projectID, ceiling, newCeiling); err != nil {
		return err
	}
	return tx.Commit()
}

func quotaCeilingMatches(ceiling sql.NullInt64, expected *int64) bool {
	if expected == nil {
		return !ceiling.Valid
	}
	return ceiling.Valid && ceiling.Int64 == *expected
}

func checkTeacherQuotaCeiling(ceiling sql.NullInt64, quota int64) error {
	if ceiling.Valid && quota > ceiling.Int64 {
		appErr := domain.NewError(domain.CodeProjectQuotaAllocation, "成员额度超出学校导师设置的上限")
		appErr.Details = map[string]any{"teacher_quota_ceiling": domain.FormatCredits(ceiling.Int64)}
		return appErr
	}
	return nil
}

func checkMemberQuotaCommitment(ctx context.Context, tx *sql.Tx, projectID, userID uuid.UUID, month time.Time, quota, minimumCoverage int64, newCeiling sql.NullInt64) error {
	var coversUsage, withinBudget bool
	err := tx.QueryRowContext(ctx, projectMonthMembersSQL+`
		SELECT COALESCE(bool_and($7::numeric>=charged+inflight+review) FILTER(WHERE user_id=$5),false),
		       (SELECT quota_milli FROM project_month_credit_buckets WHERE project_id=$1 AND month=$2)
		         >= GREATEST(COALESCE(sum(GREATEST(CASE WHEN user_id=$5 THEN $6::numeric ELSE quota END,charged+inflight+review)),0),$8::bigint)
		FROM members`, projectID, month, true, MonthEnd(month), userID, quota, minimumCoverage, newCeiling).Scan(&coversUsage, &withinBudget)
	if err != nil {
		return err
	}
	if !coversUsage {
		return domain.NewError(domain.CodeValidation, "member quota cannot be lower than charged plus pending credits")
	}
	if !withinBudget {
		return domain.NewError(domain.CodeProjectQuotaAllocation, "project quota allocation exceeded")
	}
	return nil
}
