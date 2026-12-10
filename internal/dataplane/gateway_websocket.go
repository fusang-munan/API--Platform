package dataplane

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const (
	socketWriteTimeout = 10 * time.Second
	socketReadTimeout  = 90 * time.Second
	socketPingInterval = 25 * time.Second
)

func (g *Gateway) serveWebSocket(w http.ResponseWriter, r *http.Request) {
	if !g.validateSocketHandshake(w, r) {
		return
	}
	if r.URL.Query().Has("api_key") {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "api_key_query_forbidden", "API keys are not accepted in query parameters.", "")
		return
	}
	if lifecycle.Draining(r.Context()).Err() != nil {
		writeOpenAIError(w, http.StatusServiceUnavailable, "server_error", "server_draining", "Server is stopping.", "")
		return
	}
	key, err := g.authenticateRealtime(r)
	if err != nil {
		writeGatewayAuthenticationError(w, r.URL.Path, err)
		return
	}
	release, ok := g.takeWebSocketSlot(key.OwnerUserID)
	if !ok {
		writeModelCallRejection(w, r.URL.Path, &usage.QuotaError{Code: usage.StudentConcurrencyExceeded})
		return
	}
	defer release()
	if r.URL.Path == "/v1/responses" {
		g.serveResponsesWebSocket(w, r, key)
	} else {
		g.serveRealtimeWebSocket(w, r, key)
	}
}

func (g *Gateway) takeWebSocketSlot(student uuid.UUID) (func(), bool) {
	g.webSocketMu.Lock()
	defer g.webSocketMu.Unlock()
	if g.webSocketCounts[student] >= usage.StudentConcurrencyLimit() {
		return nil, false
	}
	if g.webSocketCounts == nil {
		g.webSocketCounts = make(map[uuid.UUID]int)
	}
	g.webSocketCounts[student]++
	return func() {
		g.webSocketMu.Lock()
		defer g.webSocketMu.Unlock()
		g.webSocketCounts[student]--
		if g.webSocketCounts[student] == 0 {
			delete(g.webSocketCounts, student)
		}
	}, true
}

func (g *Gateway) validateSocketHandshake(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeOpenAIError(w, http.StatusMethodNotAllowed, "invalid_request_error", "invalid_websocket_handshake", "WebSocket requires GET.", "")
		return false
	}
	if !g.validWebSocketOrigin(r) {
		writeOpenAIError(w, http.StatusForbidden, "permission_error", "invalid_websocket_origin", "WebSocket Origin is not permitted.", "")
		return false
	}
	version := r.Header.Values("Sec-WebSocket-Version")
	if len(version) != 1 || strings.TrimSpace(version[0]) != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_websocket_handshake", "WebSocket version 13 is required.", "")
		return false
	}
	key, keyErr := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
	if r.ProtoMajor != 1 || r.ProtoMinor < 1 || !isWebSocketUpgrade(r) || keyErr != nil || len(key) != 16 || len(r.Header.Values("Sec-WebSocket-Key")) != 1 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_websocket_handshake", "Invalid WebSocket upgrade.", "")
		return false
	}
	return true
}

func (g *Gateway) validWebSocketOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	origin, err := url.Parse(origins[0])
	if err != nil || origin.Host == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" ||
		origin.Fragment != "" || (origin.Scheme != "http" && origin.Scheme != "https") {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return origins[0] == g.config.AllowedOrigin || origin.Scheme == scheme && strings.EqualFold(origin.Host, r.Host)
}

func socketProtocolCarriesIdentity(protocol string) bool {
	protocol = strings.ToLower(protocol)
	for _, prefix := range []string{"nebula-api-key.", "openai-insecure-api-key.", "openai-ephemeral-token.", "openai-organization.", "openai-project."} {
		if strings.HasPrefix(protocol, prefix) {
			return true
		}
	}
	return false
}

func clientIdentityProtocol(r *http.Request) string {
	for _, protocol := range websocket.Subprotocols(r) {
		if strings.HasPrefix(protocol, "nebula-api-key.") {
			return protocol
		}
	}
	return ""
}

