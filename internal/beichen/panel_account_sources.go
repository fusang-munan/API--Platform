package beichen

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

// ConfigurePanelFallback sets the startup bearer independently of the legacy
// per-Key group mapping.
func (s *Service) ConfigurePanelFallback(token string) {
	s.panelFallback = strings.TrimSpace(token)
}

func (s *Service) managedPanelAuthorization(ctx context.Context, provider uuid.UUID, fallback string) (authorization panelAuthorization, managed bool, resultErr error) {
	account, stored, err := s.loadStoredPanelAccount(ctx, provider)
	if err != nil {
		return panelAuthorization{}, true, err
	}
	defer func() {
		if !authorization.checkAccount {
			authorization.accountGeneration = account.generation
			authorization.checkAccount = s.db != nil && provider != uuid.Nil
		}
		captureWebsiteSession(ctx, authorization)
	}()
	if stored && panelAccountCleared(account) {
		if s.deliveredWebSessionConfigured() {
			return panelAuthorization{delivered: true}, false, nil
		}
		return panelAuthorization{}, true, errPanelAccountMissing
	}
	if s.localLogin != nil {
		authorization, err := s.localLoginAuthorization(ctx, "")
		return authorization, true, err
	}
	if stored {
		authorization, err := s.authorizeStoredPanelAccount(ctx, account)
		return authorization, true, err
	}
	if s.sharedPanelErr != nil {
		return panelAuthorization{}, true, s.sharedPanelErr
	}
	if s.sharedPanel != nil {
		if provider != uuid.Nil && provider != s.sharedPanel.provider {
			return panelAuthorization{}, true, invalid("本机北辰授权与当前供应商不匹配")
		}
		authorization, err := s.requestSharedPanelSession(ctx, "")
		return authorization, true, err
	}
	if fallback == "" {
		fallback = s.panelFallback
	}
	if fallback == "" {
		return panelAuthorization{}, false, nil
	}
	if !validPanelBearer(fallback) {
		return panelAuthorization{}, true, invalid("BEICHEN_PANEL_TOKEN 格式无效，请提供网页会话 Token")
	}
	if expiry := webBearerExpiry(fallback); expiry != nil && !s.now().Before(*expiry) {
		return panelAuthorization{}, true, errEnvironmentPanelToken
	}
	return panelAuthorization{bearer: fallback}, true, nil
}

var errEnvironmentPanelToken = errors.New("北辰网页 Token 已失效，请更新 BEICHEN_PANEL_TOKEN")

func readWithPanelAuthorization[T any](ctx context.Context, service *Service, provider uuid.UUID,
	authorization panelAuthorization, retry bool, read func(string) (T, error)) (T, error) {
	return readWithPanelSession(ctx, service, provider, authorization, retry, func(auth panelAuthorization) (T, error) {
		return read(auth.bearer)
	})
}

func readWithPanelSession[T any](ctx context.Context, service *Service, provider uuid.UUID,
	authorization panelAuthorization, retry bool, read func(panelAuthorization) (T, error)) (T, error) {
	doRead := read
	read = func(auth panelAuthorization) (T, error) {
		captureWebsiteSession(ctx, auth)
		return doRead(auth)
	}
	if authorization.delivered {
		return readWithCapturedPanelSession(ctx, service, retry, func(auth panelAuthorization) (T, error) {
			auth.delivered = true
			auth.accountGeneration, auth.checkAccount = authorization.accountGeneration, authorization.checkAccount
			return read(auth)
		})
	}
	value, err := read(authorization)
	if err == nil {
		return value, service.notePanelVerified(ctx, provider, authorization, !retry)
	}
	if !panelAuthFailed(err) {
		return value, err
	}
	rejected := err
	if authorization.checkAccount && len(authorization.tokenVersion) != 0 && !panelSessionExpired(err) {
		return value, errors.Join(err, service.markPanelTemporarilyUnavailable(ctx, provider, authorization, err))
	}
	if authorization.local {
		renewed, err := service.localLoginAuthorization(ctx, authorization.bearer)
		if err != nil {
			return value, errors.Join(err, rejected)
		}
		renewed.accountGeneration, renewed.checkAccount = authorization.accountGeneration, authorization.checkAccount
		value, err = read(renewed)
		if panelAuthFailed(err) {
			return value, localSessionError(err)
		}
		return value, err
	}
	if authorization.shared {
		renewed, err := service.requestSharedPanelSession(ctx, panelBearerDigest(authorization.bearer))
		if err != nil {
			return value, errors.Join(err, rejected)
		}
		if !retry || renewed.bearer == authorization.bearer {
			return value, errors.Join(errors.New("本次检测使用的北辰网页会话遭到拒绝，请查看学校服务器会话状态后重试"), rejected)
		}
		renewed.accountGeneration, renewed.checkAccount = authorization.accountGeneration, authorization.checkAccount
		return read(renewed)
	}
	if authorization.tokenVersion == nil {
		if !panelSessionExpired(err) {
			return value, err
		}
		return value, errEnvironmentPanelToken
	}
	if err := service.markPanelRejected(ctx, provider, authorization, false); err != nil {
		return value, errors.Join(err, rejected)
	}
	renewed, found, err := service.storedPanelAuthorization(ctx, provider)
	if err != nil {
		return value, errors.Join(err, rejected)
	}
	if !found {
		return value, errPanelAccountMissing
	}
	if !retry {
		return value, errors.Join(errors.New("北辰拒绝本次检查使用的 Token，网页会话已更新，请重新运行 check"), rejected)
	}
	value, err = read(renewed)
	if panelSessionExpired(err) {
		if recordErr := service.markPanelRejected(ctx, provider, renewed, true); recordErr != nil {
			return value, errors.Join(recordErr, err)
		}
		return value, errors.Join(errors.New("续期后北辰渠道页仍拒绝网页会话"), err)
	}
	if panelAuthFailed(err) {
		return value, errors.Join(err, service.markPanelTemporarilyUnavailable(ctx, provider, renewed, err))
	}
	if err == nil {
		err = service.notePanelVerified(ctx, provider, renewed, false)
	}
	return value, err
}

