package dataplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type socketCall struct {
	reservation   usage.Reservation
	route         usage.CallRoute
	attempt       uuid.UUID
	started       time.Time
	progress      time.Time
	quotaLimit    int64
	routed        bool
	dispatched    bool
	eventID       string
	metrics       ResponseMetrics
	output        bool
	review        string
	modelReported bool
}

func (g *Gateway) finishSocketCall(ctx context.Context, call *socketCall, success bool, category, message string, supplied *usage.CallMetrics) error {
	metrics := usage.CallMetrics{State: usage.UsageMissing}
	if supplied != nil {
		metrics = *supplied
	}
	var status *int
	if call.route.UpstreamStatus != 0 {
		status = &call.route.UpstreamStatus
	}
	err := g.finalizeCall(ctx, call.reservation, success, category, message, call.route, metrics)
	g.finishAttempt(ctx, call.attempt, call.started, success && metrics.State != usage.UsageInterrupted, status, category, message)
	return err
}

func (g *Gateway) openSocketCall(ctx context.Context, scope usage.GatewayModelAccess, selected route,
	path string, adapter modelbinding.Adapter, requestID string, turnID uuid.UUID, data []byte) (*socketCall, error) {
	callRoute := selected.callRoute()
	callRoute.DefinitelyNotSent = true
	prompt, source := extractPromptFromJSON(data)
	prompt, correlation := turnCorrelation(prompt, extractCallCorrelationFromJSON(data), turnID)
	reservation, err := g.usage.ReserveAuthorized(ctx, scope, requestID, string(adapter), path,
		prompt, source, correlation, beichenReservationRoutes([]route{selected})...)
	if err != nil {
		return nil, err
	}
	call := &socketCall{route: callRoute, reservation: reservation, started: time.Now(), routed: callRoute.Beichen}
	field := quotaTokenField(path)
	call.quotaLimit = g.quotaTokenLimit(ctx, reservation, callRoute, field)
	budget := applyOutputBudget(jsonObject(data), field, call.quotaLimit)
	call.attempt, err = g.usage.StartAttempt(ctx, reservation, callRoute, budget)
	if err != nil {
		if finalErr := g.finishSocketCall(ctx, call, false, "dispatch_rejected", "Unable to authorize upstream dispatch.", nil); finalErr != nil {
			return nil, finalErr
		}
		return nil, err
	}
	return call, nil
}

// A rejected upstream handshake has no generation reservation. Record the
// explicit authentication or rate-limit refusal after it happens so the
// ledger can distinguish it from an idle socket.
func (g *Gateway) recordRejectedSocketHandshake(r *http.Request, scope usage.GatewayModelAccess, selected route, status int, data []byte) {
	if status < 400 || selected.Provider == nil {
		return
	}
	call, err := g.openSocketCall(r.Context(), scope, selected, r.URL.Path,
		selected.Binding.Adapter, requestIDFromContext(r), uuid.Nil, data)
	if err != nil {
		slog.Error("unable to record rejected upstream WebSocket handshake", "status", status)
		return
	}
	call.route.UpstreamStatus = status
	if err := g.finishSocketCall(r.Context(), call, false, "http",
		"Unable to establish the upstream WebSocket connection.", nil); err != nil {
		slog.Error("unable to finalize rejected upstream WebSocket handshake", "status", status)
	}
}

type socketRelay struct {
	g                *Gateway
	ctx              context.Context
	client, upstream *websocket.Conn
	selected         route
	scope            usage.GatewayModelAccess
	path             string
	adapter          modelbinding.Adapter
	permit           func() bool
	turnID           uuid.UUID
	pending          []*socketCall
	active           map[string]*socketCall
	seen             map[string]struct{}
	automatic        bool
	idleAutomatic    bool
	vadActivity      bool
}

