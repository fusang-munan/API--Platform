package usage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

func (s *Store) ReviewKey(ctx context.Context, actorID, keyID uuid.UUID, quota *int64, comment string, approve, asTeacher bool) (uuid.UUID, error) {
	if quota != nil && (*quota < 0 || *quota > domain.MaxCreditMilli) {
		return uuid.Nil, domain.NewError(domain.CodeValidation, "monthly credits are out of range")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback()
	var projectID, studentID uuid.UUID
	var mentorID uuid.NullUUID
	var status string
	err = tx.QueryRowContext(ctx, `SELECT project_id FROM api_keys WHERE id=$1`, keyID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, domain.NewError(domain.CodeNotFound, "API key application not found")
	}
	if err != nil {
		return uuid.Nil, err
	}
	organizationID, err := access.LockActiveProject(ctx, tx, projectID)
	if err != nil {
		if domain.ErrorCode(err) == domain.CodeNotFound {
			return uuid.Nil, domain.NewError(domain.CodeInvalidTransition, "API key project access is inactive")
		}
		return uuid.Nil, err
	}
	err = tx.QueryRowContext(ctx, `SELECT owner_user_id,review_mentor_id,status FROM api_keys WHERE id=$1 FOR UPDATE`,
		keyID).Scan(&studentID, &mentorID, &status)
	if err != nil {
		return uuid.Nil, err
	}
	if err := access.LockReviewer(ctx, tx, projectID, studentID, actorID, mentorID.UUID, asTeacher); err != nil {
		return uuid.Nil, err
	}
	if status != "pending_mentor" && !(asTeacher && status == "pending_teacher") {
		return uuid.Nil, domain.NewError(domain.CodeInvalidTransition, "API key is no longer pending review")
	}
	var memberQuota any
	now := time.Now().UTC()
	newStatus := "rejected"
	if approve {
		if err := access.LockActiveStudent(ctx, tx, studentID); err != nil {
			return uuid.Nil, err
		}
		memberQuota, err = approveKeyQuota(ctx, tx, projectID, organizationID, studentID, keyID, actorID, quota, comment, now)
		if err != nil {
			return uuid.Nil, err
		}
		newStatus = "approved"
	}
	var changedID uuid.UUID
	err = tx.QueryRowContext(ctx, `UPDATE api_keys SET status=$2::varchar,updated_at=$3,
		monthly_credit_quota_milli=CASE WHEN $2::varchar='approved' THEN 0 ELSE monthly_credit_quota_milli END,
		mentor_monthly_credit_quota_milli=CASE WHEN $2::varchar='approved' THEN $5 ELSE mentor_monthly_credit_quota_milli END
		WHERE id=$1 AND status=$4 RETURNING id`, keyID, newStatus, now, status, memberQuota).Scan(&changedID)
	if err != nil {
		return uuid.Nil, err
	}
	reviewer := "mentor"
	if asTeacher {
		reviewer = "teacher"
	}
	action := reviewer + "_" + newStatus
	_, err = tx.ExecContext(ctx, `INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,comment,created_at)
		VALUES(gen_random_uuid(),$1,$2,$3,NULLIF($4,''),$5)`, keyID, actorID, action, comment, now)
	if err != nil {
		return uuid.Nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_access_audits
		(id,project_id,student_id,actor_user_id,subject_type,subject_id,action,from_status,to_status,mentor_id,reason)
		VALUES($1,$2,$3,$4,'api_key',$5,$6,$7,$8,$9,NULLIF($10,''))`, uuid.Must(uuid.NewV7()),
		projectID, studentID, actorID, keyID, action, status, newStatus, mentorID, comment)
	if err != nil {
		return uuid.Nil, err
	}
	if err := tx.Commit(); err != nil {
		return uuid.Nil, err
	}
	return studentID, nil
}

func approveKeyQuota(ctx context.Context, tx *sql.Tx, projectID, organizationID, studentID, keyID, actorID uuid.UUID, requested *int64, comment string, now time.Time) (int64, error) {
	month := Month(now)
	if err := lockProjectQuotaMonth(ctx, tx, projectID, month); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,$3) ON CONFLICT(organization_id,user_id) DO NOTHING`, organizationID, studentID, now); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
		VALUES(gen_random_uuid(),$1,$2,0,$3) ON CONFLICT(project_id,user_id) DO NOTHING`, projectID, studentID, now); err != nil {
		return 0, err
	}
	var quota int64
	var ceiling sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT monthly_credit_quota_milli,teacher_quota_ceiling_milli FROM project_members
		WHERE project_id=$1 AND user_id=$2 FOR UPDATE`, projectID, studentID).Scan(&quota, &ceiling)
	if err != nil {
		return 0, err
	}
	oldQuota := quota
	if requested != nil {
		quota = *requested
	}
	if err := checkTeacherQuotaCeiling(ceiling, quota); err != nil {
		return 0, err
	}
	if err := checkMemberQuotaCommitment(ctx, tx, projectID, studentID, month, quota, quota, sql.NullInt64{}); err != nil {
		return 0, err
	}
	if err := requireCurrentQuotaMonth(ctx, tx, month); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project_members SET monthly_credit_quota_milli=$3
		WHERE project_id=$1 AND user_id=$2`, projectID, studentID, quota); err != nil {
		return 0, err
	}
	if err := ensureMemberMonthBucketTx(ctx, tx, projectID, studentID, month, now); err != nil {
		return 0, err
	}
	if err := syncProjectAllocatedTx(ctx, tx, projectID, month, now); err != nil {
		return 0, err
	}
	if oldQuota != quota {
		if _, err := tx.ExecContext(ctx, `INSERT INTO quota_adjustment_audits
			(id,owner_type,owner_id,actor_user_id,old_quota_milli,new_quota_milli,reason,created_at,project_id,old_teacher_ceiling_milli,new_teacher_ceiling_milli)
			VALUES(gen_random_uuid(),'member',$1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,$8)`,
			studentID, actorID, oldQuota, quota, comment, now, projectID, ceiling); err != nil {
			return 0, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO api_key_month_credit_buckets
		(id,api_key_id,project_id,month,quota_milli,allocation_active,charged_milli,pending_milli,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,$3,0,true,0,0,$4,$4) ON CONFLICT(api_key_id,month)
		DO UPDATE SET quota_milli=0,allocation_active=true,updated_at=EXCLUDED.updated_at`, keyID, projectID, month, now)
	return quota, err
}
