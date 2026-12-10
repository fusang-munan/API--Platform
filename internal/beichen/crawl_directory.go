package beichen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type CrawlRun struct {
	StartedAt           time.Time                 `json:"started_at"`
	DurationMS          int64                     `json:"duration_ms"`
	PlatformCount       int                       `json:"platform_count"`
	GroupCount          int                       `json:"group_count"`
	ModelCount          int                       `json:"model_count"`
	ExpectedModelCount  int                       `json:"expected_model_count"`
	Failures            []CrawlFailure            `json:"failures"`
	KeyModelComparisons []CrawlKeyModelComparison `json:"key_model_comparisons,omitempty"`
	KeyModelError       string                    `json:"key_model_error,omitempty"`
	AccountRateError    string                    `json:"account_rate_error,omitempty"`
}

type CrawlFailure struct {
	ChannelID          int64  `json:"channel_id,omitempty"`
	Channel            string `json:"channel,omitempty"`
	Platform           string `json:"platform,omitempty"`
	GroupID            int64  `json:"group_id,omitempty"`
	Path               string `json:"path"`
	Reason             string `json:"reason"`
	Retained           bool   `json:"retained,omitempty"`
	Scope              string `json:"scope,omitempty"`
	SnapshotHash       string `json:"snapshot_hash,omitempty"`
	ConfirmationRounds int    `json:"confirmation_rounds,omitempty"`
}

func (run CrawlRun) panelSummary() PanelCrawlSummary {
	var startedAt *time.Time
	if !run.StartedAt.IsZero() {
		startedAt = &run.StartedAt
	}
	count := len(run.Failures)
	return PanelCrawlSummary{LastRunAt: startedAt, Platforms: &run.PlatformCount, Models: &run.ModelCount,
		Failures: &count, FailureDetails: run.Failures}
}

type directoryCrawl struct {
	CrawlRun
	platforms            []directoryPlatform
	rawResponse          []byte
	membershipComplete   bool
	accountRatesVerified bool
}

func (crawl *directoryCrawl) addFailure(path string, section directoryPlatform, reason string) {
	crawl.Failures = append(crawl.Failures, CrawlFailure{
		ChannelID: section.ChannelID, Channel: section.Channel, Platform: section.Platform, Path: path, Reason: reason,
	})
}

func failedDirectoryCrawl(err error) (directoryCrawl, error) {
	var crawl directoryCrawl
	crawl.addFailure("response", directoryPlatform{}, err.Error())
	return crawl, err
}

func decodeWebsiteDirectory(body []byte, observedAt time.Time) (directoryCrawl, error) {
	rawResponse := body
	body = bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	data := body
	if len(body) == 0 || body[0] != '[' {
		var err error
		data, err = panelData(body)
		if err != nil {
			return failedDirectoryCrawl(err)
		}
	}
	var channels []json.RawMessage
	if json.Unmarshal(data, &channels) != nil || channels == nil {
		return failedDirectoryCrawl(errors.New("北辰官网响应的 data 不是渠道数组"))
	}

	crawl := directoryCrawl{CrawlRun: CrawlRun{Failures: []CrawlFailure{}}, rawResponse: rawResponse, membershipComplete: true}
	sourceNames := map[string]struct{}{}
	for i, raw := range channels {
		var channel struct {
			ID        int64             `json:"id"`
			Name      string            `json:"name"`
			Status    string            `json:"status"`
			Platforms []json.RawMessage `json:"platforms"`
		}
		err := json.Unmarshal(raw, &channel)
		section := directoryPlatform{
			ChannelID: channel.ID, Channel: strings.TrimSpace(channel.Name), ChannelStatus: channel.Status, ObservedAt: observedAt,
		}
		channelPath := fmt.Sprintf("data[%d]", i)
		if err != nil || channel.Platforms == nil {
			crawl.addFailure(channelPath, section, "渠道资料无效或缺少 platforms 数组")
			crawl.membershipComplete = false
		}
		for j, rawPlatform := range channel.Platforms {
			path := fmt.Sprintf("%s.platforms[%d]", channelPath, j)
			platform, sourceModels, problems, readable := decodeDirectoryPlatform(rawPlatform, section)
			for _, name := range sourceModels {
				sourceNames[name] = struct{}{}
			}
			if len(problems.messages) != 0 {
				crawl.addFailure(path, platform, strings.Join(problems.messages, "，"))
			}
			crawl.membershipComplete = crawl.membershipComplete && !problems.membershipIncomplete
			if readable {
				platform.Scope = directoryScope(platform, i)
				platform.Incomplete = problems.membershipIncomplete
				platform.MembershipIncomplete = problems.membershipIncomplete
				crawl.platforms = append(crawl.platforms, platform)
			}
		}
	}
	crawl.countModelsAndGroups()
	crawl.ExpectedModelCount = len(sourceNames)
	if crawl.ModelCount == 0 {
		if len(crawl.Failures) == 0 {
			crawl.addFailure("response", directoryPlatform{}, errWebsiteDirectoryEmpty.Error())
		}
		return crawl, errWebsiteDirectoryEmpty
	}
	if crawl.ExpectedModelCount != crawl.ModelCount {
		crawl.membershipComplete = false
		if len(crawl.Failures) == 0 {
			crawl.addFailure("response", directoryPlatform{}, "报告模型数与响应中去重后的模型数不一致")
		}
	}
	if len(crawl.Failures) != 0 {
		return crawl, errWebsiteDirectoryPartial
	}
	return crawl, nil
}

