package controlplane

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type authAudit struct {
	Event       string
	Outcome     string
	UserID      uuid.UUID
	Email       string
	Identity    string
	FailureCode string
}

func (s *Service) recordAuthAudit(ctx context.Context, audit authAudit) error {
	return insertAuthAudit(ctx, s.sqlDB, audit)
}

type authAuditExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertAuthAudit(ctx context.Context, database authAuditExecer, audit authAudit) error {
	var userID any
	if audit.UserID != uuid.Nil {
		userID = audit.UserID
	}
	var email, identity, failureCode any
	if audit.Email != "" {
		email = audit.Email
	}
	if audit.Identity != "" {
		identity = audit.Identity
	}
	if audit.FailureCode != "" {
		failureCode = audit.FailureCode
	}
	_, err := database.ExecContext(ctx,
		"INSERT INTO auth_audits(id,event,outcome,user_id,email,identity,failure_code,request_id) "+
			"VALUES($1,$2,$3,$4,$5,$6,$7,$8)",
		uuid.Must(uuid.NewV7()), audit.Event, audit.Outcome, userID, email, identity, failureCode,
		nullableAuthRequestID(usage.RequestID(ctx)))
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "record authentication audit", err)
	}
	return nil
}

func nullableAuthRequestID(value string) any {
	if value == "" {
		return nil
	}
	return value
}
