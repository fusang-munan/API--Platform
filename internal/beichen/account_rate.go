package beichen

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
)

const (
	keyBillingRateSource           = "key_billing"
	groupRateSource                = "group_rate"
	websiteAccountRatesReadFailure = "官网账户倍率表读取失败"
	keyBillingDefaultRateMismatch  = "Key 账单默认倍率与官网分组不一致"
	keyBillingPeakMismatch         = "Key 账单高峰状态与官网分组不一致"
	keyBillingEffectiveMismatch    = "Key 账单生效倍率与官网分组默认倍率不一致"
)

var errWebsiteAccountRateUnverified = errors.New("北辰官网账户倍率未核实，分组倍率仅供参考")
var errAccountRateConflict = errors.New("北辰账户倍率证据冲突")

func accountRateUnverified(reason string) error {
	return fmt.Errorf("%w：%s", errWebsiteAccountRateUnverified, reason)
}

func accountRateConflict(reason string) error {
	return fmt.Errorf("%w：%w：%s", errWebsiteAccountRateUnverified, errAccountRateConflict, reason)
}

// A limited or deferred account-rate table read is not a usable fallback.
// The round keeps its previous success and waits for the upstream deadline.
func accountRateRoundFailure(err error) error {
	if err == nil {
		return nil
	}
	var status upstreamHTTPStatus
	if !errors.As(err, &status) {
		return nil
	}
	at := catalog.BeichenRetryAt(err)
	code := int(status)
	switch {
	case code == http.StatusPaymentRequired:
		return accountRateRoundDeadline(err, fmt.Sprintf("官网账户倍率表读取失败：budget_exhausted（HTTP %d）", code), at)
	case code == http.StatusTooManyRequests:
		return accountRateRoundDeadline(err, fmt.Sprintf("官网账户倍率表读取失败：rate_limited（HTTP %d）", code), at)
	case !at.IsZero():
		return accountRateRoundDeadline(err, fmt.Sprintf("官网账户倍率表读取失败（HTTP %d）", code), at)
	default:
		// An isolated table denial or outage still allows independently verified fallback.
		return nil
	}
}

func accountRateRoundDeadline(err error, reason string, at time.Time) error {
	failure := fmt.Errorf("%w：%w：%s", errWebsiteAccountRateUnverified, err, reason)
	return catalog.WithRetryDeadline(failure, at)
}

func accountRateReadFailed(reason string, err error) error {
	// Only a typed status code may reach last_error from the upstream error.
	var status upstreamHTTPStatus
	if errors.As(err, &status) {
		reason += fmt.Sprintf("（HTTP %d）", int(status))
	}
	return accountRateUnverified(reason)
}

func (group *WebsiteGroup) setKeyAccountRate(info billingInfo) {
	group.AccountRate = &info.Multiplier
	group.AccountRateSource = keyBillingRateSource
	group.AccountRateKeyID = info.APIKeyID
}

func setGroupAccountRate(group *directoryGroup, identity listedKey) bool {
	if group.ID != identity.GroupID || !validWebsiteGroupID(group.ID) || !validWebsiteGroupID(identity.ID) ||
		group.Subscription != "standard" || group.Rate == nil || websiteGroupRate(*group.Rate) == nil || group.PeakEnabled == nil ||
		*group.PeakEnabled ||
		keyBillingIdentityIssue(billingInfo{GroupRate: *group.Rate, PeakEnabled: group.PeakEnabled}, identity) != "" {
		return false
	}
	rate := *group.Rate
	group.AccountRate, group.AccountRateSource, group.AccountRateKeyID = &rate, groupRateSource, 0
	return true
}