type websiteModelLists struct {
	Supported json.RawMessage `json:"supported_models"`
	Models    json.RawMessage `json:"models"`
}

type directoryProblems struct {
	messages             []string
	membershipIncomplete bool
}

func (p *directoryProblems) add(message string) {
	p.messages = append(p.messages, message)
	p.membershipIncomplete = true
}

func decodeDirectoryPlatform(raw json.RawMessage, section directoryPlatform) (directoryPlatform, []string, directoryProblems, bool) {
	var input struct {
		websiteModelLists
		Platform string          `json:"platform"`
		Groups   json.RawMessage `json:"groups"`
	}
	err := json.Unmarshal(raw, &input)
	var problems directoryProblems
	var sourceNames []string
	platform := strings.TrimSpace(input.Platform)
	hasPlatform := err == nil && validModel(platform)
	if hasPlatform {
		section.Platform = platform
	} else {
		problems.add("platform 名称缺失或格式无效")
	}
	section.Groups = []directoryGroup{}
	section.Models = []directoryModel{}
	hasModels := readDirectoryModels(&section, input.websiteModelLists, 0, "", &sourceNames, &problems)
	var groups []json.RawMessage
	if len(input.Groups) != 0 && json.Unmarshal(input.Groups, &groups) != nil {
		problems.add("groups 不是分组数组")
	}
	for i, item := range groups {
		var group struct {
			directoryGroup
			websiteModelLists
		}
		if json.Unmarshal(item, &group) != nil || group.ID < 0 || group.ID > 9007199254740991 ||
			(group.ID == 0 && strings.TrimSpace(group.Name) == "") {
			problems.add(fmt.Sprintf("groups[%d] 分组资料无效", i))
			continue
		}
		group.AccountRate, group.AccountRateSource, group.AccountRateKeyID = nil, "", 0
		at := section.ObservedAt
		group.ObservedAt = &at
		if group.ID > 0 {
			group.OwnModels = readDirectoryModels(&section, group.websiteModelLists, group.ID,
				fmt.Sprintf("groups[%d].", i), &sourceNames, &problems)
			hasModels = hasModels || group.OwnModels
		}
		section.Groups = append(section.Groups, group.directoryGroup)
	}
	section.Models = slices.DeleteFunc(section.Models, func(model directoryModel) bool {
		if model.GroupID == 0 || namesGroup(section.Groups, model.GroupID) {
			return false
		}
		problems.add("模型的 group_id 未在本平台的 groups 中登记")
		return true
	})
	if !hasModels {
		problems.add("没有可读取的 models 或 supported_models 数组")
	}
	return section, sourceNames, problems, hasPlatform && hasModels
}

