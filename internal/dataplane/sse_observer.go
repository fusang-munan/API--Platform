package dataplane

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

const maxSSEEventBytes = 256 << 10

// sseObserver keeps one line and one event. Overflow discards only the
// current event from observation. The proxy forwards all original bytes.
type sseObserver struct {
	adapter        modelbinding.Adapter
	beichen        bool
	expectedModel  string
	modelReported  bool
	review         string
	metrics        ResponseMetrics
	line           []byte
	data           []byte
	eventName      string
	skipLF         bool
	started        bool
	overflow       bool
	longLine       bool
	outputSeen     bool
	terminal       bool
	terminalUsage  bool
	anthropicFinal bool
	incomplete     bool
	failed         bool
	retryable      bool
}

func (s *sseObserver) billable() bool {
	return s.outputSeen || s.terminal
}

func (s *sseObserver) wantsTrailingUsage() bool {
	if !s.terminal || s.failed || s.terminalUsage {
		return false
	}
	switch s.adapter {
	case modelbinding.AdapterOpenaiResponses:
		return true
	case modelbinding.AdapterOpenaiCompatible, modelbinding.AdapterAnthropic:
		if s.adapter == modelbinding.AdapterAnthropic {
			return !s.anthropicFinal
		}
		return s.metrics.PromptTokens == nil || s.metrics.CompletionTokens == nil
	}
	return false
}

// At EOF some upstreams omit the last blank line. A complete data value can
// still supply counters. A broken transport alone cannot certify the terminal.
func (s *sseObserver) finish(cleanEOF bool) {
	terminal := s.terminal
	if len(s.line) != 0 {
		s.endLine()
	}
	data := bytes.TrimSpace(s.data)
	if s.overflow || bytes.Equal(data, []byte("[DONE]")) || json.Valid(data) {
		s.endEvent()
	}
	if !cleanEOF {
		s.terminal = terminal
	}
	if s.adapter == modelbinding.AdapterAnthropic && s.terminal && !s.anthropicFinal && s.metrics.UsageReason == "" {
		s.metrics.UsageReason = "terminal_usage_incomplete"
	}
}

func (s *sseObserver) observe(chunk []byte) {
	for len(chunk) != 0 {
		if s.skipLF {
			s.skipLF = false
			if chunk[0] == '\n' {
				chunk = chunk[1:]
				continue
			}
		}
		end := bytes.IndexAny(chunk, "\r\n")
		if end < 0 {
			s.appendLine(chunk)
			return
		}
		s.appendLine(chunk[:end])
		s.endLine()
		s.skipLF = chunk[end] == '\r'
		chunk = chunk[end+1:]
	}
}

func (s *sseObserver) appendLine(part []byte) {
	if len(part) == 0 || s.longLine {
		return
	}
	room := maxSSEEventBytes - len(s.line)
	s.line = appendSSE(s.line, part[:min(room, len(part))])
	s.longLine = len(part) > room
}

func appendSSE(dst, part []byte) []byte {
	if size := len(dst) + len(part); size > cap(dst) {
		grown := make([]byte, len(dst), min(maxSSEEventBytes, max(size, 2*cap(dst), 4<<10)))
		copy(grown, dst)
		dst = grown
	}
	return append(dst, part...)
}

