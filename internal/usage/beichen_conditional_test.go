package usage

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestBeichenTokenQuoteBlocker(t *testing.T) {
	for _, tc := range []struct {
		name, quote, code, messagePart string
	}{
		{name: "omitted mode", quote: `{"input_price":0,"output_price":1e-8}`},
		{name: "empty mode", quote: `{"billing_mode":"","input_price":"0","output_price":"0.000000000000000000000000000001","cache_write_1h_price":"0.1"}`},
		{name: "valid tiers", quote: `{"billing_mode":"token","intervals":[
			{"min_tokens":0,"max_tokens":100,"input_price":0,"output_price":1},
			{"min_tokens":100,"max_tokens":null,"input_price":"1","output_price":"2"}]}`},
		{name: "missing flat output", quote: `{"billing_mode":"token","input_price":0,"output_price":null}`,
			code: "missing_output", messagePart: "缺少输出"},
		{name: "malformed price", quote: `{"billing_mode":"token","input_price":0,"output_price":"n/a"}`,
			code: "price_conditions_invalid", messagePart: "格式无效"},
		{name: "negative price", quote: `{"billing_mode":"token","input_price":0,"output_price":-1}`,
			code: "price_invalid", messagePart: "输出单价无效"},
		{name: "no input in tier", quote: `{"intervals":[{"min_tokens":0,"output_price":1}]}`,
			code: "tier_missing_input", messagePart: "第 1 档缺少输入"},
		{name: "no output in one tier even with a base price", quote: `{"input_price":0,"output_price":1,"intervals":[
			{"min_tokens":0,"max_tokens":100,"input_price":0,"output_price":1},
			{"min_tokens":100,"input_price":2}]}`, code: "tier_missing_output", messagePart: "第 2 档缺少输出"},
		{name: "explicit non-token mode", quote: `{"billing_mode":"video","input_price":0,"output_price":1}`,
			code: "billing_mode_non_token", messagePart: "非 Token 计价"},
		{name: "per request placeholder with omitted mode", quote: `{"input_price":0,"output_price":1,"per_request_price":0}`},
		{name: "image price mixed with token prices", quote: `{"billing_mode":"token","input_price":0,"output_price":1,"image_output_price":2}`},
		{name: "video price in token tier", quote: `{"intervals":[{"min_tokens":0,"input_price":0,"output_price":1,"video_output_price":2}]}`},
		{name: "explicit non-token tier", quote: `{"billing_mode":"token","intervals":[{"billing_mode":"video","min_tokens":0,"input_price":0,"output_price":1,"video_output_price":0}]}`,
			code: "billing_mode_non_token", messagePart: "第 1 档"},
		{name: "free token prices with placeholders", quote: `{"billing_mode":null,"input_price":0,"output_price":0,
			"per_request_price":"0e-8","image_input_price":null,"image_output_price":"","video_output_price":-0}`},
		{name: "ambiguously free with active per-request price", quote: `{"input_price":0,"output_price":0,"per_request_price":1}`,
			code: "billing_mode_non_token", messagePart: "非 Token 计价"},
		{name: "invalid range", quote: `{"intervals":[{"min_tokens":10,"max_tokens":10,"input_price":0,"output_price":1}]}`,
			code: "tier_range_invalid", messagePart: "第 1 档"},
		{name: "overlapping ranges", quote: `{"intervals":[
			{"min_tokens":0,"max_tokens":100,"input_price":0,"output_price":1},
			{"min_tokens":90,"input_price":0,"output_price":1}]}`,
			code: "tier_range_invalid", messagePart: "重叠"},
		{name: "invalid effort multiplier", quote: `{"input_price":0,"output_price":1,"reasoning_effort_multipliers":{"medium":-1}}`,
			code: "effort_multiplier_invalid", messagePart: "推理强度倍率无效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(tc.quote)
			code, message := BeichenTokenQuoteBlocker(raw)
			if code != tc.code || !strings.Contains(message, tc.messagePart) || (code == "") != (message == "") {
				t.Fatalf("got blocker (%q, %q), want (%q, containing %q)", code, message, tc.code, tc.messagePart)
			}
			if BeichenTokenQuoteUsable(raw) != (tc.code == "") {
				t.Fatalf("unexpected usability for blocker %q", tc.code)
			}
		})
	}
}

