package usage

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

type mentorScopeQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// An explicit project filter is an authorization request, not a hint that may
// degrade into an empty list. Keep the in-scope query condition as well so a
// concurrent assignment change cannot expose data after this check.
func requireMentorProject(ctx context.Context, queryer mentorScopeQueryer, mentorID uuid.UUID, projectID *uuid.UUID) error {
	if projectID == nil {
		return nil
	}
	var allowed bool
	if err := queryer.QueryRowContext(ctx,
		`SELECT `+access.ProjectMentorScope("$1", "$2"), *projectID, mentorID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return domain.NewError(domain.CodeForbidden, "mentor is not assigned to this project")
	}
	return nil
}
