package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	entmodel "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/model"
)

type AllowedProject struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	OrganizationID uuid.UUID `json:"organization_id"`
}

type ProjectModelGrantView struct {
	ID            uuid.UUID  `json:"id"`
	SchoolModelID uuid.UUID  `json:"school_model_id"`
	ModelID       string     `json:"model_id"`
	DisplayName   string     `json:"display_name"`
	GrantedAt     time.Time  `json:"granted_at"`
	RevokedAt     *time.Time `json:"revoked_at"`
	Effective     bool       `json:"effective"`
}

type projectAccessAudit struct {
	projectID, studentID, actorID, modelID, subjectID uuid.UUID
	previousMentorID, mentorID                        uuid.UUID
	subjectType, action, from, to, reason, actorRole  string
}

func (a projectAccessAudit) write(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO project_access_audits
		(id,project_id,student_id,actor_user_id,model_id,subject_type,subject_id,action,
		 from_status,to_status,previous_mentor_id,mentor_id,reason,actor_role)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,''),NULLIF($10,''),$11,$12,NULLIF($13,''),NULLIF($14,''))`,
		uuid.Must(uuid.NewV7()), a.projectID, a.studentID, optionalID(a.actorID), optionalID(a.modelID),
		a.subjectType, optionalID(a.subjectID), a.action, a.from, a.to,
		optionalID(a.previousMentorID), optionalID(a.mentorID), a.reason, a.actorRole)
	return err
}

func optionalID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

func accessOperationError(err error) error {
	if err == nil {
		return nil
	}
	var appErr *domain.Error
	if errors.As(err, &appErr) {
		return err
	}
	return domain.WrapError(domain.CodeDependencyUnavailable, "读取或更新项目授权失败", err)
}

func verifyGrantTarget(ctx context.Context, tx *sql.Tx, studentID, projectID, modelID uuid.UUID) error {
	if err := lockStudentProjectMembership(ctx, tx, studentID, projectID); err != nil {
		return err
	}
	return lockPublishedModel(ctx, tx, modelID)
}

func lockStudentProjectMembership(ctx context.Context, tx *sql.Tx, studentID, projectID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT u.id `+access.StudentProjectScope+
		` WHERE p.id=$1 AND u.id=$2 AND `+access.ActiveStudentProject+
		` FOR SHARE OF pm,u,sp`, projectID, studentID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		problem := domain.NewError(domain.CodeInvalidTransition, "学生尚未获得有效的项目成员资格")
		problem.Details = map[string]any{"reason": "STUDENT_PROJECT_ACCESS_INACTIVE"}
		return problem
	}
	return err
}

func lockPublishedModel(ctx context.Context, tx *sql.Tx, modelID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT id FROM models
		WHERE id=$1 AND status='active' AND credit_multiplier_milli>0 FOR SHARE`, modelID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeModelNotReady, "校内模型未发布或已停用")
	}
	return err
}

func (s *Service) publishedModels() *ent.ModelQuery {
	return s.db.Model.Query().Where(entmodel.StatusEQ(entmodel.StatusActive), entmodel.CreditMultiplierMilliGT(0))
}

// writeModelGrant holds the project lock through the state transition and audit.
// A repeated operation is a no-op. Re-granting rotates the ID pinned by sockets.
func writeModelGrant(ctx context.Context, tx *sql.Tx, event projectAccessAudit, grant bool) error {
	var id uuid.UUID
	var revoked bool
	err := tx.QueryRowContext(ctx, `SELECT id,revoked_at IS NOT NULL
		FROM student_project_model_grants WHERE student_id=$1 AND project_id=$2 AND model_id=$3 FOR UPDATE`,
		event.studentID, event.projectID, event.modelID).Scan(&id, &revoked)
	found := !errors.Is(err, sql.ErrNoRows)
	if found && err != nil {
		return err
	}
	if grant {
		if found && !revoked {
			return nil
		}
		id = uuid.Must(uuid.NewV7())
		_, err = tx.ExecContext(ctx, `INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
			VALUES($1,$2,$3,$4,clock_timestamp())
			ON CONFLICT(student_id,project_id,model_id) DO UPDATE
			SET id=EXCLUDED.id, granted_at=EXCLUDED.granted_at, revoked_at=NULL`,
			id, event.studentID, event.projectID, event.modelID)
		event.action, event.to = "granted", "active"
		if revoked {
			event.from = "revoked"
		}
	} else {
		if !found {
			return domain.NewError(domain.CodeNotFound, "项目模型授权未找到")
		}
		if revoked {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE student_project_model_grants SET revoked_at=clock_timestamp() WHERE id=$1`, id)
		event.action, event.from, event.to = "revoked", "active", "revoked"
	}
	if err != nil {
		return err
	}
	event.subjectType, event.subjectID = "model_grant", id
	return event.write(ctx, tx)
}