func (s *sseObserver) endLine() {
	line := s.line
	s.line = s.line[:0]
	if !s.started {
		s.started = true
		line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
	}
	if s.longLine {
		s.longLine = false
		if bytes.HasPrefix(line, []byte("event:")) {
			s.eventName = ""
			s.overflow = true
		} else if bytes.HasPrefix(line, []byte("data:")) {
			s.overflow = true
		}
		return
	}
	if len(line) == 0 {
		s.dispatchEvent()
		return
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch {
	case bytes.Equal(field, []byte("event")):
		s.eventName = ""
		switch string(value) {
		case "error", "response.failed", "response.completed", "response.done", "response.incomplete", "response.usage",
			"message_start", "message_stop", "message_delta",
			"image_generation.completed", "image_edit.completed", "transcript.text.done",
			"image_generation.partial_image", "image_edit.partial_image", "transcript.text.delta":
			s.eventName = string(value)
		}
	case bytes.Equal(field, []byte("data")) && !s.overflow:
		// A few compatible streams delimit complete JSON objects by a single
		// newline. Keep standard multi-line data when the current JSON is open.
		next := bytes.TrimSpace(value)
		if (bytes.HasPrefix(next, []byte("{")) || bytes.Equal(next, []byte("[DONE]"))) && s.hasCompleteData() {
			s.dispatchEvent()
		}
		if len(value)+len(s.data)+1 > maxSSEEventBytes {
			s.overflow = true
			return
		}
		s.data = appendSSE(s.data, value)
		s.data = appendSSE(s.data, []byte{'\n'})
	}
}

func (s *sseObserver) hasCompleteData() bool {
	data := bytes.TrimSpace(s.data)
	return bytes.Equal(data, []byte("[DONE]")) || bytes.HasSuffix(data, []byte("}")) && json.Valid(data)
}

func (s *sseObserver) dispatchEvent() {
	s.endEvent()
	s.data = s.data[:0]
	s.eventName = ""
	s.overflow = false
}

func (s *sseObserver) endEvent() {
	if s.terminal && s.adapter != modelbinding.AdapterGoogleGeminiV1beta {
		if s.wantsTrailingUsage() && !s.overflow {
			s.captureTrailingUsage(bytes.TrimSpace(s.data))
		}
		return
	}
	if s.overflow {
		if s.metrics.UsageReason == "" {
			s.metrics.UsageReason = "usage_observation_limit"
		}
		if s.beichen {
			s.incomplete = true
			s.review = beichenUnsupportedPrice
		}
		// Trust a protocol terminal event name even if its JSON body exceeds the
		// observation limit. Its metrics remain unavailable.
		if s.eventName == "error" || s.eventName == "response.failed" {
			s.failed = true
			s.retryable = s.eventName == "error"
		}
		s.noteTerminal(s.eventName)
		if s.adapter == modelbinding.AdapterOpenaiImages &&
			(s.eventName == "image_generation.partial_image" || s.eventName == "image_edit.partial_image") {
			s.outputSeen = true
		}
		return
	}
	data := bytes.TrimSpace(s.data)
	if len(data) == 0 {
		return
	}
	if bytes.Equal(data, []byte("[DONE]")) && s.eventName != "error" && s.eventName != "response.failed" {
		if s.adapter == modelbinding.AdapterOpenaiCompatible && !s.failed {
			s.terminal = true
		}
		return
	}
	payload := jsonObject(data)
	eventType := rawString(payload["type"])
	if eventType == "" {
		eventType = s.eventName
	}
	eventError := jsonObject(payload["error"])
	anthropicStart := s.adapter == modelbinding.AdapterAnthropic &&
		(eventType == "message_start" || s.eventName == "message_start")
	completionBeforeStart, totalBeforeStart := s.metrics.CompletionTokens, s.metrics.TotalTokens
	if s.adapter == modelbinding.AdapterAnthropic && !anthropicStart &&
		anthropicOutputUsage(payload, eventType, s.eventName) {
		s.anthropicFinal = true
	}
	if s.adapter == modelbinding.AdapterOpenaiResponses {
		if id := responsesEventID(payload); id != "" && s.metrics.UpstreamResponseID != "" && id != s.metrics.UpstreamResponseID {
			s.metrics.UsageReason = "conflicting_response_id"
			s.incomplete = true
			if s.beichen && s.review == "" {
				s.review = beichenIncompleteUsage
			}
			return
		}
	}
	if s.eventName == "error" || s.eventName == "response.failed" || eventType == "error" || eventType == "response.failed" || eventError != nil {
		// The frame that ends a stream can be the first one to disclose the
		// actual model or an unsuitable tariff. Review it before marking the
		// attempt failed; otherwise a substituted no-price model is billed at
		// the dispatched model's rate.
		if s.beichen {
			if s.review == "" {
				s.review = beichenPayloadReview(data, s.expectedModel, false)
			}
			s.modelReported = s.modelReported || beichenModelReported(payload, s.expectedModel)
		}
		if !s.failed {
			s.metrics.applyPayload(s.adapter, payload)
		}
		s.failed = true
		s.retryable = s.eventName == "error" || eventType == "error" ||
			retryableSSECode(rawString(eventError["code"])) || retryableSSECode(rawString(eventError["type"]))
		return
	}
	if payload == nil || eventType == "ping" || s.failed {
		if s.beichen && payload == nil && s.review == "" {
			s.review = beichenUnsupportedPrice
		}
		return
	}
	if s.beichen && s.review == "" {
		s.review = beichenPayloadReview(data, s.expectedModel, false)
		s.modelReported = s.modelReported || beichenModelReported(payload, s.expectedModel)
	}
	responsesDone := s.adapter == modelbinding.AdapterOpenaiResponses &&
		(responsesTerminalEvent(eventType) || responsesTerminalEvent(s.eventName))
	if s.beichen && responsesDone {
		response := jsonObject(payload["response"])
		status := rawString(response["status"])
		incompleteEvent := eventType == "response.incomplete" || s.eventName == "response.incomplete"
		limited := eventType != "response.completed" && s.eventName != "response.completed" &&
			beichenResponsesOutputLimited(response)
		s.incomplete = s.incomplete || ((incompleteEvent || (status != "" && status != "completed")) &&
			!limited)
	}
	if responsesDone {
		var snapshot ResponseMetrics
		snapshot.applyPayload(s.adapter, payload)
		s.terminalUsage = snapshot.PromptTokens != nil && snapshot.CompletionTokens != nil
	}
	conflictingResponseID := s.metrics.UsageReason == "conflicting_response_id"
	if s.beichen && (responsesDone || (s.adapter == modelbinding.AdapterOpenaiCompatible && jsonObject(payload["usage"]) != nil)) {
		s.metrics.applyUsageSnapshot(s.adapter, payload)
	} else {
		if !s.beichen && s.metrics.UsageReason == "usage_observation_limit" && (jsonObject(payload["usage"]) != nil ||
			jsonObject(jsonObject(payload["response"])["usage"]) != nil || jsonObject(payload["usageMetadata"]) != nil) {
			s.metrics.UsageReason = ""
		}
		s.metrics.applyPayload(s.adapter, payload)
	}
	if conflictingResponseID {
		s.metrics.UsageReason = "conflicting_response_id"
	}
	if anthropicStart {
		if s.anthropicFinal {
			// A repeated start frame cannot erase output already confirmed by
			// message_delta or a usage-bearing terminal event.
			s.metrics.CompletionTokens, s.metrics.TotalTokens = completionBeforeStart, totalBeforeStart
		} else {
			// message_start can advertise a provisional output count (including
			// zero). Only message_delta or a usage-bearing terminal makes it final.
			s.metrics.CompletionTokens, s.metrics.TotalTokens = nil, nil
		}
	}
	s.noteTerminal(eventType)
	s.noteTerminal(s.eventName)
	s.outputSeen = s.outputSeen || sseHasOutput(s.adapter, eventType, payload)
	if s.adapter == modelbinding.AdapterGoogleGeminiV1beta {
		var candidates []struct {
			FinishReason string `json:"finishReason"`
		}
		if json.Unmarshal(payload["candidates"], &candidates) == nil {
			for _, candidate := range candidates {
				s.terminal = s.terminal || (candidate.FinishReason != "" && candidate.FinishReason != "FINISH_REASON_UNSPECIFIED")
			}
		}
		promptFeedback := jsonObject(payload["promptFeedback"])
		s.terminal = s.terminal || strings.HasPrefix(rawString(promptFeedback["blockReason"]), "BLOCK_REASON_") &&
			rawString(promptFeedback["blockReason"]) != "BLOCK_REASON_UNSPECIFIED"
	}
}

func anthropicOutputUsage(payload map[string]json.RawMessage, events ...string) bool {
	final := false
	for _, event := range events {
		switch event {
		case "message_delta", "message_stop":
			final = true
		}
	}
	if !final {
		return false
	}
	for _, usage := range []map[string]json.RawMessage{
		jsonObject(payload["usage"]),
		jsonObject(jsonObject(payload["message"])["usage"]),
	} {
		if raw, present := usage["output_tokens"]; present && len(bytes.TrimSpace(raw)) != 0 &&
			!bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return true
		}
	}
	return false
}

