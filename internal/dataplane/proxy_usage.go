package dataplane

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const (
	usageFinishTimeout   = 3 * time.Second
	maxHTTPMetricsBody   = 8 << 20
	beichenReceiptHeader = "X-Client-Request-ID"
)

func beichenReceiptID(header http.Header) uuid.UUID {
	var raw string
	count := 0
	for name, values := range header {
		if strings.EqualFold(name, beichenReceiptHeader) {
			count += len(values)
			if len(values) == 1 {
				raw = values[0]
			}
		}
	}
	if count != 1 || len(raw) != 36 {
		return uuid.Nil
	}
	id, err := uuid.Parse(raw)
	if err != nil || id.String() != raw {
		return uuid.Nil
	}
	return id
}

func (g *Gateway) recordBeichenReceipt(ctx context.Context, callID, credentialID uuid.UUID, header http.Header) {
	id := beichenReceiptID(header)
	if id == uuid.Nil {
		return
	}
	ctx, cancel := usageFinishContext(ctx)
	defer cancel()
	// Receipt matching is independent of the ordinary terminal usage report.
	_ = g.usage.RecordBeichenReceiptID(ctx, callID, credentialID, id)
}

func usageFinishContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), usageFinishTimeout)
}

func (candidate route) callRoute() usage.CallRoute {
	return usage.CallRoute{
		Beichen:    isBeichenAPI(candidate.Provider.BaseURL),
		ProviderID: candidate.Provider.ID, ProviderName: candidate.Provider.Name,
		CredentialID: candidate.CredentialID, BindingID: candidate.Binding.ID,
		UpstreamModelName:  candidate.Binding.UpstreamModelName,
		PriceModel:         candidate.PriceModel,
		CredentialRevision: candidate.CredentialRevision, GroupID: candidate.GroupID,
		PriceSnapshotAt: candidate.PriceSnapshotAt, PriceUpstreamVersion: candidate.PriceUpstreamVersion,
		PriceMultiplierVersion: candidate.PriceMultiplierVersion, PriceSchoolVersion: candidate.PriceSchoolVersion,
	}
}

func beichenReservationRoutes(routes []route) []usage.CallRoute {
	for _, candidate := range routes {
		if isBeichenAPI(candidate.Provider.BaseURL) {
			result := make([]usage.CallRoute, 0, len(routes))
			for _, item := range routes {
				result = append(result, item.callRoute())
			}
			return result
		}
	}
	return nil
}

func (g *Gateway) finalizeCall(ctx context.Context, reservation usage.Reservation, success bool, category, message string, candidate usage.CallRoute, metrics usage.CallMetrics) error {
	outcome := "upstream_failed"
	if success {
		outcome = "succeeded"
	}
	if metrics.UsageReason == "" {
		switch metrics.State {
		case usage.UsageMissing:
			metrics.UsageReason = "usage_not_reported"
		case usage.UsageInterrupted:
			metrics.UsageReason = "response_interrupted"
		}
	}
	final := usage.CallFinalization{Success: success, Outcome: outcome, Category: category, Message: message, Route: candidate, Metrics: metrics}
	err := retryUsageWrite(ctx, func(writeCtx context.Context) error {
		return g.usage.Finalize(writeCtx, reservation, success, outcome, category, message, candidate, metrics)
	})
	if err == nil {
		return nil
	}
	queueErr := retryUsageWrite(ctx, func(writeCtx context.Context) error {
		return g.usage.QueueCallFinalization(writeCtx, reservation.CallID, final)
	})
	if queueErr != nil {
		retrying := g.retryUnqueuedUsage(ctx, reservation, final)
		slog.Error("unable to save gateway terminal usage", "call_id", reservation.CallID, "retry_queued", false, "retry_in_memory", retrying)
		return errors.Join(err, queueErr)
	}
	slog.Warn("gateway terminal usage queued for retry", "call_id", reservation.CallID)
	// The durable result is already safe. A transport success must not be
	// converted into a client-visible billing failure after this point.
	return nil
}