func readDirectoryModels(section *directoryPlatform, input websiteModelLists, groupID int64, prefix string,
	sourceNames *[]string, problems *directoryProblems) bool {
	hasModelList := false
	for _, list := range []struct {
		name string
		raw  json.RawMessage
	}{{"supported_models", input.Supported}, {"models", input.Models}} {
		if websiteMissing(list.raw) {
			continue
		}
		var rows []json.RawMessage
		if json.Unmarshal(list.raw, &rows) != nil {
			problems.add(prefix + list.name + " 不是模型数组")
			continue
		}
		hasModelList = true
		for i, item := range rows {
			path := fmt.Sprintf("%s%s[%d]", prefix, list.name, i)
			model, membershipIssue, protocolIssue := decodeDirectoryModel(item, section.ObservedAt)
			if model.Name != "" {
				*sourceNames = append(*sourceNames, model.Name)
			}
			if membershipIssue != "" {
				problems.add(path + " " + membershipIssue)
				continue
			}
			if groupID != 0 && model.GroupID != 0 && model.GroupID != groupID {
				problems.add(path + " 的 group_id 与所属分组冲突")
				continue
			}
			if groupID != 0 {
				model.GroupID = groupID
			}
			section.Models = append(section.Models, model)
			if protocolIssue {
				problems.messages = append(problems.messages, fmt.Sprintf("%s（%s）supported_protocols 格式无效", path, model.Name))
			}
			if model.priceBlocker == crawlPriceInvalid {
				problems.messages = append(problems.messages, fmt.Sprintf("%s（%s）pricing 报价格式无效", path, model.Name))
			}
		}
	}
	return hasModelList
}

const crawlPriceInvalid = "price_conditions_invalid"

func decodeDirectoryModel(raw json.RawMessage, at time.Time) (model directoryModel, membershipIssue string, protocolIssue bool) {
	var input struct {
		Name      json.RawMessage `json:"name"`
		ID        json.RawMessage `json:"id"`
		Platform  json.RawMessage `json:"platform"`
		GroupID   json.RawMessage `json:"group_id"`
		Protocols json.RawMessage `json:"supported_protocols"`
		Pricing   json.RawMessage `json:"pricing"`
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return model, "模型资料格式无效", false
	}
	switch raw[0] {
	case '"':
		input.Name = raw
	case '{':
		if json.Unmarshal(raw, &input) != nil {
			return model, "模型资料格式无效", false
		}
	default:
		return model, "模型资料格式无效", false
	}
	var name string
	if len(input.Name) != 0 && json.Unmarshal(input.Name, &name) != nil {
		return model, "模型名称格式无效", false
	}
	if strings.TrimSpace(name) == "" && len(input.ID) != 0 && json.Unmarshal(input.ID, &name) != nil {
		return model, "模型 ID 格式无效", false
	}
	model.Name = strings.TrimSpace(name)
	if !validModel(model.Name) {
		return model, "缺少有效模型名称", false
	}
	if len(input.Platform) != 0 && json.Unmarshal(input.Platform, &model.Platform) != nil {
		return model, "platform 格式无效", false
	}
	if !websiteMissing(input.GroupID) {
		var number json.Number
		if json.Unmarshal(input.GroupID, &number) != nil {
			return model, "group_id 格式无效", false
		}
		groupID, err := number.Int64()
		if err != nil || groupID < 0 || groupID > 9007199254740991 {
			return model, "group_id 格式无效", false
		}
		model.GroupID = groupID
	}
	if protocolsRaw := bytes.TrimSpace(input.Protocols); len(protocolsRaw) != 0 && !bytes.Equal(protocolsRaw, []byte("null")) {
		protocolIssue = json.Unmarshal(protocolsRaw, &model.Protocols) != nil || model.Protocols == nil ||
			slices.ContainsFunc(model.Protocols, func(protocol string) bool { return strings.TrimSpace(protocol) == "" })
		if protocolIssue {
			model.Protocols = nil
		}
	}
	pricing := normalizeWebsitePricing(input.Pricing)
	var number json.Number
	if json.Unmarshal(pricing, &number) == nil {
		if amount := exactDecimal(number); amount != nil && amount.Sign() == 0 {
			pricing = nil
		}
	}
	model.priceBlocker = usage.BeichenDirectoryQuoteBlocker(pricing)
	if model.priceBlocker != crawlPriceInvalid {
		model.Pricing = pricing
	}
	model.ObservedAt = at
	return model, "", protocolIssue
}

