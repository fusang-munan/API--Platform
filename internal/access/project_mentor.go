package access

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

// ProjectMentorScope accepts only SQL column names or bind placeholders
// supplied by the caller, never request values.
func ProjectMentorScope(project, actor string) string {
	return `EXISTS (SELECT 1 FROM active_project_mentors am WHERE am.project_id=` + project + ` AND am.user_id=` + actor + `)`
}

func HasProjectMentor(ctx context.Context, db *sql.DB, projectID, actorID uuid.UUID) (bool, error) {
	var allowed bool
	err := db.QueryRowContext(ctx, `SELECT `+ProjectMentorScope("$1", "$2"), projectID, actorID).Scan(&allowed)
	return allowed, err
}

// LockProjectMentor holds the assignment, organization membership, and account
// and profile rows for the duration of an authorized write.
func LockProjectMentor(ctx context.Context, tx *sql.Tx, projectID, actorID uuid.UUID) (bool, error) {
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT true FROM active_project_mentors WHERE project_id=$1 AND user_id=$2 FOR SHARE`, projectID, actorID).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return allowed, err
}
