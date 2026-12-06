package access

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

func LockActiveProject(ctx context.Context, tx *sql.Tx, projectID uuid.UUID) (uuid.UUID, error) {
	var orgID uuid.UUID
	err := tx.QueryRowContext(ctx, `
		SELECT p.organization_id FROM projects p JOIN organizations o ON o.id=p.organization_id
		WHERE p.id=$1 AND p.status='active' AND o.status='active'
		FOR NO KEY UPDATE OF p FOR SHARE OF o`, projectID).Scan(&orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, domain.NewError(domain.CodeNotFound, "启用的项目或组织未找到")
	}
	return orgID, err
}

func LockActiveStudent(ctx context.Context, tx *sql.Tx, studentID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT u.id FROM users u
		JOIN student_profiles sp ON sp.user_id=u.id AND sp.status='active'
		WHERE u.id=$1 AND u.status='active' FOR SHARE OF u,sp`, studentID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeNotFound, "有效学生身份未找到")
	}
	return err
}

func LockTeacher(ctx context.Context, tx *sql.Tx, actorID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT id FROM users
		WHERE id=$1 AND role='teacher' AND status='active' FOR SHARE`, actorID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeForbidden, "需要有效的学校导师身份")
	}
	return err
}

func IndependentMentorExists(ctx context.Context, tx *sql.Tx, projectID, studentID uuid.UUID) (bool, error) {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM active_project_mentors
		WHERE project_id=$1 AND user_id<>$2 ORDER BY user_id LIMIT 1 FOR SHARE`, projectID, studentID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// LockReviewer is called after locking the active project. Assignment changes
// take the same project lock. A teacher can decide only when no independent
// project mentor is eligible to handle the case.
func LockReviewer(ctx context.Context, tx *sql.Tx, projectID, studentID, actorID, mentorID uuid.UUID, asTeacher bool) error {
	if actorID == studentID {
		return domain.NewError(domain.CodeForbidden, "不能审核自己的申请或管理自己的授权")
	}
	if asTeacher {
		if err := LockTeacher(ctx, tx, actorID); err != nil {
			return err
		}
		exists, err := IndependentMentorExists(ctx, tx, projectID, studentID)
		if err != nil {
			return err
		}
		if exists {
			return domain.NewError(domain.CodeInvalidTransition, "项目有有效导师，请交由导师处理或先改派")
		}
		return nil
	}
	if mentorID != uuid.Nil && mentorID != actorID {
		return domain.NewError(domain.CodeNotFound, "申请未分派给当前导师")
	}
	responsible, err := LockProjectMentor(ctx, tx, projectID, actorID)
	if err != nil {
		return err
	}
	if !responsible {
		return domain.NewError(domain.CodeNotFound, "申请或项目成员未找到")
	}
	return nil
}
