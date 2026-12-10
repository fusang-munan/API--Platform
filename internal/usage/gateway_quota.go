package usage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/beichensql"
)

const (
	StudentConcurrencyExceeded = "student_concurrency_exceeded"
	PendingReviewLimit         = "pending_review_limit"
	UnresolvedExposureLimit    = "unresolved_exposure_limit"
)

const gatewayModelGrantSQL = access.StudentProjectScope + `
JOIN api_keys k ON k.project_id=p.id AND k.owner_user_id=u.id
JOIN student_project_model_grants km ON km.project_id=k.project_id AND km.student_id=k.owner_user_id AND km.revoked_at IS NULL
JOIN models m ON m.id=km.model_id`

const activeModelAccessSQL = gatewayModelGrantSQL + `
WHERE k.id=$1 AND m.id=$2 AND k.status='active' AND m.status='active'
  AND m.credit_multiplier_milli>0
  AND ($3::bigint IS NULL OR k.key_version=$3) AND ($4::uuid IS NULL OR km.id=$4)
  AND ` + access.ActiveStudentProject

const activeKeyAccessSQL = access.StudentProjectScope + `
JOIN api_keys k ON k.project_id=p.id AND k.owner_user_id=u.id
WHERE k.id=$1 AND k.status='active' AND ($2::bigint IS NULL OR k.key_version=$2)
  AND ` + access.ActiveStudentProject

// Lock the project before the student and Key, as mentor actions do. Check the
// call limit in a later statement so it sees the dispatch holding the student.
const activeCallAccessSQL = activeModelAccessSQL + `
FOR SHARE OF p,o,pm,sp FOR NO KEY UPDATE OF u FOR SHARE OF k,km,m`

// GatewayModelAccess binds an admitted request to the presented Key version.
// For a socket, GrantID also pins the authorization for the selected model.
type GatewayModelAccess struct {
	KeyID, ModelID, GrantID uuid.UUID
	KeyVersion              int64
}

type GatewayKeyAccess struct {
	KeyID      uuid.UUID
	KeyVersion int64
}

func (s *Store) ReadGatewayKeyAccess(ctx context.Context, scope GatewayKeyAccess) error {
	var keyID uuid.UUID
	err := s.db.QueryRowContext(ctx, `SELECT k.id `+activeKeyAccessSQL,
		scope.KeyID, scope.KeyVersion).Scan(&keyID)
	return callAccessError(err)
}

func (s *Store) ReadGatewayModelAccess(ctx context.Context, scope GatewayModelAccess) (GatewayModelAccess, error) {
	err := s.db.QueryRowContext(ctx, `SELECT km.id `+activeModelAccessSQL,
		scope.KeyID, scope.ModelID, scope.KeyVersion, nullableUUID(scope.GrantID)).Scan(&scope.GrantID)
	return scope, callAccessError(err)
}

// ReadRecordedGatewayGrant distinguishes an unpublished school model from a
// missing or revoked grant. Only the error explanation uses this query.
func (s *Store) ReadRecordedGatewayGrant(ctx context.Context, scope GatewayKeyAccess, publicModelID string) (uuid.UUID, string, error) {
	if s == nil {
		return uuid.Nil, "", domain.NewError(domain.CodeNotFound, "gateway access store is unavailable")
	}
	var id uuid.UUID
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT m.id,m.status `+gatewayModelGrantSQL+`
		WHERE k.id=$1 AND m.model_id=$2 AND k.key_version=$3 AND k.status='active' AND `+access.ActiveStudentProject,
		scope.KeyID, publicModelID, scope.KeyVersion).Scan(&id, &status)
	return id, status, callAccessError(err)
}

const callDispatchStartedSQL = `c.sent_at IS NOT NULL OR c.beichen_dispatch_at IS NOT NULL OR EXISTS (
	SELECT 1 FROM gateway_call_attempts a WHERE a.call_id=c.id AND a.status='connecting'
) OR EXISTS (SELECT 1 FROM gateway_call_finalizations q WHERE q.call_id=c.id)`

func callAccessError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeNotFound, "active gateway access is unavailable")
	}
	return err
}

func studentCallLimit(name string, fallback int) int {
	limit, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || limit < 1 {
		return fallback
	}
	return limit
}

func pendingReserveCredits() int {
	return studentCallLimit("NEBULA_STUDENT_PENDING_RESERVE_CREDITS", 10)
}

func StudentConcurrencyLimit() int {
	return studentCallLimit("NEBULA_STUDENT_CONCURRENCY_LIMIT", 5)
}

func unresolvedExposureEnabled() bool {
	return strings.TrimSpace(os.Getenv("NEBULA_UNRESOLVED_EXPOSURE")) != "0"
}

func unresolvedCreditLimit() int {
	return studentCallLimit("NEBULA_STUDENT_UNRESOLVED_CREDIT_LIMIT", 1000)
}

func checkStudentCallLimits(ctx context.Context, tx *sql.Tx, studentID, ownCallID uuid.UUID, beichen bool) error {
	concurrency := StudentConcurrencyLimit()
	exposure := unresolvedExposureEnabled()
	reviewLimit := studentCallLimit("NEBULA_STUDENT_PENDING_REVIEW_LIMIT", 20)
	var concurrentFull, exposureFull bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM gateway_calls c WHERE c.user_id=$1 AND c.id<>$2
			AND c.billing_state='pending' AND (`+callDispatchStartedSQL+`) OFFSET $3),
		CASE WHEN NOT $6::boolean THEN EXISTS (
			SELECT 1 FROM gateway_calls c WHERE c.user_id=$1 AND c.beichen_state='pending_review' OFFSET $7)
		WHEN $8::boolean THEN (SELECT COALESCE(SUM(c.unresolved_credit_milli),0) + $4::bigint >= $5::bigint
			FROM gateway_calls c WHERE c.user_id=$1 AND c.beichen_state='pending_review')
		ELSE false END`, studentID, ownCallID, concurrency-1, pendingReserveCredits(), unresolvedCreditLimit(),
		exposure, reviewLimit-1, beichen).Scan(&concurrentFull, &exposureFull)
	if err != nil {
		return err
	}
	if concurrentFull {
		return &QuotaError{Code: StudentConcurrencyExceeded}
	}
	if exposureFull {
		if !exposure {
			return &QuotaError{Code: PendingReviewLimit}
		}
		return &QuotaError{Code: UnresolvedExposureLimit}
	}
	return nil
}