func TestBeichenUniqueAmountBoundaries(t *testing.T) {
	const flat = `{"input_price":1,"output_price":2,"cache_read_price":0.5,"cache_write_price":1}`
	zero, read, prompt, output := int64(0), int64(2), int64(5), int64(1)
	metrics := CallMetrics{State: UsageReported, PromptTokens: &prompt, CompletionTokens: &output, CacheHitTokens: &read}
	for _, tc := range []struct {
		name, terms, credits, blocker string
		zeroGroup                     bool
	}{
		{"equal", flat, "600", "", false},
		{"zero unknown rates", `{"input_price":0,"output_price":2,"cache_read_price":0.5,"cache_write_price":0}`, "300", "", false},
		{"different even below ledger precision", `{"input_price":1,"output_price":2,"cache_read_price":0.5,"cache_write_price":1.000000000000000000001}`, "", "incomplete_token_breakdown", false},
		{"missing write price", `{"input_price":0,"output_price":2,"cache_read_price":0.5}`, "", "missing_cache_write_price", false},
		{"group zero", `{"input_price":1,"output_price":2,"cache_read_price":0.5,"cache_write_price":2}`, "0", "", true},
		{"effort zero", `{"input_price":1,"output_price":2,"cache_read_price":0.5,"cache_write_price":2,"reasoning_effort_multipliers":{"medium":0}}`, "0", "", false},
		{"active tier at boundary", `{"intervals":[{"min_tokens":0,"max_tokens":5,"input_price":1,"output_price":2,"cache_read_price":0.5,"cache_write_price":8},{"min_tokens":5,"input_price":1,"output_price":2,"cache_read_price":0.5,"cache_write_price":1}]}`, "600", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := metrics.ClassifyBeichenUsage("openai_compatible")
			got, reason := evaluateBeichenConditional(json.RawMessage(tc.terms), m, nil, "", "openai_compatible", tc.zeroGroup)
			if m.State != UsagePartial || m.CacheMissTokens != nil || m.CacheWriteTokens != nil || got.Credits != tc.credits || reason != tc.blocker {
				t.Fatalf("metrics=%+v credits=%s reason=%s", m, got.Credits, reason)
			}
			if reason == "" && !strings.Contains(string(got.Detail), `"amount_source":"estimated_unique_amount"`) {
				t.Fatal(string(got.Detail))
			}
		})
	}
	// A single unknown can be positive. An explicit zero is evidence.
	metrics.CacheMissTokens = &zero
	report := metrics.ClassifyBeichenUsage("openai_responses")
	if report.State != UsageReported || report.CacheWriteTokens == nil || *report.CacheWriteTokens != 3 {
		t.Fatalf("expected positive write uniquely inferred: %+v", report)
	}
	for _, tc := range []struct {
		p, o, r, w int64
		protocol   string
	}{
		{5444, 469, 0, 0, "openai_responses"}, {24, 9, 0, 572, "anthropic"}, {24, 9, 465, 107, "anthropic"},
	} {
		m := CallMetrics{State: UsageReported, PromptTokens: &tc.p, CompletionTokens: &tc.o, CacheHitTokens: &tc.r, CacheWriteTokens: &tc.w}.ClassifyBeichenUsage(tc.protocol)
		if m.State != UsageReported || m.CacheMissTokens == nil || *m.CacheMissTokens != tc.p {
			t.Fatalf("real reported usage changed: %+v", m)
		}
	}
}

