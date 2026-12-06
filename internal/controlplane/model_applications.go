package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
)

type ReviewMentor struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	IsSelf bool      `json:"is_self,omitempty"`
}

type ModelApplicationView struct {
	ID                    uuid.UUID       `json:"id"`
	Type                  string          `json:"type"`
	StudentID             uuid.UUID       `json:"student_id"`
	StudentName           string          `json:"student_name"`
	Project               AllowedProject  `json:"project"`
	Mentor                ReviewMentor    `json:"mentor"`
	SchoolModelID         uuid.UUID       `json:"school_model_id"`
	ModelID               string          `json:"model_id"`
	DisplayName           string          `json:"display_name"`
	Status                string          `json:"status"`
	RequestNote           *string         `json:"request_note"`
	DecisionNote          *string         `json:"decision_note"`
	ReviewedBy            uuid.NullUUID   `json:"reviewed_by"`
	ReviewedRole          *string         `json:"reviewed_role,omitempty"`
	ReviewedAt            *time.Time      `json:"reviewed_at"`
	CreatedAt             time.Time       `json:"created_at"`
	UpdatedAt             time.Time       `json:"updated_at"`
	NeedsReassignment     bool            `json:"needs_reassignment"`
	ApprovalBlockedReason string          `json:"approval_blocked_reason,omitempty"`
	AllowedActions        []string        `json:"allowed_actions"`
	ReassignmentMentors   *[]ReviewMentor `json:"reassignment_mentors,omitempty"`
}

type ModelApplicationInput struct {
	ProjectID, MentorID, SchoolModelID uuid.UUID
	Note                               string
}

