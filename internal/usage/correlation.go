package usage

import (
	"crypto/sha256"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// QuestionContinue is a tool result or harness replay of the open question.
	QuestionContinue = "continue"
	// QuestionNew is human text after a reply that did not ask for a tool.
	QuestionNew = "new"
	// QuestionUnknown has human text but no assistant reply in this body.
	// Resolution then uses the stored finish flag, or the idle gap.
	QuestionUnknown = "unknown"
)

type CallCorrelation struct {
	TaskKey            string
	PreviousResponseID string
	ClientTurnRef      string
	PinnedTurnID       uuid.UUID // Set by the gateway for an already open WebSocket turn.
	ModelID            uuid.UUID
	QuestionState      string
}

func clientTurnRefHash(ref string) []byte {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	// Keep the UUID spellings accepted by older clients equivalent.
	if id, err := uuid.Parse(ref); err == nil {
		ref = id.String()
	}
	digest := sha256.Sum256([]byte(ref))
	return digest[:]
}

type CallMetrics struct {
	UpstreamResponseID string
	PromptTokens       *int64
	CompletionTokens   *int64
	TotalTokens        *int64
	CacheHitTokens     *int64
	CacheMissTokens    *int64
	CacheWriteTokens   *int64
	// These fields retain Anthropic cache-creation evidence across streamed
	// cumulative usage frames. Only the computed total is persisted.
	cacheWrite5m       *int64
	cacheWrite1h       *int64
	cacheWriteReported *int64
	ReasoningTokens    *int64
	ToolPromptTokens   *int64
	// UpstreamCreditMicros is the explicit upstream credit in millionths.
	UpstreamCreditMicros *int64
	BilledSearchUnits    *int64
	State                UsageState
	UsageReason          string
	// CacheTTL is a billing duration directly observed in the response. It
	// is used only when settling a terminal-missing call; empty falls back to
	// the request TTL stored on the call.
	CacheTTL string
	// ReplyClosed is set when the upstream stop flag is known.
	// False means the model asked for a tool and the question is still open.
	ReplyClosed *bool
}

// CacheWriteEvidence returns the Anthropic cache-creation fields exactly as
// the upstream reported them. Only the reconciled total is billed; these
// values let a reviewer reconstruct a conflicting observation.
func (m CallMetrics) CacheWriteEvidence() map[string]int64 {
	evidence := map[string]int64{}
	if m.cacheWrite5m != nil {
		evidence["cache_write_5m_tokens"] = *m.cacheWrite5m
	}
	if m.cacheWrite1h != nil {
		evidence["cache_write_1h_tokens"] = *m.cacheWrite1h
	}
	if m.cacheWriteReported != nil {
		evidence["cache_write_reported_tokens"] = *m.cacheWriteReported
	}
	return evidence
}

func (m CallMetrics) HasUsage() bool {
	return m.HasTokenUsage() || m.UpstreamCreditMicros != nil || m.BilledSearchUnits != nil
}

func (m CallMetrics) HasTokenUsage() bool {
	return m.PromptTokens != nil || m.CompletionTokens != nil || m.TotalTokens != nil ||
		m.CacheHitTokens != nil || m.CacheMissTokens != nil || m.CacheWriteTokens != nil ||
		m.ReasoningTokens != nil || m.ToolPromptTokens != nil
}

type UsageState string

const DefaultReasoningEffort = "medium"

const (
	UsageReported    UsageState = "reported"
	UsagePartial     UsageState = "partial"
	UsageMissing     UsageState = "missing"
	UsageInterrupted UsageState = "interrupted"
)

type CallRoute struct {
	Beichen                bool
	DefinitelyNotSent      bool
	ProviderID             uuid.UUID
	ProviderName           string
	CredentialID           uuid.UUID
	BindingID              uuid.UUID
	UpstreamModelName      string
	CredentialRevision     time.Time
	GroupID                *int64
	PriceSnapshotAt        *time.Time
	PriceUpstreamVersion   *int64
	PriceMultiplierVersion *int64
	PriceSchoolVersion     *int64
	// PriceModel holds the catalog spelling for Beichen settlement and receipts.
	PriceModel string
	// UpstreamStatus is the final HTTP status returned by the upstream, when known.
	// A deterministic 4xx means the request was rejected before any billable work.
	UpstreamStatus int
	// ReasoningEffort is the observed level or the default for an omitted level.
	// A nil value means the gateway could not observe the request.
	ReasoningEffort *string
	// CacheTTL is the verified single duration for cache writes. Empty means unknown.
	CacheTTL string
	// SentAt is the observed upstream write time of this HTTP attempt.
	SentAt time.Time
}

func (route CallRoute) priceModel() string {
	if route.PriceModel != "" {
		return route.PriceModel
	}
	return route.UpstreamModelName
}