func upstreamSocketProtocols(r *http.Request) []string {
	var protocols []string
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, token := range strings.Split(line, ",") {
			protocol := strings.TrimSpace(token)
			if protocol != "" && !socketProtocolCarriesIdentity(protocol) {
				protocols = append(protocols, protocol)
			}
		}
	}
	return protocols
}

func socketProtocolOffered(r *http.Request, protocol string) bool {
	for _, offered := range upstreamSocketProtocols(r) {
		if offered == protocol {
			return true
		}
	}
	return false
}

// upgradeClientSocket selects the application protocol negotiated upstream.
// Responses has no upstream yet at its initial handshake and passes an empty
// protocol, so its first application offer is selected and later rechecked.
func (g *Gateway) upgradeClientSocket(w http.ResponseWriter, r *http.Request, negotiatedProtocol string) (*websocket.Conn, error) {
	protocols := make([]string, 0, 2)
	if negotiatedProtocol != "" {
		protocols = append(protocols, negotiatedProtocol)
	} else if offered := upstreamSocketProtocols(r); len(offered) > 0 {
		protocols = append(protocols, offered[0])
	}
	if identity := clientIdentityProtocol(r); identity != "" {
		protocols = append(protocols, identity)
	}
	upgrader := websocket.Upgrader{CheckOrigin: g.validWebSocketOrigin, Subprotocols: protocols, HandshakeTimeout: socketWriteTimeout}
	return upgrader.Upgrade(w, r, http.Header{
		"Cache-Control": {"no-store"},
		"X-Request-Id":  {requestIDFromContext(r)},
	})
}

func upstreamWebSocketHeaders(source http.Header, credential string) http.Header {
	headers := source.Clone()
	removeHopByHop(headers)
	for name := range headers {
		lower := strings.ToLower(name)
		switch lower {
		case "authorization", "cookie", "cookie2", "x-api-key", "x-goog-api-key", "forwarded", "x-real-ip",
			"true-client-ip", "cf-connecting-ip", "fly-client-ip", "x-client-ip", "x-remote-user", "x-authenticated-user",
			"x-user-id", "x-user-email", "openai-organization", "openai-project", "origin", strings.ToLower(beichenReceiptHeader):
			delete(headers, name)
		default:
			if strings.HasPrefix(lower, "sec-websocket-") || strings.HasPrefix(lower, "x-forwarded-") ||
				strings.HasPrefix(lower, "x-auth-request-") || strings.HasPrefix(lower, "x-nebula-") {
				delete(headers, name)
			}
		}
	}
	headers.Set("Authorization", "Bearer "+credential)
	return headers
}

func (g *Gateway) authenticateRealtime(r *http.Request) (*ent.APIKey, error) {
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	raw := ""
	if len(authorization) > 7 && strings.EqualFold(authorization[:7], "Bearer ") {
		raw = strings.TrimSpace(authorization[7:])
	}
	if raw == "" {
		for _, protocol := range websocket.Subprotocols(r) {
			if strings.HasPrefix(protocol, "nebula-api-key.") {
				raw = strings.TrimPrefix(protocol, "nebula-api-key.")
				break
			}
		}
	}
	if raw == "" {
		return nil, errInvalidAPIKey
	}
	key, err := g.activeAPIKey(r.Context(), raw)
	if err != nil {
		return nil, err
	}
	return key, g.requireStudentKeyAccess(r.Context(), key)
}

var errSocketUpstream = errors.New("unable to establish the upstream WebSocket connection")