func TestEvaluateBeichenConditional(t *testing.T) {
	const tiers = `{
		"billing_mode":"token","input_price":0.009,"output_price":0.009,
		"intervals":[
			{"min_tokens":0,"max_tokens":100,"input_price":1e-6,"output_price":2e-6},
			{"min_tokens":100,"max_tokens":200,"input_price":5e-6,"output_price":6e-6,
				"cache_read_price":7e-6,"cache_write_price":8e-6},
			{"min_tokens":200,"max_tokens":null,"input_price":9e-6,"output_price":10e-6}
		]}`
	const rates = `{"billing_mode":"token","input_price":"0.000001","output_price":2e-6,
		"cache_read_price":3e-6,"cache_write_price":4e-6`
	const reasoning = rates + `,"reasoning_effort_multipliers":{"medium":2,"high":"1.5"}}`
	const timed = rates + `,"cache_write_1h_price":7e-6,"cache_write_12h_price":8e-6}`
	const noCache = `{"billing_mode":"token","input_price":1e-6,"output_price":2e-6}`
	metrics := func(input, output, read, write int64) CallMetrics {
		return CallMetrics{PromptTokens: &input, CompletionTokens: &output, CacheHitTokens: &read, CacheWriteTokens: &write}
	}
	zero, uncached := int64(0), int64(80)
	openaiCache := metrics(100, 0, 15, 5)
	openaiCache.CacheMissTokens = &uncached
	provenZero := metrics(0, 0, 0, 0)
	provenZero.CacheMissTokens, provenZero.CacheWriteTokens = &zero, nil
	incomplete := provenZero
	incomplete.CacheMissTokens = nil
	omitted, high, low := "", "high", "low"
	tests := []struct {
		name, terms                       string
		usage                             CallMetrics
		protocol, ttl                     string
		effort                            *string
		credits, tier, multiplier, review string
	}{
		{name: "tier 1", terms: tiers, usage: metrics(99, 0, 0, 0), credits: "0.0099", tier: "[0,100)"},
		{name: "tier 2 lower edge", terms: tiers, usage: metrics(100, 0, 0, 0), credits: "0.05", tier: "[100,200)"},
		{name: "tier 2 upper edge", terms: tiers, usage: metrics(199, 0, 0, 0), credits: "0.0995", tier: "[100,200)"},
		{name: "tier 3 lower edge", terms: tiers, usage: metrics(200, 0, 0, 0), credits: "0.18", tier: "[200,)"},
		{name: "tier 3 unbounded", terms: tiers, usage: metrics(10000, 0, 0, 0), credits: "9", tier: "[200,)"},
		{name: "OpenAI cache already in prompt", terms: tiers, usage: openaiCache, credits: "0.0545", tier: "[100,200)"},
		{name: "Anthropic cache counts separate", terms: tiers, usage: metrics(80, 0, 15, 5), protocol: "anthropic", ttl: "5m", credits: "0.0545", tier: "[100,200)"},
		{name: "tiered default mode", terms: `{"intervals":[{"min_tokens":0,"input_price":1e-6,"output_price":2e-6}]}`,
			usage: metrics(1, 1, 0, 0), credits: "0.0003", tier: "[0,)"},
		{name: "tier missing output ignores base rate", terms: rates + `,"intervals":[{"min_tokens":0,"input_price":1e-6}]}`,
			usage: metrics(1, 1, 0, 0), review: "missing_output_price"},
		{name: "tier gap ignores base rates", terms: rates + `,"intervals":[{"min_tokens":100}]}`,
			usage: metrics(99, 0, 0, 0), review: "missing_price_tier"},
		{name: "tiers overlap", terms: rates + `,"intervals":[{"min_tokens":0},{"min_tokens":50}]}`,
			usage: metrics(99, 0, 0, 0), review: "ambiguous_price_tier"},
		{name: "effort scales all four categories", terms: reasoning, usage: metrics(11, 3, 4, 5),
			effort: &high, credits: "0.006", multiplier: "1.5"},
		{name: "omitted effort defaults to medium", terms: reasoning, usage: metrics(11, 3, 4, 5),
			effort: &omitted, credits: "0.008", multiplier: "2"},
		{name: "medium absent", terms: rates + `,"reasoning_effort_multipliers":{"high":1.5}}`,
			usage: metrics(11, 3, 4, 5), effort: &omitted, review: "missing_reasoning_effort_multiplier"},
		{name: "unrecorded effort defaults to medium", terms: reasoning, usage: metrics(11, 3, 4, 5), credits: "0.008", multiplier: "2"},
		{name: "unquoted observed effort", terms: reasoning, usage: metrics(11, 3, 4, 5), effort: &low, review: "missing_reasoning_effort_multiplier"},
		{name: "5m uses base rate", terms: timed, protocol: "anthropic", usage: metrics(1, 0, 0, 3), ttl: "5m", credits: "0.0013"},
		{name: "1h rate", terms: timed, protocol: "anthropic", usage: metrics(1, 0, 0, 3), ttl: "3600", credits: "0.0022"},
		{name: "12h rate", terms: timed, protocol: "anthropic", usage: metrics(1, 0, 0, 3), ttl: "12h", credits: "0.0025"},
		{name: "unknown cache duration", terms: timed, protocol: "anthropic", usage: metrics(1, 0, 0, 3), ttl: "20m", review: "unknown_cache_ttl"},
		{name: "unrecorded cache duration", terms: timed, protocol: "anthropic", usage: metrics(1, 0, 0, 3), review: "unknown_cache_ttl"},
		{name: "no cache writes needs no duration", terms: timed, protocol: "anthropic", usage: metrics(1, 0, 0, 0), credits: "0.0001"},
		{name: "OpenAI prices implicit cache at base", terms: timed, usage: metrics(4, 0, 0, 3), ttl: "1h", credits: "0.0013"},
		{name: "OpenAI missing TTL uses base", terms: timed, protocol: "openai_compatible", usage: metrics(4, 0, 0, 3), credits: "0.0013"},
		{name: "TTL rate missing", terms: rates + `,"cache_write_1h_price":7e-6}`,
			protocol: "anthropic", usage: metrics(1, 0, 0, 3), ttl: "12h", review: "missing_cache_write_price"},
		{name: "cache write without price", terms: noCache, usage: metrics(4, 0, 0, 3), review: "missing_cache_write_price"},
		{name: "cache read without price", terms: noCache, usage: metrics(4, 0, 3, 0), review: "missing_cache_read_price"},
		{name: "confirmed zero write price", terms: noCache[:len(noCache)-1] + `,"cache_write_price":0}`,
			usage: metrics(4, 0, 0, 4), credits: "0"},
		{name: "per request", terms: `{"billing_mode":"per_request","per_request_price":1}`,
			usage: metrics(1, 0, 0, 0), review: "unsupported_billing_mode"},
		{name: "image price mixed in", terms: rates + `,"image_output_price":0.75,"video_input_price":"","per_request_price":0}`,
			usage: metrics(1, 0, 0, 0), credits: "0.0001"},
		{name: "video billing", terms: `{"billing_mode":"video","video_output_price":1}`,
			usage: metrics(1, 0, 0, 0), review: "unsupported_billing_mode"},
		{name: "unknown condition", terms: rates + `,"cache_write_30m_price":1e-6}`,
			usage: metrics(1, 0, 0, 0), review: "invalid_price_conditions"},
		{name: "unsupported protocol", terms: noCache, usage: metrics(1, 0, 0, 0),
			protocol: "openai_images", review: "unsupported_pricing_protocol"},
		{name: "cache write proved zero", terms: noCache, usage: provenZero, credits: "0"},
		{name: "zero prompt proves every input count zero", terms: noCache, usage: incomplete, credits: "0"},
		{name: "inconsistent OpenAI counts", terms: rates + "}", usage: metrics(2, 1, 2, 1), review: "inconsistent_token_breakdown"},
		{name: "preserves long decimals", terms: `{"billing_mode":"token","input_price":0.000012000000000000000019,
			"output_price":0,"reasoning_effort_multipliers":{"high":1.25}}`,
			usage: metrics(1, 0, 0, 0), effort: &high, credits: "0.001500000000000000002375", multiplier: "1.25"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			protocol := tc.protocol
			if protocol == "" {
				protocol = "openai_responses"
			}
			got, reason := evaluateBeichenConditional(json.RawMessage(tc.terms), tc.usage, tc.effort, tc.ttl, protocol, false)
			if reason != tc.review || got.Credits != tc.credits {
				t.Fatalf("credits=%q, review=%q; want credits=%q, review=%q", got.Credits, reason, tc.credits, tc.review)
			}
			if reason != "" {
				return
			}
			if tc.tier == "" {
				tc.tier = "base"
			}
			if tc.multiplier == "" {
				tc.multiplier = "1"
			}
			if got.Tier != tc.tier || got.Multiplier != tc.multiplier || !json.Valid(got.Detail) {
				t.Fatalf("tier=%q multiplier=%q detail=%s; want tier=%q multiplier=%q", got.Tier, got.Multiplier, got.Detail, tc.tier, tc.multiplier)
			}
		})
	}
}