func newSocketRelay(g *Gateway, ctx context.Context, client, upstream *websocket.Conn, selected route, scope usage.GatewayModelAccess, path string, permit func() bool) *socketRelay {
	return &socketRelay{g: g, ctx: ctx, client: client, upstream: upstream, selected: selected, scope: scope, path: path,
		adapter: selected.Binding.Adapter, permit: permit,
		active: make(map[string]*socketCall), seen: make(map[string]struct{})}
}

func (s *socketRelay) openCall(data []byte) (*socketCall, error) {
	if err := s.checkPinnedRoute(s.ctx); err != nil {
		return nil, err
	}
	requestID := usage.RequestID(s.ctx)
	if s.turnID != uuid.Nil || requestID == "" {
		requestID = uuid.Must(uuid.NewV7()).String()
	}
	return s.g.openSocketCall(s.ctx, s.scope, s.selected, s.path, s.adapter,
		requestID, s.turnID, data)
}

// A socket can outlive a routine quote refresh. It can use newly published
// terms for another turn only while the connected Key and group still match.
func (s *socketRelay) checkPinnedRoute(ctx context.Context) error {
	selected := &s.selected
	err := s.g.usage.CheckBeichenDispatch(ctx, selected.callRoute())
	if !errors.Is(err, usage.ErrBeichenRouteChanged) {
		return err
	}
	routes, err := catalog.LoadModelRoutes(ctx, s.g.db, []uuid.UUID{selected.Binding.ModelID}, s.g.security)
	if err != nil {
		return err
	}
	current := routes[selected.Binding.ID]
	sameGroup := current.GroupID == nil && selected.GroupID == nil ||
		current.GroupID != nil && selected.GroupID != nil && *current.GroupID == *selected.GroupID
	if !sameGroup || current.CredentialID != selected.CredentialID ||
		!current.CredentialRevision.Equal(selected.CredentialRevision) || !current.MatchesBinding(selected.Binding) ||
		current.DispatchCredential() != selected.Credential {
		return usage.ErrBeichenRouteChanged
	}
	selected.PriceSnapshotAt = current.PriceSnapshotAt
	selected.PriceUpstreamVersion = current.PriceUpstreamVersion
	selected.PriceMultiplierVersion = current.PriceMultiplierVersion
	selected.PriceSchoolVersion = current.PriceSchoolVersion
	return s.g.usage.CheckBeichenDispatch(ctx, selected.callRoute())
}

func (s *socketRelay) beginDispatch(call *socketCall) error {
	if call.dispatched {
		return nil
	}
	if _, err := s.g.usage.ReadGatewayModelAccess(s.ctx, s.scope); err != nil {
		return err
	}
	// Save the route before any frame capable of starting a generation.
	if call.routed {
		if err := s.g.usage.PrepareDispatch(s.ctx, call.reservation.CallID, call.route); err != nil {
			return err
		}
	}
	call.dispatched, call.route.DefinitelyNotSent = true, false
	call.progress = time.Now()
	if s.adapter != modelbinding.AdapterOpenaiRealtime || !call.route.Beichen {
		call.route.SentAt = call.progress.UTC()
	}
	return nil
}