func (g *Gateway) dialGatewayWebSocket(r *http.Request, routes []route, adapter modelbinding.Adapter, protocols []string) (*websocket.Conn, route, int, error) {
	ctx := r.Context()
	dialer := *g.dialer
	dialer.Subprotocols = protocols
	rejection := errSocketUpstream
	selected := route{}
	status := 0
	for i, candidate := range routes {
		query := r.URL.Query()
		if adapter == modelbinding.AdapterOpenaiRealtime {
			query.Set("model", candidate.Binding.UpstreamModelName)
		}
		target, err := joinUpstreamURL(candidate.Provider.BaseURL, r.URL.Path, query.Encode())
		if err != nil {
			continue
		}
		target = strings.Replace(target, "https://", "wss://", 1)
		target = strings.Replace(target, "http://", "ws://", 1)
		selected = candidate
		dialCtx := ctx
		var checkErr error
		if !candidate.CredentialRevision.IsZero() {
			// Gorilla reports the TCP connection before TLS. For wss wait
			// until TLS completes, then confirm before sending the upgrade.
			var connection httptrace.GotConnInfo
			check := func() {
				checkErr = g.usage.CheckBeichenDispatch(ctx, candidate.callRoute())
				if checkErr != nil && connection.Conn != nil {
					_ = connection.Conn.Close()
				}
			}
			beforeTLS := !strings.HasPrefix(target, "wss://") || dialer.NetDialTLSContext != nil
			dialCtx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				GotConn: func(info httptrace.GotConnInfo) {
					connection = info
					if beforeTLS {
						check()
					}
				},
				TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
					if err == nil {
						check()
					}
				},
			})
		}
		upstream, response, err := dialer.DialContext(dialCtx, target, upstreamWebSocketHeaders(r.Header, candidate.Credential))
		if checkErr != nil {
			if errors.Is(checkErr, usage.ErrBeichenRouteChanged) {
				continue
			}
			return nil, selected, 0, checkErr
		}
		if err == nil {
			return upstream, candidate, 0, nil
		}
		if response != nil {
			status = response.StatusCode
			_ = response.Body.Close()
			break
		}
		if i+1 < len(routes) && ctx.Err() == nil {
			continue
		}
	}
	return nil, selected, status, rejection
}

func (g *Gateway) serveRealtimeWebSocket(w http.ResponseWriter, r *http.Request, key *ent.APIKey) {
	const adapter = modelbinding.AdapterOpenaiRealtime
	modelID := strings.TrimSpace(r.URL.Query().Get("model"))
	if modelID == "" || len(modelID) > 256 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_model", "A valid model query parameter is required.", "model")
		return
	}
	routes, err := g.routesForModel(r.Context(), key, modelID, adapter)
	if err != nil || len(routes) == 0 {
		g.writeModelProtocolRejection(w, r, key, modelID, adapter)
		return
	}
	scope, err := g.usage.ReadGatewayModelAccess(r.Context(), gatewayModelAccess(key, routes[0].Binding.ModelID))
	if err != nil {
		writeModelCallRejection(w, r.URL.Path, err)
		return
	}
	upstream, selected, status, err := g.dialGatewayWebSocket(r, routes, adapter, upstreamSocketProtocols(r))
	if err != nil {
		g.recordRejectedSocketHandshake(r, scope, selected, status, nil)
		if status != 0 {
			writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_unavailable", "Unable to establish the upstream WebSocket connection.", "")
			return
		}
		if errors.Is(err, errSocketUpstream) {
			writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_unavailable", errSocketUpstream.Error(), "")
		} else {
			writeModelCallRejection(w, r.URL.Path, err)
		}
		return
	}
	defer upstream.Close()
	if _, err := g.usage.ReadGatewayModelAccess(r.Context(), scope); err != nil {
		writeModelCallRejection(w, r.URL.Path, err)
		return
	}
	if upstream.Subprotocol() != "" && !socketProtocolOffered(r, upstream.Subprotocol()) ||
		upstream.Subprotocol() == "" && len(upstreamSocketProtocols(r)) != 0 {
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "subprotocol_mismatch", "The upstream and client WebSocket protocols do not match.", "")
		return
	}
	client, err := g.upgradeClientSocket(w, r, upstream.Subprotocol())
	if err != nil {
		return
	}
	defer client.Close()
	permit, stop := g.guardWebSocketAccess(r.Context(), client, upstream, scope)
	defer stop()
	relay := newSocketRelay(g, r.Context(), client, upstream, selected, scope, r.URL.Path, permit)
	relay.run()
}