func TestBeichenUnsplitInputEvidence(t *testing.T) {
	one, two, three, five := int64(1), int64(2), int64(3), int64(5)
	max, negative := int64(math.MaxInt64), int64(-1)
	for _, tc := range []struct {
		name   string
		m      CallMetrics
		reason string
	}{
		{"negative write", CallMetrics{CacheWriteTokens: &negative}, "inconsistent_token_breakdown"},
		{"known categories exceed prompt", CallMetrics{CacheHitTokens: &three, CacheMissTokens: &three}, "inconsistent_token_breakdown"},
		{"partial total mismatch", CallMetrics{CacheHitTokens: &two, TotalTokens: &five}, "inconsistent_token_total"},
		{"reasoning exceeds output", CallMetrics{ReasoningTokens: &two}, "inconsistent_token_breakdown"},
		{"sum overflow", CallMetrics{PromptTokens: &max}, "inconsistent_token_total"},
		{"interrupted", CallMetrics{UsageReason: "response_interrupted"}, "response_interrupted"},
	} {
		m := tc.m
		if m.PromptTokens == nil {
			m.PromptTokens = &five
		}
		m.CompletionTokens, m.State = &one, UsageReported
		m = m.ClassifyBeichenUsage("openai_compatible")
		if m.State != UsagePartial || m.UsageReason != tc.reason || m.CanPriceBeichenUsage("openai_compatible") {
			t.Fatalf("%s: %+v", tc.name, m)
		}
	}
	m := CallMetrics{PromptTokens: &five, CompletionTokens: &one, State: UsageReported}.ClassifyBeichenUsage("openai_compatible")
	got, reason := evaluateBeichenConditional(json.RawMessage(`{"input_price":1,"output_price":2,"cache_read_price":1,"cache_write_price":1}`), m, nil, "", "openai_compatible", false)
	if reason != "" || got.Credits != "700" || m.CacheMissTokens != nil || m.CacheHitTokens != nil || m.CacheWriteTokens != nil {
		t.Fatalf("all three unknown: %+v, %s, %s", m, got.Credits, reason)
	}
}

