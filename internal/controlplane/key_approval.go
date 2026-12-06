package controlplane

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikey"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/user"
)

func (s *Service) ReviewKey(ctx context.Context, actorID, keyID uuid.UUID, approve, asTeacher bool, comment string, quota *int64) error {
	status, action := domain.KeyApproved, "mentor_approved"
	if !approve {
		status, action = domain.KeyRejected, "mentor_rejected"
	}
	comment, err := ValidateComment(action, comment)
	if err != nil {
		return err
	}
	if asTeacher && comment == "" {
		return domain.NewError(domain.CodeValidation, "请填写导师兜底原因")
	}
	ownerID, err := s.usage.ReviewKey(ctx, actorID, keyID, quota, comment, approve, asTeacher)
	if err != nil {
		var appErr *domain.Error
		if errors.As(err, &appErr) {
			return err
		}
		dependencyErr := domain.WrapError(domain.CodeDependencyUnavailable, "review API key application", err)
		dependencyErr.Details = map[string]any{"operation": "api_key_approval", "state_changed": false}
		return dependencyErr
	}
	s.publishKeyStatus(ctx, ownerID, keyID, status, s.now().UTC())
	return nil
}

func (s *Service) TeacherKeyReviews(ctx context.Context, before uuid.UUID, limit int) ([]APIKeyView, error) {
	query := s.db.APIKey.Query().Where(
		apikey.StatusIn(apikey.StatusPendingMentor, apikey.StatusPendingTeacher),
		apikey.HasOwnerWith(user.StatusEQ(user.StatusActive)),
	)
	if before != uuid.Nil {
		query.Where(apikey.IDLT(before))
	}
	rows, err := query.Order(ent.Desc(apikey.FieldID)).Limit(limit).All(ctx)
	if err != nil {
		return nil, accessOperationError(err)
	}
	views, err := s.keyViews(ctx, rows)
	for i := range views {
		setTeacherKeyActions(&views[i])
	}
	return views, err
}

func (s *Service) TeacherKeyReview(ctx context.Context, keyID uuid.UUID) (APIKeyView, error) {
	view, err := s.keyView(ctx, s.db.APIKey.Query().Where(apikey.IDEQ(keyID)))
	if err == nil {
		setTeacherKeyActions(&view)
		err = s.populateMemberQuota(ctx, &view)
	}
	return view, err
}

func setTeacherKeyActions(view *APIKeyView) {
	if view.Applicant.Status != string(user.StatusActive) ||
		(view.Status != domain.KeyPendingMentor && view.Status != domain.KeyPendingTeacher) ||
		view.Project.Status != "active" || view.Organization.Status != "active" {
		return
	}
	if view.Project.HasMentor {
		view.AllowedActions = []string{"reassign"}
	} else {
		view.AllowedActions = []string{"approve", "reject"}
	}
}

func (s *Service) ReassignKeyReview(ctx context.Context, teacherID, keyID, mentorID uuid.UUID, reason string) (err error) {
	defer func() { err = accessOperationError(err) }()
	reason, err = ValidateComment("key_reassignment", reason)
	if err != nil {
		return err
	}
	if reason == "" {
		return domain.NewError(domain.CodeValidation, "请填写改派原因")
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	event := projectAccessAudit{actorID: teacherID, subjectType: "api_key", subjectID: keyID, action: "reassigned",
		to: domain.KeyPendingMentor, mentorID: mentorID, reason: reason}
	err = tx.QueryRowContext(ctx, `SELECT project_id FROM api_keys WHERE id=$1`, keyID).Scan(&event.projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeNotFound, "API key application not found")
	}
	if err != nil {
		return err
	}
	if _, err := access.LockActiveProject(ctx, tx, event.projectID); err != nil {
		return err
	}
	if err := access.LockTeacher(ctx, tx, teacherID); err != nil {
		return err
	}
	var previousMentor uuid.NullUUID
	err = tx.QueryRowContext(ctx, `SELECT owner_user_id,status,review_mentor_id FROM api_keys WHERE id=$1 FOR UPDATE`, keyID).
		Scan(&event.studentID, &event.from, &previousMentor)
	if err != nil {
		return err
	}
	if event.from != domain.KeyPendingMentor && event.from != domain.KeyPendingTeacher {
		return domain.NewError(domain.CodeInvalidTransition, "API Key 申请已经处理")
	}
	if event.studentID == mentorID || event.studentID == teacherID {
		return domain.NewError(domain.CodeForbidden, "不能指定申请人审核")
	}
	if err := access.LockActiveStudent(ctx, tx, event.studentID); err != nil {
		return err
	}
	valid, err := access.LockProjectMentor(ctx, tx, event.projectID, mentorID)
	if err != nil {
		return err
	}
	if !valid {
		return domain.NewError(domain.CodeNotFound, "指定导师在该项目没有有效指派")
	}
	event.previousMentorID = previousMentor.UUID
	if event.from == event.to && event.previousMentorID == mentorID {
		return nil
	}
	now := s.now().UTC()
	_, err = tx.ExecContext(ctx, `UPDATE api_keys SET review_mentor_id=$2,status='pending_mentor',updated_at=$3
		WHERE id=$1 AND status=$4`, keyID, mentorID, now, event.from)
	if err != nil {
		return err
	}
	if err := event.write(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.publishKeyStatus(ctx, event.studentID, keyID, event.to, now)
	return nil
}
