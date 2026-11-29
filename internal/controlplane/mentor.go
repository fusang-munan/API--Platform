package controlplane

import (
	"context"
	"database/sql"
	"errors"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikey"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/mentorprojectapplication"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/organization"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/predicate"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/project"
)

func (s *Service) MentorOrganizations(ctx context.Context, mentorID uuid.UUID) ([]OrganizationView, error) {
	rows, err := s.db.Organization.Query().Where(
		organization.StatusEQ(organization.StatusActive),
		func(sel *entsql.Selector) { applyMentorOrganizationScope(sel, organization.FieldID, mentorID) },
	).Order(ent.Asc(organization.FieldName)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list mentor organizations", err)
	}
	result := make([]OrganizationView, 0, len(rows))
	for _, row := range rows {
		result = append(result, organizationView(row))
	}
	return result, nil
}

func applyMentorOrganizationScope(sel *entsql.Selector, column string, mentorID uuid.UUID) {
	assignments, projects := entsql.Table("active_project_mentors"), entsql.Table("projects").As("mentor_scope_project")
	sel.Where(entsql.Exists(entsql.Select(assignments.C("project_id")).From(assignments).
		Join(projects).On(assignments.C("project_id"), projects.C("id")).
		Where(entsql.And(entsql.ColumnsEQ(projects.C("organization_id"), sel.C(column)), entsql.EQ(assignments.C("user_id"), mentorID)))))
}

func (s *Service) MentorProjects(ctx context.Context, mentorID, organizationID uuid.UUID) ([]ProjectView, error) {
	orgExists, err := s.db.Organization.Query().Where(
		organization.IDEQ(organizationID),
		organization.StatusEQ(organization.StatusActive),
	).Exist(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query organization", err)
	}
	if !orgExists {
		return nil, domain.NewError(domain.CodeNotFound, "organization not found")
	}
	allowed, err := s.hasMentorOrganizationAccess(ctx, mentorID, organizationID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.NewError(domain.CodeMentorNotInOrganization, "mentor does not belong to the organization")
	}
	rows, err := s.db.Project.Query().Where(
		project.OrganizationIDEQ(organizationID),
		project.StatusEQ(project.StatusActive),
		project.HasOrganizationWith(organization.StatusEQ(organization.StatusActive)),
		func(sel *entsql.Selector) { applyMentorOrganizationScope(sel, project.FieldOrganizationID, mentorID) },
	).Order(ent.Asc(project.FieldName)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list organization projects", err)
	}
	projectIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		projectIDs = append(projectIDs, row.ID)
	}
	responsible := make(map[uuid.UUID]bool)
	applicationStatus := make(map[uuid.UUID]string)
	if len(projectIDs) > 0 {
		assignments, err := s.mentorProjectIDs(ctx, mentorID)
		if err != nil {
			return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query mentor projects", err)
		}
		for _, projectID := range assignments {
			responsible[projectID] = true
		}
		applications, err := s.db.MentorProjectApplication.Query().Where(
			mentorprojectapplication.ProjectIDIn(projectIDs...),
			mentorprojectapplication.MentorIDEQ(mentorID),
		).Order(ent.Desc(mentorprojectapplication.FieldCreatedAt)).All(ctx)
		if err != nil {
			return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query project applications", err)
		}
		for _, application := range applications {
			if _, exists := applicationStatus[application.ProjectID]; !exists {
				applicationStatus[application.ProjectID] = string(application.Status)
			}
		}
	}
	result := make([]ProjectView, 0, len(rows))
	for _, row := range rows {
		item := projectView(row, responsible[row.ID])
		item.IsResponsible = responsible[row.ID]
		if !item.IsResponsible {
			item.MonthlyCreditQuota = ""
		}
		if status, exists := applicationStatus[row.ID]; exists {
			item.ApplicationStatus = &status
		}
		result = append(result, item)
	}
	return result, nil
}

