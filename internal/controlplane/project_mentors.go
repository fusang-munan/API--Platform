package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/mentorprofile"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/project"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/user"
)

type MentorSummaryView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// A model application can use the student's own assignment if both project
// identities are active. A Key application still needs an independent reviewer.
func lockModelReviewerAvailable(ctx context.Context, tx *sql.Tx, projectID, studentID uuid.UUID) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx, `
		SELECT true FROM active_project_mentors am WHERE am.project_id=$1
		AND (am.user_id<>$2 OR EXISTS (SELECT 1 `+access.StudentProjectScope+`
			WHERE p.id=$1 AND u.id=$2 AND `+access.ActiveStudentProject+`))
		ORDER BY am.user_id LIMIT 1 FOR SHARE OF am`, projectID, studentID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return found, err
}

func (s *Service) ProjectMentorCandidates(
	ctx context.Context,
	projectID uuid.UUID,
	search string,
	cursor *MentorCandidateCursor,
	limit int,
) ([]MentorCandidateView, *string, error) {
	if limit < 1 || limit > 50 {
		return nil, nil, domain.NewError(domain.CodeValidation, "limit must be between 1 and 50")
	}
	exists, err := s.db.Project.Query().Where(project.IDEQ(projectID)).Exist(ctx)
	if err != nil {
		return nil, nil, domain.WrapError(domain.CodeDependencyUnavailable, "query project", err)
	}
	if !exists {
		return nil, nil, domain.NewError(domain.CodeNotFound, "project not found")
	}
	query := s.db.User.Query().Where(
		user.StatusEQ(user.StatusActive),
		user.HasMentorProfileWith(mentorprofile.StatusEQ(mentorprofile.StatusActive)),
	).Order(ent.Asc(user.FieldName), ent.Asc(user.FieldID))
	if search = strings.TrimSpace(search); search != "" {
		query.Where(user.Or(user.NameContainsFold(search), user.EmailContainsFold(search)))
	}
	if cursor != nil {
		query.Where(user.Or(
			user.NameGT(cursor.Name),
			user.And(user.NameEQ(cursor.Name), user.IDGT(cursor.ID)),
		))
	}
	rows, err := query.Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, nil, domain.WrapError(domain.CodeDependencyUnavailable, "list mentor candidates", err)
	}
	var nextCursor *string
	if len(rows) > limit {
		last := rows[limit-1]
		encoded := encodeMentorCandidateCursor(last.Name, last.ID)
		nextCursor = &encoded
		rows = rows[:limit]
	}
	result := make([]MentorCandidateView, 0, len(rows))
	for _, row := range rows {
		var member bool
		err := s.sqlDB.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM project_mentor_assignments WHERE project_id=$1 AND user_id=$2
		)`, projectID, row.ID).Scan(&member)
		if err != nil {
			return nil, nil, domain.WrapError(domain.CodeDependencyUnavailable, "query project membership", err)
		}
		result = append(result, MentorCandidateView{
			ID: row.ID.String(), Name: row.Name, Email: row.Email, IsMember: member,
		})
	}
	return result, nextCursor, nil
}

func (s *Service) projectMentorsByProjectIDs(ctx context.Context, projectIDs []uuid.UUID) (map[uuid.UUID][]MentorSummaryView, error) {
	result := make(map[uuid.UUID][]MentorSummaryView, len(projectIDs))
	if len(projectIDs) == 0 {
		return result, nil
	}
	rows, err := s.sqlDB.QueryContext(ctx, `
		SELECT am.project_id,u.id::text,u.name,u.email
		FROM active_project_mentors am JOIN users u ON u.id=am.user_id
		WHERE am.project_id=ANY($1) ORDER BY am.created_at,u.id
	`, projectIDs)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query project mentors", err)
	}
	defer rows.Close()
	for rows.Next() {
		var projectID uuid.UUID
		var mentor MentorSummaryView
		if err := rows.Scan(&projectID, &mentor.ID, &mentor.Name, &mentor.Email); err != nil {
			return nil, domain.WrapError(domain.CodeDependencyUnavailable, "read project mentors", err)
		}
		result[projectID] = append(result[projectID], mentor)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "read project mentors", err)
	}
	return result, nil
}

func (s *Service) enrichTeacherProjectViews(ctx context.Context, rows []*ent.Project) ([]ProjectView, error) {
	projectIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		projectIDs = append(projectIDs, row.ID)
	}
	mentors, err := s.projectMentorsByProjectIDs(ctx, projectIDs)
	if err != nil {
		return nil, err
	}
	result := make([]ProjectView, 0, len(rows))
	for _, row := range rows {
		projectMentors := mentors[row.ID]
		view := projectView(row, len(projectMentors) > 0)
		view.Mentors = projectMentors
		result = append(result, view)
	}
	return result, nil
}

func (s *Service) RemoveProjectMentor(ctx context.Context, projectID, mentorID uuid.UUID) error {
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "start remove mentor transaction", err)
	}
	defer tx.Rollback()
	// Member quota writes take the same project lock before any assignment
	// or account-month rows. A dual-role student's membership is separate.
	var id uuid.UUID
	err = tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE id=$1 FOR NO KEY UPDATE`, projectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeNotFound, "project not found")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "lock project", err)
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM project_mentor_assignments WHERE project_id=$1 AND user_id=$2`, projectID, mentorID)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "remove project mentor", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "remove project mentor", err)
	}
	if removed == 0 {
		return domain.NewError(domain.CodeMentorNotProjectMember, "mentor does not belong to the project")
	}
	if err := tx.Commit(); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "commit mentor removal", err)
	}
	return nil
}

func lockActiveProject(ctx context.Context, tx *sql.Tx, projectID uuid.UUID) (uuid.UUID, error) {
	var orgID uuid.UUID
	err := tx.QueryRowContext(ctx, `
		SELECT p.organization_id FROM projects p JOIN organizations o ON o.id=p.organization_id
		WHERE p.id=$1 AND p.status='active' AND o.status='active'
		FOR NO KEY UPDATE OF p FOR SHARE OF o`, projectID).Scan(&orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, domain.NewError(domain.CodeNotFound, "启用的项目或组织未找到")
	}
	if err != nil {
		return uuid.Nil, domain.WrapError(domain.CodeDependencyUnavailable, "lock active project", err)
	}
	return orgID, nil
}

func lockMentorOrganization(ctx context.Context, tx *sql.Tx, orgID, mentorID uuid.UUID) (bool, error) {
	var allowed bool
	err := tx.QueryRowContext(ctx, `
		SELECT true FROM project_mentor_assignments a
		JOIN projects p ON p.id=a.project_id AND p.organization_id=$1
		JOIN organization_members om ON om.organization_id=p.organization_id AND om.user_id=a.user_id
		JOIN users u ON u.id=a.user_id AND u.status='active' AND u.role IN ('student','mentor')
		JOIN mentor_profiles mp ON mp.user_id=u.id AND mp.status='active'
		WHERE a.user_id=$2 ORDER BY a.project_id LIMIT 1 FOR SHARE OF a,om,u,mp
	`, orgID, mentorID).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, domain.WrapError(domain.CodeDependencyUnavailable, "query mentor organization scope", err)
	}
	return allowed, nil
}

func addProjectMentor(ctx context.Context, tx *sql.Tx, projectID, organizationID, mentorID uuid.UUID) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `
		SELECT true FROM users u JOIN mentor_profiles mp ON mp.user_id=u.id
		WHERE u.id=$1 AND u.role IN ('student','mentor') AND u.status='active' AND mp.status='active'
		FOR SHARE OF u,mp
	`, mentorID).Scan(&active)
	if err == sql.ErrNoRows {
		return false, domain.NewError(domain.CodeNotFound, "active mentor not found")
	}
	if err != nil {
		return false, domain.WrapError(domain.CodeDependencyUnavailable, "query active mentor", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO organization_members(id,organization_id,user_id,created_at)
		VALUES(gen_random_uuid(),$1,$2,now()) ON CONFLICT(organization_id,user_id) DO NOTHING
	`, organizationID, mentorID); err != nil {
		return false, domain.WrapError(domain.CodeDependencyUnavailable, "create organization membership", err)
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO project_mentor_assignments(project_id,user_id)
		VALUES($1,$2) ON CONFLICT(project_id,user_id) DO NOTHING
	`, projectID, mentorID)
	if err != nil {
		return false, domain.WrapError(domain.CodeDependencyUnavailable, "assign project mentor", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, domain.WrapError(domain.CodeDependencyUnavailable, "assign project mentor", err)
	}
	return count == 1, nil
}
