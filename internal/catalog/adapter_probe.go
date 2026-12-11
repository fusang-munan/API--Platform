package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type RouteProbe struct {
	BaseURL    string
	Credential string
	Client     *http.Client
}

const bindingProbeTimeout = 8 * time.Second

type BindingRouteProbeEndpoint string

const (
	BindingRouteProbeChatCompletions       BindingRouteProbeEndpoint = "chat_completions"
	BindingRouteProbeResponses             BindingRouteProbeEndpoint = "responses"
	BindingRouteProbeMessages              BindingRouteProbeEndpoint = "messages"
	BindingRouteProbeImagesGenerations     BindingRouteProbeEndpoint = "images_generations"
	BindingRouteProbeGenerateContent       BindingRouteProbeEndpoint = "generate_content"
	BindingRouteProbeStreamGenerateContent BindingRouteProbeEndpoint = "stream_generate_content"
	BindingRouteProbeEmbedContent          BindingRouteProbeEndpoint = "embed_content"
)

var bindingRouteProbeOrder = []BindingRouteProbeEndpoint{
	BindingRouteProbeChatCompletions,
	BindingRouteProbeResponses,
	BindingRouteProbeMessages,
	BindingRouteProbeImagesGenerations,
	BindingRouteProbeGenerateContent,
	BindingRouteProbeStreamGenerateContent,
	BindingRouteProbeEmbedContent,
}

// ProbeUsage contains native protocol counts. Missing counters remain nil.
// Reason records why reported counters cannot be trusted. Any non-empty reason
// makes all counters unavailable to callers.
type ProbeUsage struct {
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens *int64
	Reason                                                       string
	// Evidence keeps the raw usage object when counters contradict each other.
	Evidence json.RawMessage
}

// AccountingErrorCode distinguishes contradictory upstream evidence from
// malformed or out-of-range counters. Both cases make the counts unusable.
func (usage ProbeUsage) AccountingErrorCode() string {
	switch {
	case usage.Reason == "":
		return ""
	case strings.HasPrefix(usage.Reason, "conflicting_"):
		return "probe_usage_conflict"
	default:
		return "invalid_usage"
	}
}

type RouteProbeStep struct {
	Usage       ProbeUsage                `json:"-"`
	ResponseID  uuid.UUID                 `json:"-"`
	Endpoint    BindingRouteProbeEndpoint `json:"endpoint"`
	Path        string                    `json:"path"`
	Adapter     modelbinding.Adapter      `json:"adapter"`
	HTTPStatus  int                       `json:"http_status"`
	OK          bool                      `json:"ok"`
	DurationMS  int64                     `json:"duration_ms"`
	Error       string                    `json:"error,omitempty"`
	FailureCode string                    `json:"-"`
}

func TokenProbeEndpoint(protocol string) (BindingRouteProbeEndpoint, bool) {
	switch modelbinding.Adapter(protocol) {
	case modelbinding.AdapterOpenaiCompatible:
		return BindingRouteProbeChatCompletions, true
	case modelbinding.AdapterOpenaiResponses:
		return BindingRouteProbeResponses, true
	case modelbinding.AdapterAnthropic:
		return BindingRouteProbeMessages, true
	case modelbinding.AdapterGoogleGeminiV1beta:
		return BindingRouteProbeGenerateContent, true
	default:
		return "", false
	}
}

func BindingRouteProbeOrder() []BindingRouteProbeEndpoint {
	out := make([]BindingRouteProbeEndpoint, len(bindingRouteProbeOrder))
	copy(out, bindingRouteProbeOrder)
	return out
}

// BindingRouteProbeEndpointsForModel returns the endpoints worth probing for a model.
// Chat models skip /v1/images/generations to avoid slow upstream failures blocking saves.
func BindingRouteProbeEndpointsForModel(modelID string) []BindingRouteProbeEndpoint {
	if IsImageGenerationModel(modelID) {
		return []BindingRouteProbeEndpoint{BindingRouteProbeImagesGenerations}
	}
	chat := []BindingRouteProbeEndpoint{
		BindingRouteProbeChatCompletions,
		BindingRouteProbeResponses,
		BindingRouteProbeMessages,
	}
	if geminiEmbeddingModel(modelID) {
		return []BindingRouteProbeEndpoint{BindingRouteProbeEmbedContent}
	}
	if IsGeminiFamilyModel(modelID) {
		return append([]BindingRouteProbeEndpoint{BindingRouteProbeGenerateContent, BindingRouteProbeStreamGenerateContent}, chat...)
	}
	return chat
}