func (s *socketRelay) sendExplicit(data []byte, call *socketCall) error {
	payload := jsonObject(data)
	var err error
	original := data
	if s.adapter == modelbinding.AdapterOpenaiResponses {
		data, err = rewriteResponsesWebSocketModel(data, s.selected.Binding.UpstreamModelName)
		if err != nil {
			if call != nil {
				if finalErr := s.g.finishSocketCall(s.ctx, call, false, "request_rewrite", "Invalid response.create message.", nil); finalErr != nil {
					return finalErr
				}
			}
			return writeSocketEvent(s.client, socketError("invalid_response_create", err.Error()))
		}
	}
	if call == nil {
		call, err = s.openCall(original)
		if err != nil {
			return writeSocketEvent(s.client, modelCallErrorEvent(err))
		}
	}
	s.vadActivity = false
	if call.route.Beichen && s.adapter == modelbinding.AdapterOpenaiResponses {
		call.review = beichenRequestReview(data, s.path, &call.route)
		if call.quotaLimit > 0 {
			adjusted := jsonObject(data)
			applyOutputBudget(adjusted, quotaTokenField(s.path), call.quotaLimit)
			data, err = json.Marshal(adjusted)
			if err != nil {
				return errors.Join(err, s.g.finishSocketCall(s.ctx, call, false, "request_rewrite", "Unable to prepare upstream message.", nil))
			}
		}
	}
	call.eventID = rawString(payload["event_id"])
	if err := s.beginDispatch(call); err != nil {
		return errors.Join(err, s.g.finishSocketCall(s.ctx, call, false, "dispatch_rejected", "Unable to record dispatch.", nil))
	}
	s.turnID = call.reservation.TurnID
	s.pending = append(s.pending, call)
	if err := writeSocketMessage(s.upstream, websocket.TextMessage, data); err != nil {
		return err
	}
	if call.route.Beichen {
		s.g.markCallSent(s.ctx, call.reservation.CallID)
	}
	return nil
}

func (s *socketRelay) clientFrame(kind int, data []byte) error {
	payload := jsonObject(data)
	event := rawString(payload["type"])
	if kind == websocket.TextMessage && event == "response.create" {
		if lifecycle.Draining(s.ctx).Err() != nil {
			return writeSocketEvent(s.client, webSocketDrainingEvent)
		}
		if len(s.seen) >= 4096 {
			return &socketRelayError{code: "connection_limit", message: "Open a new connection to continue."}
		}
		if isBeichenAPI(s.selected.Provider.BaseURL) && s.adapter == modelbinding.AdapterOpenaiResponses && len(s.pending)+len(s.active) > 0 {
			return writeSocketEvent(s.client, socketError("response_in_progress", "Wait for the current response to finish."))
		}
		return s.sendExplicit(data, nil)
	}
	// Realtime can start a response from audio or a session change without a
	// response.create frame. Verify the pinned grant before forwarding input.
	if s.adapter == modelbinding.AdapterOpenaiRealtime {
		ctx, cancel := context.WithTimeout(s.ctx, webSocketAccessCheckInterval)
		_, err := s.g.usage.ReadGatewayModelAccess(ctx, s.scope)
		if err == nil && (kind != websocket.TextMessage || event == "session.update" ||
			event == "input_audio_buffer.append" || event == "input_audio_buffer.commit") {
			err = s.checkPinnedRoute(ctx)
		}
		cancel()
		if err != nil {
			if errors.Is(err, usage.ErrBeichenRouteChanged) {
				return &socketRelayError{code: "upstream_unavailable", message: "The upstream route changed. Reconnect to continue."}
			}
			if domain.ErrorCode(err) == domain.CodeNotFound {
				return err
			}
			return &socketRelayError{code: "dependency_unavailable", message: "Unable to verify gateway access."}
		}
	}
	if s.adapter == modelbinding.AdapterOpenaiRealtime && kind == websocket.TextMessage {
		if event == "session.update" {
			session := jsonObject(payload["session"])
			enablesVAD := !s.automatic && realtimeAutomaticSetting(session, false)
			enablesIdleTimer := !s.idleAutomatic && realtimeIdleGeneration(session, false)
			s.automatic = s.automatic || enablesVAD
			s.idleAutomatic = s.idleAutomatic || enablesIdleTimer
		}
		if s.automatic && (event == "input_audio_buffer.append" || event == "input_audio_buffer.commit") {
			if lifecycle.Draining(s.ctx).Err() != nil {
				return writeSocketEvent(s.client, webSocketDrainingEvent)
			}
			s.vadActivity = true
		}
	}
	if s.adapter == modelbinding.AdapterOpenaiRealtime && kind != websocket.TextMessage && s.automatic {
		s.vadActivity = true
	}
	if s.adapter == modelbinding.AdapterOpenaiResponses && isBeichenAPI(s.selected.Provider.BaseURL) &&
		(kind != websocket.TextMessage || event != "response.cancel") {
		return writeSocketEvent(s.client, socketError("unsupported_event", "This WebSocket accepts response.create and response.cancel."))
	}
	return writeSocketMessage(s.upstream, kind, data)
}

