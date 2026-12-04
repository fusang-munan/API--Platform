package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikeyaudit"
)

func (s *Service) WithdrawAPIKey(ctx context.Context, studentID, keyID uuid.UUID, reason string) error {
	reason, err := ValidateComment(string(apikeyaudit.ActionStudentWithdrawn), reason)
	if err != nil {
		return err
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "start API key withdrawal", err)
	}
	defer tx.Rollback()

	now := s.now().UTC()
	event := projectAccessAudit{studentID: studentID, actorID: studentID, subjectID: keyID, subjectType: "api_key",
		action: "withdrawn", to: domain.KeyRejected, reason: reason}
	err = tx.QueryRowContext(ctx, `WITH pending AS (
		SELECT id,project_id,status FROM api_keys WHERE id=$1 AND owner_user_id=$2
		AND status IN ('pending_mentor','pending_teacher') FOR UPDATE
	)
	UPDATE api_keys k SET status='rejected',updated_at=$3 FROM pending
	WHERE k.id=pending.id AND k.status=pending.status RETURNING pending.project_id,pending.status`,
		keyID, studentID, now).Scan(&event.projectID, &event.from)
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM api_keys WHERE id=$1 AND owner_user_id=$2)`,
			keyID, studentID).Scan(&exists); err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "query API key", err)
		}
		if !exists {
			return domain.NewError(domain.CodeNotFound, "API key not found")
		}
		return domain.NewError(domain.CodeInvalidTransition, "only a pending API key application can be withdrawn")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "withdraw API key application", err)
	}
	if err := writeStudentKeyAudit(ctx, tx, studentID, keyID, apikeyaudit.ActionStudentWithdrawn, reason, now); err != nil {
		return err
	}
	if err := event.write(ctx, tx); err != nil {
		return accessOperationError(err)
	}
	if err := tx.Commit(); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "commit API key withdrawal", err)
	}
	s.publishKeyStatus(ctx, studentID, keyID, "withdrawn", now)
	return nil
}

func (s *Service) ClaimAPIKey(ctx context.Context, studentID, keyID uuid.UUID) (ClaimView, error) {
	return s.issueStudentAPIKey(ctx, studentID, keyID, apikeyaudit.ActionStudentClaimed)
}

func (s *Service) RegenerateAPIKey(ctx context.Context, studentID, keyID uuid.UUID) (ClaimView, error) {
	return s.issueStudentAPIKey(ctx, studentID, keyID, apikeyaudit.ActionStudentRegenerated)
}

func (s *Service) issueStudentAPIKey(ctx context.Context, studentID, keyID uuid.UUID, action apikeyaudit.Action) (ClaimView, error) {
	tx, err := s.sqlDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ClaimView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start API key material update", err)
	}
	defer tx.Rollback()

	var projectID uuid.UUID
	var oldStatus string
	var version int64
	var claimedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT project_id,status,key_version,claimed_at
		FROM api_keys WHERE id=$1 AND owner_user_id=$2`, keyID, studentID).
		Scan(&projectID, &oldStatus, &version, &claimedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ClaimView{}, domain.NewError(domain.CodeNotFound, "API key not found")
	}
	if err != nil {
		return ClaimView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query API key material version", err)
	}

	status := oldStatus
	if action == apikeyaudit.ActionStudentClaimed {
		if claimedAt.Valid {
			return ClaimView{}, domain.NewError(domain.CodeKeyAlreadyClaimed, "API key has already been claimed")
		}
		if oldStatus != domain.KeyApproved {
			return ClaimView{}, domain.NewError(domain.CodeInvalidTransition, "API key is not approved")
		}
		status = domain.KeyActive
	} else if oldStatus != domain.KeyActive && oldStatus != domain.KeyInactive {
		return ClaimView{}, domain.NewError(domain.CodeNotFound, "API key not found")
	}

	// Lock the current access rows through commit. The Key itself remains
	// optimistic so two rotations that observed the same version cannot win.
	// Admission likewise locks the project before the student and Key.
	var eligible int
	err = tx.QueryRowContext(ctx, `SELECT 1 `+access.StudentProjectScope+
		` WHERE p.id=$1 AND u.id=$2 AND `+access.ActiveStudentProject+
		` FOR SHARE OF p,o,pm,sp,u`, projectID, studentID).Scan(&eligible)
	if errors.Is(err, sql.ErrNoRows) {
		return ClaimView{}, domain.NewError(domain.CodeInvalidTransition, "API key project access is inactive")
	}
	if err != nil {
		return ClaimView{}, domain.WrapError(domain.CodeDependencyUnavailable, "verify API key project access", err)
	}

	secret, prefix, hash, err := s.security.NewAPIKey()
	if err != nil {
		return ClaimView{}, domain.WrapError("INTERNAL_ERROR", "generate API key", err)
	}
	ciphertext, err := s.security.EncryptAPIKey(secret)
	if err != nil {
		return ClaimView{}, domain.WrapError("INTERNAL_ERROR", "encrypt API key", err)
	}
	now := s.now().UTC()
	if !claimedAt.Valid {
		claimedAt.Time = now
	}
	var updatedAt time.Time
	err = tx.QueryRowContext(ctx, `UPDATE api_keys SET status=$5,key_hash=$6,key_prefix=$7,key_ciphertext=$8,
		claimed_at=$9,key_version=key_version+1,updated_at=$10
		WHERE id=$1 AND owner_user_id=$2 AND status=$3 AND key_version=$4 RETURNING updated_at,claimed_at`,
		keyID, studentID, oldStatus, version, status, hash, prefix, ciphertext, claimedAt.Time, now).Scan(&updatedAt, &claimedAt.Time)
	if errors.Is(err, sql.ErrNoRows) {
		if action == apikeyaudit.ActionStudentClaimed {
			return ClaimView{}, domain.NewError(domain.CodeKeyAlreadyClaimed, "API key has already been claimed")
		}
		return ClaimView{}, domain.NewError(domain.CodeInvalidTransition, "API key changed concurrently; refresh and retry")
	}
	if err != nil {
		return ClaimView{}, domain.WrapError(domain.CodeDependencyUnavailable, "write API key material", err)
	}
	if err := writeStudentKeyAudit(ctx, tx, studentID, keyID, action, "", updatedAt); err != nil {
		return ClaimView{}, err
	}
	if err := tx.Commit(); err != nil {
		return ClaimView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit API key material update", err)
	}
	s.publishKeyStatus(ctx, studentID, keyID, status, updatedAt, string(action))
	return ClaimView{APIKey: secret, KeyPrefix: prefix, ClaimedAt: claimedAt.Time}, nil
}

func writeStudentKeyAudit(ctx context.Context, tx *sql.Tx, studentID, keyID uuid.UUID, action apikeyaudit.Action, comment string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO api_key_audits(id,api_key_id,actor_user_id,action,comment,created_at)
		VALUES($1,$2,$3,$4,NULLIF($5,''),$6)`, uuid.Must(uuid.NewV7()), keyID, studentID, action, comment, now); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "audit API key change", err)
	}
	return nil
}