func (s *Service) ApplyMentorProject(ctx context.Context, mentorID, projectID uuid.UUID) (MentorProjectApplicationView, error) {
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return MentorProjectApplicationView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start mentor project application", err)
	}
	defer tx.Rollback()
	orgID, err := lockActiveProject(ctx, tx, projectID)
	if err != nil {
		return MentorProjectApplicationView{}, err
	}
	allowed, err := lockMentorOrganization(ctx, tx, orgID, mentorID)
	if err != nil {
		return MentorProjectApplicationView{}, err
	}
	if !allowed {
		return MentorProjectApplicationView{}, domain.NewError(domain.CodeMentorNotInOrganization, "mentor does not belong to the organization")
	}
	isProjectMember, err := access.LockProjectMentor(ctx, tx, projectID, mentorID)
	if err != nil {
		return MentorProjectApplicationView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query project membership", err)
	}
	if isProjectMember {
		return MentorProjectApplicationView{}, domain.NewError(domain.CodeInvalidTransition, "mentor already manages this project")
	}
	var id uuid.UUID
	err = tx.QueryRowContext(ctx, `INSERT INTO mentor_project_applications(id,project_id,mentor_id,status,created_at)
		VALUES($1,$2,$3,'pending',$4) ON CONFLICT DO NOTHING RETURNING id`,
		uuid.Must(uuid.NewV7()), projectID, mentorID, s.now().UTC()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return MentorProjectApplicationView{}, domain.NewError(domain.CodeInvalidTransition, "project application is already pending")
	}
	if err != nil {
		return MentorProjectApplicationView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create project application", err)
	}
	if err := tx.Commit(); err != nil {
		return MentorProjectApplicationView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit mentor project application", err)
	}
	return s.mentorApplication(ctx, id, mentorID)
}

