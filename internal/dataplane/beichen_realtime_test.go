package dataplane

import (
	"testing"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

func TestRealtimeVADSettingAndCacheUsage(t *testing.T) {
	for _, tc := range []struct {
		settings string
		want     bool
	}{
		{`{"turn_detection":{"type":"server_vad"}}`, true},
		{`{"turn_detection":null}`, false},
		{`{"audio":{"input":{"turn_detection":{"create_response":false}}}}`, false},
		{`{"audio":{"input":{"turn_detection":{"create_response":true}}}}`, true},
	} {
		if got := realtimeAutomaticSetting(jsonObject([]byte(tc.settings)), true); got != tc.want {
			t.Errorf("VAD setting %s: got %t want %t", tc.settings, got, tc.want)
		}
	}
	idle := jsonObject([]byte(`{"audio":{"input":{"turn_detection":{"create_response":true,"idle_timeout_ms":5000}}}}`))
	if !realtimeIdleGeneration(idle, false) {
		t.Fatal("active idle generation was not detected")
	}
	if realtimeIdleGeneration(jsonObject([]byte(`{"turn_detection":null}`)), true) {
		t.Fatal("disabling turn detection left idle generation enabled")
	}
	payload := []byte(`{"type":"response.done","response":{"id":"rt-1","usage":{"input_tokens":10,"output_tokens":2,"input_token_details":{"cached_tokens":3}}}}`)
	metrics := parseJSONResponseMetrics(modelbinding.AdapterOpenaiRealtime, payload)
	if metrics.UpstreamResponseID != "rt-1" || !tokenIs(metrics.PromptTokens, 10) ||
		!tokenIs(metrics.CompletionTokens, 2) || !tokenIs(metrics.CacheHitTokens, 3) {
		t.Fatalf("unexpected Realtime usage: %+v", metrics)
	}
}