// StartAttempt takes an in-flight slot and saves the exact outgoing limit
// before any request bytes can be sent. A reservation alone takes no slot.
func (s *Store) StartAttempt(ctx context.Context, r Reservation, route CallRoute, quotaBudgetTokens int64) (uuid.UUID, error) {
	if !route.Beichen && r.MultiplierMilli <= 0 {
		return uuid.Nil, domain.NewError(domain.CodeModelNotReady, "model credit multiplier must be positive")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback()
	var confirmed interface{}
	if route.Beichen {
		quote, quoteErr := s.confirmBeichenQuote(ctx, tx, route)
		if quoteErr != nil {
			return uuid.Nil, quoteErr
		}
		if len(quote.raw) != 0 {
			confirmed = string(quote.raw)
		}
	}
	var studentID uuid.UUID
	if err = tx.QueryRowContext(ctx, `SELECT u.id `+activeCallAccessSQL,
		r.APIKeyID, r.ModelID, r.keyVersion, nullableUUID(r.modelGrantID)).Scan(&studentID); err != nil {
		return uuid.Nil, callAccessError(err)
	}
	if err = checkStudentCallLimits(ctx, tx, studentID, r.CallID, route.Beichen); err != nil {
		return uuid.Nil, err
	}
	id := uuid.Must(uuid.NewV7())
	result, err := tx.ExecContext(ctx, `WITH started AS (
		INSERT INTO gateway_call_attempts(id,call_id,provider_id,binding_id,provider_name,status,created_at)
		VALUES($1,$2,$3,$4,$5,'connecting',now()) RETURNING call_id
	)
	UPDATE gateway_calls SET provider_id=$3,binding_id=$4,provider_name=$5,
		provider_credential_id=$6,upstream_model_name=NULLIF($7,''),
		quota_budget_tokens=NULLIF($8::bigint,0),lease_expires_at=now()+interval '15 minutes',
		beichen_dispatch_quote=CASE WHEN $13::boolean THEN $12::jsonb ELSE NULL END
	WHERE id=(SELECT call_id FROM started) AND user_id=$9 AND api_key_id=$10 AND model_id=$11 AND billing_state='pending'`,
		id, r.CallID, route.ProviderID, route.BindingID, route.ProviderName, nullableUUID(route.CredentialID), route.UpstreamModelName,
		quotaBudgetTokens, studentID, r.APIKeyID, r.ModelID, confirmed, route.Beichen)
	if err := requireLedgerRow(result, err); err != nil {
		return uuid.Nil, err
	}
	if err := tx.Commit(); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// BeichenOutputPrice returns a confirmed, effective student price in yuan per
// million output tokens. Follow rates are upstream micro-units and manual
// rates are micro-credits, in the same proportions as the billing ledger.
func (s *Store) BeichenOutputPrice(ctx context.Context, route CallRoute) (string, error) {
	var price sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT
		trim_scale(CASE WHEN price.mode='manual' OR version.source IS DISTINCT FROM $4 THEN
			price.school_output * CASE WHEN price.mode='manual' THEN 0.00000001 ELSE 0.000001 END *
			CASE WHEN EXISTS (
				SELECT 1 FROM beichen_provision_channels school
				JOIN provider_credentials pc ON pc.id=school.credential_id
				WHERE school.credential_id=$1 AND pc.provider_id=$3
			) THEN 1.10 ELSE 1 END
		END)::text
		FROM (SELECT $1::uuid AS credential_id,$2::text AS model_id) k
		`+beichenCurrentPriceJoinsSQL+`
		WHERE ($5::boolean=false OR (e.revision=$6::timestamptz
		  AND e.group_id IS NOT DISTINCT FROM $7::bigint
		  AND snap.effective_at IS NOT DISTINCT FROM $8::timestamptz
		  AND price.upstream_version IS NOT DISTINCT FROM $9::bigint
		  AND `+beichensql.DispatchMultiplierVersionSQL+` IS NOT DISTINCT FROM $10::bigint
		  AND price.school_version IS NOT DISTINCT FROM $11::bigint))`,
		route.CredentialID, route.priceModel(), route.ProviderID, derivedPriceSource,
		!route.CredentialRevision.IsZero(), route.CredentialRevision, route.GroupID,
		route.PriceSnapshotAt, route.PriceUpstreamVersion, route.PriceMultiplierVersion, route.PriceSchoolVersion).
		Scan(&price)
	return price.String, err
}