func (g *Gateway) retryUnqueuedUsage(ctx context.Context, reservation usage.Reservation, final usage.CallFinalization) bool {
	select {
	case g.usageRetrySlots <- struct{}{}:
	default:
		return false
	}
	go func() {
		defer func() { <-g.usageRetrySlots }()
		forced := lifecycle.Forced(ctx)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		for _, delay := range []time.Duration{time.Second, 3 * time.Second, 8 * time.Second} {
			timer := time.NewTimer(delay)
			select {
			case <-forced:
				timer.Stop()
				return
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			writeCtx, done := context.WithTimeout(ctx, usageFinishTimeout)
			err := g.usage.QueueCallFinalization(writeCtx, reservation.CallID, final)
			done()
			if err == nil {
				slog.Info("gateway terminal usage queued after database recovery", "call_id", reservation.CallID)
				return
			}
			writeCtx, done = context.WithTimeout(ctx, usageFinishTimeout)
			err = g.usage.Finalize(writeCtx, reservation, final.Success, final.Outcome, final.Category, final.Message, final.Route, final.Metrics)
			done()
			if err == nil {
				return
			}
		}
		slog.Error("gateway terminal usage retry exhausted", "call_id", reservation.CallID)
	}()
	return true
}
func retryUsageWrite(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := usageFinishContext(ctx)
	defer cancel()
	var err error
	for attempt := range 3 {
		if attempt > 0 && !sleepUpstreamRetry(ctx, time.Duration(attempt)*50*time.Millisecond) {
			break
		}
		if err = write(ctx); err == nil {
			return nil
		}
	}
	return err
}

func (g *Gateway) finishAttempt(ctx context.Context, id uuid.UUID, started time.Time, success bool, status *int, category, message string) {
	if id == uuid.Nil {
		return
	}
	if err := retryUsageWrite(ctx, func(writeCtx context.Context) error {
		return g.usage.FinishAttempt(writeCtx, id, success, status, category, message, started)
	}); err != nil {
		slog.Error("unable to close gateway upstream attempt after retry", "attempt_id", id)
	}
}

func traceUpstreamWrite(request *http.Request, routed bool) (*http.Request, func() (time.Time, bool)) {
	var mu sync.Mutex
	var sentAt time.Time
	var connected bool
	record := func() {
		mu.Lock()
		defer mu.Unlock()
		if !routed || sentAt.IsZero() {
			sentAt = time.Now().UTC()
		}
	}
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			mu.Lock()
			defer mu.Unlock()
			connected = true
		},
		// An upstream can respond before Go has finished writing the body.
		WroteHeaders: record,
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				record()
			}
		},
	}
	return request.WithContext(httptrace.WithClientTrace(request.Context(), trace)), func() (time.Time, bool) {
		mu.Lock()
		defer mu.Unlock()
		return sentAt, connected
	}
}