func (s *sseObserver) captureTrailingUsage(data []byte) {
	payload := jsonObject(data)
	if payload == nil {
		return
	}
	event := rawString(payload["type"])
	if event == "" {
		event = s.eventName
	}
	switch s.adapter {
	case modelbinding.AdapterOpenaiCompatible:
		choices := bytes.TrimSpace(payload["choices"])
		if event == "error" || len(choices) != 0 && !bytes.Equal(choices, []byte("[]")) && !bytes.Equal(choices, []byte("null")) {
			return
		}
	case modelbinding.AdapterOpenaiResponses:
		if event != "" && event != "response.usage" && event != "response.completed" && event != "response.done" {
			return
		}
	case modelbinding.AdapterAnthropic:
		if event != "" && event != "message_delta" && event != "message_stop" {
			return
		}
	}
	if jsonObject(payload["error"]) != nil {
		return
	}
	var snapshot ResponseMetrics
	snapshot.applyPayload(s.adapter, payload)
	if !snapshot.HasTokenUsage() || (snapshot.UpstreamResponseID != "" && s.metrics.UpstreamResponseID != "" &&
		snapshot.UpstreamResponseID != s.metrics.UpstreamResponseID) {
		return
	}
	if s.beichen {
		if s.review == "" {
			s.review = beichenPayloadReview(data, s.expectedModel, false)
		}
		s.modelReported = s.modelReported || beichenModelReported(payload, s.expectedModel)
	}
	// Post-terminal frames without their own terminal marker can fill the
	// observed row, but are insufficient to authorize a new price decision.
	status := rawString(jsonObject(payload["response"])["status"])
	completeResponse := snapshot.PromptTokens != nil && snapshot.CompletionTokens != nil &&
		(event == "response.usage" || event == "response.completed" || event == "response.done") &&
		(event == "response.usage" || status == "" || status == "completed") && snapshot.UpstreamResponseID != ""
	if s.adapter == modelbinding.AdapterOpenaiResponses && completeResponse {
		s.metrics.applyUsageSnapshot(s.adapter, payload)
		s.terminalUsage = true
	} else {
		s.metrics.applyPayload(s.adapter, payload)
		if s.metrics.UsageReason == "" {
			s.metrics.UsageReason = "usage_after_terminal"
		}
	}
	if s.adapter != modelbinding.AdapterOpenaiResponses {
		s.terminalUsage = true
	}
}

func (s *sseObserver) noteTerminal(eventType string) {
	if s.failed {
		return
	}
	if !s.beichen && eventType == "response.incomplete" {
		s.incomplete = true
	}
	if (s.adapter == modelbinding.AdapterAnthropic && eventType == "message_stop") ||
		(s.adapter == modelbinding.AdapterOpenaiResponses && responsesTerminalEvent(eventType)) ||
		(s.adapter == modelbinding.AdapterOpenaiImages && (eventType == "image_generation.completed" || eventType == "image_edit.completed")) ||
		(s.adapter == modelbinding.AdapterOpenaiAudio && eventType == "transcript.text.done") {
		s.terminal = true
	}
}

func responsesTerminalEvent(eventType string) bool {
	switch eventType {
	case "response.completed", "response.done", "response.incomplete", "response.failed":
		return true
	}
	return false
}

func retryableSSECode(value string) bool {
	switch value {
	case "server_is_overloaded", "overloaded_error", "service_unavailable", "service_unavailable_error", "upstream_unavailable":
		return true
	default:
		return false
	}
}
