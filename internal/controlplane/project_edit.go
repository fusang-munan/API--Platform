package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type resourceEdit struct {
	name, description, status *string
}

func prepareResourceEdit(name string, description, status *string, version time.Time) (resourceEdit, error) {
	edit := resourceEdit{}
	if version.IsZero() {
		return edit, domain.NewError(domain.CodeValidation, "expected_updated_at is required")
	}
	if name != "" {
		value, err := ValidateName(name, 128)
		if err != nil {
			return edit, err
		}
		edit.name = &value
	}
	if description != nil {
		value := strings.TrimSpace(*description)
		if len([]rune(value)) > 1024 {
			return edit, domain.NewError(domain.CodeValidation, "description is too long")
		}
		edit.description = &value
	}
	if status != nil {
		value, err := resourceStatus(status, "")
		if err != nil {
			return edit, err
		}
		edit.status = &value
	}
	return edit, nil
}

func staleResourceEdit() error {
	return domain.NewError(domain.CodeInvalidTransition, "资料已被其他操作修改，请读取最新资料后重试")
}

func resourceEditWriteError(err error, operation, duplicateName string) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return domain.NewError(domain.CodeNameConflict, duplicateName)
	}
	return domain.WrapError(domain.CodeDependencyUnavailable, operation, err)
}

func (s *Service) editProject(ctx context.Context, actorID, projectID uuid.UUID, input ProjectInput, returnBudget bool) (ProjectView, usage.ProjectBalance, error) {
	var view ProjectView
	var balance usage.ProjectBalance
	edit, err := prepareResourceEdit(input.Name, input.Description, input.Status, input.ExpectedUpdatedAt)
	if err != nil {
		return view, balance, err
	}
	if edit.name == nil && edit.description == nil && edit.status == nil && input.MonthlyCreditQuotaMilli == nil {
		return view, balance, domain.NewError(domain.CodeValidation, "at least one project field is required")
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return view, balance, domain.WrapError(domain.CodeDependencyUnavailable, "start project edit", err)
	}
	defer tx.Rollback()
	var oldQuota int64
	var version time.Time
	err = tx.QueryRowContext(ctx, `SELECT monthly_credit_quota_milli,updated_at FROM projects WHERE id=$1 FOR NO KEY UPDATE`, projectID).
		Scan(&oldQuota, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return view, balance, domain.NewError(domain.CodeNotFound, "project not found")
	}
	if err != nil {
		return view, balance, domain.WrapError(domain.CodeDependencyUnavailable, "lock project", err)
	}
	if !version.Equal(input.ExpectedUpdatedAt) {
		return view, balance, staleResourceEdit()
	}
	if input.MonthlyCreditQuotaMilli != nil {
		err = usage.ChangeProjectBudgetTx(ctx, tx, actorID, projectID, input.QuotaMonth, oldQuota, *input.MonthlyCreditQuotaMilli, input.QuotaChangeReason)
		var appErr *domain.Error
		if errors.As(err, &appErr) {
			return view, balance, err
		}
		if err != nil {
			return view, balance, domain.WrapError(domain.CodeDependencyUnavailable, "update project budget", err)
		}
	}
	var quota int64
	err = tx.QueryRowContext(ctx, `
		UPDATE projects p SET name=COALESCE($2,name),
			description=CASE WHEN $3::text IS NULL THEN description ELSE NULLIF($3,'') END,
			status=COALESCE($4,status),monthly_credit_quota_milli=COALESCE($5,monthly_credit_quota_milli),
			updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond')
		WHERE p.id=$1 AND p.updated_at=$6
		RETURNING p.id,p.organization_id,p.name,p.description,p.status,p.monthly_credit_quota_milli,p.updated_at,
			EXISTS(SELECT 1 FROM active_project_mentors a WHERE a.project_id=p.id)
	`, projectID, edit.name, edit.description, edit.status, input.MonthlyCreditQuotaMilli, input.ExpectedUpdatedAt).
		Scan(&view.ID, &view.OrganizationID, &view.Name, &view.Description, &view.Status, &quota, &view.UpdatedAt, &view.HasMentor)
	if err != nil {
		return ProjectView{}, balance, resourceEditWriteError(err, "update project", "同一组织中已有该项目名称")
	}
	view.MonthlyCreditQuota = domain.FormatCredits(quota)
	if returnBudget {
		balance, err = usage.ProjectBalanceTx(ctx, tx, projectID, input.QuotaMonth)
		if err != nil {
			return ProjectView{}, balance, domain.WrapError(domain.CodeDependencyUnavailable, "read saved project budget", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return ProjectView{}, balance, domain.WrapError(domain.CodeDependencyUnavailable, "commit project edit", err)
	}
	return view, balance, nil
}