type websiteSessionVersion struct {
	account uuid.UUID
	token   []byte
	fenced  bool
}

type websiteSessionVersionKey struct{}

func captureWebsiteSession(ctx context.Context, auth panelAuthorization) {
	if version, ok := ctx.Value(websiteSessionVersionKey{}).(*websiteSessionVersion); ok {
		*version = websiteSessionVersion{account: auth.accountGeneration, token: auth.tokenVersion, fenced: auth.checkAccount}
	}
}

// The account lock also covers the first database login and clears while a
// delivered or environment session is doing a read.
func (s *Service) lockWebsiteSessionVersion(ctx context.Context, tx *sql.Tx, provider uuid.UUID, version websiteSessionVersion) (bool, func(), error) {
	if version.fenced {
		if err := lockPanelAccount(ctx, tx, provider); err != nil {
			return false, nil, err
		}
		var generation uuid.UUID
		var token []byte
		err := tx.QueryRowContext(ctx, `
SELECT session_generation,token_ciphertext FROM beichen_panel_accounts WHERE provider_id=$1`, provider).Scan(&generation, &token)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, nil, err
		}
		if generation != version.account || len(version.token) > capturedWebVersionSize && !bytes.Equal(token, version.token) {
			return false, nil, nil
		}
	}
	if len(version.token) == capturedWebVersionSize {
		account := s.webAccount
		if account == nil {
			return false, nil, nil
		}
		account.mu.Lock()
		return account.generation == binary.BigEndian.Uint64(version.token), account.mu.Unlock, nil
	}
	return true, nil, nil
}

func (s *Service) managedChannelQuote(ctx context.Context, access priceAccess, key string, group int64,
	info billingInfo, entries []catalog.ProviderEntry) (panelQuote, bool) {
	authorization, handled, err := s.managedPanelAuthorization(ctx, access.providerID, "")
	if err != nil {
		return panelQuote{groupID: group, err: err}, true
	}
	if !handled && !authorization.delivered {
		return panelQuote{}, false
	}
	read := func(token string) (panelQuote, error) {
		quote := s.fetchPanelQuote(ctx, token, key, group, access, info, entries)
		return quote, quote.err
	}
	if authorization.delivered {
		if err := s.checkLegacyPriceAccount(access, true); err != nil {
			return panelQuote{groupID: group, err: err}, true
		}
		read = func(token string) (panelQuote, error) {
			return readIdentifiedWebsiteKey(ctx, s, access, key, token, func(token string, identity listedKey) (panelQuote, error) {
				if identity.GroupID == 0 || group != 0 && group != identity.GroupID {
					return panelQuote{groupID: group}, errPanelGroupUnverified
				}
				quote := s.fetchPanelQuote(ctx, token, key, identity.GroupID, access, info, entries)
				return quote, quote.err
			})
		}
	}
	quote, err := readWithPanelAuthorization(ctx, s, access.providerID, authorization, true, read)
	quote.err = err
	return quote, true
}

// CheckPanelAccount reads channels/available once. It prepares a new password
// session if rejected and leaves the new directory check to the caller.
func (s *Service) CheckPanelAccount(ctx context.Context, provider uuid.UUID) (PanelCrawlSummary, error) {
	if s.db != nil {
		resolved, err := s.ResolvePanelProvider(ctx, provider)
		if err != nil {
			return PanelCrawlSummary{}, err
		}
		provider = resolved
	}
	authorization, handled, err := s.managedPanelAuthorization(ctx, provider, "")
	if err != nil {
		return PanelCrawlSummary{}, err
	}
	if !handled && !authorization.delivered {
		return PanelCrawlSummary{}, errPanelAccountMissing
	}
	crawl, err := readWithPanelAuthorization(ctx, s, provider, authorization, false, func(token string) (directoryCrawl, error) {
		return s.fetchWebsiteCrawl(ctx, token)
	})
	return crawl.panelSummary(), err
}

func (s *Service) CrawlPanelDirectory(ctx context.Context, provider uuid.UUID) (PanelCrawlSummary, error) {
	provider, err := s.ResolvePanelProvider(ctx, provider)
	if err != nil {
		return PanelCrawlSummary{}, err
	}
	summary, err := s.syncWebsiteDirectory(ctx, provider, true)
	if err != nil && !errors.Is(err, errWebsiteDirectoryPartial) {
		var appErr *domain.Error
		if errors.As(err, &appErr) {
			return PanelCrawlSummary{}, domain.NewError(appErr.Code, appErr.Message)
		}
		return PanelCrawlSummary{}, domain.NewError(domain.CodeDependencyUnavailable, err.Error())
	}
	return summary, nil
}