// The caller has identified the live Key but has no verified account-table
// entry for its group.
func (s *Service) fetchVerifiedKeyAccountRate(ctx context.Context, credential uuid.UUID, key string,
	identity listedKey, group directoryGroup) (billingInfo, time.Time, error) {
	if group.ID != identity.GroupID || !validWebsiteGroupID(group.ID) || !validWebsiteGroupID(identity.ID) {
		return billingInfo{}, time.Time{}, accountRateUnverified("官网分组身份或默认倍率无法核对")
	}
	if group.Subscription != "standard" {
		return billingInfo{}, time.Time{}, accountRateUnverified("官网分组不是标准余额计费")
	}
	if group.PeakEnabled == nil || *group.PeakEnabled {
		return billingInfo{}, time.Time{}, accountRateUnverified("官网分组未确认关闭高峰计费")
	}
	if group.Rate == nil || websiteGroupRate(*group.Rate) == nil {
		return billingInfo{}, time.Time{}, accountRateUnverified("官网分组身份或默认倍率无法核对")
	}
	info, err := s.fetchKeyBillingInfo(ctx, key, identity.GroupID)
	if errors.Is(err, errKeyGroupNotAllowed) || keyBillingAuthFailure(err) {
		return billingInfo{}, time.Time{}, err
	}
	if err != nil {
		var readErr keyBillingReadError
		if errors.As(err, &readErr) {
			err = accountRateReadFailed("Key 账单读取失败", readErr.cause)
		} else {
			err = accountRateUnverified("Key 账单格式或生效倍率无效")
		}
		return billingInfo{}, time.Time{}, err
	}
	if reason := keyBillingIdentityIssue(info, identity); reason != "" {
		return billingInfo{}, time.Time{}, accountRateConflict(reason)
	}
	if info.GroupRate != "" && !samePanelRate(*group.Rate, info.GroupRate) {
		return billingInfo{}, time.Time{}, accountRateConflict(keyBillingDefaultRateMismatch)
	}
	if (info.PeakEnabled != nil && *info.PeakEnabled) || (info.AppliedPeak != "" && !samePanelRate(info.AppliedPeak, "1")) {
		return billingInfo{}, time.Time{}, accountRateConflict(keyBillingPeakMismatch)
	}
	if info.Multiplier != "" && ((info.UserRate != nil && !samePanelRate(*info.UserRate, info.Multiplier)) ||
		(info.ResolvedRate != "" && !samePanelRate(info.ResolvedRate, info.Multiplier))) {
		return billingInfo{}, time.Time{}, accountRateConflict("Key 账单的账户倍率与生效倍率不一致")
	}
	override := info.Multiplier != "" && !samePanelRate(*group.Rate, info.Multiplier)
	if override && (info.GroupRate == "" || billingPanelGroup(info) == 0 || info.APIKeyID == 0 || info.PeakEnabled == nil) {
		return billingInfo{}, time.Time{}, accountRateConflict(keyBillingEffectiveMismatch + "，缺少核实个人倍率的账单字段")
	}
	// Adopting the Key's rate still requires its independent group and ID.
	if billingPanelGroup(info) == 0 {
		return billingInfo{}, time.Time{}, accountRateUnverified("Key 账单缺少分组号（group_id 未提供或为 0）")
	}
	if info.APIKeyID == 0 {
		return billingInfo{}, time.Time{}, accountRateUnverified("Key 账单缺少 Key 编号（api_key_id 未提供或为 0）")
	}
	if info.Multiplier == "" {
		if info.GroupRate == "" {
			return billingInfo{}, time.Time{}, accountRateUnverified("Key 账单缺少分组默认倍率")
		}
		return billingInfo{}, time.Time{}, accountRateUnverified("Key 账单缺少生效倍率")
	}
	if info.PeakEnabled == nil {
		return billingInfo{}, time.Time{}, accountRateUnverified("Key 账单缺少高峰状态")
	}
	at, err := s.currentKeyBillingAt(ctx, info)
	if override && err != nil {
		if errors.Is(err, errKeyBillingSampleExpired) {
			return billingInfo{}, time.Time{}, accountRateConflict("个人倍率的 Key 账单采样时段已结束")
		}
		return billingInfo{}, time.Time{}, accountRateConflict("个人倍率的 Key 账单采样时间无法核对")
	}
	if errors.Is(err, errKeyBillingSampleExpired) {
		return billingInfo{}, time.Time{}, accountRateUnverified("Key 账单采样时段已结束")
	}
	if err != nil {
		return billingInfo{}, time.Time{}, accountRateUnverified("Key 账单采样时间无法核对")
	}
	// A fresh matching bill can clear its own contradiction. Adopting
	// key_billing still needs the independent usage check.
	err = s.confirmRecentKeyUsageRate(ctx, credential, identity, info.Multiplier, at)
	if err != nil && override {
		return billingInfo{}, time.Time{}, errors.Join(accountRateConflict(keyBillingEffectiveMismatch), err)
	}
	return info, at, err
}

func (s *Service) confirmRecentKeyUsageRate(ctx context.Context, credential uuid.UUID, identity listedKey,
	rate json.Number, at time.Time) error {
	today := at.In(beijing).Format(dayLayout)
	var raw []byte
	err := s.db.QueryRowContext(ctx, `
SELECT d.daily_usage FROM beichen_key_usage_days d
JOIN provider_credentials c ON c.id=d.credential_id AND d.key_digest=sha256(c.credential_ciphertext)
WHERE d.credential_id=$1 AND c.status='active' AND d.website_key_id=$2
  AND d.day=$3::text::date AND d.fetched_at BETWEEN $4 AND $5`,
		credential, identity.ID, today, at.Add(-keyUsageFreshness), at).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return accountRateUnverified("近 30 分钟用量读取失败")
	}
	const insufficientUsage = "近 30 分钟用量不足以核对"
	var day websiteDailyUsage
	if err != nil || json.Unmarshal(raw, &day) != nil || day.Date != today ||
		day.GroupID != identity.GroupID || day.Requests == nil || *day.Requests <= 0 {
		return accountRateUnverified(insufficientUsage)
	}
	observed := observedUsageMultiplier(day.usageCounters)
	if observed == nil {
		return accountRateUnverified(insufficientUsage)
	}
	if expected := exactDecimal(rate); expected == nil || observed.Cmp(expected) != 0 {
		return accountRateUnverified("近 30 分钟用量的实付与原价比值和 Key 账单倍率不一致")
	}
	return nil
}