func geminiEmbeddingModel(modelID string) bool {
	return IsGeminiFamilyModel(modelID) && containsToken(NormalizeSignal(modelID), "embed")
}

func probeHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func NewRouteProbe(baseURL, credential string) *RouteProbe {
	return &RouteProbe{
		BaseURL:    strings.TrimSpace(baseURL),
		Credential: strings.TrimSpace(credential),
		Client:     probeHTTPClient(bindingProbeTimeout),
	}
}

type bindingProbeRequest struct {
	path      string
	body      []byte
	adapter   modelbinding.Adapter
	anthropic bool
}

func bindingProbeRequests(model string) ([]bindingProbeRequest, error) {
	chatBody, err := json.Marshal(map[string]any{
		"model":      model,
		"messages":   []any{map[string]any{"role": "user", "content": "Reply with OK."}},
		"max_tokens": 1,
	})
	if err != nil {
		return nil, err
	}
	responsesBody, err := json.Marshal(map[string]any{
		"model":             model,
		"input":             "Reply with OK.",
		"max_output_tokens": 1,
	})
	if err != nil {
		return nil, err
	}
	messagesBody, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 1,
		"messages":   []any{map[string]any{"role": "user", "content": "Reply with OK."}},
	})
	if err != nil {
		return nil, err
	}
	imagesBody, err := json.Marshal(map[string]any{
		"model":  model,
		"prompt": "probe",
		"size":   "256x256",
		"n":      1,
	})
	if err != nil {
		return nil, err
	}
	return []bindingProbeRequest{
		{path: "/v1/chat/completions", body: chatBody, adapter: modelbinding.AdapterOpenaiCompatible},
		{path: "/v1/responses", body: responsesBody, adapter: modelbinding.AdapterOpenaiResponses},
		{path: "/v1/messages", body: messagesBody, adapter: modelbinding.AdapterAnthropic, anthropic: true},
		{path: "/v1/images/generations", body: imagesBody, adapter: modelbinding.AdapterOpenaiImages},
	}, nil
}

func bindingProbeRequestForEndpoint(model string, endpoint BindingRouteProbeEndpoint) (bindingProbeRequest, error) {
	switch endpoint {
	case BindingRouteProbeGenerateContent, BindingRouteProbeStreamGenerateContent, BindingRouteProbeEmbedContent:
		path, body, err := GeminiProbeRequest(model, endpoint)
		return bindingProbeRequest{path: path, body: body, adapter: modelbinding.AdapterGoogleGeminiV1beta}, err
	}
	requests, err := bindingProbeRequests(model)
	if err != nil {
		return bindingProbeRequest{}, err
	}
	switch endpoint {
	case BindingRouteProbeChatCompletions:
		return requests[0], nil
	case BindingRouteProbeResponses:
		return requests[1], nil
	case BindingRouteProbeMessages:
		return requests[2], nil
	case BindingRouteProbeImagesGenerations:
		return requests[3], nil
	default:
		return bindingProbeRequest{}, fmt.Errorf("unknown binding route probe endpoint %q", endpoint)
	}
}

func GeminiProbeRequest(model string, endpoint BindingRouteProbeEndpoint) (string, []byte, error) {
	if endpoint == BindingRouteProbeEmbedContent {
		body, err := json.Marshal(map[string]any{
			"model":   "models/" + strings.TrimPrefix(model, "models/"),
			"content": map[string]any{"parts": []map[string]string{{"text": "probe"}}},
		})
		return GeminiModelPath(model, "embedContent"), body, err
	}
	operation := "generateContent"
	if endpoint == BindingRouteProbeStreamGenerateContent {
		operation = "streamGenerateContent"
	}
	body, err := json.Marshal(map[string]any{
		"contents":         []any{map[string]any{"role": "user", "parts": []map[string]string{{"text": "Reply with OK."}}}},
		"generationConfig": map[string]int{"maxOutputTokens": 1},
	})
	return GeminiModelPath(model, operation), body, err
}

func (p *RouteProbe) ProbeStep(ctx context.Context, upstreamModelID string, endpoint BindingRouteProbeEndpoint) (RouteProbeStep, error) {
	return p.probeStep(ctx, upstreamModelID, endpoint, false)
}

// ProbeTokenStep verifies the protocol with one short embedding or one capped
// generation request. It returns sanitized failures for the scheduler.
func (p *RouteProbe) ProbeTokenStep(ctx context.Context, upstreamModelID, protocol string) (RouteProbeStep, error) {
	endpoint, ok := TokenProbeEndpoint(protocol)
	if !ok {
		return RouteProbeStep{}, errors.New("protocol does not support a one-token probe")
	}
	if endpoint == BindingRouteProbeGenerateContent && geminiEmbeddingModel(upstreamModelID) {
		endpoint = BindingRouteProbeEmbedContent
	}
	return p.probeStep(ctx, upstreamModelID, endpoint, true)
}

