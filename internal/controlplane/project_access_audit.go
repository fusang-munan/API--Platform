package controlplane

import (
	"context"
	"time"

	"github.com/google/uuid"
)

type ProjectAccessAuditView struct {
	ID               uuid.UUID     `json:"id"`
	StudentID        uuid.UUID     `json:"student_id"`
	ActorID          uuid.NullUUID `json:"actor_user_id"`
	ActorRole        *string       `json:"actor_role,omitempty"`
	SchoolModelID    uuid.NullUUID `json:"school_model_id"`
	SubjectType      string        `json:"subject_type"`
	SubjectID        uuid.NullUUID `json:"subject_id"`
	Action           string        `json:"action"`
	From             *string       `json:"from_status"`
	To               *string       `json:"to_status"`
	PreviousMentorID uuid.NullUUID `json:"previous_mentor_id"`
	MentorID         uuid.NullUUID `json:"mentor_id"`
	Reason           *string       `json:"reason"`
	CreatedAt        time.Time     `json:"created_at"`
}

func (s *Service) ProjectAccessAudits(ctx context.Context, projectID, before uuid.UUID, limit int) (_ []ProjectAccessAuditView, err error) {
	defer func() { err = accessOperationError(err) }()
	rows, err := s.sqlDB.QueryContext(ctx, `SELECT id,student_id,actor_user_id,actor_role,model_id,
		subject_type,subject_id,action,from_status,to_status,previous_mentor_id,mentor_id,reason,created_at
		FROM project_access_audits WHERE project_id=$1 AND ($2::uuid IS NULL OR id<$2)
		ORDER BY id DESC LIMIT $3`, projectID, optionalID(before), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ProjectAccessAuditView{}
	for rows.Next() {
		var row ProjectAccessAuditView
		if err := rows.Scan(&row.ID, &row.StudentID, &row.ActorID, &row.ActorRole, &row.SchoolModelID, &row.SubjectType, &row.SubjectID,
			&row.Action, &row.From, &row.To, &row.PreviousMentorID, &row.MentorID, &row.Reason, &row.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

type LegacyProjectModelGrantView struct {
	ID            uuid.UUID `json:"id"`
	KeyID         uuid.UUID `json:"api_key_id"`
	StudentID     uuid.UUID `json:"student_id"`
	SchoolModelID uuid.UUID `json:"school_model_id"`
	ModelID       string    `json:"model_id"`
	Disposition   string    `json:"disposition"`
	RecordedAt    time.Time `json:"recorded_at"`
}

func (s *Service) LegacyProjectModelGrants(ctx context.Context, projectID, before uuid.UUID, limit int) (_ []LegacyProjectModelGrantView, err error) {
	defer func() { err = accessOperationError(err) }()
	rows, err := s.sqlDB.QueryContext(ctx, `SELECT l.legacy_link_id,l.api_key_id,l.student_id,l.model_id,
		m.model_id,l.disposition,l.recorded_at
		FROM legacy_key_model_migration l JOIN models m ON m.id=l.model_id
		WHERE l.project_id=$1 AND ($2::uuid IS NULL OR l.legacy_link_id<$2)
		ORDER BY l.legacy_link_id DESC LIMIT $3`, projectID, optionalID(before), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []LegacyProjectModelGrantView{}
	for rows.Next() {
		var row LegacyProjectModelGrantView
		if err := rows.Scan(&row.ID, &row.KeyID, &row.StudentID, &row.SchoolModelID, &row.ModelID, &row.Disposition, &row.RecordedAt); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