func (g *Gateway) serveResponsesWebSocket(w http.ResponseWriter, r *http.Request, key *ent.APIKey) {
	const adapter = modelbinding.AdapterOpenaiResponses
	ctx := r.Context()
	client, err := g.upgradeClientSocket(w, r, "")
	if err != nil {
		return
	}
	defer client.Close()
	access := g.guardResponsesWebSocketAccess(ctx, client, key)
	defer access.stop()
	client.SetReadLimit(g.config.MaxRequestBytes)
	_ = client.SetReadDeadline(time.Now().Add(g.firstFrameWait))
	messageType, body, err := client.ReadMessage()
	if err != nil {
		if _, closed := err.(*websocket.CloseError); !closed {
			closeSocket(client, websocket.ClosePolicyViolation, "A first response.create is required.")
		}
		return
	}
	if lifecycle.Draining(ctx).Err() != nil {
		closeSocket(client, websocket.CloseGoingAway, "Server is stopping")
		return
	}
	modelID, err := responsesWebSocketModel(body)
	if err != nil || messageType != websocket.TextMessage {
		_ = writeSocketEvent(client, socketError("invalid_model", "response.create with model is required."))
		return
	}
	routes, err := g.routesForModel(ctx, key, modelID, adapter)
	if err != nil || len(routes) == 0 {
		_, fields := g.modelProtocolRejection(ctx, key, modelID, adapter)
		_ = writeSocketEvent(client, map[string]any{"type": "error", "error": fields})
		return
	}
	scope, err := g.usage.ReadGatewayModelAccess(ctx, gatewayModelAccess(key, routes[0].Binding.ModelID))
	if err != nil {
		_ = writeSocketEvent(client, modelCallErrorEvent(err))
		return
	}
	access.setScope(scope)
	offered := upstreamSocketProtocols(r)
	downstreamProtocol := client.Subprotocol()
	expectedUpstream := ""
	if len(offered) > 0 {
		if downstreamProtocol == "" || !socketProtocolOffered(r, downstreamProtocol) {
			_ = writeSocketEvent(client, socketError("subprotocol_mismatch", "The WebSocket protocols do not match."))
			closeSocket(client, websocket.CloseProtocolError, "Subprotocol negotiation mismatch")
			return
		}
		expectedUpstream = downstreamProtocol
	}
	upstreamProtocols := []string(nil)
	if expectedUpstream != "" {
		upstreamProtocols = []string{expectedUpstream}
	}
	upstream, selected, status, err := g.dialGatewayWebSocket(r, routes, adapter, upstreamProtocols)
	if err != nil {
		g.recordRejectedSocketHandshake(r, scope, selected, status, body)
		if errors.Is(err, errSocketUpstream) {
			_ = writeSocketEvent(client, socketError("upstream_unavailable", errSocketUpstream.Error()))
		} else {
			_ = writeSocketEvent(client, modelCallErrorEvent(err))
		}
		return
	}
	defer upstream.Close()
	if upstream.Subprotocol() != expectedUpstream {
		_ = writeSocketEvent(client, socketError("subprotocol_mismatch", "The WebSocket protocols do not match."))
		closeSocket(client, websocket.CloseProtocolError, "Subprotocol negotiation mismatch")
		return
	}
	access.attachUpstream(upstream)
	relay := newSocketRelay(g, ctx, client, upstream, selected, scope, r.URL.Path, access.permitFrame)
	if err := relay.sendExplicit(body, nil); err != nil {
		relay.closeOnError(err)
		relay.finishOpenCalls()
		return
	}
	relay.run()
}

func responsesWebSocketModel(message []byte) (string, error) {
	var payload struct {
		Type  string `json:"type"`
		Model string `json:"model"`
	}
	if err := json.Unmarshal(message, &payload); err != nil {
		return "", errors.New("invalid response.create message")
	}
	payload.Model = strings.TrimSpace(payload.Model)
	if payload.Type != "response.create" || payload.Model == "" || len(payload.Model) > 256 {
		return "", errors.New("response.create with model is required")
	}
	return payload.Model, nil
}

func rewriteResponsesWebSocketModel(message []byte, upstreamModel string) ([]byte, error) {
	payload := jsonObject(message)
	if rawString(payload["type"]) != "response.create" {
		return nil, errors.New("response.create message is required")
	}
	if value, present := payload["model"]; present {
		var model string
		if json.Unmarshal(value, &model) != nil || strings.TrimSpace(model) == "" || len(model) > 256 {
			return nil, errors.New("invalid model in response.create")
		}
	}
	model, err := json.Marshal(upstreamModel)
	if err != nil {
		return nil, err
	}
	payload["model"] = model
	return json.Marshal(payload)
}