func TestBeichenGeminiConfirmedUsage(t *testing.T) {
	const protocol = "google_gemini_v1beta"
	const terms = `{"input_price":0.000002,"output_price":0.000004,"cache_read_price":0.000001,"cache_write_1h_price":0.000008}`
	prompt, candidate, cached, thought, tool, total := int64(10), int64(2), int64(4), int64(3), int64(1), int64(16)
	m := CallMetrics{State: UsageReported, PromptTokens: &prompt, CompletionTokens: &candidate, CacheHitTokens: &cached,
		ReasoningTokens: &thought, ToolPromptTokens: &tool, TotalTokens: &total}
	got := m.ClassifyBeichenUsage(protocol)
	if got.State != UsagePartial || got.UsageReason != geminiCacheWriteUnreported || !got.CanPriceBeichenUsage(protocol) ||
		got.CacheWriteTokens != nil || got.CacheMissTokens == nil || *got.CacheMissTokens != 6 {
		t.Fatalf("wrong evidence: %+v", got)
	}
	price, reason := evaluateBeichenConditional(json.RawMessage(terms), got, nil, "", protocol, false)
	if reason != "" || price.Credits != "0.0038" || !strings.Contains(string(price.Detail), `"cache_write_tokens":null`) {
		t.Fatalf("wrong partial price: %+v, %s", price, reason)
	}

	m.CacheHitTokens, m.CompletionTokens = nil, nil
	zeroOutputTotal := prompt + thought + tool
	m.TotalTokens = &zeroOutputTotal
	got = m.ClassifyBeichenUsage(protocol)
	if got.CacheHitTokens != nil || got.CacheMissTokens != nil || got.State != UsagePartial ||
		got.UsageReason != "cache_read_not_in_usage_metadata" || got.CanPriceBeichenUsage(protocol) {
		t.Fatalf("an omitted cache counter became a confirmed zero: %+v", got)
	}
	m.CacheHitTokens, m.CompletionTokens = &cached, nil
	m.TotalTokens = &total
	got = m.ClassifyBeichenUsage(protocol)
	if got.UsageReason != "inconsistent_token_total" || got.CanPriceBeichenUsage(protocol) {
		t.Fatalf("inconsistent Gemini usage could be priced: %+v", got)
	}
}