func (s *socketRelay) upstreamFrame(kind int, data []byte) error {
	if kind != websocket.TextMessage {
		if s.adapter == modelbinding.AdapterOpenaiRealtime && len(s.active) != 1 {
			return errUntrackedSocketResponse()
		}
		if s.adapter != modelbinding.AdapterOpenaiRealtime && len(s.active) == 0 && len(s.pending) == 0 {
			return errUntrackedSocketResponse()
		}
		for _, call := range s.active {
			call.progress = time.Now()
		}
		return s.writeDownstream(kind, data)
	}
	payload := jsonObject(data)
	event, id := rawString(payload["type"]), responsesEventID(payload)
	if s.replayedResponsesTerminal(event, id) {
		return nil
	}
	if s.adapter == modelbinding.AdapterOpenaiRealtime {
		switch event {
		case "session.created", "session.updated":
			session := jsonObject(payload["session"])
			s.automatic = realtimeAutomaticSetting(session, s.automatic)
			s.idleAutomatic = realtimeIdleGeneration(session, s.idleAutomatic)
			if !s.automatic {
				s.vadActivity = false
			}
		case "input_audio_buffer.cleared":
			s.vadActivity = false
		case "input_audio_buffer.speech_started", "input_audio_buffer.speech_stopped", "input_audio_buffer.timeout_triggered":
			if s.automatic {
				if lifecycle.Draining(s.ctx).Err() != nil {
					return &socketRelayError{code: "server_draining", message: "Server is stopping."}
				}
				s.vadActivity = true
			}
		}
	}
	if err := s.observeResponse(event, id, payload, data); err != nil {
		return err
	}
	return s.writeDownstream(kind, data)
}

func (s *socketRelay) replayedResponsesTerminal(event, id string) bool {
	_, seen := s.seen[id]
	return s.adapter == modelbinding.AdapterOpenaiResponses && responsesTerminalEvent(event) && seen && s.active[id] == nil
}

type socketDownstreamError struct{ error }

func (s *socketRelay) writeDownstream(kind int, data []byte) error {
	if err := writeSocketMessage(s.client, kind, data); err != nil {
		return &socketDownstreamError{err}
	}
	return nil
}

func (s *socketRelay) observeResponse(event, id string, payload map[string]json.RawMessage, data []byte) error {
	terminal := responsesTerminalEvent(event)
	failed := event == "error"
	_, replayed := s.seen[id]
	call := s.active[id]
	if replayed && call == nil {
		return errUntrackedSocketResponse()
	}
	if call == nil && (event == "response.created" || responseBusinessEvent(event)) {
		var claimErr error
		call, claimErr = s.claimResponse(event, id, rawString(jsonObject(payload["error"])["event_id"]))
		if claimErr != nil {
			slog.Warn("isolated WebSocket response without a matching admission", "api_key_id", s.scope.KeyID, "protocol", s.adapter)
			return claimErr
		}
	}
	if call == nil {
		if responseBusinessEvent(event) {
			return errUntrackedSocketResponse()
		}
		return nil
	}
	call.progress = time.Now()
	if call.route.Beichen && s.adapter == modelbinding.AdapterOpenaiResponses && call.review == "" {
		call.review = beichenPayloadReview(data, call.route.UpstreamModelName, false)
		call.modelReported = call.modelReported || beichenModelReported(payload, call.route.UpstreamModelName)
	}
	if !terminal && !failed {
		call.metrics.applyPayload(s.adapter, payload)
		if !call.output && sseHasOutput(s.adapter, event, payload) {
			call.output = true
			if !call.route.Beichen {
				s.g.markCallSent(s.ctx, call.reservation.CallID)
			}
		}
		return nil
	}
	if terminal {
		call.metrics.applyUsageSnapshot(s.adapter, payload)
	} else if failed {
		call.metrics.applyPayload(s.adapter, payload)
	}
	response := jsonObject(payload["response"])
	status := rawString(response["status"])
	completed := id != "" && (event == "response.completed" || event == "response.done") && (status == "" || status == "completed")
	limited := id != "" && s.adapter == modelbinding.AdapterOpenaiResponses && call.route.Beichen &&
		(event == "response.incomplete" || event == "response.done") && beichenResponsesOutputLimited(response)
	if failed && !call.output {
		call.route.UpstreamStatus = socketRejectionStatus(jsonObject(payload["error"]))
	}
	for responseID, active := range s.active {
		if active == call {
			delete(s.active, responseID)
			break
		}
	}
	if err := s.settle(call, completed || limited); err != nil && s.adapter != modelbinding.AdapterOpenaiResponses {
		return &socketRelayError{code: "billing_unavailable", message: "Unable to finalize model usage."}
	}
	return nil
}