func (a projectAccessAudit) blockSubmission(ctx context.Context, tx *sql.Tx) error {
	a.action, a.reason = "submission_blocked", domain.CodeProjectNoMentor
	if err := a.write(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return domain.NewError(domain.CodeProjectNoMentor, "项目暂无可审核此申请的导师")
}

func (s *Service) SubmitModelApplication(ctx context.Context, studentID uuid.UUID, input ModelApplicationInput) (_ ModelApplicationView, err error) {
	defer func() { err = accessOperationError(err) }()
	note, err := ValidateComment("model_application", input.Note)
	if err != nil {
		return ModelApplicationView{}, err
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return ModelApplicationView{}, err
	}
	defer tx.Rollback()
	if _, err := access.LockActiveProject(ctx, tx, input.ProjectID); err != nil {
		return ModelApplicationView{}, err
	}
	if err := access.LockActiveStudent(ctx, tx, studentID); err != nil {
		return ModelApplicationView{}, err
	}
	if err := lockStudentProjectMembership(ctx, tx, studentID, input.ProjectID); err != nil {
		return ModelApplicationView{}, err
	}
	if err := lockPublishedModel(ctx, tx, input.SchoolModelID); err != nil {
		return ModelApplicationView{}, err
	}
	event := projectAccessAudit{projectID: input.ProjectID, studentID: studentID, actorID: studentID, actorRole: "student",
		modelID: input.SchoolModelID, subjectType: "model_application", mentorID: input.MentorID}
	valid, err := access.LockProjectMentor(ctx, tx, input.ProjectID, input.MentorID)
	if err != nil {
		return ModelApplicationView{}, err
	}
	if !valid {
		available, err := lockModelReviewerAvailable(ctx, tx, input.ProjectID, studentID)
		if err != nil {
			return ModelApplicationView{}, err
		}
		if !available {
			event.mentorID = uuid.Nil
			return ModelApplicationView{}, event.blockSubmission(ctx, tx)
		}
		return ModelApplicationView{}, domain.NewError(domain.CodeNotFound, "指定导师在该项目没有有效指派")
	}
	var granted bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM student_project_model_grants
		WHERE student_id=$1 AND project_id=$2 AND model_id=$3 AND revoked_at IS NULL)`,
		studentID, input.ProjectID, input.SchoolModelID).Scan(&granted)
	if err != nil {
		return ModelApplicationView{}, err
	}
	if granted {
		return ModelApplicationView{}, domain.NewError(domain.CodeInvalidTransition, "项目中已有该模型授权")
	}
	if err := s.checkModelApplicationAvailability(ctx, tx, input.SchoolModelID); err != nil {
		return ModelApplicationView{}, err
	}
	id, now := uuid.Must(uuid.NewV7()), s.now().UTC()
	err = tx.QueryRowContext(ctx, `INSERT INTO student_model_applications
		(id,student_id,project_id,model_id,mentor_id,status,request_note,created_at,updated_at)
		VALUES($1,$2,$3,$4,$5,'pending_mentor',NULLIF($6,''),$7,$7)
		ON CONFLICT(student_id,project_id,model_id) WHERE status='pending_mentor' DO NOTHING RETURNING id`,
		id, studentID, input.ProjectID, input.SchoolModelID, input.MentorID, note, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ModelApplicationView{}, domain.NewError(domain.CodeInvalidTransition, "已有相同模型的待审申请")
	}
	if err != nil {
		return ModelApplicationView{}, err
	}
	event.subjectID, event.action, event.to, event.reason = id, "submitted", "pending_mentor", note
	if err := event.write(ctx, tx); err != nil {
		return ModelApplicationView{}, err
	}
	if err := tx.Commit(); err != nil {
		return ModelApplicationView{}, err
	}
	return s.ModelApplication(ctx, studentID, id, "student")
}

func (s *Service) checkModelApplicationAvailability(ctx context.Context, tx *sql.Tx, id uuid.UUID) error {
	// The caller holds the publication lock. Use its connection to read the
	// current route, Key and pricing evidence before inserting the application.
	client := ent.ClientForSQLTx(tx)
	row, err := client.Model.Get(ctx, id)
	if err != nil {
		return err
	}
	protocols, err := catalog.LoadPublishedProtocolsWithStudentOffers(ctx, client, []uuid.UUID{id}, s.security)
	if err != nil {
		return err
	}
	view := modelView(row)
	view.setAvailability(catalog.SummarizeModelAvailability(row.ModelID, row.Status, protocols[id]))
	// The binding query already checks coverage for the exact Key. The
	// additional catalog evidence on listing reads supplies explanations.
	setModelListingState(&view, nil, true)
	applyOrdinaryPriceFallback(&view)
	if modelListingIncludes(view) {
		return nil
	}
	reason := "route_unavailable"
	message := "该模型当前没有本校 Key 覆盖且可派发的线路"
	offers := view.StudentOffers
	if view.AvailabilityState == "price_missing" || (offers != nil &&
		(view.ModelAvailability.Addable() || offers.Reason == "price_missing" || offers.Reason == "limited_price")) {
		reason = "quote_unavailable"
		message = "该模型当前没有可核实的普通档报价"
	}
	return &domain.Error{
		Code: domain.CodeModelNotReady, Message: message + "，请刷新模型广场后重试",
		Details: map[string]string{"reason_code": reason},
	}
}

func (s *Service) ModelApplication(ctx context.Context, actorID, id uuid.UUID, role string) (ModelApplicationView, error) {
	items, err := s.readModelApplications(ctx, actorID, role, id, uuid.Nil, 1)
	if err != nil {
		return ModelApplicationView{}, err
	}
	if len(items) == 0 {
		return ModelApplicationView{}, domain.NewError(domain.CodeNotFound, "模型申请未找到")
	}
	item := items[0]
	if slices.Contains(item.AllowedActions, "reassign") {
		byProject, err := s.projectMentorsByProjectIDs(ctx, []uuid.UUID{item.Project.ID})
		if err != nil {
			// The detail remains readable and the client can retry obtaining candidates.
			return item, nil
		}
		mentors := make([]ReviewMentor, 0, len(byProject[item.Project.ID]))
		for _, mentor := range byProject[item.Project.ID] {
			id, err := uuid.Parse(mentor.ID)
			if err == nil && (id != item.StudentID || item.ApprovalBlockedReason != "STUDENT_PROJECT_ACCESS_INACTIVE") {
				mentors = append(mentors, ReviewMentor{ID: id, Name: mentor.Name})
			}
		}
		item.ReassignmentMentors = &mentors
	}
	return item, nil
}

func (s *Service) ModelApplications(ctx context.Context, actorID uuid.UUID, role string, before uuid.UUID, limit int) ([]ModelApplicationView, error) {
	return s.readModelApplications(ctx, actorID, role, uuid.Nil, before, limit)
}

func (s *Service) readModelApplications(ctx context.Context, actorID uuid.UUID, role string, id, before uuid.UUID, limit int) (_ []ModelApplicationView, err error) {
	defer func() { err = accessOperationError(err) }()
	const studentEligibleSQL = `pm.user_id IS NOT NULL AND sp.user_id IS NOT NULL AND student.status='active'`
	rows, err := s.sqlDB.QueryContext(ctx, `SELECT a.id,a.student_id,student.name,p.id,p.name,p.organization_id,
		a.mentor_id,mentor.name,a.model_id,m.model_id,m.display_name,a.status,a.request_note,a.decision_note,
		a.reviewed_by,a.reviewed_role,a.reviewed_at,a.created_at,a.updated_at,
		p.status='active' AND o.status='active',
		`+access.ProjectMentorScope("a.project_id", "a.mentor_id")+`,
		EXISTS(SELECT 1 FROM active_project_mentors am WHERE am.project_id=p.id
			AND (am.user_id<>a.student_id OR (`+studentEligibleSQL+`))),
		`+studentEligibleSQL+`,
		student.status='active',
		m.status='active' AND COALESCE(m.credit_multiplier_milli,0)>0
		FROM student_model_applications a JOIN projects p ON p.id=a.project_id
		JOIN organizations o ON o.id=p.organization_id JOIN models m ON m.id=a.model_id
		JOIN users student ON student.id=a.student_id JOIN users mentor ON mentor.id=a.mentor_id
		LEFT JOIN project_members pm ON pm.project_id=p.id AND pm.user_id=a.student_id
		LEFT JOIN student_profiles sp ON sp.user_id=a.student_id AND sp.status='active'
		WHERE ($3::uuid IS NULL OR a.id=$3) AND ($4::uuid IS NULL OR a.id<$4)
		  AND ($3::uuid IS NOT NULL OR a.status<>'pending_mentor' OR student.status='active')
		  AND CASE $2 WHEN 'student' THEN a.student_id=$1
		    WHEN 'teacher' THEN true
		    WHEN 'mentor' THEN p.status='active' AND o.status='active'
		      AND (a.mentor_id=$1 OR (a.student_id=$1 AND a.status='pending_mentor' AND `+studentEligibleSQL+`))
		      AND `+access.ProjectMentorScope("a.project_id", "$1")+` ELSE false END
		ORDER BY a.id DESC LIMIT $5`, actorID, role, optionalID(id), optionalID(before), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ModelApplicationView{}
	for rows.Next() {
		var item ModelApplicationView
		var projectActive, mentorActive, mentorAvailable, studentEligible, studentActive, modelPublished bool
		err := rows.Scan(&item.ID, &item.StudentID, &item.StudentName, &item.Project.ID, &item.Project.Name,
			&item.Project.OrganizationID, &item.Mentor.ID, &item.Mentor.Name, &item.SchoolModelID, &item.ModelID,
			&item.DisplayName, &item.Status, &item.RequestNote, &item.DecisionNote, &item.ReviewedBy, &item.ReviewedRole, &item.ReviewedAt,
			&item.CreatedAt, &item.UpdatedAt, &projectActive, &mentorActive, &mentorAvailable, &studentEligible,
			&studentActive, &modelPublished)
		if err != nil {
			return nil, err
		}
		item.Type = "model"
		item.Mentor.IsSelf = role == "student" && item.Mentor.ID == actorID
		item.AllowedActions = []string{}
		if item.Status == "pending_mentor" && studentActive {
			item.NeedsReassignment = !projectActive || !mentorActive
			switch {
			case !projectActive:
				item.ApprovalBlockedReason = "PROJECT_INACTIVE"
			case !studentEligible:
				item.ApprovalBlockedReason = "STUDENT_PROJECT_ACCESS_INACTIVE"
			case !modelPublished:
				item.ApprovalBlockedReason = domain.CodeModelNotReady
			}
			self := item.StudentID == actorID
			if role == "student" {
				item.AllowedActions = append(item.AllowedActions, "withdraw")
			} else if projectActive {
				if (role == "teacher" && mentorAvailable) || (role == "mentor" && self && studentEligible) {
					item.AllowedActions = append(item.AllowedActions, "reassign")
				}
				canDecide := (role == "teacher" && !mentorAvailable) ||
					(role == "mentor" && item.Mentor.ID == actorID && (!self || studentEligible))
				if canDecide {
					if item.ApprovalBlockedReason == "" {
						item.AllowedActions = append(item.AllowedActions, "approve")
					}
					item.AllowedActions = append(item.AllowedActions, "reject")
				}
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Service) ChangeModelApplication(ctx context.Context, actorID, id uuid.UUID, role, action, note string, mentorID uuid.UUID) (err error) {
	defer func() { err = accessOperationError(err) }()
	note, err = ValidateComment(action, note)
	if err != nil {
		return err
	}
	if note == "" && (action != "approve" || role == "teacher") {
		return domain.NewError(domain.CodeValidation, "请填写操作原因")
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	event := projectAccessAudit{actorID: actorID, actorRole: role, subjectType: "model_application", subjectID: id, reason: note}
	err = tx.QueryRowContext(ctx, `SELECT project_id FROM student_model_applications WHERE id=$1`, id).Scan(&event.projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeNotFound, "模型申请未找到")
	}
	if err != nil {
		return err
	}
	if action != "withdraw" {
		if _, err := access.LockActiveProject(ctx, tx, event.projectID); err != nil {
			return err
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT student_id,model_id,mentor_id,status FROM student_model_applications WHERE id=$1 FOR UPDATE`, id).
		Scan(&event.studentID, &event.modelID, &event.mentorID, &event.from)
	if err != nil {
		return err
	}
	switch action {
	case "withdraw":
		if role != "student" || event.studentID != actorID {
			return domain.NewError(domain.CodeNotFound, "模型申请未找到")
		}
		if err := access.LockActiveStudent(ctx, tx, actorID); err != nil {
			return err
		}
	case "reassign":
		if err := lockModelReassignment(ctx, tx, event, mentorID); err != nil {
			return err
		}
	case "approve", "reject":
		if err := lockModelDecision(ctx, tx, event); err != nil {
			return err
		}
	default:
		return domain.NewError(domain.CodeValidation, "模型申请操作无效")
	}
	if event.from != "pending_mentor" {
		return domain.NewError(domain.CodeInvalidTransition, "模型申请已经处理")
	}
	now := s.now().UTC()
	if action == "reassign" {
		if mentorID == event.mentorID {
			return nil
		}
		event.previousMentorID, event.mentorID = event.mentorID, mentorID
		event.to, event.action = event.from, "reassigned"
		_, err = tx.ExecContext(ctx, `UPDATE student_model_applications SET mentor_id=$2,updated_at=$3
			WHERE id=$1 AND status='pending_mentor'`, id, mentorID, now)
	} else {
		var reviewer, reviewedRole, reviewedAt any
		switch action {
		case "approve":
			if err := verifyGrantTarget(ctx, tx, event.studentID, event.projectID, event.modelID); err != nil {
				return err
			}
			event.to = "approved"
			if err := writeModelGrant(ctx, tx, projectAccessAudit{
				projectID: event.projectID, studentID: event.studentID, actorID: actorID, modelID: event.modelID,
				mentorID: event.mentorID, reason: note, actorRole: role,
			}, true); err != nil {
				return err
			}
		case "reject":
			if role == "mentor" && actorID == event.studentID {
				if err := lockStudentProjectMembership(ctx, tx, event.studentID, event.projectID); err != nil {
					return err
				}
			}
			event.to = "rejected"
		case "withdraw":
			event.to = "withdrawn"
		}
		if action != "withdraw" {
			reviewer, reviewedRole, reviewedAt = actorID, role, now
		}
		event.action = event.to
		_, err = tx.ExecContext(ctx, `UPDATE student_model_applications SET status=$2,decision_note=NULLIF($3,''),
			reviewed_by=$4,reviewed_role=$5,reviewed_at=$6,updated_at=$7 WHERE id=$1 AND status='pending_mentor'`,
			id, event.to, note, reviewer, reviewedRole, reviewedAt, now)
	}
	if err != nil {
		return err
	}
	if err := event.write(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func lockModelDecision(ctx context.Context, tx *sql.Tx, event projectAccessAudit) error {
	switch event.actorRole {
	case "teacher":
		if err := access.LockTeacher(ctx, tx, event.actorID); err != nil {
			return err
		}
		available, err := lockModelReviewerAvailable(ctx, tx, event.projectID, event.studentID)
		if err != nil {
			return err
		}
		if available {
			return domain.NewError(domain.CodeInvalidTransition, "项目有有效导师，请交由导师处理或先改派")
		}
	case "mentor":
		if event.actorID != event.mentorID {
			return domain.NewError(domain.CodeNotFound, "申请未分派给当前导师")
		}
		return requireProjectModelMentor(ctx, tx, event.projectID, event.actorID)
	default:
		return domain.NewError(domain.CodeForbidden, "需要项目导师或导师的审核权限")
	}
	return nil
}

func lockModelReassignment(ctx context.Context, tx *sql.Tx, event projectAccessAudit, mentorID uuid.UUID) error {
	switch event.actorRole {
	case "teacher":
		if err := access.LockTeacher(ctx, tx, event.actorID); err != nil {
			return err
		}
		if err := access.LockActiveStudent(ctx, tx, event.studentID); err != nil {
			return err
		}
		if mentorID == event.studentID {
			if err := lockStudentProjectMembership(ctx, tx, event.studentID, event.projectID); err != nil {
				return err
			}
		}
	case "mentor":
		if event.actorID != event.studentID {
			return domain.NewError(domain.CodeNotFound, "模型申请未找到")
		}
		if err := requireProjectModelMentor(ctx, tx, event.projectID, event.actorID); err != nil {
			return err
		}
		if err := lockStudentProjectMembership(ctx, tx, event.studentID, event.projectID); err != nil {
			return err
		}
	default:
		return domain.NewError(domain.CodeForbidden, "需要改派模型申请的权限")
	}
	return requireProjectModelMentor(ctx, tx, event.projectID, mentorID)
}

func requireProjectModelMentor(ctx context.Context, tx *sql.Tx, projectID, mentorID uuid.UUID) error {
	valid, err := access.LockProjectMentor(ctx, tx, projectID, mentorID)
	if err != nil {
		return err
	}
	if !valid {
		return domain.NewError(domain.CodeNotFound, "指定导师在该项目没有有效指派")
	}
	return nil
}
