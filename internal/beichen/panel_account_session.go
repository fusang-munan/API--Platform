package beichen

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
)

// Each authorization retains the version of the encrypted bearer used for a
// request. A late 401 cannot invalidate a concurrently rotated session.
type panelAuthorization struct {
	bearer       string
	tokenVersion []byte
	verified     bool
	shared       bool
	local        bool
	delivered    bool
	checkAccount bool
	accountGeneration uuid.UUID
}

// A cleared login keeps an empty row so the previous environment token or an
// older saved session cannot resume. It is not a usable account, so callers
// must decide whether the deployment-delivered school session may still read.
var errPanelAccountCleared = fmt.Errorf("%w（网页登录已清除）", errPanelAccountMissing)

func (s *Service) storedPanelAuthorization(ctx context.Context, provider uuid.UUID) (panelAuthorization, bool, error) {
	account, found, err := s.loadStoredPanelAccount(ctx, provider)
	if err != nil || !found {
		return panelAuthorization{}, found, err
	}
	authorization, err := s.authorizeStoredPanelAccount(ctx, account)
	return authorization, true, err
}

func (s *Service) loadStoredPanelAccount(ctx context.Context, provider uuid.UUID) (panelAccount, bool, error) {
	if s.db == nil || provider == uuid.Nil {
		return panelAccount{}, false, nil
	}
	return readPanelAccount(ctx, s.db, provider)
}

func (s *Service) authorizeStoredPanelAccount(ctx context.Context, account panelAccount) (panelAuthorization, error) {
	if panelAccountCleared(account) {
		return panelAuthorization{}, errPanelAccountCleared
	}
	provider := account.provider
	if account.status != panelStateActive || account.hasExpired(s.now()) {
		updated, sessionErr, err := s.updatePanelSession(ctx, provider, false)
		if err != nil || sessionErr != nil {
			return panelAuthorization{}, errors.Join(err, sessionErr)
		}
		account = updated
	}
	bearer, err := s.decryptPanelSecret(provider, "token", account.token)
	if err != nil || !validPanelBearer(bearer) {
		return panelAuthorization{}, errPanelAccountCrypto
	}
	return panelAuthorization{bearer: bearer, tokenVersion: account.token, verified: account.lastVerifiedAt != nil,
		checkAccount: true, accountGeneration: account.generation}, nil
}

func panelAccountCleared(account panelAccount) bool {
	return account.status == panelStateNone && len(account.token) == 0 && len(account.password) == 0
}

func (s *Service) updatePanelSession(ctx context.Context, provider uuid.UUID, verify bool) (panelAccount, error, error) {
	var account panelAccount
	var sessionErr error
	err := s.withPanelAccountLock(ctx, provider, func(tx *sql.Tx) error {
		var err error
		account, _, err = readPanelAccount(ctx, tx, provider)
		if err != nil {
			return err
		}
		var changed bool
		changed, sessionErr = s.maintainPanelSession(ctx, &account, verify)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if changed {
			return s.savePanelAccount(ctx, tx, account, uuid.Nil)
		}
		return nil
	})
	return account, sessionErr, err
}

func (s *Service) maintainPanelSession(ctx context.Context, account *panelAccount, verify bool) (bool, error) {
	if account.status == panelStateNone {
		return false, errPanelAccountMissing
	}
	if len(account.token) == 0 && len(account.password) == 0 {
		return false, errors.New(account.lastError)
	}
	if account.mode == panelModeToken && (account.status == panelStateExpired || account.hasExpired(s.now())) {
		if account.status == panelStateExpired {
			return false, errPanelTokenExpired
		}
		account.fail(panelStateExpired, errPanelTokenExpired.Error())
		return true, errPanelTokenExpired
	}
	if !verify && account.nextAttempt != nil && s.now().Before(*account.nextAttempt) {
		return false, catalog.WithRetryDeadline(errors.New(account.lastError), *account.nextAttempt)
	}
	verify = verify || account.status == panelStateError && len(account.token) != 0 && !account.hasExpired(s.now())
	renewed := account.mode == panelModePassword && (len(account.token) == 0 || account.status == panelStateExpired || account.hasExpired(s.now()))
	if renewed {
		if err := s.renewPanelSession(ctx, account); err != nil {
			return true, s.deferPanelSession(account, err, panelRenewalMessage(err))
		}
	}
	if !verify {
		return renewed, nil
	}
	expiry, err := s.verifyPanelSession(ctx, *account)
	if panelSessionExpired(err) && account.mode == panelModePassword && !renewed {
		if err := s.renewPanelSession(ctx, account); err != nil {
			return true, s.deferPanelSession(account, err, panelRenewalMessage(err))
		}
		expiry, err = s.verifyPanelSession(ctx, *account)
	}
	if err != nil {
		if account.mode == panelModeToken && panelSessionExpired(err) {
			account.fail(panelStateExpired, errPanelTokenExpired.Error())
			return true, errPanelTokenExpired
		}
		message := "验证北辰网页会话失败，请稍后重试"
		if panelAuthFailed(err) {
			message = "北辰拒绝续期后的网页会话，请检查账号权限"
		} else if errors.Is(err, errPanelAccountCrypto) {
			message = errPanelAccountCrypto.Message
		}
		return true, s.deferPanelSession(account, err, message)
	}
	if expiry != nil {
		account.expiresAt = earliestPanelExpiry(account.expiresAt, *expiry)
	}
	account.verified(s.now())
	return true, nil
}