func responseBusinessEvent(event string) bool {
	return event == "error" || strings.HasPrefix(event, "response.")
}

func errUntrackedSocketResponse() error {
	return &socketRelayError{
		code:    "untracked_response",
		message: "The upstream response could not be linked to an admitted call.",
	}
}

func socketAdmissionError(err error) error {
	_, _, code, message := modelCallRejection(err)
	return &socketRelayError{code: code, message: message}
}

func (s *socketRelay) claimResponse(event, id, errorEventID string) (*socketCall, error) {
	validID := id != "" && len(id) <= 128 && !strings.ContainsRune(id, 0) && len(s.seen) < 4096
	if event == "response.created" && !validID {
		return nil, errUntrackedSocketResponse()
	}
	if s.adapter == modelbinding.AdapterOpenaiResponses && event != "error" && !validID {
		if id != "" || len(s.pending)+len(s.active) != 1 {
			return nil, errUntrackedSocketResponse()
		}
		if len(s.pending) == 1 && !responsesTerminalEvent(event) {
			// An ID-less delta cannot claim and remove a pending admission.
			// Keep it available for the uniquely identifying terminal event.
			return s.pending[0], nil
		}
	}
	var call *socketCall
	switch {
	case event == "error" && errorEventID != "":
		for _, active := range s.active {
			if active.eventID == errorEventID {
				return active, nil
			}
		}
		for i, pending := range s.pending {
			if pending.eventID == errorEventID {
				s.pending = append(s.pending[:i], s.pending[i+1:]...)
				return pending, nil
			}
		}
		return nil, errUntrackedSocketResponse()
	case event == "error" && (s.adapter == modelbinding.AdapterOpenaiResponses || s.adapter == modelbinding.AdapterOpenaiRealtime):
		if len(s.pending) == 1 && len(s.active) == 0 {
			call, s.pending = s.pending[0], s.pending[1:]
		} else if len(s.active) == 1 && len(s.pending) == 0 {
			for _, active := range s.active {
				return active, nil
			}
		} else {
			return nil, errUntrackedSocketResponse()
		}
	case event == "response.created":
		if len(s.pending) > 0 {
			call, s.pending = s.pending[0], s.pending[1:]
		} else if s.adapter == modelbinding.AdapterOpenaiRealtime && s.automatic && (s.vadActivity || s.idleAutomatic) {
			var err error
			call, err = s.openCall(nil)
			if err != nil {
				return nil, socketAdmissionError(err)
			}
			if err := s.beginDispatch(call); err != nil {
				_ = s.g.finishSocketCall(s.ctx, call, false, "dispatch_rejected", "Unable to record dispatch.", nil)
				return nil, &socketRelayError{code: "billing_unavailable", message: "Unable to record upstream dispatch."}
			}
			if call.route.Beichen {
				s.g.markCallSent(s.ctx, call.reservation.CallID)
			}
			s.turnID = call.reservation.TurnID
			s.vadActivity = false
		} else {
			return nil, errUntrackedSocketResponse()
		}
	case event != "error":
		if len(s.pending) > 0 {
			call, s.pending = s.pending[0], s.pending[1:]
		} else if id == "" && len(s.active) == 1 {
			for _, active := range s.active {
				return active, nil
			}
		} else {
			return nil, errUntrackedSocketResponse()
		}
	}
	if call != nil && validID {
		s.active[id] = call
		s.seen[id] = struct{}{}
	}
	return call, nil
}