func (crawl *directoryCrawl) countModelsAndGroups() {
	models := map[string]struct{}{}
	groups := map[string]struct{}{}
	for _, platform := range crawl.platforms {
		for _, model := range platform.Models {
			models[model.Name] = struct{}{}
		}
		for _, group := range platform.Groups {
			key := fmt.Sprint(group.ID)
			if group.ID == 0 {
				key = fmt.Sprintf("%s/%q", platform.Scope, strings.TrimSpace(group.Name))
			}
			groups[key] = struct{}{}
		}
	}
	crawl.PlatformCount, crawl.GroupCount, crawl.ModelCount = len(crawl.platforms), len(groups), len(models)
}

func directoryScope(section directoryPlatform, index int) string {
	platform := strings.ToLower(section.Platform)
	if section.ChannelID > 0 {
		return fmt.Sprintf("%d/%s", section.ChannelID, platform)
	}
	if section.Channel != "" {
		return fmt.Sprintf("%q/%s", strings.ToLower(section.Channel), platform)
	}
	groups := make([]int64, 0, len(section.Groups))
	for _, group := range section.Groups {
		if group.ID > 0 {
			groups = append(groups, group.ID)
		}
	}
	if len(groups) != 0 {
		slices.Sort(groups)
		return fmt.Sprintf("%v/%s", groups, platform)
	}
	return fmt.Sprintf("channel-%d/%s", index, platform)
}

func (s *Service) crawlWebsiteDirectory(ctx context.Context, provider uuid.UUID, panelToken string) (directoryCrawl, error) {
	start := time.Now()
	crawl, err := s.readWebsiteCrawl(ctx, provider, panelToken)
	crawl.StartedAt, crawl.DurationMS = start.UTC(), time.Since(start).Milliseconds()
	return crawl, err
}

func (s *Service) fetchWebsiteCrawl(ctx context.Context, bearer string) (directoryCrawl, error) {
	body, err := s.fetchPanelBody(ctx, bearer)
	if err != nil {
		return failedDirectoryCrawl(err)
	}
	return decodeWebsiteDirectory(body, s.now().UTC())
}

func (s *Service) readWebsiteCrawl(ctx context.Context, provider uuid.UUID, panelToken string) (directoryCrawl, error) {
	authorization, managed, err := s.managedPanelAuthorization(ctx, provider, panelToken)
	if err != nil {
		return failedDirectoryCrawl(err)
	}
	if managed {
		crawl, err := readWithPanelAuthorization(ctx, s, provider, authorization, true, func(token string) (directoryCrawl, error) {
			return s.fetchWebsiteCrawl(ctx, token)
		})
		if err != nil && !errors.Is(err, errWebsiteDirectoryPartial) && !errors.Is(err, errWebsiteDirectoryEmpty) {
			return failedDirectoryCrawl(err)
		}
		return crawl, err
	}
	if !s.WebSessionConfigured() {
		return failedDirectoryCrawl(errors.New("未提供真实凭据，仅 fixture"))
	}
	token, err := s.webPanelToken(ctx)
	if err != nil {
		return failedDirectoryCrawl(errors.New("北辰官网目录会话不可用，请核对网页凭据或登录验证"))
	}
	crawl, err := s.fetchWebsiteCrawl(ctx, token)
	if !panelAuthFailed(err) {
		return crawl, err
	}
	s.webReadError(token, upstreamHTTPStatus(http.StatusUnauthorized))
	token, err = s.webPanelToken(ctx)
	if err != nil {
		return failedDirectoryCrawl(errors.New("北辰官网目录会话续期失败"))
	}
	crawl, err = s.fetchWebsiteCrawl(ctx, token)
	if panelAuthFailed(err) {
		s.webReadError(token, upstreamHTTPStatus(http.StatusUnauthorized))
	}
	return crawl, err
}
