package usage

import (
	"math"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

const geminiCacheWriteUnreported = "cache_write_not_in_usage_metadata"

// ClassifyBeichenUsage preserves nullable native counts even when a terminal
// observation has enough evidence to price only the input as a group.
func (m CallMetrics) ClassifyBeichenUsage(protocol string) CallMetrics {
	if m.State != UsageReported && !(m.State == UsageInterrupted && m.UsageReason == "response_interrupted") {
		if m.State == UsagePartial || m.State == UsageInterrupted {
			return m.classifyObservedInput(protocol)
		}
		return m
	}
	if !m.HasTokenUsage() && m.State == UsageReported {
		m.State, m.UsageReason = UsageMissing, "usage_not_reported"
		return m
	}
	if m.State == UsageReported && m.UsageReason != "" {
		m.State = UsagePartial
		return m.classifyObservedInput(protocol)
	}
	if protocol == string(modelbinding.AdapterGoogleGeminiV1beta) {
		if m.State == UsageReported {
			tokens, reason := normalizeBeichenConditionalTokens(m, protocol)
			if reason != "" {
				m.State, m.UsageReason = UsagePartial, reason
			} else {
				uncached := *m.PromptTokens - *tokens.Read
				m.CacheMissTokens, m.CacheHitTokens = &uncached, tokens.Read
				if m.CompletionTokens == nil {
					m.CompletionTokens = new(int64)
				}
				if tokens.UnconfirmedReason != "" {
					m.State, m.UsageReason = UsagePartial, tokens.UnconfirmedReason
				}
			}
		} else {
			m = m.classifyObservedInput(protocol)
		}
		return m
	}
	tokens, reason := normalizeBeichenConditionalTokens(m, protocol)
	if reason == "" {
		m.CacheMissTokens, m.CacheHitTokens, m.CacheWriteTokens = tokens.Input, tokens.Read, tokens.Write
	} else if reason == "missing_price_or_token_breakdown" {
		m = m.classifyObservedInput(protocol)
	}
	if m.State == UsageReported && (reason != "" || tokens.Unsplit > 0) {
		m.State = UsagePartial
		switch reason {
		case "inconsistent_token_total", "inconsistent_token_breakdown":
			m.UsageReason = reason
		default:
			m.UsageReason = "token_breakdown_unconfirmed"
		}
	}
	return m
}

// A missing output or terminal frame does not erase an independently
// provable input split. Keep the native missing fields and the reason.
func (m CallMetrics) classifyObservedInput(protocol string) CallMetrics {
	if terminalEvidenceBlocked(m.UsageReason) || m.PromptTokens == nil || *m.PromptTokens < 0 {
		return m
	}
	prompt := *m.PromptTokens
	switch protocol {
	case "openai_compatible", "openai_responses", "openai_realtime":
		if m.TotalTokens != nil && (*m.TotalTokens < prompt || m.CompletionTokens != nil && *m.TotalTokens-prompt != *m.CompletionTokens) {
			return m
		}
		tokens := beichenBillableTokens{Input: m.CacheMissTokens, Read: m.CacheHitTokens, Write: m.CacheWriteTokens, TotalIn: prompt}
		if splitBeichenInput(&tokens) == "" {
			m.CacheMissTokens, m.CacheHitTokens, m.CacheWriteTokens = tokens.Input, tokens.Read, tokens.Write
		}
	case "anthropic":
		if m.CacheMissTokens == nil {
			m.CacheMissTokens = m.PromptTokens
		}
	case "google_gemini_v1beta":
		if m.CacheMissTokens == nil && m.CacheHitTokens != nil && *m.CacheHitTokens >= 0 && *m.CacheHitTokens <= prompt {
			uncached := prompt - *m.CacheHitTokens
			m.CacheMissTokens = &uncached
		}
	}
	return m
}

// CanPriceBeichenUsage admits terminal input allocations with a unique price
// and Gemini usage whose only unreported charge is cache creation.
func (m CallMetrics) CanPriceBeichenUsage(protocol string) bool {
	if m.State == UsageReported {
		return true
	}
	if m.State != UsagePartial {
		return false
	}
	if protocol == string(modelbinding.AdapterGoogleGeminiV1beta) {
		if m.UsageReason != geminiCacheWriteUnreported {
			return false
		}
		tokens, reason := normalizeBeichenConditionalTokens(m, protocol)
		return reason == "" && tokens.UnconfirmedReason == geminiCacheWriteUnreported
	}
	if m.UsageReason != "token_breakdown_unconfirmed" {
		return false
	}
	tokens, reason := normalizeBeichenConditionalTokens(m, protocol)
	return reason == "" && tokens.Unsplit > 0
}

func normalizeBeichenConditionalTokens(m CallMetrics, protocol string) (beichenBillableTokens, string) {
	var t beichenBillableTokens
	for _, count := range []*int64{m.PromptTokens, m.CompletionTokens, m.TotalTokens, m.CacheHitTokens, m.CacheMissTokens, m.CacheWriteTokens, m.ReasoningTokens, m.ToolPromptTokens} {
		if count != nil && *count < 0 {
			return t, "inconsistent_token_breakdown"
		}
	}
	if protocol == string(modelbinding.AdapterGoogleGeminiV1beta) {
		return normalizeGeminiTokens(m)
	}
	if m.PromptTokens == nil || m.CompletionTokens == nil {
		return t, "missing_price_or_token_breakdown"
	}
	t.Input, t.Read, t.Write = m.CacheMissTokens, m.CacheHitTokens, m.CacheWriteTokens
	t.TotalIn, t.Output = *m.PromptTokens, *m.CompletionTokens
	if m.ReasoningTokens != nil && *m.ReasoningTokens > t.Output {
		return t, "inconsistent_token_breakdown"
	}
	switch protocol {
	case "anthropic":
		if t.Input != nil && *t.Input != t.TotalIn {
			return t, "inconsistent_token_breakdown"
		}
		t.Input = m.PromptTokens
		if m.TotalTokens != nil && *m.TotalTokens >= t.Output {
			t.TotalIn = *m.TotalTokens - t.Output
		} else {
			for _, cache := range []*int64{t.Read, t.Write} {
				if cache == nil {
					return t, "missing_price_or_token_breakdown"
				}
				if *cache > math.MaxInt64-t.TotalIn {
					return t, "inconsistent_token_breakdown"
				}
				t.TotalIn += *cache
			}
		}
	case "openai_compatible", "openai_responses", "openai_realtime":
	default:
		return t, "unsupported_pricing_protocol"
	}
	if t.Output > math.MaxInt64-t.TotalIn || (m.TotalTokens != nil && *m.TotalTokens != t.TotalIn+t.Output) {
		return t, "inconsistent_token_total"
	}
	reason := splitBeichenInput(&t)
	return t, reason
}

func splitBeichenInput(t *beichenBillableTokens) string {
	remaining, unknown := t.TotalIn, 0
	parts := []**int64{&t.Input, &t.Read, &t.Write}
	for _, part := range parts {
		if *part == nil {
			unknown++
			continue
		}
		if **part < 0 || **part > remaining {
			return "inconsistent_token_breakdown"
		}
		remaining -= **part
	}
	if unknown == 0 && remaining != 0 {
		return "inconsistent_token_breakdown"
	}
	if unknown <= 1 || remaining == 0 {
		for _, part := range parts {
			if *part == nil {
				*part = &remaining
			}
		}
	} else {
		t.Unsplit = remaining
	}
	return ""
}

func normalizeGeminiTokens(m CallMetrics) (beichenBillableTokens, string) {
	var t beichenBillableTokens
	if m.PromptTokens == nil || (m.CompletionTokens == nil && m.TotalTokens == nil) {
		return t, "missing_price_or_token_breakdown"
	}
	// Gemini's native counters are proto3 scalars. A zero count can be
	// omitted. Cache creation has no native counter and stays unknown.
	t.Read, t.Write = m.CacheHitTokens, m.CacheWriteTokens
	if t.Read == nil {
		// Gemini omits default scalar values. Without cachedContentTokenCount
		// the cached and uncached portions of promptTokenCount are unknown.
		return t, "cache_read_not_in_usage_metadata"
	}
	prompt := *m.PromptTokens
	if *t.Read > prompt {
		return t, "inconsistent_token_breakdown"
	}
	uncached := prompt - *t.Read
	if m.CacheMissTokens != nil && *m.CacheMissTokens != uncached {
		return t, "inconsistent_token_breakdown"
	}

	// Tools consume additional input. Thoughts are additional output.
	tool, thoughts, candidates := int64(0), int64(0), int64(0)
	if m.ToolPromptTokens != nil {
		tool = *m.ToolPromptTokens
	}
	if m.ReasoningTokens != nil {
		thoughts = *m.ReasoningTokens
	}
	if m.CompletionTokens != nil {
		candidates = *m.CompletionTokens
	}
	if tool > math.MaxInt64-prompt || thoughts > math.MaxInt64-candidates {
		return t, "inconsistent_token_total"
	}
	input := uncached + tool
	t.Input, t.TotalIn, t.Output = &input, prompt+tool, candidates+thoughts
	if t.Output > math.MaxInt64-t.TotalIn || (m.TotalTokens != nil && *m.TotalTokens != t.TotalIn+t.Output) {
		return t, "inconsistent_token_total"
	}
	if t.Write == nil {
		t.UnconfirmedReason = geminiCacheWriteUnreported
	}
	return t, ""
}