func (s *socketRelay) settle(call *socketCall, complete bool) error {
	success := complete || !call.route.Beichen && call.output
	metrics := call.metrics.finished(!complete)
	category, message := "stream", "Upstream WebSocket response did not complete."
	if !call.dispatched {
		category, message = "no_generation", "The WebSocket closed before a generation was dispatched."
		metrics = usage.CallMetrics{State: usage.UsageMissing}
	} else if complete {
		category, message = "", ""
	}
	if call.route.Beichen && call.dispatched && call.route.UpstreamStatus == 0 {
		if s.adapter == modelbinding.AdapterOpenaiRealtime {
			call.review = beichenUnsupportedPrice
		} else if call.review == "" && !call.modelReported {
			call.review = beichenModelUnconfirmed
		}
		var review string
		metrics, review = beichenReviewMetrics(s.adapter, metrics, call.review)
		if review != "" {
			category, message = review, "The response requires billing review."
		}
	}
	return s.g.finishSocketCall(s.ctx, call, success, category, message, &metrics)
}

func (s *socketRelay) finishOpenCalls() {
	for _, call := range s.pending {
		s.settle(call, false)
	}
	for _, call := range s.active {
		s.settle(call, false)
	}
}

func (s *socketRelay) renew() error {
	var err error
	renew := func(call *socketCall) {
		if err == nil {
			err = retryUsageWrite(s.ctx, func(ctx context.Context) error {
				return s.g.usage.RenewLease(ctx, call.reservation.CallID)
			})
			if err != nil {
				slog.Error("unable to renew WebSocket call lease", "call_id", call.reservation.CallID)
			}
		}
	}
	for _, call := range s.pending {
		renew(call)
	}
	for _, call := range s.active {
		renew(call)
	}
	return err
}

func (s *socketRelay) generationStalled(now time.Time) bool {
	stalled := func(call *socketCall) bool {
		return call != nil && call.dispatched && now.Sub(call.progress) >= 5*time.Minute
	}
	for _, call := range s.pending {
		if stalled(call) {
			return true
		}
	}
	for _, call := range s.active {
		if stalled(call) {
			return true
		}
	}
	return false
}