func (g *Gateway) proxyHTTP(w http.ResponseWriter, original *http.Request, replay *replayBody, routes []route, reservation *usage.Reservation, resource *usage.GatewayModelAccess) {
	ctx := original.Context()
	routed := reservation != nil && len(beichenReservationRoutes(routes)) != 0
	attempted := usage.CallRoute{DefinitelyNotSent: routed}
	var rejection error
	category, message := "connection", "No upstream provider is available."
	var retryDelay time.Duration
	var failures []string
	exhausted := false
	// Keep a bounded, credential-free summary so a multi-route model can report
	// why every candidate was rejected. Single-route responses keep their
	// historical upstream status and body.
	noteFailure := func(candidate route, reason string) {
		if len(routes) < 2 {
			return
		}
		name := "upstream"
		if candidate.Provider != nil && strings.TrimSpace(candidate.Provider.Name) != "" {
			name = strings.TrimSpace(candidate.Provider.Name)
		}
		if candidate.Binding != nil && strings.TrimSpace(candidate.Binding.UpstreamModelName) != "" {
			name += " (" + strings.TrimSpace(candidate.Binding.UpstreamModelName) + ")"
		}
		failures = append(failures, name+": "+reason)
	}
	// A single route may be retried for transient transport failures. With
	// multiple routes, visit every configured candidate once so the final error
	// can name each rejected line instead of silently leaving one untried.
	maxAttempts := upstreamRetryAttempts
	if len(routes) > 1 {
		maxAttempts = len(routes)
	}
	for attempt, index := 0, 0; index < len(routes) && attempt < maxAttempts; attempt, index = attempt+1, index+1 {
		if ctx.Err() != nil || !sleepUpstreamRetry(ctx, retryDelay) {
			break
		}
		candidate := routes[index]
		candidateRoute := candidate.callRoute()
		north := candidateRoute.Beichen
		review := ""
		var adjustments []func(map[string]json.RawMessage) error
		var quotaBudget int64
		if north && reservation != nil {
			review = beichenHTTPRequestReview(original.URL.Path, replay, &candidateRoute)
			field := quotaTokenField(original.URL.Path)
			if limit := g.quotaTokenLimit(ctx, *reservation, candidateRoute, field); limit > 0 {
				adjustments = append(adjustments, func(payload map[string]json.RawMessage) error {
					quotaBudget = applyOutputBudget(payload, field, limit)
					return nil
				})
			}
		}
		request, cleanup, err := g.upstreamRequest(original, replay, candidate, adjustments...)
		if err != nil {
			category, message = "request_rewrite", "Unable to prepare the upstream request."
			break
		}
		attempted = candidateRoute
		started := time.Now()
		var attemptID uuid.UUID
		var writeObservation func() (time.Time, bool)
		var cancelAttempt context.CancelFunc
		_, standardTransport := g.client.Transport.(*http.Transport)
		guardAtConnect := routed && north && !attempted.CredentialRevision.IsZero() && standardTransport
		if reservation != nil {
			attempted.DefinitelyNotSent = true
			attemptID, err = g.usage.StartAttempt(ctx, *reservation, attempted, quotaBudget)
			if err != nil {
				cleanup()
				category, message = "dispatch_rejected", "Unable to authorize upstream dispatch."
				if errors.Is(err, usage.ErrBeichenRouteChanged) {
					noteFailure(candidate, "route changed before dispatch")
					continue
				}
				rejection = err
				break
			}
			if routed && !guardAtConnect {
				err = g.usage.PrepareDispatch(ctx, reservation.CallID, attempted)
				if err != nil {
					cleanup()
					category, message = "connection", "Unable to record upstream dispatch."
					g.finishAttempt(ctx, attemptID, started, false, nil, category, message)
					if errors.Is(err, usage.ErrBeichenRouteChanged) {
						noteFailure(candidate, "route changed before dispatch")
						continue
					}
					break
				}
			}
			grace := time.Duration(0)
			if north && beichenNonStreamingRequest(original, replay) {
				grace = g.disconnectGrace
			}
			if grace > 0 {
				if ctx.Err() != nil {
					if request.Body != nil {
						_ = request.Body.Close()
					}
					cleanup()
					g.finishAttempt(ctx, attemptID, started, false, nil, category, message)
					break
				}
				request, writeObservation, cancelAttempt = beichenHTTPAttempt(request, grace)
			}
		}
		if writeObservation == nil {
			request, writeObservation = traceUpstreamWrite(request, routed)
		}
		attemptCtx, cancelBody := context.WithCancel(request.Context())
		request = request.WithContext(attemptCtx)
		if reservation != nil && g.leaseInterval > 0 {
			go g.renewHTTPLease(attemptCtx, reservation.CallID, cancelBody)
		}
		request.GetBody = nil
		client := *g.client
		client.CheckRedirect = stopUpstreamRedirect
		if resource != nil {
			if _, err := g.usage.ReadGatewayModelAccess(ctx, *resource); err != nil {
				cleanup()
				cancelBody()
				if domain.ErrorCode(err) == domain.CodeNotFound {
					writeProtocolError(w, original.URL.Path, http.StatusNotFound, "invalid_request_error", "resource_not_found", "The requested upstream resource is unavailable.", "")
				} else {
					writeProtocolError(w, original.URL.Path, http.StatusServiceUnavailable, "server_error", "dependency_unavailable", "Unable to verify resource ownership.", "")
				}
				return
			}
		}
		var dispatchErr error
		if guardAtConnect {
			// The transport may spend seconds waiting for a usable connection.
			// Confirm after that wait, before it can write request headers.
			trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
				dispatchErr = g.usage.PrepareDispatch(request.Context(), reservation.CallID, attempted)
				if dispatchErr == nil {
					return
				}
				cancelBody()
				// HTTP/1 can queue a write despite cancellation at GotConn.
				// HTTP/2 checks cancellation before sending headers and its
				// connection may carry other students' requests.
				if conn, ok := info.Conn.(interface{ ConnectionState() tls.ConnectionState }); !ok ||
					conn.ConnectionState().NegotiatedProtocol != "h2" {
					_ = info.Conn.Close()
				}
			}}
			request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
		}
		response, err := client.Do(request)
		cleanup()
		sentAt, connected := writeObservation()
		attempted.SentAt = sentAt
		attempted.DefinitelyNotSent = !connected && response == nil && sentAt.IsZero()
		if reservation != nil && routed && (response != nil || !sentAt.IsZero()) {
			g.markCallSent(ctx, reservation.CallID)
		}
		if dispatchErr != nil {
			attempted.DefinitelyNotSent = sentAt.IsZero()
			cancelBody()
			if cancelAttempt != nil {
				cancelAttempt()
			}
			category, message = "dispatch_rejected", "Unable to record upstream dispatch."
			g.finishAttempt(ctx, attemptID, started, false, nil, category, message)
			if attempted.DefinitelyNotSent && errors.Is(dispatchErr, usage.ErrBeichenRouteChanged) {
				noteFailure(candidate, "route changed before dispatch")
				continue
			}
			break
		}
		if cancelAttempt != nil && err == nil {
			// A routed response is final. Keep its context through the body read.
			defer cancelAttempt()
		}
		if err != nil {
			cancelBody()
			if cancelAttempt != nil {
				cancelAttempt()
			}
			category, message = "connection", "Unable to connect to the upstream provider."
			g.finishAttempt(ctx, attemptID, started, false, nil, category, message)
			noteFailure(candidate, "connection failure")
			if !attempted.DefinitelyNotSent {
				category = "dispatch_interrupted"
				break
			}
			retryDelay = upstreamRetryDelay(attempt+1, "", time.Now())
			if len(routes) == 1 && reservation != nil {
				index--
			}
			if index+1 >= len(routes) || attempt+1 >= maxAttempts {
				exhausted = true
			}
			continue
		}
		idle := g.bodyIdleTimeout
		if idle <= 0 {
			idle = 2 * time.Minute
		}
		response.Body = &upstreamIdleBody{body: response.Body, timeout: idle, cancel: cancelBody}
		if reservation != nil && !routed {
			g.markCallSent(ctx, reservation.CallID)
		}
		status := response.StatusCode
		attempted.UpstreamStatus = status
		if status >= 300 && status < 400 && response.Header.Get("Location") != "" {
			_ = response.Body.Close()
			cancelBody()
			const message = "The upstream returned an unsupported redirect."
			g.finishAttempt(ctx, attemptID, started, false, &status, "http", message)
			if reservation != nil {
				if err := g.finalizeCall(ctx, *reservation, false, "http", message, attempted, usage.CallMetrics{State: usage.UsageMissing}); err != nil {
					writeProtocolError(w, original.URL.Path, http.StatusServiceUnavailable, "server_error", "billing_unavailable", "Unable to finalize model usage.", "")
					return
				}
			}
			writeProtocolError(w, original.URL.Path, http.StatusBadGateway, "upstream_error", "upstream_redirect", message, "")
			return
		}
		success := status >= 200 && status < 300
		hasNext := index+1 < len(routes) && attempt+1 < maxAttempts && ctx.Err() == nil
		// A 429 keeps the existing Retry-After policy. A 401/403 authentication
		// rejection or 404 model rejection was refused before the model could run,
		// so it is safe to replay on another route. Other HTTP failures may have
		// run the model and must stay on this route.
		retrySingle := len(routes) == 1 && attempt+1 < upstreamRetryAttempts && ctx.Err() == nil
		retryDelay = upstreamRetryDelay(attempt+1, response.Header.Get("Retry-After"), time.Now())
		deadline, hasDeadline := ctx.Deadline()
		waitAllowed := retryDelay <= upstreamRetryMaxDelay && (!hasDeadline || time.Until(deadline) > retryDelay)
		if upstreamRouteRejection(status) && len(routes) > 1 {
			_ = response.Body.Close()
			cancelBody()
			if cancelAttempt != nil {
				cancelAttempt()
			}
			g.recordRouteRejection(ctx, candidate, status, started)
			category, message = "http", fmt.Sprintf("HTTP %d", status)
			g.finishAttempt(ctx, attemptID, started, false, &status, category, message)
			noteFailure(candidate, message)
			retryDelay = 0
			if hasNext {
				continue
			}
			exhausted = true
			break
		}
		if !routed && !north && upstreamHTTPRetryable(status) && (hasNext || retrySingle) && waitAllowed {
			_ = response.Body.Close()
			cancelBody()
			category, message = "http", fmt.Sprintf("HTTP %d", status)
			g.finishAttempt(ctx, attemptID, started, false, &status, category, message)
			if retrySingle {
				index--
			}
			continue
		}
		defer cancelBody()
		if north && reservation != nil {
			// Any response after this point belongs to the final dispatched
			// attempt. Routed calls never switch or retry once it responds.
			g.recordBeichenReceipt(ctx, reservation.CallID, attempted.CredentialID, response.Header)
		}
		observeGeneration := generatedUsage(candidate.Binding.Adapter, original.URL.Path)
		streamResponse := reservation != nil && success && observeAsSSE(response, observeGeneration)
		if cancelAttempt != nil && streamResponse {
			stop := limitSSECancellation(ctx, attemptCtx, cancelAttempt)
			defer stop()
		}
		if streamResponse {
			observer := sseObserver{adapter: candidate.Binding.Adapter, beichen: north, expectedModel: attempted.UpstreamModelName, review: review}
			buffer := make([]byte, 32<<10)
			n, readErr := response.Body.Read(buffer)
			observer.observe(buffer[:n])
			interrupted, abort := g.proxySSE(w, original, response, *reservation, attempted, &observer, buffer, n, readErr, north)
			if interrupted {
				g.finishAttempt(ctx, attemptID, started, false, &status, "stream", "Upstream stream did not complete.")
			} else {
				g.finishAttempt(ctx, attemptID, started, true, &status, "", "")
			}
			if abort {
				panic(http.ErrAbortHandler)
			}
			return
		}
		interrupted, abort := g.proxyHTTPBody(request.Context(), w, original, response, candidate.Binding.Adapter, attempted, reservation, success, north, review)
		switch {
		case !success:
			g.finishAttempt(ctx, attemptID, started, false, &status, "http", fmt.Sprintf("HTTP %d", status))
		case interrupted:
			g.finishAttempt(ctx, attemptID, started, false, &status, "stream", "Upstream response did not complete.")
		default:
			g.finishAttempt(ctx, attemptID, started, true, &status, "", "")
		}
		if abort {
			panic(http.ErrAbortHandler)
		}
		return
	}
	if exhausted && len(failures) > 0 {
		message = "All upstream routes failed: " + strings.Join(failures, "; ")
	}
	if reservation != nil {
		state := usage.UsageMissing
		if ctx.Err() != nil || category == "stream" || category == "dispatch_interrupted" {
			state = usage.UsageInterrupted
		}
		if err := g.finalizeCall(ctx, *reservation, false, category, message, attempted, usage.CallMetrics{State: state}); err != nil && ctx.Err() == nil {
			writeProtocolError(w, original.URL.Path, http.StatusServiceUnavailable, "server_error", "billing_unavailable", "Unable to finalize model usage.", "")
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	if rejection != nil {
		writeModelCallRejection(w, original.URL.Path, rejection)
		return
	}
	writeProtocolError(w, original.URL.Path, http.StatusBadGateway, "server_error", "upstream_unavailable", message, "")
}

func (g *Gateway) markCallSent(ctx context.Context, callID uuid.UUID) {
	if err := retryUsageWrite(ctx, func(writeCtx context.Context) error {
		return g.usage.MarkSent(writeCtx, callID)
	}); err != nil {
		slog.Error("unable to record gateway dispatch time", "call_id", callID)
	}
}

func (g *Gateway) renewHTTPLease(ctx context.Context, callID uuid.UUID, stop context.CancelFunc) {
	ticker := time.NewTicker(g.leaseInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := retryUsageWrite(ctx, func(writeCtx context.Context) error {
				return g.usage.RenewLease(writeCtx, callID)
			}); err != nil && ctx.Err() == nil {
				slog.Error("unable to renew HTTP gateway call lease", "call_id", callID)
				stop()
				return
			}
		}
	}
}