// BILL-04: both Anthropic cache durations reported with positive counts are
// priced from their own rates instead of being written off as unknown.
func TestBeichenMixedCacheWritePricing(t *testing.T) {
	const timed = `{"billing_mode":"token","input_price":"0.000001","output_price":"0.000002",
		"cache_read_price":"0.0000005","cache_write_price":"0.0000004","cache_write_1h_price":"0.0000007"}`
	prompt, output, read := int64(1), int64(0), int64(0)
	five, one := int64(3), int64(4)
	write := five + one
	metrics := CallMetrics{PromptTokens: &prompt, CompletionTokens: &output, CacheHitTokens: &read,
		CacheWriteTokens: &write, cacheWrite5m: &five, cacheWrite1h: &one}
	got, reason := evaluateBeichenConditional(json.RawMessage(timed), metrics, nil, "mixed", "anthropic", false)
	if reason != "" || got.Credits != "0.0005" || got.Tier != "base" {
		t.Fatalf("mixed credits=%s tier=%s reason=%s detail=%s", got.Credits, got.Tier, reason, got.Detail)
	}
	const noHour = `{"billing_mode":"token","input_price":"0.000001","output_price":"0.000002",
		"cache_read_price":"0.0000005","cache_write_price":"0.0000004"}`
	if _, reason := evaluateBeichenConditional(json.RawMessage(noHour), metrics, nil, "mixed", "anthropic", false); reason != "unknown_cache_ttl" {
		t.Fatalf("missing 1h rate reason=%s", reason)
	}
	if _, reason := evaluateBeichenConditional(json.RawMessage(timed), CallMetrics{PromptTokens: &prompt,
		CompletionTokens: &output, CacheHitTokens: &read, CacheWriteTokens: &write,
		cacheWrite5m: &five, cacheWrite1h: &one}, nil, "mixed", "google_gemini_v1beta", false); reason == "" {
		t.Fatal("mixed TTL accepted for a non-Anthropic protocol")
	}
}