func (s *socketRelay) run() {
	ctx, cancel := context.WithCancel(s.ctx)
	defer func() {
		cancel()
		_ = s.upstream.Close()
		s.finishOpenCalls()
	}()
	configureSocket(s.client, s.g.config.MaxRequestBytes)
	configureSocket(s.upstream, s.g.config.MaxRequestBytes)
	upstreamBudget := newSocketReadBudget()
	downstream := readSocketFrames(ctx, s.client, s.g.config.MaxRequestBytes, nil)
	upstream := readSocketFrames(ctx, s.upstream, s.g.config.MaxRequestBytes, upstreamBudget)
	lease := time.NewTicker(s.g.leaseInterval)
	defer lease.Stop()
	ping := time.NewTicker(socketPingInterval)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case frame := <-downstream:
			if frame.err != nil {
				s.observeResponsesTail(upstream, upstreamBudget)
				relaySocketClose(s.upstream, frame.err)
				return
			}
			if !s.permit() {
				return
			}
			err = s.clientFrame(frame.kind, frame.data)
		case frame := <-upstream:
			if frame.err != nil {
				relaySocketClose(s.client, frame.err)
				awaitSocketClose(ctx, downstream)
				return
			}
			if !s.permit() {
				return
			}
			err = s.upstreamFrame(frame.kind, frame.data)
		case <-lease.C:
			if s.renew() != nil {
				err = &socketRelayError{code: "billing_unavailable", message: "Unable to maintain the model call lease."}
			}
		case now := <-ping.C:
			if s.generationStalled(now) {
				err = &socketRelayError{code: "upstream_stream_interrupted", message: "The upstream generation stopped sending events."}
				s.observeResponsesTail(upstream, upstreamBudget)
			} else {
				deadline := now.Add(socketWriteTimeout)
				err = errors.Join(s.client.WriteControl(websocket.PingMessage, nil, deadline), s.upstream.WriteControl(websocket.PingMessage, nil, deadline))
			}
		}
		if err != nil {
			var downstreamErr *socketDownstreamError
			if errors.As(err, &downstreamErr) {
				s.observeResponsesTail(upstream, upstreamBudget)
			}
			s.closeOnError(err)
			awaitSocketClose(ctx, downstream)
			return
		}
	}
}

// Consume only upstream frames from existing Responses admissions after
// the downstream stops. The relay remains the sole reader of the channel.
func (s *socketRelay) observeResponsesTail(upstream <-chan socketFrame, budget *socketReadBudget) {
	if s.adapter != modelbinding.AdapterOpenaiResponses || len(s.pending)+len(s.active) == 0 || !s.permit() {
		return
	}
	budget.begin(maxUsageTailBytes)
	timer := time.NewTimer(usageTailGrace)
	defer timer.Stop()
	for remaining := maxUsageTailBytes; remaining > 0 && len(s.pending)+len(s.active) > 0; {
		select {
		case <-timer.C:
			return
		case <-s.ctx.Done():
			return
		case <-lifecycle.Forced(s.ctx):
			return
		case frame := <-upstream:
			if frame.err != nil || len(frame.data) > remaining || !s.permit() {
				return
			}
			remaining -= len(frame.data)
			if frame.kind != websocket.TextMessage {
				continue
			}
			payload := jsonObject(frame.data)
			event, id := rawString(payload["type"]), responsesEventID(payload)
			if !s.replayedResponsesTerminal(event, id) && s.observeResponse(event, id, payload, frame.data) != nil {
				return
			}
		}
	}
}

type socketRelayError struct {
	code, message string
}

func (e *socketRelayError) Error() string { return e.message }

func (s *socketRelay) closeOnError(err error) {
	if domain.ErrorCode(err) == domain.CodeNotFound {
		closeSocket(s.client, websocket.ClosePolicyViolation, "Gateway access was revoked")
		return
	}
	var failure *socketRelayError
	if errors.As(err, &failure) {
		_ = writeSocketEvent(s.client, socketError(failure.code, failure.message))
	}
	closeSocket(s.client, websocket.CloseInternalServerErr, "WebSocket relay interrupted")
}

type socketFrame struct {
	kind int
	data []byte
	err  error
}

func configureSocket(conn *websocket.Conn, maximum int64) {
	conn.SetReadLimit(maximum)
	extend := func() error { return conn.SetReadDeadline(time.Now().Add(socketReadTimeout)) }
	_ = extend()
	conn.SetPongHandler(func(string) error { return extend() })
}

func readSocketFrames(ctx context.Context, conn *websocket.Conn, maximum int64, budget *socketReadBudget) <-chan socketFrame {
	frames := make(chan socketFrame, 1)
	go func() {
		for {
			kind, reader, err := conn.NextReader()
			var data []byte
			if err == nil {
				data, err = readSocketPayload(reader, maximum, budget)
			}
			select {
			case <-ctx.Done():
				return
			case frames <- socketFrame{kind, data, err}:
			}
			if err != nil {
				return
			}
		}
	}()
	return frames
}

