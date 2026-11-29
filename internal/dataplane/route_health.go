package dataplane

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

const routeHealthWriteTimeout = 2 * time.Second

// recordRouteRejection feeds an authentication/model rejection back into the
// existing Beichen probe evidence. The next dispatch sees the same block as a
// failed sweep, and the probe runner re-verifies the route in the background.
// A health write failure is logged and never replaces the client-visible error
// or changes the charge.
func (g *Gateway) recordRouteRejection(ctx context.Context, candidate route, status int, started time.Time) {
	if g == nil || g.usage == nil || candidate.Provider == nil || candidate.Binding == nil {
		return
	}
	if candidate.CredentialID == uuid.Nil || !isBeichenAPI(candidate.Provider.BaseURL) {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), routeHealthWriteTimeout)
	defer cancel()
	if err := g.usage.RecordUpstreamRouteRejection(writeCtx, candidate.Provider.ID, candidate.CredentialID,
		candidate.Binding.UpstreamModelName, string(candidate.Binding.Adapter), status, time.Since(started)); err != nil {
		slog.Warn("unable to record upstream route rejection",
			"provider_id", candidate.Provider.ID, "credential_id", candidate.CredentialID,
			"status", status, "error", err)
	}
}
