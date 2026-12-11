package beichen

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type websiteBasePrice struct {
	raw      json.RawMessage
	conflict bool
}

type websiteBasePrices struct {
	byPlatform map[string]map[string]websiteBasePrice
	all        map[string]websiteBasePrice
}

// Only take base terms from this crawl. Group and account rates belong to
// the target Key and are never included in the price candidates.
func collectWebsiteBasePrices(platforms []directoryPlatform) websiteBasePrices {
	prices := websiteBasePrices{
		byPlatform: make(map[string]map[string]websiteBasePrice),
		all:        make(map[string]websiteBasePrice),
	}
	for _, section := range platforms {
		if section.Retained || section.MembershipIncomplete ||
			(section.ChannelStatus != "" && section.ChannelStatus != "active") {
			continue
		}
		activeGroups := map[int64]bool{0: true}
		for _, group := range section.Groups {
			if !group.Retained && (group.Status == "" || group.Status == "active") {
				activeGroups[group.ID] = true
			}
		}
		platform := strings.ToLower(section.Platform)
		if prices.byPlatform[platform] == nil {
			prices.byPlatform[platform] = make(map[string]websiteBasePrice)
		}
		for _, model := range section.Models {
			if !activeGroups[model.GroupID] || model.priceBlocker == crawlPriceInvalid ||
				(model.Platform != "" && model.Platform != section.Platform) || !usage.BeichenTokenQuoteUsable(model.Pricing) {
				continue
			}
			name := strings.ToLower(model.Name)
			mergeWebsiteBasePrice(prices.byPlatform[platform], name, model.Pricing)
			mergeWebsiteBasePrice(prices.all, name, model.Pricing)
		}
	}
	return prices
}

func mergeWebsiteBasePrice(prices map[string]websiteBasePrice, name string, raw json.RawMessage) {
	previous := prices[name]
	switch {
	case previous.conflict:
		return
	case previous.raw == nil:
		prices[name] = websiteBasePrice{raw: raw}
	case !usage.BeichenTokenQuotesEquivalent(previous.raw, raw):
		prices[name] = websiteBasePrice{conflict: true}
	}
}

func matchWebsiteBasePrices(names []string, candidates map[string]websiteBasePrice) map[string]websiteBasePrice {
	pairs, _, _ := compareCrawlModelNames(names, slices.Sorted(maps.Keys(candidates)))
	matched := make(map[string]websiteBasePrice, len(pairs))
	for _, pair := range pairs {
		matched[pair.KeyModel] = candidates[pair.ChannelModel]
	}
	return matched
}

func (directory websiteKeyCatalog) withSharedBasePrices(actual []catalog.ProviderEntry) websiteKeyCatalog {
	if len(directory.basePrices.all) == 0 {
		return directory
	}
	websiteCount := len(directory.entries)
	entries := slices.Clone(directory.entries)
	websiteNames := newCatalogNameMatcher(crawlModelIDs(directory.entries), nil)
	for _, model := range actual {
		// Keep ambiguous spellings and blocked group terms from being
		// bypassed by treating another spelling as a Key-only model.
		if websiteNames.match(model.ID, false).kind == "" {
			entries = append(entries, model)
		}
	}
	names := make(map[string]bool, len(entries))
	for _, model := range entries {
		names[strings.ToLower(model.ID)] = true
	}
	folded := slices.Sorted(maps.Keys(names))
	crossPlatform := matchWebsiteBasePrices(folded, directory.basePrices.all)
	samePlatform := make(map[string]map[string]websiteBasePrice)
	for i, model := range entries {
		if len(directory.prices[model.ID]) != 0 {
			continue
		}
		platform := directory.modelPlatforms[model.ID]
		if platform == "" {
			platform = directory.platform
		}
		if samePlatform[platform] == nil {
			samePlatform[platform] = matchWebsiteBasePrices(folded, directory.basePrices.byPlatform[platform])
		}
		name := strings.ToLower(model.ID)
		price, ok := samePlatform[platform][name]
		if !ok {
			price = crossPlatform[name]
		}
		if !price.conflict && price.raw == nil {
			continue
		}
		if directory.prices == nil {
			directory.prices = make(map[string]json.RawMessage)
		}
		if price.conflict {
			directory.priceConflicts = append(directory.priceConflicts, model.ID)
			directory.prices[model.ID] = json.RawMessage("null")
		} else {
			directory.prices[model.ID] = price.raw
		}
		if i >= websiteCount {
			if directory.websiteModels == nil {
				directory.websiteModels = crawlModelIDs(directory.entries)
			}
			directory.entries = append(directory.entries, model)
		}
	}
	return directory
}