func (s *Service) SetProjectModelGrant(ctx context.Context, actorID, studentID, projectID, modelID uuid.UUID, asTeacher, grant bool, reason string) (err error) {
	defer func() { err = accessOperationError(err) }()
	reason, err = ValidateComment("model_grant", reason)
	if err != nil {
		return err
	}
	if (!grant || asTeacher) && reason == "" {
		return domain.NewError(domain.CodeValidation, "请填写操作原因")
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := access.LockActiveProject(ctx, tx, projectID); err != nil {
		return err
	}
	if actorID == studentID {
		return domain.NewError(domain.CodeForbidden, "本人模型授权请由其他项目导师处理")
	}
	if err := access.LockReviewer(ctx, tx, projectID, studentID, actorID, uuid.Nil, asTeacher); err != nil {
		return err
	}
	if grant {
		if err := verifyGrantTarget(ctx, tx, studentID, projectID, modelID); err != nil {
			return err
		}
		var pending bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM student_model_applications
			WHERE student_id=$1 AND project_id=$2 AND model_id=$3 AND status='pending_mentor')`,
			studentID, projectID, modelID).Scan(&pending)
		if err != nil {
			return err
		}
		if pending {
			return domain.NewError(domain.CodeInvalidTransition, "该模型有待审核的申请，请使用审核入口")
		}
	}
	actorRole := "mentor"
	if asTeacher {
		actorRole = "teacher"
	}
	event := projectAccessAudit{projectID: projectID, studentID: studentID, actorID: actorID,
		modelID: modelID, reason: reason, actorRole: actorRole}
	if err := writeModelGrant(ctx, tx, event, grant); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) ProjectModelGrants(ctx context.Context, actorID, projectID, studentID uuid.UUID, asTeacher bool) (_ []ProjectModelGrantView, err error) {
	defer func() { err = accessOperationError(err) }()
	var exists bool
	err = s.sqlDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects p JOIN organizations o ON o.id=p.organization_id
		WHERE p.id=$1 AND ($3 OR (p.status='active' AND o.status='active' AND `+access.ProjectMentorScope("p.id", "$2")+`))
		  AND (EXISTS (SELECT 1 FROM project_members pm WHERE pm.project_id=p.id AND pm.user_id=$4)
		    OR EXISTS (SELECT 1 FROM student_project_model_grants g WHERE g.project_id=p.id AND g.student_id=$4)))`,
		projectID, actorID, asTeacher, studentID).Scan(&exists)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, domain.NewError(domain.CodeNotFound, "项目或学生未找到")
	}
	rows, err := s.sqlDB.QueryContext(ctx, `SELECT g.id,g.model_id,m.model_id,m.display_name,g.granted_at,g.revoked_at,
		EXISTS (SELECT 1 FROM active_student_project_model_grants a WHERE a.id=g.id)
		FROM student_project_model_grants g JOIN models m ON m.id=g.model_id
		JOIN projects p ON p.id=g.project_id JOIN organizations o ON o.id=p.organization_id
		WHERE g.project_id=$1 AND g.student_id=$2
		  AND ($4 OR (p.status='active' AND o.status='active' AND `+access.ProjectMentorScope("p.id", "$3")+`))
		ORDER BY m.model_id`, projectID, studentID, actorID, asTeacher)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ProjectModelGrantView{}
	for rows.Next() {
		var item ProjectModelGrantView
		if err := rows.Scan(&item.ID, &item.SchoolModelID, &item.ModelID, &item.DisplayName, &item.GrantedAt, &item.RevokedAt, &item.Effective); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Service) studentAllowedProjects(ctx context.Context, studentID uuid.UUID) (map[uuid.UUID][]AllowedProject, error) {
	rows, err := s.sqlDB.QueryContext(ctx, `SELECT g.model_id,p.id,p.name,p.organization_id
		FROM active_student_project_model_grants g JOIN projects p ON p.id=g.project_id
		WHERE g.student_id=$1 ORDER BY p.name,p.id`, studentID)
	if err != nil {
		return nil, accessOperationError(err)
	}
	defer rows.Close()
	result := make(map[uuid.UUID][]AllowedProject)
	for rows.Next() {
		var modelID uuid.UUID
		var project AllowedProject
		if err := rows.Scan(&modelID, &project.ID, &project.Name, &project.OrganizationID); err != nil {
			return nil, accessOperationError(err)
		}
		result[modelID] = append(result[modelID], project)
	}
	return result, accessOperationError(rows.Err())
}