func isSSEResponse(response *http.Response) bool {
	mediaType, _, _ := strings.Cut(response.Header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream")
}

func (g *Gateway) proxyHTTPBody(attemptCtx context.Context, w http.ResponseWriter, original *http.Request, response *http.Response, adapter modelbinding.Adapter, candidate usage.CallRoute, reservation *usage.Reservation, success, north bool, review string) (interrupted, abort bool) {
	ctx := original.Context()
	writeReadError := func(err error) (bool, bool) {
		var upstreamErr *upstreamCopyError
		if !errors.As(err, &upstreamErr) {
			return false, false
		}
		if ctx.Err() != nil {
			return true, false
		}
		if upstreamErr.started {
			return true, true
		}
		writeProtocolError(w, original.URL.Path, http.StatusBadGateway, "server_error", "upstream_response_interrupted", "Unable to read the upstream response.", "")
		return true, false
	}
	if reservation == nil {
		return writeReadError(copyUpstreamResponse(ctx, w, response))
	}
	metrics := usage.CallMetrics{State: usage.UsageMissing, UsageReason: "upstream_http_error"}
	category, message := "http", fmt.Sprintf("HTTP %d", response.StatusCode)
	var resourceID string
	var bodyErr error
	streamed := false
	_, isCreation := createdResourceType(original.Method, original.URL.Path)
	observeGeneration := generatedUsage(adapter, original.URL.Path)
	if success {
		category, message = "", ""
		limit := int64(maxHTTPMetricsBody)
		if isCreation {
			limit = 10 << 20
		}
		// Replay the inspected prefix and copy the original remainder unchanged.
		// A large or binary response remains valid even without observable usage.
		prefix, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
		body := response.Body
		response.Body = struct {
			io.Reader
			io.Closer
		}{Reader: io.MultiReader(bytes.NewReader(prefix), body), Closer: body}
		switch {
		case err != nil || (north && attemptCtx.Err() != nil):
			metrics.State, metrics.UsageReason = usage.UsageInterrupted, "response_interrupted"
			if observeGeneration && identityResponse(response) {
				parsed := parseJSONResponseMetrics(adapter, prefix)
				if parsed.UsageReason == "invalid_usage_payload" {
					parsed = parsePartialJSONResponseMetrics(adapter, prefix)
				}
				metrics = parsed.finished(true)
			}
			bodyErr = &upstreamCopyError{}
		case observeGeneration && !identityResponse(response):
			metrics.UsageReason = "unsupported_usage_encoding"
		case int64(len(prefix)) <= limit:
			interrupted := false
			parsed := parseJSONResponseMetrics(adapter, prefix)
			if observeGeneration && parsed.UsageReason == "invalid_usage_payload" {
				observed := parsePartialJSONResponseMetrics(adapter, prefix)
				if observed.HasUsage() {
					observed.UsageReason = parsed.UsageReason
					parsed = observed
				}
			}
			if north && review == "" {
				if adapter == modelbinding.AdapterGoogleGeminiV1beta {
					review = parsed.beichenGeminiResponseReview(candidate.UpstreamModelName)
				} else {
					review = beichenPayloadReview(prefix, candidate.UpstreamModelName, false)
					if review == "" && !beichenModelReported(jsonObject(prefix), candidate.UpstreamModelName) {
						review = beichenModelUnconfirmed
					}
				}
			}
			if north && adapter == modelbinding.AdapterOpenaiResponses {
				payload := jsonObject(prefix)
				status := rawString(payload["status"])
				interrupted = (status != "" || ctx.Err() != nil) && status != "completed" && !beichenResponsesOutputLimited(payload)
			}
			metrics = parsed.finishedJSON(adapter, original.URL.Path, interrupted)
			if isCreation {
				resourceID = videoResourceID(prefix)
				if resourceID != "" {
					metrics.UpstreamResponseID = resourceID
				}
			}
		default:
			metrics.UsageReason = "usage_observation_limit"
			if observeGeneration {
				parsed := parsePartialJSONResponseMetrics(adapter, prefix)
				if parsed.HasUsage() {
					metrics = parsed.finished(false)
					metrics.State, metrics.UsageReason = usage.UsagePartial, "usage_observation_limit"
				}
			}
			// Observe the entire transfer before recording its result. These
			// bytes can no longer be replaced with a different upstream.
			streamed = true
			transferErr := copyUpstreamResponse(ctx, w, response)
			var upstreamErr *upstreamCopyError
			if errors.As(transferErr, &upstreamErr) {
				bodyErr = upstreamErr
				metrics.State = usage.UsageInterrupted
			} else if transferErr != nil {
				metrics.State = usage.UsageInterrupted
			}
		}
	}
	if north && success {
		metrics, review = beichenReviewMetrics(adapter, metrics, review)
		if review != "" {
			category, message = review, "The response requires billing review."
		}
	}
	if metrics.State == usage.UsageInterrupted {
		success = false
		if review != "" {
			// A review reason already established from the response (for
			// example a substituted model) outranks the transport symptom.
			category, message = review, "The response requires billing review."
		} else {
			category, message = "stream", "Upstream response did not reach a terminal state."
		}
	}
	if err := g.finalizeCall(ctx, *reservation, success, category, message, candidate, metrics); err != nil && !observeGeneration {
		_ = response.Body.Close()
		if ctx.Err() == nil {
			if streamed {
				return true, true
			}
			writeProtocolError(w, original.URL.Path, http.StatusServiceUnavailable, "server_error", "billing_unavailable", "Unable to finalize model usage.", "")
		}
		return true, false
	}
	if bodyErr != nil {
		_ = response.Body.Close()
		return writeReadError(bodyErr)
	}
	if !streamed {
		interrupted, abort = writeReadError(copyUpstreamResponse(ctx, w, response))
	}
	return interrupted || metrics.State == usage.UsageInterrupted, abort
}

// proxySSE consumes the first read already inspected for retry eligibility.
// Every read is forwarded and flushed before waiting for the next one.
func (g *Gateway) proxySSE(w http.ResponseWriter, original *http.Request, response *http.Response, reservation usage.Reservation, candidate usage.CallRoute, observer *sseObserver, buffer []byte, n int, readErr error, north bool) (interrupted, abort bool) {
	ctx := original.Context()
	controller := http.NewResponseController(w)
	started, writeFailed := false, false
	for {
		if ctx.Err() != nil {
			writeFailed = true
			break
		}
		if !started && n > 0 {
			copyHeaders(w.Header(), response.Header)
			removeHopByHop(w.Header())
			w.WriteHeader(response.StatusCode)
			started = true
		}
		if n > 0 {
			if err := forwardResponseChunk(w, controller, buffer[:n]); err != nil {
				writeFailed = true
				break
			}
		}
		if observer.terminal && observer.adapter != modelbinding.AdapterGoogleGeminiV1beta {
			break
		}
		if readErr != nil || observer.failed {
			break
		}
		n, readErr = response.Body.Read(buffer)
		observer.observe(buffer[:n])
	}
	observeGeneration := generatedUsage(observer.adapter, original.URL.Path)
	if readErr == nil && observeGeneration && !observer.failed &&
		(observer.wantsTrailingUsage() || writeFailed && (!observer.terminal || observer.adapter == modelbinding.AdapterGoogleGeminiV1beta)) {
		readErr = observeSSETail(ctx, response.Body, observer, buffer)
	}
	observer.finish(readErr == io.EOF)
	closeUpstreamBody(response.Body)
	if observer.adapter == modelbinding.AdapterOpenaiResponses && observer.terminal &&
		!observer.terminalUsage && observer.metrics.HasTokenUsage() && observer.metrics.UsageReason == "" {
		observer.metrics.UsageReason = "terminal_usage_incomplete"
	}
	if observer.metrics.UsageReason == "" && (!observer.terminal || observer.wantsTrailingUsage() || !observer.metrics.HasTokenUsage()) {
		switch {
		case errors.Is(readErr, errUsageTailLimit):
			observer.metrics.UsageReason = "usage_observation_limit"
		case errors.Is(readErr, errUsageTailTimeout) && !observer.terminal, errors.Is(readErr, errUpstreamBodyIdle):
			observer.metrics.UsageReason = "usage_observation_timeout"
		}
	}
	interrupted = observer.failed || observer.incomplete || !observer.terminal
	if observer.adapter == modelbinding.AdapterGoogleGeminiV1beta && readErr != io.EOF {
		interrupted = true
	}
	success := observer.outputSeen || !interrupted
	category, message := "", ""
	if interrupted {
		category, message = "stream", "Upstream stream did not complete."
		if !success {
			message = "Stream ended before output or completion."
		}
	}
	metrics := observer.metrics.finished(interrupted)
	if north {
		// Once the upstream terminal frame has been observed, a downstream
		// write error cannot invalidate the final upstream usage.
		interrupted = observer.failed || observer.incomplete || !observer.terminal
		if observer.adapter == modelbinding.AdapterGoogleGeminiV1beta {
			// A Gemini finishReason can precede the final usageMetadata.
			interrupted = observer.failed || observer.incomplete || !observer.metrics.geminiTerminalComplete() || readErr != io.EOF
			if observer.review == "" {
				observer.review = observer.metrics.beichenGeminiResponseReview(candidate.UpstreamModelName)
			}
		} else if observer.review == "" && !observer.modelReported {
			observer.review = beichenModelUnconfirmed
		}
		success = !interrupted
		var review string
		metrics, review = beichenReviewMetrics(observer.adapter, observer.metrics.finished(interrupted), observer.review)
		if interrupted {
			category, message = "stream", "Upstream stream did not complete."
		}
		if review != "" {
			category, message = review, "The response requires billing review."
		}
	}
	finalizeErr := g.finalizeCall(ctx, reservation, success, category, message, candidate, metrics)
	if observeGeneration {
		finalizeErr = nil
	}
	if ctx.Err() != nil || writeFailed {
		return interrupted || finalizeErr != nil, false
	}
	if finalizeErr != nil {
		if !started {
			writeProtocolError(w, original.URL.Path, http.StatusServiceUnavailable, "server_error", "billing_unavailable", "Unable to finalize model usage.", "")
		}
		return true, started
	}
	if !started {
		writeProtocolError(w, original.URL.Path, http.StatusBadGateway, "server_error", "upstream_stream_interrupted", "Upstream stream ended before sending an event.", "")
	}
	// A terminal error event carries its protocol's failure signal. A
	// premature EOF without a terminal event must interrupt the transport.
	terminal := observer.terminal
	if observer.adapter == modelbinding.AdapterGoogleGeminiV1beta && readErr != io.EOF {
		terminal = false
	}
	return interrupted, started && interrupted && !observer.failed && !terminal
}

func forwardResponseChunk(w http.ResponseWriter, controller *http.ResponseController, chunk []byte) error {
	n, err := w.Write(chunk)
	if err != nil {
		return err
	}
	if n != len(chunk) {
		return io.ErrShortWrite
	}
	if err := controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func isBeichenAPI(baseURL string) bool {
	u, err := url.Parse(baseURL)
	return err == nil && u.Scheme == "https" && u.User == nil &&
		strings.EqualFold(u.Hostname(), "api.beichenapi.com") && (u.Port() == "" || u.Port() == "443")
}

func requestBeichenStreamUsage(payload map[string]json.RawMessage) error {
	if !bytes.Equal(bytes.TrimSpace(payload["stream"]), []byte("true")) {
		return nil
	}
	options := make(map[string]json.RawMessage)
	if raw, explicit := payload["stream_options"]; explicit {
		options = jsonObject(raw)
		if options == nil {
			return nil
		}
		if _, explicit := options["include_usage"]; explicit {
			return nil
		}
	}
	options["include_usage"] = json.RawMessage("true")
	encoded, err := json.Marshal(options)
	if err != nil {
		return err
	}
	payload["stream_options"] = encoded
	return nil
}