var errSocketReadBudget = errors.New("upstream WebSocket tail exceeded the usage observation limit")

type socketReadBudget struct {
	remaining atomic.Int64
}

func newSocketReadBudget() *socketReadBudget {
	budget := &socketReadBudget{}
	budget.remaining.Store(-1)
	return budget
}

func (budget *socketReadBudget) begin(limit int64) {
	budget.remaining.Store(limit)
}

func (budget *socketReadBudget) room(maximum int64, used int) int64 {
	room := maximum - int64(used)
	if budget == nil {
		return room
	}
	if remaining := budget.remaining.Load(); remaining >= 0 {
		room = min(room, remaining)
	}
	return room
}

func (budget *socketReadBudget) charge(n int) bool {
	if budget == nil {
		return true
	}
	for {
		remaining := budget.remaining.Load()
		if remaining < 0 {
			return true
		}
		if int64(n) > remaining {
			budget.remaining.Store(0)
			return false
		}
		if budget.remaining.CompareAndSwap(remaining, remaining-int64(n)) {
			return true
		}
	}
}

func readSocketPayload(reader io.Reader, maximum int64, budget *socketReadBudget) ([]byte, error) {
	var data []byte
	buffer := make([]byte, 4<<10)
	for {
		room := budget.room(maximum, len(data))
		if room <= 0 {
			var probe [1]byte
			n, err := reader.Read(probe[:])
			if n == 0 && errors.Is(err, io.EOF) {
				return data, nil
			}
			if n > 0 {
				return data, errSocketReadBudget
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return data, err
			}
			return data, errSocketReadBudget
		}
		n, err := reader.Read(buffer[:min(len(buffer), int(room))])
		if n > 0 {
			data = append(data, buffer[:n]...)
			if !budget.charge(n) {
				return data, errSocketReadBudget
			}
		}
		if errors.Is(err, io.EOF) {
			return data, nil
		}
		if err != nil {
			return data, err
		}
	}
}

func writeSocketMessage(conn *websocket.Conn, kind int, data []byte) error {
	if err := conn.SetWriteDeadline(time.Now().Add(socketWriteTimeout)); err != nil {
		return err
	}
	return conn.WriteMessage(kind, data)
}

func writeSocketEvent(conn *websocket.Conn, event map[string]any) error {
	if err := conn.SetWriteDeadline(time.Now().Add(socketWriteTimeout)); err != nil {
		return err
	}
	return conn.WriteJSON(event)
}

func socketError(code, message string) map[string]any {
	return map[string]any{"type": "error", "error": map[string]string{"code": code, "message": message}}
}

func closeSocket(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(250*time.Millisecond))
}

func relaySocketClose(conn *websocket.Conn, err error) {
	var closed *websocket.CloseError
	if errors.As(err, &closed) && closed.Code != websocket.CloseAbnormalClosure && closed.Code != websocket.CloseTLSHandshake {
		closeSocket(conn, closed.Code, closed.Text)
		return
	}
	closeSocket(conn, websocket.CloseInternalServerErr, "Peer WebSocket connection interrupted")
}

func awaitSocketClose(ctx context.Context, frames <-chan socketFrame) error {
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case frame := <-frames:
			if frame.err != nil {
				return frame.err
			}
		}
	}
}

func responsesEventID(payload map[string]json.RawMessage) string {
	if id := rawString(jsonObject(payload["response"])["id"]); id != "" {
		return id
	}
	return rawString(payload["response_id"])
}

func socketRejectionStatus(failure map[string]json.RawMessage) int {
	for _, field := range []string{"code", "type"} {
		switch rawString(failure[field]) {
		case "invalid_api_key", "authentication_error":
			return http.StatusUnauthorized
		case "permission_denied", "permission_error":
			return http.StatusForbidden
		case "rate_limit_exceeded", "rate_limit_error":
			return http.StatusTooManyRequests
		}
	}
	return 0
}