func panelSessionExpired(err error) bool {
	return errors.Is(err, errPanelLoginRequired) || errors.Is(err, upstreamHTTPStatus(http.StatusUnauthorized))
}

func (s *Service) deferPanelSession(account *panelAccount, cause error, message string) error {
	account.fail(panelStateError, message)
	at := s.now().UTC().Add(time.Minute * (1 << min(account.failureCount, 6)))
	if retryAt := catalog.BeichenRetryAt(cause); retryAt.After(at) {
		at = retryAt
	}
	account.nextAttempt = &at
	return catalog.WithRetryDeadline(errors.New(message), at)
}

func (s *Service) markPanelTemporarilyUnavailable(ctx context.Context, provider uuid.UUID, auth panelAuthorization, cause error) error {
	return s.withPanelAccountLock(ctx, provider, func(tx *sql.Tx) error {
		account, found, err := readPanelAccount(ctx, tx, provider)
		if err != nil || !found || account.generation != auth.accountGeneration || !bytes.Equal(account.token, auth.tokenVersion) {
			return err
		}
		s.deferPanelSession(&account, cause, "北辰暂未授权本次网页读取，后台会重试")
		return s.savePanelAccount(ctx, tx, account, uuid.Nil)
	})
}

func (s *Service) verifyPanelSession(ctx context.Context, account panelAccount) (*time.Time, error) {
	bearer, err := s.decryptPanelSecret(account.provider, "token", account.token)
	if err != nil || !validPanelBearer(bearer) {
		return nil, errPanelAccountCrypto
	}
	return s.verifyWebTokens(ctx, bearer)
}

func (s *Service) renewPanelSession(ctx context.Context, account *panelAccount) error {
	refresh, err := s.panelRefreshCredential(*account)
	if err != nil {
		return err
	}
	if refresh.Token != "" {
		tokens, err := s.refreshWebTokens(ctx, refresh)
		if err == nil {
			if tokens.Refresh == "" && tokens.Cookie == "" {
				tokens.Refresh, tokens.Cookie = refresh.Token, refresh.CookieName
			}
			return s.saveWebTokens(account, tokens)
		}
		if !panelSignInRejected(err) {
			return err
		}
	}
	email, err := s.decryptPanelSecret(account.provider, "email", account.email)
	if err != nil {
		return err
	}
	password, err := s.decryptPanelSecret(account.provider, "password", account.password)
	if err != nil {
		return err
	}
	tokens, err := s.signInPanelAccount(ctx, email, password)
	if err != nil {
		return err
	}
	return s.saveWebTokens(account, tokens)
}

func panelRenewalMessage(err error) string {
	if errors.Is(err, errPanelAccountCrypto) {
		return errPanelAccountCrypto.Message
	}
	return panelSignInMessage(err)
}

func (s *Service) markPanelRejected(ctx context.Context, provider uuid.UUID, authorization panelAuthorization, final bool) error {
	return s.withPanelAccountLock(ctx, provider, func(tx *sql.Tx) error {
		account, found, err := readPanelAccount(ctx, tx, provider)
		if err != nil || !found || account.generation != authorization.accountGeneration ||
			!bytes.Equal(account.token, authorization.tokenVersion) || account.status == panelStateExpired {
			return err
		}
		switch {
		case account.mode == panelModeToken:
			account.fail(panelStateExpired, errPanelTokenExpired.Error())
		case final:
			account.fail(panelStateError, "北辰拒绝续期后的网页会话，请检查账号权限")
		default:
			account.fail(panelStateExpired, "北辰拒绝当前网页会话，需续期")
		}
		return s.savePanelAccount(ctx, tx, account, uuid.Nil)
	})
}

func (s *Service) notePanelVerified(ctx context.Context, provider uuid.UUID, authorization panelAuthorization, force bool) error {
	if authorization.tokenVersion == nil || authorization.verified && !force {
		return nil
	}
	return s.withPanelAccountLock(ctx, provider, func(tx *sql.Tx) error {
		account, found, err := readPanelAccount(ctx, tx, provider)
		if err != nil || !found || account.generation != authorization.accountGeneration ||
			!bytes.Equal(authorization.tokenVersion, account.token) || account.status != panelStateActive {
			return err
		}
		account.verified(s.now())
		return s.savePanelAccount(ctx, tx, account, uuid.Nil)
	})
}
