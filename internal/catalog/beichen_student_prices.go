package catalog

import (
	"bytes"
	"encoding/json"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type StudentQuoteBand struct {
	MinInputTokens  int64             `json:"min_input_tokens"`
	MaxInputTokens  *int64            `json:"max_input_tokens"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	Rates           StudentQuoteRates `json:"rates"`
	NotApplicable   []string          `json:"not_applicable,omitempty"`
}

// A nil applicable rate is missing. An explicit zero is the string "0".
type StudentQuoteRates struct {
	Input         *string `json:"input"`
	Output        *string `json:"output"`
	CacheRead     *string `json:"cache_read"`
	CacheWrite    *string `json:"cache_write"`
	CacheWrite5m  *string `json:"cache_write_5m"`
	CacheWrite1h  *string `json:"cache_write_1h"`
	CacheWrite12h *string `json:"cache_write_12h"`
}

// These bands replace the whole manual quote for usage in UnpricedParts.
type StudentQuoteFallback struct {
	UnpricedParts []string           `json:"when_usage_includes"`
	Bands         []StudentQuoteBand `json:"bands"`
}

type studentQuoteEvidence struct {
	ReadAt               time.Time     `json:"read_at"`
	CredentialRevision   time.Time     `json:"credential_revision"`
	EvidenceSince        time.Time     `json:"evidence_since"`
	GroupID              *int64        `json:"group_id"`
	CatalogLastSuccessAt *time.Time    `json:"catalog_last_success_at"`
	Snapshot             dispatchQuote `json:"snapshot"`
	FollowCurrent        bool          `json:"follow_current"`
	PanelCurrent         bool          `json:"panel_current"`
	PanelAt              *time.Time    `json:"panel_at"`
	PanelUntil           *time.Time    `json:"panel_until"`
	FixedAt              *time.Time    `json:"fixed_at"`
	SchoolChannel        bool          `json:"school_channel"`
	ManualAt             *time.Time    `json:"manual_at"`
}

// Field names match beichen_dispatch_quote_at, including historical rates.
type dispatchQuote struct {
	Mode                string          `json:"mode"`
	SchoolVersion       *int64          `json:"school_version"`
	UpstreamVersion     *int64          `json:"upstream_version"`
	MultiplierVersion   *int64          `json:"multiplier_version"`
	UpstreamSource      string          `json:"upstream_source"`
	SchoolInput         *json.Number    `json:"school_input"`
	SchoolOutput        *json.Number    `json:"school_output"`
	SchoolCacheRead     *json.Number    `json:"school_cache_read"`
	SchoolCacheWrite    *json.Number    `json:"school_cache_write"`
	UpstreamInput       *json.Number    `json:"upstream_input"`
	UpstreamOutput      *json.Number    `json:"upstream_output"`
	UpstreamCacheRead   *json.Number    `json:"upstream_cache_read"`
	UpstreamCacheWrite  *json.Number    `json:"upstream_cache_write"`
	Terms               json.RawMessage `json:"terms"`
	ConditionVersion    *int64          `json:"condition_multiplier_version"`
	ConditionMultiplier *json.Number    `json:"condition_multiplier"`
	PriceLastSuccessAt  *time.Time      `json:"price_last_success_at"`
}

type studentPanelRates struct {
	Input         *json.Number `json:"input_price"`
	Output        *json.Number `json:"output_price"`
	CacheRead     *json.Number `json:"cache_read_price"`
	CacheWrite    *json.Number `json:"cache_write_price"`
	CacheWrite1h  *json.Number `json:"cache_write_1h_price"`
	CacheWrite12h *json.Number `json:"cache_write_12h_price"`
}

type studentPanelTier struct {
	studentPanelRates
	Min int64  `json:"min_tokens"`
	Max *int64 `json:"max_tokens"`
}

type studentPanelTerms struct {
	studentPanelRates
	Intervals []studentPanelTier      `json:"intervals"`
	Effort    map[string]*json.Number `json:"reasoning_effort_multipliers"`
}

type studentFollowPrice struct {
	Bands      []StudentQuoteBand
	At         time.Time
	Until      *time.Time
	Version    *int64
	Multiplier *int64
}

func (e studentQuoteEvidence) quote(protocol, routeRef string) (*StudentQuote, string) {
	switch modelbinding.Adapter(protocol) {
	case modelbinding.AdapterOpenaiCompatible, modelbinding.AdapterOpenaiResponses,
		modelbinding.AdapterAnthropic, modelbinding.AdapterGoogleGeminiV1beta:
	default:
		return nil, "unsupported_protocol_pricing"
	}
	school := big.NewRat(1, 1)
	if e.SchoolChannel {
		school.SetFrac64(11, 10)
	}
	quote := &StudentQuote{
		Protocol: protocol, RouteRef: routeRef, QuotedAt: e.ReadAt.UTC(),
		Unit: "credits_per_million_tokens", PriceStatus: "quoted", Source: "follow",
	}
	p := e.Snapshot
	var followVersion, followMultiplier *int64
	usesFollow := true
	if p.Mode == "manual" && e.ManualAt != nil && p.SchoolInput != nil && p.SchoolOutput != nil {
		usesFollow = false
		quote.Source, quote.EffectiveAt = "manual", e.ManualAt.UTC()
		rates := studentPanelRates{Input: p.SchoolInput, Output: p.SchoolOutput, CacheRead: p.SchoolCacheRead,
			CacheWrite: p.SchoolCacheWrite, CacheWrite1h: p.SchoolCacheWrite, CacheWrite12h: p.SchoolCacheWrite}
		scale := new(big.Rat).Mul(school, big.NewRat(1, 1_000_000))
		quote.Bands = []StudentQuoteBand{rates.band(protocol, 0, nil, "", scale)}
		var gaps []string
		if p.SchoolCacheRead == nil {
			gaps = append(gaps, "cache_read")
		}
		if p.SchoolCacheWrite == nil && protocol != string(modelbinding.AdapterGoogleGeminiV1beta) {
			gaps = append(gaps, "cache_write")
		}
		if len(gaps) > 0 {
			follow, _ := e.followPrice(protocol, school)
			if len(follow.Bands) != 0 {
				usesFollow = true
				quote.FollowOption = &StudentQuoteFallback{UnpricedParts: gaps, Bands: follow.Bands}
				quote.EffectiveAt = laterPriceTime(quote.EffectiveAt, follow.At)
				quote.ValidUntil = follow.Until
				followVersion, followMultiplier = follow.Version, follow.Multiplier
			}
		}
	} else {
		follow, blocker := e.followPrice(protocol, school)
		if blocker != "" {
			return nil, blocker
		}
		quote.Bands, quote.EffectiveAt, quote.ValidUntil = follow.Bands, follow.At, follow.Until
		followVersion, followMultiplier = follow.Version, follow.Multiplier
	}
	if usesFollow {
		quote.PriceLastSuccessAt = utcPriceTime(p.PriceLastSuccessAt)
		quote.PriceGrace = quote.PriceLastSuccessAt != nil
	}
	// Include the underlying version even for a numerically identical update.
	// A default manual rate has no school_version, so manual_at and the rates
	// also participate in the version.
	quote.Version = studentQuoteRef("q", routeRef, quote.Source, quote.Unit, quote.EffectiveAt, quote.ValidUntil,
		p.SchoolVersion, followVersion, followMultiplier, e.SchoolChannel, quote.Bands, quote.FollowOption)
	if slices.ContainsFunc(quote.Bands, func(b StudentQuoteBand) bool {
		return b.MinInputTokens == 0 && (b.ReasoningEffort == "" || b.ReasoningEffort == usage.DefaultReasoningEffort)
	}) {
		return quote, ""
	}
	quote.PriceStatus = "limited"
	return quote, "limited_price"
}

func laterPriceTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func (e studentQuoteEvidence) followPrice(protocol string, school *big.Rat) (studentFollowPrice, string) {
	p := e.Snapshot
	if p.UpstreamSource == "derived_from_usage" {
		return studentFollowPrice{}, "derived_price_requires_review"
	}
	if e.PanelCurrent && len(p.Terms) != 0 && !bytes.Equal(p.Terms, []byte("null")) {
		if code, _ := usage.BeichenPanelQuoteBlocker(p.Terms); code != "" {
			return studentFollowPrice{}, code
		}
		var terms studentPanelTerms
		if err := json.Unmarshal(usage.BeichenPanelDisplayTerms(p.Terms), &terms); err != nil {
			return studentFollowPrice{}, "price_conditions_invalid"
		}
		conditional := len(terms.Intervals) != 0 || len(terms.Effort) != 0 ||
			terms.CacheWrite1h != nil || terms.CacheWrite12h != nil
		noFixed := p.UpstreamInput == nil && p.UpstreamOutput == nil && p.UpstreamCacheRead == nil && p.UpstreamCacheWrite == nil
		if conditional || noFixed {
			group := quoteDecimal(p.ConditionMultiplier)
			if group == nil || e.PanelAt == nil || p.ConditionVersion == nil {
				return studentFollowPrice{}, "missing_upstream_multiplier"
			}
			// Stored panel terms are base upstream units per Token. Fixed
			// effective rates use the other branch and already include the group.
			scale := new(big.Rat).Mul(school, group)
			scale.Mul(scale, big.NewRat(100_000_000, 1))
			bands := terms.bands(protocol, scale, hasPanelBaseFallback(p.Terms))
			if len(bands) == 0 {
				return studentFollowPrice{}, "missing_reasoning_effort_multiplier"
			}
			return studentFollowPrice{bands, e.PanelAt.UTC(), utcPriceTime(e.PanelUntil), p.ConditionVersion, nil}, ""
		}
	}
	if e.FollowCurrent && e.FixedAt != nil && p.UpstreamInput != nil && p.UpstreamOutput != nil {
		scale := new(big.Rat).Mul(school, big.NewRat(1, 10_000))
		rates := studentPanelRates{Input: p.UpstreamInput, Output: p.UpstreamOutput,
			CacheRead: p.UpstreamCacheRead, CacheWrite: p.UpstreamCacheWrite}
		price := studentFollowPrice{
			Bands: []StudentQuoteBand{rates.band(protocol, 0, nil, "", scale)}, At: e.FixedAt.UTC(),
			Version: p.UpstreamVersion, Multiplier: p.MultiplierVersion,
		}
		if p.UpstreamSource == "panel" {
			price.Until = utcPriceTime(e.PanelUntil)
		}
		return price, ""
	}
	if e.PanelUntil != nil && !e.PanelUntil.After(e.ReadAt) {
		return studentFollowPrice{}, "price_expired"
	}
	return studentFollowPrice{}, "price_missing"
}

func utcPriceTime(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	value := at.UTC()
	return &value
}

// The ledger normalizes the website's multiplier tiers to absolute, half-open
// bands. Only that format allows the base rates in gaps between the tiers.
func hasPanelBaseFallback(raw json.RawMessage) bool {
	var pricing struct {
		Intervals []map[string]json.RawMessage `json:"intervals"`
	}
	if json.Unmarshal(raw, &pricing) != nil {
		return false
	}
	for _, tier := range pricing.Intervals {
		for _, name := range []string{"input_multiplier", "output_multiplier", "cache_read_multiplier", "cache_write_multiplier"} {
			if value := tier[name]; len(value) != 0 && !bytes.Equal(value, []byte("null")) {
				return true
			}
		}
	}
	return false
}

func (terms studentPanelTerms) bands(protocol string, scale *big.Rat, baseFallback bool) []StudentQuoteBand {
	if len(terms.Intervals) == 0 {
		terms.Intervals = []studentPanelTier{{studentPanelRates: terms.studentPanelRates}}
	}
	slices.SortFunc(terms.Intervals, func(a, b studentPanelTier) int {
		switch {
		case a.Min < b.Min:
			return -1
		case a.Min > b.Min:
			return 1
		default:
			return 0
		}
	})
	efforts := slices.Sorted(maps.Keys(terms.Effort))
	if len(efforts) == 0 {
		efforts = []string{""}
	}
	var bands []StudentQuoteBand
	for _, effort := range efforts {
		factor := scale
		if effort != "" {
			if len(effort) > 32 || strings.IndexFunc(effort, func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-')
			}) != -1 {
				continue
			}
			factor = new(big.Rat).Mul(scale, quoteDecimal(terms.Effort[effort]))
		}
		next := int64(0)
		unbounded := false
		for _, tier := range terms.Intervals {
			if baseFallback && next < tier.Min {
				end := tier.Min
				bands = append(bands, terms.studentPanelRates.band(protocol, next, &end, effort, factor))
			}
			bands = append(bands, tier.studentPanelRates.band(protocol, tier.Min, tier.Max, effort, factor))
			unbounded = tier.Max == nil
			if !unbounded {
				next = *tier.Max
			}
		}
		if baseFallback && !unbounded {
			bands = append(bands, terms.studentPanelRates.band(protocol, next, nil, effort, factor))
		}
	}
	return bands
}

func (rates studentPanelRates) band(protocol string, min int64, max *int64, effort string, factor *big.Rat) StudentQuoteBand {
	band := StudentQuoteBand{MinInputTokens: min, MaxInputTokens: max, ReasoningEffort: effort,
		Rates: StudentQuoteRates{Input: quoteRate(rates.Input, factor), Output: quoteRate(rates.Output, factor),
			CacheRead: quoteRate(rates.CacheRead, factor)}}
	switch modelbinding.Adapter(protocol) {
	case modelbinding.AdapterAnthropic:
		band.Rates.CacheWrite5m = quoteRate(rates.CacheWrite, factor)
		band.Rates.CacheWrite1h = quoteRate(rates.CacheWrite1h, factor)
		band.Rates.CacheWrite12h = quoteRate(rates.CacheWrite12h, factor)
		band.NotApplicable = []string{"cache_write"}
	case modelbinding.AdapterGoogleGeminiV1beta:
		// Native usage does not report a cache creation count. Keep that
		// component unknown and omit the Anthropic duration options.
		band.NotApplicable = []string{"cache_write_5m", "cache_write_1h", "cache_write_12h"}
	default:
		band.Rates.CacheWrite = quoteRate(rates.CacheWrite, factor)
		band.NotApplicable = []string{"cache_write_5m", "cache_write_1h", "cache_write_12h"}
	}
	return band
}

func quoteRate(rate *json.Number, factor *big.Rat) *string {
	number := quoteDecimal(rate)
	if number == nil {
		return nil
	}
	number.Mul(number, factor)
	// The snapshot and all factors are finite decimals. Keep every place.
	places, _ := number.FloatPrec()
	value := number.FloatString(places)
	return &value
}

func quoteDecimal(rate *json.Number) *big.Rat {
	if rate == nil {
		return nil
	}
	number, valid := new(big.Rat).SetString(rate.String())
	if !valid || number.Sign() < 0 {
		return nil
	}
	return number
}
