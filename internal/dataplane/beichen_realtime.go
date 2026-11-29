package dataplane

import (
	"bytes"
	"encoding/json"
)

// Realtime beta and GA expose VAD at different levels of the session.
func realtimeAutomaticSetting(session map[string]json.RawMessage, fallback bool) bool {
	detection := realtimeTurnDetection(session)
	if bytes.Equal(bytes.TrimSpace(detection), []byte("null")) {
		return false
	}
	if settings := jsonObject(detection); settings != nil {
		return !bytes.Equal(bytes.TrimSpace(settings["create_response"]), []byte("false"))
	}
	return fallback
}

func realtimeTurnDetection(session map[string]json.RawMessage) json.RawMessage {
	if input := jsonObject(jsonObject(session["audio"])["input"]); input["turn_detection"] != nil {
		return input["turn_detection"]
	}
	return session["turn_detection"]
}

func realtimeIdleGeneration(session map[string]json.RawMessage, fallback bool) bool {
	detection := realtimeTurnDetection(session)
	if detection == nil {
		return fallback
	}
	var timeout int64
	return realtimeAutomaticSetting(session, true) &&
		json.Unmarshal(jsonObject(detection)["idle_timeout_ms"], &timeout) == nil && timeout > 0
}
