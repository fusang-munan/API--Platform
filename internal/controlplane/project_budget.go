package controlplane

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/project"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type ProjectBudgetView struct {
	usage.ProjectBalance
	ID             string    `json:"id"`
	OrganizationID string    `json:"organization_id"`
	Name           string    `json:"name"`
	Status         string    `json:"status"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type ProjectReadError struct {
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Code        string `json:"code"`
	Message     string `json:"message"`
}

type ProjectReadResult[T any] struct {
	Items  []T
	Errors []ProjectReadError
}

func readProjectList[T any](ctx context.Context, db *ent.Client, month time.Time, organizationID, query string, read func(*ent.Project) (T, error)) (ProjectReadResult[T], error) {
	result := ProjectReadResult[T]{Items: []T{}, Errors: []ProjectReadError{}}
	filter := db.Project.Query().Order(ent.Asc(project.FieldName))
	if organizationID != "" {
		id, err := UUID(organizationID)
		if err != nil {
			return result, err
		}
		filter.Where(project.OrganizationIDEQ(id))
	}
	if query = strings.TrimSpace(query); query != "" {
		filter.Where(project.NameContainsFold(query))
	}
	projects, err := filter.All(ctx)
	if err != nil {
		return result, domain.WrapError(domain.CodeDependencyUnavailable, "list projects for monthly report", err)
	}
	monthEnd := usage.MonthEnd(month)
	for _, row := range projects {
		item, err := read(row)
		if err == nil {
			result.Items = append(result.Items, item)
		} else if ctx.Err() != nil {
			return result, domain.WrapError(domain.CodeDependencyUnavailable, "read monthly project report", ctx.Err())
		} else if domain.ErrorCode(err) == domain.CodeNotFound {
			if row.CreatedAt.Before(monthEnd) {
				result.Errors = append(result.Errors, ProjectReadError{row.ID.String(), row.Name, domain.CodeNotFound, "该项目在所选账月没有可读账目"})
			}
		} else {
			result.Errors = append(result.Errors, ProjectReadError{row.ID.String(), row.Name, domain.CodeDependencyUnavailable, "项目账目读取失败，请重试"})
		}
	}
	return result, nil
}

func (s *Service) ListProjectBudgets(ctx context.Context, month time.Time, organizationID, query string) (ProjectReadResult[ProjectBudgetView], error) {
	return readProjectList(ctx, s.db, month, organizationID, query, func(row *ent.Project) (ProjectBudgetView, error) {
		balance, err := s.usage.ProjectBalance(ctx, row.ID, month)
		if err != nil {
			return ProjectBudgetView{}, err
		}
		return ProjectBudgetView{
			ProjectBalance: balance, ID: row.ID.String(), OrganizationID: row.OrganizationID.String(),
			Name: row.Name, Status: string(row.Status), UpdatedAt: row.UpdatedAt,
		}, nil
	})
}

func (s *Service) UpdateProjectBudget(ctx context.Context, actorID, projectID uuid.UUID, input ProjectInput) (ProjectBudgetView, error) {
	view, balance, err := s.editProject(ctx, actorID, projectID, input, true)
	if err != nil {
		return ProjectBudgetView{}, err
	}
	return ProjectBudgetView{
		ProjectBalance: balance, ID: view.ID, OrganizationID: view.OrganizationID,
		Name: view.Name, Status: view.Status, UpdatedAt: view.UpdatedAt,
	}, nil
}

func (s *Service) AssignProjectMentor(ctx context.Context, teacherID, projectID, mentorID uuid.UUID) error {
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "start assign mentor transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	orgID, err := lockActiveProject(ctx, tx, projectID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE mentor_project_applications SET status='approved',reviewed_by=$3,reviewed_at=$4
		WHERE project_id=$1 AND mentor_id=$2 AND status='pending'
	`, projectID, mentorID, teacherID, s.now().UTC()); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "close pending mentor application", err)
	}
	added, err := addProjectMentor(ctx, tx, projectID, orgID, mentorID)
	if err != nil {
		return err
	}
	if !added {
		return domain.NewError(domain.CodeMentorAlreadyProjectMember, "mentor already belongs to the project")
	}
	if err := tx.Commit(); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "commit mentor assignment", err)
	}
	return nil
}