func (p *RouteProbe) probeStep(ctx context.Context, upstreamModelID string, endpoint BindingRouteProbeEndpoint, validateResponse bool) (RouteProbeStep, error) {
	upstreamModelID = strings.TrimSpace(upstreamModelID)
	if upstreamModelID == "" {
		return RouteProbeStep{}, errors.New("upstream model id is required")
	}
	if p == nil || p.BaseURL == "" || p.Credential == "" {
		return RouteProbeStep{}, errors.New("route probe is not configured")
	}
	item, err := bindingProbeRequestForEndpoint(upstreamModelID, endpoint)
	if err != nil {
		return RouteProbeStep{}, err
	}
	step := RouteProbeStep{Endpoint: endpoint, Path: item.path, Adapter: item.adapter}
	client := p.Client
	if client == nil {
		client = NewRouteProbe(p.BaseURL, p.Credential).Client
	}
	var target string
	native := item.adapter == modelbinding.AdapterGoogleGeminiV1beta
	if native {
		target, err = GeminiUpstreamURL(p.BaseURL, item.path, "")
	} else {
		target, err = probeTargetURL(probeBaseForRequest(p.BaseURL, item.anthropic), item.path)
	}
	if err != nil {
		step.Error = err.Error()
		step.FailureCode = "network_error"
		return step, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(item.body))
	if err != nil {
		return RouteProbeStep{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if validateResponse {
		req.Header.Set("X-Nebula-Probe", "1")
		req.Header.Set("User-Agent", "Nebula-Probe/1.0")
	}
	if item.anthropic {
		req.Header.Set("x-api-key", p.Credential)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if native {
		req.Header.Set("x-goog-api-key", p.Credential)
	} else {
		req.Header.Set("Authorization", "Bearer "+p.Credential)
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		step.DurationMS = time.Since(started).Milliseconds()
		step.FailureCode = probeTransportError(err)
		if validateResponse {
			step.Error = step.FailureCode
		} else {
			step.Error = err.Error()
		}
		return step, nil
	}
	defer resp.Body.Close()
	step.ResponseID = BeichenProbeResponseID(req.URL, resp.Header)
	step.HTTPStatus = resp.StatusCode
	step.OK = probeEndpointSuccess(resp.StatusCode)
	if !step.OK {
		step.FailureCode = "http_error"
		step.Error = fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode)
	}
	if validateResponse || native {
		const maxBody = 64 << 10
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		var fields map[string]json.RawMessage
		if validateResponse && err == nil && len(body) <= maxBody && json.Unmarshal(body, &fields) == nil {
			raw := fields["usage"]
			if endpoint == BindingRouteProbeGenerateContent {
				raw = fields["usageMetadata"]
			}
			var counters usage.CallMetrics
			counters.MergeProtocolUsage(item.adapter, raw)
			step.Usage = ProbeUsage{Reason: counters.UsageReason}
			if counters.UsageReason != "" {
				step.Usage.Evidence = append(json.RawMessage(nil), raw...)
			}
			if counters.UsageReason == "" {
				step.Usage.InputTokens = counters.PromptTokens
				step.Usage.OutputTokens = counters.CompletionTokens
				step.Usage.CacheReadTokens = counters.CacheHitTokens
				step.Usage.CacheWriteTokens = counters.CacheWriteTokens
			}
		}
		if step.OK {
			valid := validTokenProbeResponse(fields, endpoint)
			if native {
				valid = GeminiProbeResponseOK(body, endpoint)
			}
			switch {
			case err != nil:
				step.FailureCode = probeTransportError(err)
			case len(body) > maxBody || !valid:
				step.FailureCode = "invalid_response"
			}
			step.OK = step.FailureCode == ""
			step.Error = step.FailureCode
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	}
	step.DurationMS = time.Since(started).Milliseconds()
	return step, nil
}

// BeichenProbeResponseID reads only the canonical response header from the
// fixed upstream. The callers disable redirects and never supply this header.
func BeichenProbeResponseID(target *url.URL, header http.Header) uuid.UUID {
	if target == nil || target.Scheme != "https" || !strings.EqualFold(target.Host, "api.beichenapi.com") || target.User != nil {
		return uuid.Nil
	}
	var values []string
	for name, entries := range header {
		if strings.EqualFold(name, "X-Client-Request-ID") {
			values = append(values, entries...)
		}
	}
	if len(values) != 1 || len(values[0]) != 36 {
		return uuid.Nil
	}
	id, err := uuid.Parse(values[0])
	if err != nil || id.String() != values[0] {
		return uuid.Nil
	}
	return id
}

func probeTransportError(err error) string {
	var timeout interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return "timeout"
	}
	return "network_error"
}

func validTokenProbeResponse(fields map[string]json.RawMessage, endpoint BindingRouteProbeEndpoint) bool {
	if !probeResponseObjectOK(fields) {
		return false
	}
	var field string
	switch endpoint {
	case BindingRouteProbeChatCompletions:
		field = "choices"
	case BindingRouteProbeResponses:
		status := string(fields["status"])
		if status == `"failed"` || status == `"cancelled"` {
			return false
		}
		field = "output"
	case BindingRouteProbeMessages:
		field = "content"
	case BindingRouteProbeGenerateContent:
		field = "candidates"
	}
	value := fields[field]
	return len(value) > 0 && value[0] == '['
}

func probeResponseObjectOK(fields map[string]json.RawMessage) bool {
	return fields != nil && (len(fields["error"]) == 0 || string(fields["error"]) == "null")
}

// GeminiProbeResponseOK verifies only the operation that received a response.
// StreamGenerateContent returns a JSON array when alt=sse is omitted.
func GeminiProbeResponseOK(body []byte, endpoint BindingRouteProbeEndpoint) bool {
	if endpoint == BindingRouteProbeStreamGenerateContent {
		var frames []map[string]json.RawMessage
		if json.Unmarshal(body, &frames) != nil {
			return false
		}
		state := geminiProbeState{}
		for _, frame := range frames {
			if !probeResponseObjectOK(frame) || !state.observe(frame) {
				return false
			}
		}
		return state.complete()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || !probeResponseObjectOK(fields) {
		return false
	}
	if endpoint == BindingRouteProbeEmbedContent {
		var embedding struct{ Values []float64 }
		return json.Unmarshal(fields["embedding"], &embedding) == nil && len(embedding.Values) > 0
	}
	state := geminiProbeState{}
	return state.observe(fields) && state.complete()
}

type geminiProbeState struct {
	candidates map[int]geminiProbeCandidate
}

type geminiProbeCandidate struct {
	hasContent bool
	finish     string
}

func (state *geminiProbeState) observe(fields map[string]json.RawMessage) bool {
	rawCandidates := bytes.TrimSpace(fields["candidates"])
	if len(rawCandidates) == 0 || bytes.Equal(rawCandidates, []byte("null")) {
		return true // A stream may end with a usage-only frame.
	}
	var candidates []map[string]json.RawMessage
	if json.Unmarshal(rawCandidates, &candidates) != nil || candidates == nil {
		return false
	}
	if state.candidates == nil {
		state.candidates = make(map[int]geminiProbeCandidate)
	}
	frameIndices := make(map[int]bool, len(candidates))
	for position, candidate := range candidates {
		if candidate == nil {
			return false
		}
		index := position
		if raw, present := candidate["index"]; present &&
			(string(raw) == "null" || json.Unmarshal(raw, &index) != nil || index < 0) {
			return false
		}
		if frameIndices[index] {
			return false
		}
		frameIndices[index] = true
		current := state.candidates[index]
		reason := rawProbeString(candidate["finishReason"])
		if reason != "" && reason != "FINISH_REASON_UNSPECIFIED" {
			current.finish = reason
		}
		var content map[string]json.RawMessage
		if json.Unmarshal(candidate["content"], &content) != nil {
			state.candidates[index] = current
			continue
		}
		var parts []map[string]json.RawMessage
		if json.Unmarshal(content["parts"], &parts) != nil {
			state.candidates[index] = current
			continue
		}
		for _, part := range parts {
			if rawProbeString(part["text"]) != "" || rawProbeString(part["thought"]) != "" ||
				string(part["thought"]) == "true" {
				current.hasContent = true
			}
		}
		state.candidates[index] = current
	}
	return true
}

func (state geminiProbeState) complete() bool {
	for _, candidate := range state.candidates {
		if candidate.finish == "" || (!candidate.hasContent && candidate.finish != "MAX_TOKENS") {
			return false
		}
	}
	return len(state.candidates) > 0
}

func rawProbeString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func (p *RouteProbe) Discover(ctx context.Context, upstreamModelID string) ([]modelbinding.Adapter, error) {
	upstreamModelID = strings.TrimSpace(upstreamModelID)
	if upstreamModelID == "" {
		return nil, errors.New("upstream model id is required")
	}
	if p == nil || p.BaseURL == "" || p.Credential == "" {
		return nil, errors.New("route probe is not configured")
	}
	if _, err := probeTargetURL(p.BaseURL, "/"); err != nil {
		return nil, err
	}
	endpoints := BindingRouteProbeEndpointsForModel(upstreamModelID)
	seen := map[modelbinding.Adapter]struct{}{}
	result := make([]modelbinding.Adapter, 0, len(endpoints))
	for _, endpoint := range endpoints {
		step, err := p.ProbeStep(ctx, upstreamModelID, endpoint)
		if err != nil {
			return nil, err
		}
		if !step.OK {
			continue
		}
		if _, ok := seen[step.Adapter]; ok {
			continue
		}
		seen[step.Adapter] = struct{}{}
		result = append(result, step.Adapter)
	}
	return result, nil
}

func probeEndpointSuccess(statusCode int) bool {
	return statusCode >= 200 && statusCode < 300
}

func probeBaseForRequest(baseURL string, anthropic bool) string {
	if anthropic {
		return AnthropicUpstreamBase(baseURL)
	}
	return baseURL
}

func probeTargetURL(baseURL, requestPath string) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Hostname() == "" {
		return "", errors.New("invalid probe base URL")
	}
	basePath := strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(basePath, "/v1") && strings.HasPrefix(requestPath, "/v1/") {
		requestPath = requestPath[3:]
	}
	rawPath := strings.TrimRight(parsed.EscapedPath(), "/") + "/" + strings.TrimLeft(requestPath, "/")
	decoded, err := url.PathUnescape(rawPath)
	if err != nil {
		return "", errors.New("invalid probe path")
	}
	parsed.Path, parsed.RawPath = decoded, rawPath
	return parsed.String(), nil
}

func AdaptersFromCatalogSignals(entry ProviderEntry) []modelbinding.Adapter {
	adapters := AdaptersFromSignals(EndpointSignals(entry)...)
	protocols := entry.SupportedProtocols
	if len(protocols) == 0 {
		protocols = extractStringSlice(entry.Raw, "supported_protocols")
	}
	declared := AdaptersFromSignals(protocols...)
	native := modelbinding.AdapterGoogleGeminiV1beta
	// A model name alone does not prove the native route. Keep the existing
	// Chat/Responses baseline until the catalog or a probe confirms v1beta.
	if slices.Contains(adapters, native) || slices.Contains(declared, native) {
		if len(protocols) > 0 {
			adapters = declared
		}
		return expandChatGatewayAdapters(entry.ID, adapters)
	}
	suggestion := SuggestConfiguration(ProviderEntryItem(entry))
	switch suggestion.Category {
	case "image":
		return []modelbinding.Adapter{modelbinding.AdapterOpenaiImages}
	case "embedding":
		return []modelbinding.Adapter{modelbinding.AdapterOpenaiEmbeddings}
	case "rerank":
		return []modelbinding.Adapter{modelbinding.AdapterCohereRerankV2}
	case "audio":
		return []modelbinding.Adapter{modelbinding.AdapterOpenaiAudio}
	case "video":
		return []modelbinding.Adapter{modelbinding.AdapterOpenaiVideo}
	}
	if len(adapters) == 0 {
		return nil
	}
	for _, adapter := range adapters {
		if adapter == modelbinding.AdapterOpenaiImages ||
			adapter == modelbinding.AdapterOpenaiEmbeddings ||
			adapter == modelbinding.AdapterCohereRerankV2 ||
			adapter == modelbinding.AdapterOpenaiAudio ||
			adapter == modelbinding.AdapterOpenaiVideo {
			return []modelbinding.Adapter{adapter}
		}
	}
	return expandChatGatewayAdapters(entry.ID, adapters)
}

func ResolveBindingAdapters(ctx context.Context, probe *RouteProbe, entry ProviderEntry) ([]modelbinding.Adapter, error) {
	if catalogAdapters := AdaptersFromCatalogSignals(entry); len(catalogAdapters) > 0 {
		return catalogAdapters, nil
	}
	if probe != nil {
		return probe.Discover(ctx, entry.ID)
	}
	return DefaultAdaptersForModel(entry.ID), nil
}

func expandChatGatewayAdapters(modelID string, adapters []modelbinding.Adapter) []modelbinding.Adapter {
	return ExpandChatGatewayAdapters(modelID, adapters)
}