func (s *Service) hasMentorOrganizationAccess(ctx context.Context, mentorID, organizationID uuid.UUID) (bool, error) {
	var allowed bool
	err := s.sqlDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM active_project_mentors am
			JOIN projects p ON p.id=am.project_id
			WHERE p.organization_id=$1 AND am.user_id=$2
		)`, organizationID, mentorID).Scan(&allowed)
	if err != nil {
		return false, domain.WrapError(domain.CodeDependencyUnavailable, "query mentor organization assignment", err)
	}
	return allowed, nil
}

func (s *Service) MentorProjectApplications(ctx context.Context, mentorID uuid.UUID) ([]MentorProjectApplicationView, error) {
	rows, err := s.db.MentorProjectApplication.Query().Where(
		mentorprojectapplication.MentorIDEQ(mentorID),
	).Order(ent.Desc(mentorprojectapplication.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list project applications", err)
	}
	result := make([]MentorProjectApplicationView, 0, len(rows))
	for _, row := range rows {
		item, err := s.mentorApplication(ctx, row.ID, mentorID)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

func (s *Service) MentorKeyReviews(ctx context.Context, mentorID uuid.UUID) ([]APIKeyView, error) {
	rows, err := s.db.APIKey.Query().Where(
		mentorKeyScope(mentorID),
		apikey.StatusEQ(apikey.StatusPendingMentor),
	).Order(ent.Asc(apikey.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list mentor key reviews", err)
	}
	return s.keyViews(ctx, rows)
}

func (s *Service) MentorAPIKeys(ctx context.Context, mentorID uuid.UUID) ([]APIKeyView, error) {
	rows, err := s.db.APIKey.Query().Where(
		mentorKeyScope(mentorID),
		apikey.StatusIn(
			apikey.StatusPendingMentor,
			apikey.StatusPendingTeacher,
			apikey.StatusApproved,
			apikey.StatusActive,
			apikey.StatusInactive,
			apikey.StatusRejected,
		),
	).Order(ent.Desc(apikey.FieldUpdatedAt), ent.Desc(apikey.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list mentor API keys", err)
	}
	return s.keyViews(ctx, rows)
}

func (s *Service) MentorAPIKey(ctx context.Context, mentorID, keyID uuid.UUID) (APIKeyView, error) {
	return s.keyView(ctx, s.db.APIKey.Query().Where(
		apikey.IDEQ(keyID),
		mentorKeyScope(mentorID),
	))
}

func (s *Service) MentorKeyReview(ctx context.Context, mentorID, keyID uuid.UUID) (APIKeyView, error) {
	return s.keyView(ctx, s.db.APIKey.Query().Where(
		apikey.IDEQ(keyID),
		mentorKeyScope(mentorID),
		apikey.StatusEQ(apikey.StatusPendingMentor),
	))
}

func mentorKeyScope(mentorID uuid.UUID) predicate.APIKey {
	return func(sel *entsql.Selector) {
		am := entsql.Table("active_project_mentors")
		sel.Where(entsql.Exists(entsql.Select(am.C("project_id")).From(am).Where(entsql.And(
			entsql.ColumnsEQ(am.C("project_id"), sel.C(apikey.FieldProjectID)),
			entsql.EQ(am.C("user_id"), mentorID),
		))))
	}
}

func (s *Service) ReviewKeyAsMentor(ctx context.Context, mentorID, keyID uuid.UUID, approve bool, comment string, monthly ...int64) error {
	action := "mentor_approved"
	if !approve {
		action = "mentor_rejected"
	}
	comment, err := ValidateComment(action, comment)
	if err != nil {
		return err
	}
	if approve {
		var quota int64
		if len(monthly) == 1 {
			quota = monthly[0]
			if quota < 0 || quota > 1_000_000_000_000 {
				return domain.NewError(domain.CodeValidation, "monthly credits are out of range")
			}
		}
		ownerID, approveErr := s.FinalizeKeyApproval(ctx, mentorID, keyID, quota, comment)
		if approveErr != nil {
			return approveErr
		}
		s.publishKeyStatus(ctx, ownerID, keyID, string(apikey.StatusApproved), s.now().UTC())
		return nil
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "start mentor review transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	var projectID, ownerID uuid.UUID
	err = tx.QueryRowContext(ctx, `SELECT project_id,owner_user_id FROM api_keys WHERE id=$1 AND status='pending_mentor'`, keyID).
		Scan(&projectID, &ownerID)
	if err == sql.ErrNoRows {
		return domain.NewError(domain.CodeInvalidTransition, "API key is no longer pending mentor review")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query API key", err)
	}
	responsible, err := access.LockProjectMentor(ctx, tx, projectID, mentorID)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query mentor responsibility", err)
	}
	if !responsible {
		return domain.NewError(domain.CodeNotFound, "API key application not found")
	}
	now := s.now().UTC()
	result, err := tx.ExecContext(ctx, `UPDATE api_keys SET status='rejected',updated_at=$2 WHERE id=$1 AND status='pending_mentor'`, keyID, now)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "update API key review", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "update API key review", err)
	}
	if updated != 1 {
		return domain.NewError(domain.CodeInvalidTransition, "API key was reviewed concurrently")
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,comment,created_at)
		VALUES(gen_random_uuid(),$1,$2,$3,NULLIF($4,''),$5)
	`, keyID, mentorID, action, comment, now); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "create key audit", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "commit mentor review", err)
	}
	s.publishKeyStatus(ctx, ownerID, keyID, string(apikey.StatusRejected), now)
	return nil
}

func (s *Service) MentorActiveKeys(ctx context.Context, mentorID, projectID uuid.UUID) ([]APIKeyView, error) {
	responsible, err := access.HasProjectMentor(ctx, s.sqlDB, projectID, mentorID)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query mentor responsibility", err)
	}
	if !responsible {
		return nil, domain.NewError(domain.CodeNotFound, "project not found")
	}
	rows, err := s.db.APIKey.Query().Where(
		apikey.ProjectIDEQ(projectID),
		mentorKeyScope(mentorID),
		apikey.StatusEQ(apikey.StatusActive),
	).Order(ent.Desc(apikey.FieldCreatedAt)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list active API keys", err)
	}
	return s.keyViews(ctx, rows)
}

