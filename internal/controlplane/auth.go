package controlplane

import (
	"context"
	cryptorand "crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/cache"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/mentorprofile"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/user"
)

const (
	PurposeStudentRegistration = "student_registration"
	PurposeMentorRegistration  = "mentor_registration"
	PurposePasswordReset       = "password_reset"
	authRequestTimeout         = 3 * time.Second
)

var dummyPasswordHash = func() string {
	hash, _ := security.HashPassword("not-a-real-user-password")
	return hash
}()

type BootstrapAccount struct {
	Role     string
	Name     string
	Email    string
	Password string
}

type preparedBootstrapAccount struct {
	Name              string
	Email             string
	Password          string
	WithMentorProfile bool
}

func (s *Service) SendRegistrationCode(ctx context.Context, email, purpose string) (devCode string, err error) {
	if purpose != PurposeStudentRegistration {
		return "", domain.NewError(domain.CodeValidation, "invalid verification purpose")
	}
	normalized, err := NormalizeEmail(email)
	if err != nil {
		return "", err
	}
	var exists bool
	err = s.sqlDB.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM users WHERE email=$1 AND NOT (
			role='teacher' AND status='pending_invite'
			AND (teacher_invite_expires_at IS NULL OR teacher_invite_expires_at<=clock_timestamp())
		))`, normalized).Scan(&exists)
	if err != nil {
		return "", domain.WrapError(domain.CodeDependencyUnavailable, "query user", err)
	}
	if exists {
		return "", domain.NewError(domain.CodeEmailRegistered, "email is already registered")
	}
	code, err := s.sendCode(ctx, normalized, purpose)
	if err != nil {
		return "", err
	}
	if s.config.ExposeVerificationCodeInResponse {
		return code, nil
	}
	return "", nil
}

func (s *Service) ForgotPassword(ctx context.Context, email string) error {
	normalized, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	exists, err := s.db.User.Query().Where(user.EmailEQ(normalized), user.StatusNEQ(user.StatusDisabled)).Exist(ctx)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query user", err)
	}
	if !exists {
		return nil
	}
	_, err = s.sendCode(ctx, normalized, PurposePasswordReset)
	return err
}

func (s *Service) sendCode(ctx context.Context, email, purpose string) (string, error) {
	code, err := randomCode()
	if err != nil {
		return "", domain.WrapError("INTERNAL_ERROR", "generate verification code", err)
	}
	hash := s.security.HashAuthState(email + "|" + purpose + "|" + code)
	if err := s.cache.PutVerification(ctx, email, purpose, hash, s.config.VerificationTTL, s.config.SendCooldown); err != nil {
		if err == cache.ErrRateLimited {
			return "", domain.NewError(domain.CodeRateLimited, "verification code was sent recently")
		}
		return "", domain.WrapError(domain.CodeDependencyUnavailable, "store verification code", err)
	}
	subject := "Nebula verification code"
	body := fmt.Sprintf("Your Nebula verification code is %s. It expires in %d minutes.", code, int(s.config.VerificationTTL.Minutes()))
	if err := s.mailer.Send(ctx, email, subject, body); err != nil {
		_ = s.cache.DeleteVerification(ctx, email, purpose)
		return "", domain.WrapError(domain.CodeDependencyUnavailable, "send verification email", err)
	}
	return code, nil
}

func (s *Service) Register(ctx context.Context, role, name, email, password, code string) (UserView, error) {
	if role != string(user.RoleStudent) {
		return UserView{}, domain.NewError(domain.CodeValidation, "invalid registration role")
	}
	name, err := ValidateName(name, 64)
	if err != nil {
		return UserView{}, err
	}
	email, err = NormalizeEmail(email)
	if err != nil {
		return UserView{}, err
	}
	purpose := PurposeStudentRegistration
	passwordHash, err := security.HashPassword(password)
	if err != nil {
		return UserView{}, domain.NewError(domain.CodeValidation, err.Error())
	}
	hash := s.security.HashAuthState(email + "|" + purpose + "|" + strings.TrimSpace(code))
	// The email unique constraint makes a successful registration one-time.
	// Keep the code valid until its TTL so a rolled-back write is retryable.
	if err := s.verifyCode(ctx, email, purpose, hash, false); err != nil {
		return UserView{}, err
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start registration transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC()
	created := &ent.User{Name: name, Email: email, Role: user.RoleStudent, Status: user.StatusActive}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO users(id,name,email,password_hash,role,status,created_at,updated_at)
		VALUES ($1,$2,$3,$4,'student','active',$5,$5)
		ON CONFLICT (email) DO UPDATE SET
			name=EXCLUDED.name,password_hash=EXCLUDED.password_hash,role='student',status='active',
			teacher_invite_expires_at=NULL,auth_version=users.auth_version+1,
			updated_at=EXCLUDED.updated_at
		WHERE users.role='teacher' AND users.status='pending_invite'
		  AND (users.teacher_invite_expires_at IS NULL OR users.teacher_invite_expires_at<=clock_timestamp())
		RETURNING id,created_at`, uuid.Must(uuid.NewV7()), name, email, passwordHash, now).Scan(&created.ID, &created.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UserView{}, domain.NewError(domain.CodeEmailRegistered, "email is already registered")
	}
	if err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create user", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO student_profiles(id,user_id,created_at,updated_at) VALUES ($1,$2,$3,$3)
	`, uuid.Must(uuid.NewV7()), created.ID, now); err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create student profile", err)
	}
	if err := tx.Commit(); err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit registration", err)
	}
	return userViewWithIdentity(created, IdentityStudent), nil
}

func (s *Service) Login(ctx context.Context, email, password string) (LoginChallengeView, string, error) {
	normalized, err := NormalizeEmail(email)
	if err != nil {
		if auditErr := s.recordAuthAudit(ctx, authAudit{
			Event: "login", Outcome: "failed", FailureCode: domain.CodeInvalidCredentials,
		}); auditErr != nil {
			return LoginChallengeView{}, "", auditErr
		}
		return LoginChallengeView{}, "", domain.NewError(domain.CodeInvalidCredentials, "invalid email or password")
	}
	account, err := s.db.User.Query().Where(user.EmailEQ(normalized)).Only(ctx)
	if ent.IsNotFound(err) {
		_ = security.VerifyPassword(dummyPasswordHash, password)
		if auditErr := s.recordAuthAudit(ctx, authAudit{
			Event: "login", Outcome: "failed", Email: normalized, FailureCode: domain.CodeInvalidCredentials,
		}); auditErr != nil {
			return LoginChallengeView{}, "", auditErr
		}
		return LoginChallengeView{}, "", domain.NewError(domain.CodeInvalidCredentials, "invalid email or password")
	}
	if err != nil {
		return LoginChallengeView{}, "", domain.WrapError(domain.CodeDependencyUnavailable, "query user", err)
	}
	if !security.VerifyPassword(account.PasswordHash, password) {
		if auditErr := s.recordAuthAudit(ctx, authAudit{
			Event: "login", Outcome: "failed", UserID: account.ID, Email: normalized,
			FailureCode: domain.CodeInvalidCredentials,
		}); auditErr != nil {
			return LoginChallengeView{}, "", auditErr
		}
		return LoginChallengeView{}, "", domain.NewError(domain.CodeInvalidCredentials, "invalid email or password")
	}
	if account.Status != user.StatusActive {
		if auditErr := s.recordAuthAudit(ctx, authAudit{
			Event: "login", Outcome: "failed", UserID: account.ID, Email: normalized,
			FailureCode: domain.CodeAccountDisabled,
		}); auditErr != nil {
			return LoginChallengeView{}, "", auditErr
		}
		return LoginChallengeView{}, "", domain.NewError(domain.CodeAccountDisabled, "account is not active")
	}
	identities, err := listIdentities(ctx, s.db, account)
	if err != nil {
		return LoginChallengeView{}, "", err
	}
	if len(identities) == 0 {
		if auditErr := s.recordAuthAudit(ctx, authAudit{
			Event: "login", Outcome: "failed", UserID: account.ID, Email: normalized,
			FailureCode: domain.CodeAccountDisabled,
		}); auditErr != nil {
			return LoginChallengeView{}, "", auditErr
		}
		return LoginChallengeView{}, "", domain.NewError(domain.CodeAccountDisabled, "account is not active")
	}
	challengeToken, err := s.security.NewOpaqueToken("neb_lc_", 32)
	if err != nil {
		return LoginChallengeView{}, "", domain.WrapError("INTERNAL_ERROR", "generate login challenge", err)
	}
	hash := cache.HashKey(s.security.HashAuthState(challengeToken))
	cacheCtx, cancel := context.WithTimeout(ctx, authRequestTimeout)
	defer cancel()
	if err := s.cache.CreateLoginChallenge(cacheCtx, hash, cache.LoginChallenge{
		UserID: account.ID.String(), AuthVersion: &account.AuthVersion,
	}, 5*time.Minute); err != nil {
		return LoginChallengeView{}, "", domain.WrapError(domain.CodeDependencyUnavailable, "store login challenge", err)
	}
	if err := s.recordAuthAudit(ctx, authAudit{
		Event: "login", Outcome: "succeeded", UserID: account.ID, Email: normalized,
	}); err != nil {
		return LoginChallengeView{}, "", err
	}
	view := userView(account)
	view.Role = ""
	return LoginChallengeView{User: view, Identities: identities}, challengeToken, nil
}

func (s *Service) CreateSession(ctx context.Context, rawChallengeToken, identity string) (SessionView, error) {
	identity = strings.TrimSpace(identity)
	if identity == "" {
		return SessionView{}, domain.NewError(domain.CodeValidation, "identity is required")
	}
	if rawChallengeToken == "" {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "login challenge is required")
	}
	ctx, cancel := context.WithTimeout(ctx, authRequestTimeout)
	defer cancel()
	hash := cache.HashKey(s.security.HashAuthState(rawChallengeToken))
	challenge, err := s.cache.ConsumeLoginChallenge(ctx, hash)
	if errors.Is(err, cache.ErrSessionMissing) {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "login challenge is invalid or expired")
	}
	if err != nil {
		return SessionView{}, domain.WrapError(domain.CodeDependencyUnavailable, "read login challenge", err)
	}
	userID, err := uuid.Parse(challenge.UserID)
	if err != nil {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "login challenge is invalid or expired")
	}
	tx, account, err := s.lockSessionAccount(ctx, userID)
	if ent.IsNotFound(err) {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "login challenge is invalid or expired")
	}
	if err != nil {
		return SessionView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query user", err)
	}
	defer tx.Rollback()
	if challenge.AuthVersion == nil || *challenge.AuthVersion != account.AuthVersion {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "login challenge is invalid or expired")
	}
	return s.issueSession(ctx, tx.Client(), account, identity)
}

func (s *Service) Refresh(ctx context.Context, rawRefreshToken string) (SessionView, error) {
	if rawRefreshToken == "" {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "refresh token is required")
	}
	ctx, cancel := context.WithTimeout(ctx, authRequestTimeout)
	defer cancel()
	oldHash := cache.HashKey(s.security.HashAuthState(rawRefreshToken))
	session, err := s.cache.GetSession(ctx, oldHash, s.refreshRetention())
	if err != nil {
		return SessionView{}, refreshError(err)
	}
	userID, err := uuid.Parse(session.UserID)
	if err != nil {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "invalid refresh token")
	}
	tx, account, err := s.lockSessionAccount(ctx, userID)
	if ent.IsNotFound(err) {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "invalid refresh token")
	}
	if err != nil {
		return SessionView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query user", err)
	}
	defer tx.Rollback()
	if account.AuthVersion != session.AuthVersion || session.Identity == "" || session.FamilyID == "" {
		return SessionView{}, domain.NewError(domain.CodeAuthenticationRequired, "invalid refresh token")
	}
	view, err := s.prepareSession(ctx, tx.Client(), account, session.FamilyID, session.Identity)
	if err != nil {
		return SessionView{}, err
	}
	newHash := cache.HashKey(s.security.HashAuthState(view.RefreshToken))
	if err := s.cache.RotateSession(ctx, oldHash, newHash, s.config.RefreshTTL, s.refreshRetention()); err != nil {
		return SessionView{}, refreshError(err)
	}
	return view, nil
}

// Keep the password version fixed until the Redis write completes. The
// transaction only reads account state and is rolled back to release its lock.
func (s *Service) lockSessionAccount(ctx context.Context, userID uuid.UUID) (*ent.Tx, *ent.User, error) {
	tx, err := s.db.Tx(ctx)
	if err != nil {
		return nil, nil, err
	}
	account, err := tx.User.Query().Where(user.IDEQ(userID)).ForShare().Only(ctx)
	if err != nil {
		_ = tx.Rollback()
		return nil, nil, err
	}
	return tx, account, nil
}

func refreshError(err error) error {
	switch {
	case errors.Is(err, cache.ErrRefreshInProgress):
		return domain.NewError(domain.CodeRefreshInProgress, "refresh rotation is still in progress")
	case errors.Is(err, cache.ErrSessionMissing), errors.Is(err, cache.ErrSessionReused), errors.Is(err, cache.ErrSessionRevoked):
		return domain.NewError(domain.CodeAuthenticationRequired, "invalid refresh token")
	default:
		return domain.WrapError(domain.CodeDependencyUnavailable, "refresh session temporarily unavailable", err)
	}
}

func (s *Service) refreshRetention() time.Duration {
	return max(s.config.RefreshTTL, s.config.AccessTTL)
}

func (s *Service) CompleteRefresh(ctx context.Context, rawRefreshToken string) error {
	ctx, cancel := context.WithTimeout(ctx, authRequestTimeout)
	defer cancel()
	hash := cache.HashKey(s.security.HashAuthState(rawRefreshToken))
	if err := s.cache.CompleteRefresh(ctx, hash, s.refreshRetention()); err != nil {
		return refreshError(err)
	}
	return nil
}

func (s *Service) Logout(ctx context.Context, rawRefreshToken, accessFamily string) error {
	if rawRefreshToken == "" && accessFamily == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, authRequestTimeout)
	defer cancel()
	var err error
	if rawRefreshToken != "" {
		hash := cache.HashKey(s.security.HashAuthState(rawRefreshToken))
		err = s.cache.LogoutSession(ctx, hash, s.refreshRetention())
	} else {
		err = s.cache.RevokeSessionFamily(ctx, accessFamily, s.refreshRetention())
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "logout temporarily unavailable", err)
	}
	return nil
}

func (s *Service) ResetPassword(ctx context.Context, email, code, newPassword string) error {
	normalized, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	passwordHash, err := security.HashPassword(newPassword)
	if err != nil {
		return domain.NewError(domain.CodeValidation, err.Error())
	}
	hash := s.security.HashAuthState(normalized + "|" + PurposePasswordReset + "|" + strings.TrimSpace(code))
	account, err := s.db.User.Query().Where(user.EmailEQ(normalized)).Only(ctx)
	if ent.IsNotFound(err) {
		return domain.NewError(domain.CodeVerificationInvalid, "invalid or expired verification code")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query user", err)
	}
	if err := s.verifyCode(ctx, normalized, PurposePasswordReset, hash, true); err != nil {
		return err
	}
	// Password change and its audit commit together. Redis state loaded before
	// the change is inert because every protected request checks auth_version.
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "start password reset", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx,
		"UPDATE users SET password_hash=$1,auth_version=auth_version+1,updated_at=clock_timestamp() "+
			"WHERE id=$2 AND auth_version=$3",
		passwordHash, account.ID, account.AuthVersion)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "update password", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "verify password reset", err)
	}
	if updated != 1 {
		return domain.NewError(domain.CodeVerificationInvalid, "invalid or expired verification code")
	}
	if err := insertAuthAudit(ctx, tx, authAudit{
		Event: "password_reset", Outcome: "succeeded", UserID: account.ID, Email: normalized,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "commit password reset", err)
	}
	return nil
}

func (s *Service) currentAccount(ctx context.Context, userID uuid.UUID) (*ent.User, error) {
	account, err := s.db.User.Get(ctx, userID)
	if ent.IsNotFound(err) {
		return nil, domain.NewError(domain.CodeAuthenticationRequired, "user no longer exists")
	}
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query user", err)
	}
	return account, nil
}

func (s *Service) ValidateAccess(ctx context.Context, identity Identity, authVersion int64, familyID string) error {
	account, err := s.currentAccount(ctx, identity.UserID)
	if err != nil {
		return err
	}
	if account.AuthVersion != authVersion {
		return domain.NewError(domain.CodeAuthenticationRequired, "access token is no longer valid")
	}
	if err := s.validateSessionIdentity(ctx, account, identity.Role); err != nil {
		return err
	}
	if familyID != "" {
		cacheCtx, cancel := context.WithTimeout(ctx, authRequestTimeout)
		defer cancel()
		revoked, err := s.cache.SessionRevoked(cacheCtx, familyID)
		if err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "session verification temporarily unavailable", err)
		}
		if revoked {
			return domain.NewError(domain.CodeAuthenticationRequired, "access token is no longer valid")
		}
	}
	return nil
}

func (s *Service) Me(ctx context.Context, identity Identity) (MeView, error) {
	account, err := s.currentAccount(ctx, identity.UserID)
	if err != nil {
		return MeView{}, err
	}
	identities, err := sessionIdentities(ctx, s.db, account, identity.Role)
	if err != nil {
		return MeView{}, err
	}
	return MeView{User: userViewWithIdentity(account, identity.Role), Identity: identity.Role, Identities: identities}, nil
}

func (s *Service) InviteTeacher(ctx context.Context, inviter Identity, email, appOrigin string) error {
	normalized, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	token, err := s.security.NewOpaqueToken("neb_inv_", 32)
	if err != nil {
		return domain.WrapError("INTERNAL_ERROR", "generate teacher invitation", err)
	}
	pendingPassword, err := s.security.NewOpaqueToken("", 32)
	if err != nil {
		return domain.WrapError("INTERNAL_ERROR", "generate pending password", err)
	}
	passwordHash, err := security.HashPassword(pendingPassword)
	if err != nil {
		return domain.WrapError("INTERNAL_ERROR", "hash pending password", err)
	}
	var accountID uuid.UUID
	var version int64
	// The database generation changes before sending mail, so any older link
	// already loaded from Redis fails the activation condition as well.
	err = s.sqlDB.QueryRowContext(ctx, `
		INSERT INTO users(id,name,email,password_hash,role,status,auth_version,created_at,updated_at,teacher_invite_expires_at)
		VALUES ($1,'Pending Teacher',$2,$3,'teacher','pending_invite',1,clock_timestamp(),clock_timestamp(),
		        clock_timestamp()+$4::bigint*interval '1 microsecond')
		ON CONFLICT (email) DO UPDATE SET
			auth_version=users.auth_version+1,updated_at=clock_timestamp(),
			teacher_invite_expires_at=clock_timestamp()+$4::bigint*interval '1 microsecond'
		WHERE users.role='teacher' AND users.status='pending_invite'
		RETURNING id,auth_version
	`, uuid.Must(uuid.NewV7()), normalized, passwordHash, s.config.InvitationTTL.Microseconds()).Scan(&accountID, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NewError(domain.CodeEmailRegistered, "email is already registered")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "reserve teacher invitation", err)
	}
	hash := cache.HashKey(s.security.HashAuthState(token))
	if err := s.cache.PutInvitation(ctx, hash, cache.Invitation{
		Email: normalized, InviterID: inviter.UserID.String(), AccountID: accountID.String(), AuthVersion: version,
	}, s.config.InvitationTTL); err != nil {
		s.releaseTeacherInvitation(ctx, accountID, version, hash)
		return domain.WrapError(domain.CodeDependencyUnavailable, "store teacher invitation", err)
	}
	if appOrigin == "" {
		appOrigin = s.config.PublicAppURL
	}
	link := strings.TrimRight(appOrigin, "/") + "/activate-teacher#token=" + token
	body := "You were invited as a Nebula teacher. Activate the account at: " + link
	if err := s.mailer.Send(ctx, normalized, "Nebula teacher invitation", body); err != nil {
		s.releaseTeacherInvitation(ctx, accountID, version, hash)
		return domain.WrapError(domain.CodeDependencyUnavailable, "send teacher invitation", err)
	}
	return nil
}

func (s *Service) releaseTeacherInvitation(ctx context.Context, id uuid.UUID, version int64, hash string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), authRequestTimeout)
	defer cancel()
	// A failed earlier send must never release a newer invitation's lease.
	_, _ = s.sqlDB.ExecContext(ctx, `
		UPDATE users SET teacher_invite_expires_at=NULL
		WHERE id=$1 AND role='teacher' AND status='pending_invite' AND auth_version=$2
	`, id, version)
	_ = s.cache.DeleteInvitation(ctx, hash)
}

func (s *Service) ActivateTeacher(ctx context.Context, token, name, password string) (UserView, error) {
	name, err := ValidateName(name, 64)
	if err != nil {
		return UserView{}, err
	}
	hash := cache.HashKey(s.security.HashAuthState(strings.TrimSpace(token)))
	cacheCtx, cancel := context.WithTimeout(ctx, authRequestTimeout)
	invitation, err := s.cache.GetInvitation(cacheCtx, hash)
	cancel()
	if errors.Is(err, cache.ErrInvitationMissing) {
		return UserView{}, domain.NewError(domain.CodeInvitationInvalid, "invalid or expired invitation")
	}
	if err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "teacher invitation temporarily unavailable", err)
	}
	accountID, err := uuid.Parse(invitation.AccountID)
	if err != nil || invitation.AuthVersion < 1 {
		return UserView{}, domain.NewError(domain.CodeInvitationInvalid, "invalid or expired invitation")
	}
	passwordHash, err := security.HashPassword(password)
	if err != nil {
		return UserView{}, domain.NewError(domain.CodeValidation, err.Error())
	}
	account := &ent.User{ID: accountID, Name: name, Email: invitation.Email, Role: user.RoleTeacher, Status: user.StatusActive}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start teacher activation", err)
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx,
		"UPDATE users SET name=$3,password_hash=$4,status='active',auth_version=auth_version+1, "+
			"teacher_invite_expires_at=NULL,updated_at=clock_timestamp() "+
			"WHERE id=$1 AND email=$5 AND role='teacher' AND status='pending_invite' AND auth_version=$2 "+
			"AND teacher_invite_expires_at>clock_timestamp() RETURNING created_at",
		accountID, invitation.AuthVersion, name, passwordHash, invitation.Email).Scan(&account.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UserView{}, domain.NewError(domain.CodeInvitationInvalid, "invalid or expired invitation")
	}
	if err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "activate teacher", err)
	}
	if err := insertAuthAudit(ctx, tx, authAudit{
		Event: "teacher_activation", Outcome: "succeeded", UserID: accountID,
		Email: invitation.Email, Identity: IdentityTeacher,
	}); err != nil {
		return UserView{}, err
	}
	if err := tx.Commit(); err != nil {
		return UserView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit teacher activation", err)
	}
	cacheCtx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	_ = s.cache.DeleteInvitation(cacheCtx, hash)
	return userView(account), nil
}

func (s *Service) BootstrapTeacher(ctx context.Context, name, email, password string) error {
	if name == "" && email == "" && password == "" {
		return nil
	}
	exists, err := s.db.User.Query().Where(user.RoleEQ(user.RoleTeacher)).Exist(ctx)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query bootstrap teacher", err)
	}
	if exists {
		return nil
	}
	name, err = ValidateName(name, 64)
	if err != nil {
		return err
	}
	email, err = NormalizeEmail(email)
	if err != nil {
		return err
	}
	passwordHash, err := security.HashPassword(password)
	if err != nil {
		return domain.NewError(domain.CodeValidation, err.Error())
	}
	_, err = s.db.User.Create().
		SetName(name).
		SetEmail(email).
		SetPasswordHash(passwordHash).
		SetRole(user.RoleTeacher).
		SetStatus(user.StatusActive).
		Save(ctx)
	if ent.IsConstraintError(err) {
		return domain.NewError(domain.CodeEmailRegistered, "bootstrap teacher email already exists")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "create bootstrap teacher", err)
	}
	return nil
}

func (s *Service) BootstrapTestAccounts(ctx context.Context, accounts []BootstrapAccount) error {
	for _, input := range accounts {
		account, err := prepareBootstrapAccount(input)
		if err != nil {
			return err
		}
		existing, err := s.db.User.Query().Where(user.EmailEQ(account.Email)).Only(ctx)
		if err == nil {
			if err := validateExistingBootstrapAccount(existing, account.WithMentorProfile); err != nil {
				return err
			}
			continue
		}
		if !ent.IsNotFound(err) {
			return domain.WrapError(domain.CodeDependencyUnavailable, "query bootstrap test account", err)
		}
		passwordHash, err := security.HashPassword(account.Password)
		if err != nil {
			return domain.NewError(domain.CodeValidation, err.Error())
		}
		tx, err := s.db.Tx(ctx)
		if err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "start bootstrap test account transaction", err)
		}
		defer func() { _ = tx.Rollback() }()
		created, err := tx.User.Create().
			SetName(account.Name).
			SetEmail(account.Email).
			SetPasswordHash(passwordHash).
			SetRole(user.RoleStudent).
			SetStatus(user.StatusActive).
			Save(ctx)
		if ent.IsConstraintError(err) {
			existing, queryErr := s.db.User.Query().Where(user.EmailEQ(account.Email)).Only(ctx)
			if queryErr != nil {
				return domain.WrapError(domain.CodeDependencyUnavailable, "query concurrent bootstrap test account", queryErr)
			}
			if err := validateExistingBootstrapAccount(existing, account.WithMentorProfile); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "create bootstrap test account", err)
		}
		if _, err := tx.StudentProfile.Create().SetUserID(created.ID).Save(ctx); err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "create bootstrap student profile", err)
		}
		if account.WithMentorProfile {
			now := s.now().UTC()
			if _, err := tx.MentorProfile.Create().
				SetUserID(created.ID).
				SetStatus(mentorprofile.StatusActive).
				SetGrantedAt(now).
				Save(ctx); err != nil {
				return domain.WrapError(domain.CodeDependencyUnavailable, "create bootstrap mentor profile", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "commit bootstrap test account", err)
		}
	}
	return nil
}

func prepareBootstrapAccount(input BootstrapAccount) (preparedBootstrapAccount, error) {
	var withMentorProfile bool
	switch input.Role {
	case string(user.RoleStudent):
		withMentorProfile = false
	case string(user.RoleMentor):
		withMentorProfile = true
	default:
		return preparedBootstrapAccount{}, domain.NewError(domain.CodeValidation, "invalid bootstrap account role")
	}
	name, err := ValidateName(input.Name, 64)
	if err != nil {
		return preparedBootstrapAccount{}, err
	}
	email, err := NormalizeEmail(input.Email)
	if err != nil {
		return preparedBootstrapAccount{}, err
	}
	return preparedBootstrapAccount{
		Name: name, Email: email, Password: input.Password, WithMentorProfile: withMentorProfile,
	}, nil
}

func validateExistingBootstrapAccount(account *ent.User, withMentorProfile bool) error {
	if account.Role == user.RoleTeacher {
		return domain.NewError(domain.CodeValidation, "bootstrap account role conflicts with existing user")
	}
	if account.Role != user.RoleStudent && account.Role != user.RoleMentor {
		return domain.NewError(domain.CodeValidation, "bootstrap account role conflicts with existing user")
	}
	_ = withMentorProfile
	return nil
}

func (s *Service) issueSession(ctx context.Context, db *ent.Client, account *ent.User, identity string) (SessionView, error) {
	familyID := uuid.Must(uuid.NewV7()).String()
	view, err := s.prepareSession(ctx, db, account, familyID, identity)
	if err != nil {
		return SessionView{}, err
	}
	hash := cache.HashKey(s.security.HashAuthState(view.RefreshToken))
	if err := s.cache.CreateSession(ctx, hash, cache.Session{
		UserID: account.ID.String(), FamilyID: familyID, Identity: identity, AuthVersion: account.AuthVersion,
	}, s.config.RefreshTTL); err != nil {
		return SessionView{}, domain.WrapError(domain.CodeDependencyUnavailable, "store refresh session", err)
	}
	return view, nil
}

func (s *Service) prepareSession(ctx context.Context, db *ent.Client, account *ent.User, familyID, identity string) (SessionView, error) {
	identities, err := sessionIdentities(ctx, db, account, identity)
	if err != nil {
		return SessionView{}, err
	}
	refreshToken, err := s.security.NewOpaqueToken("neb_rt_", 32)
	if err != nil {
		return SessionView{}, domain.WrapError("INTERNAL_ERROR", "generate refresh token", err)
	}
	access, expiresAt, err := s.security.IssueSessionAccessToken(account.ID, identity, familyID, account.AuthVersion)
	if err != nil {
		return SessionView{}, domain.WrapError("INTERNAL_ERROR", "issue access token", err)
	}
	return SessionView{
		AccessToken: access, TokenType: "Bearer",
		ExpiresIn:    int64(time.Until(expiresAt).Seconds()),
		RefreshToken: refreshToken, Identity: identity,
		User: userViewWithIdentity(account, identity), Identities: identities,
	}, nil
}

func (s *Service) verifyCode(ctx context.Context, email, purpose string, hash []byte, consume bool) error {
	ctx, cancel := context.WithTimeout(ctx, authRequestTimeout)
	defer cancel()
	err := s.cache.VerifyCode(ctx, email, purpose, hash, s.config.MaxAttempts, s.config.Lockout, consume)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cache.ErrVerificationLocked):
		return domain.NewError(domain.CodeVerificationLocked, "verification attempts are locked")
	case errors.Is(err, cache.ErrVerificationMissing):
		return domain.NewError(domain.CodeVerificationExpired, "verification code expired")
	case errors.Is(err, cache.ErrVerificationInvalid):
		return domain.NewError(domain.CodeVerificationInvalid, "invalid verification code")
	default:
		return domain.WrapError(domain.CodeDependencyUnavailable, "verify code", err)
	}
}

func randomCode() (string, error) {
	value, err := cryptorand.Int(cryptorand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", value.Int64()), nil
}
