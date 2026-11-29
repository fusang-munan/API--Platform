package dataplane

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const webSocketAccessCheckInterval = time.Second
const webSocketAccessMaxAge = 2 * time.Second

var webSocketDrainingEvent = map[string]any{
	"type": "error", "error": map[string]string{
		"code": "server_draining", "message": "Server is stopping. Reconnect to start a new response.",
	},
}

func (g *Gateway) guardWebSocketAccess(ctx context.Context, client, upstream *websocket.Conn, scope usage.GatewayModelAccess) (permitFrame func() bool, stop func()) {
	return monitorWebSocketAccess(ctx, func(ctx context.Context) error {
		_, err := g.usage.ReadGatewayModelAccess(ctx, scope)
		return err
	}, func(code int, reason string) {
		deadline := time.Now().Add(250 * time.Millisecond)
		_ = client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), deadline)
		_ = client.Close()
		_ = upstream.Close()
	})
}

type responsesWebSocketAccess struct {
	mu                     sync.RWMutex
	client, upstream       *websocket.Conn
	scope                  usage.GatewayModelAccess
	modelReady             bool
	verifyKey, verifyModel func(context.Context) error
	permitFrame            func() bool
	stop                   func()
}

// Responses can upgrade before it knows which model the first frame selects.
// Start the Key-level monitor at upgrade and atomically extend it after routing.
func (g *Gateway) guardResponsesWebSocketAccess(ctx context.Context, client *websocket.Conn, key *ent.APIKey) *responsesWebSocketAccess {
	guard := &responsesWebSocketAccess{client: client}
	guard.verifyKey = func(ctx context.Context) error {
		return g.usage.ReadGatewayKeyAccess(ctx, usage.GatewayKeyAccess{
			KeyID: key.ID, KeyVersion: key.KeyVersion,
		})
	}
	guard.verifyModel = func(ctx context.Context) error {
		guard.mu.RLock()
		scope := guard.scope
		guard.mu.RUnlock()
		_, err := g.usage.ReadGatewayModelAccess(ctx, scope)
		return err
	}
	guard.permitFrame, guard.stop = monitorWebSocketAccess(ctx, guard.verify, guard.close)
	return guard
}

func (guard *responsesWebSocketAccess) setScope(scope usage.GatewayModelAccess) {
	guard.mu.Lock()
	guard.scope, guard.modelReady = scope, true
	guard.mu.Unlock()
}

func (guard *responsesWebSocketAccess) attachUpstream(upstream *websocket.Conn) {
	guard.mu.Lock()
	guard.upstream = upstream
	guard.mu.Unlock()
}

func (guard *responsesWebSocketAccess) verify(ctx context.Context) error {
	guard.mu.RLock()
	ready := guard.modelReady
	guard.mu.RUnlock()
	if ready {
		return guard.verifyModel(ctx)
	}
	return guard.verifyKey(ctx)
}

func (guard *responsesWebSocketAccess) close(code int, reason string) {
	guard.mu.RLock()
	client, upstream := guard.client, guard.upstream
	guard.mu.RUnlock()
	if client != nil {
		deadline := time.Now().Add(250 * time.Millisecond)
		_ = client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), deadline)
		_ = client.Close()
	}
	if upstream != nil {
		_ = upstream.Close()
	}
}

// Admission has already verified access. Thereafter one background check
// refreshes both frame directions, regardless of frame rate.
func monitorWebSocketAccess(ctx context.Context, verify func(context.Context) error, closeConnection func(int, string)) (permitFrame func() bool, stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	started := time.Now()
	var lastVerified atomic.Int64
	var closeOnce sync.Once
	fresh := func() bool {
		return time.Since(started)-time.Duration(lastVerified.Load()) < webSocketAccessMaxAge
	}
	closeSocket := func(code int, reason string) {
		closeOnce.Do(func() {
			cancel()
			select {
			case <-lifecycle.Forced(ctx):
				code, reason = websocket.CloseGoingAway, "Server is stopping"
			default:
			}
			closeConnection(code, reason)
		})
	}
	go func() {
		ticker := time.NewTicker(webSocketAccessCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				closeSocket(websocket.CloseNormalClosure, "")
				return
			case <-ticker.C:
				checkStarted := time.Since(started)
				checkCtx, done := context.WithTimeout(ctx, webSocketAccessCheckInterval)
				err := verify(checkCtx)
				done()
				if err == nil {
					lastVerified.Store(int64(checkStarted))
					continue
				}
				if ctx.Err() != nil {
					closeSocket(websocket.CloseNormalClosure, "")
					return
				}
				if domain.ErrorCode(err) == domain.CodeNotFound {
					closeSocket(websocket.ClosePolicyViolation, "Gateway access was revoked")
				} else {
					closeSocket(websocket.CloseTryAgainLater, "Unable to verify gateway access")
				}
				return
			}
		}
	}()
	return func() bool {
			return ctx.Err() == nil && fresh()
		}, func() {
			if !fresh() {
				closeSocket(websocket.CloseTryAgainLater, "Unable to verify gateway access")
				return
			}
			closeSocket(websocket.CloseNormalClosure, "")
		}
}