func (s *Service) DeactivateKeyAsMentor(ctx context.Context, mentorID, keyID uuid.UUID, comment string) error {
	comment, err := ValidateComment("mentor_deactivated", comment)
	if err != nil {
		return err
	}
	ownerID, err := s.usage.DeactivateKey(ctx, mentorID, keyID, comment)
	if err != nil {
		var appErr *domain.Error
		if errors.As(err, &appErr) {
			return err
		}
		return domain.WrapError(domain.CodeDependencyUnavailable, "deactivate API key", err)
	}
	deactivatedAt := s.now().UTC()
	s.publishKeyStatus(ctx, ownerID, keyID, domain.KeyInactive, deactivatedAt)
	return nil
}

func (s *Service) ActivateKeyAsMentor(ctx context.Context, mentorID, keyID uuid.UUID) error {
	ownerID, err := s.usage.ActivateKey(ctx, mentorID, keyID)
	if err != nil {
		var appErr *domain.Error
		if errors.As(err, &appErr) {
			return err
		}
		return domain.WrapError(domain.CodeDependencyUnavailable, "activate API key", err)
	}
	activatedAt := s.now().UTC()
	s.publishKeyStatus(ctx, ownerID, keyID, domain.KeyActive, activatedAt)
	return nil
}

func (s *Service) mentorProjectIDs(ctx context.Context, mentorID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.sqlDB.QueryContext(ctx, `SELECT project_id FROM active_project_mentors WHERE user_id=$1`, mentorID)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query mentor projects", err)
	}
	defer rows.Close()
	var result []uuid.UUID
	for rows.Next() {
		var projectID uuid.UUID
		if err := rows.Scan(&projectID); err != nil {
			return nil, domain.WrapError(domain.CodeDependencyUnavailable, "read mentor projects", err)
		}
		result = append(result, projectID)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "read mentor projects", err)
	}
	return result, nil
}

func (s *Service) keyViews(ctx context.Context, rows []*ent.APIKey) ([]APIKeyView, error) {
	result := make([]APIKeyView, 0, len(rows))
	for _, row := range rows {
		view, err := s.keyView(ctx, s.db.APIKey.Query().Where(apikey.IDEQ(row.ID)))
		if err != nil && domain.ErrorCode(err) == domain.CodeNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := s.populateKeyAvailability(ctx, &view); err != nil {
			return nil, err
		}
		if err := s.populateMemberQuota(ctx, &view); err != nil {
			return nil, err
		}
		result = append(result, view)
	}
	return result, nil
}

func (s *Service) mentorApplication(ctx context.Context, applicationID, mentorID uuid.UUID) (MentorProjectApplicationView, error) {
	query := s.db.MentorProjectApplication.Query().Where(mentorprojectapplication.IDEQ(applicationID))
	if mentorID != uuid.Nil {
		query.Where(mentorprojectapplication.MentorIDEQ(mentorID))
	}
	row, err := query.
		WithMentor().
		WithProject().
		WithReviewer().
		Only(ctx)
	if ent.IsNotFound(err) {
		return MentorProjectApplicationView{}, domain.NewError(domain.CodeNotFound, "project application not found")
	}
	if err != nil {
		return MentorProjectApplicationView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query project application", err)
	}
	view := MentorProjectApplicationView{
		ID: row.ID.String(), Status: string(row.Status),
		ReviewComment: row.ReviewComment, ReviewedAt: row.ReviewedAt, CreatedAt: row.CreatedAt,
	}
	if row.Edges.Mentor != nil {
		view.Mentor = userView(row.Edges.Mentor)
	}
	if row.Edges.Project != nil {
		view.Project = projectView(row.Edges.Project, false)
		if mentorID != uuid.Nil {
			view.Project.MonthlyCreditQuota = ""
		}
	}
	if row.Edges.Reviewer != nil {
		reviewer := userView(row.Edges.Reviewer)
		view.Reviewer = &reviewer
	}
	return view, nil
}
