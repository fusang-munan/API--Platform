package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/starprince1234/Nebula-api/internal/lifecycle"
)

const (
	maxSSEPermissionCheck    = 12 * time.Second
	ssePermissionCheckBudget = 2 * time.Second
)

func (s *Server) events(c *gin.Context) {
	claims, who := accessClaims(c), identity(c)
	expires := claims.ValidUntil()
	ctx, cancel := context.WithDeadline(c.Request.Context(), expires)
	defer cancel()
	stop := context.AfterFunc(lifecycle.Draining(ctx), cancel)
	defer stop()
	interval := s.config.SSEHeartbeat
	if interval <= 0 || interval > maxSSEPermissionCheck {
		interval = maxSSEPermissionCheck
	}
	nextCheck := time.Now().Add(interval)

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		writeError(c, fmt.Errorf("streaming is unsupported"))
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache, no-transform")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	flusher.Flush()

	lastID := strings.TrimSpace(c.GetHeader("Last-Event-ID"))
	for ctx.Err() == nil {
		// Redis stream reads and authorization share a deadline so a slow
		// dependency cannot consume the full revocation window.
		checkDeadline := nextCheck.Add(ssePermissionCheckBudget)
		readCtx, cancelRead := context.WithDeadline(ctx, checkDeadline)
		events, err := s.cache.ReadEvents(readCtx, who.UserID.String(), lastID, max(time.Millisecond, time.Until(nextCheck)))
		cancelRead()

		checkedAt := time.Now()
		if err != nil || ctx.Err() != nil || !checkedAt.Before(expires) || !checkedAt.Before(checkDeadline) {
			return
		}
		if len(events) == 0 && checkedAt.Before(nextCheck) {
			continue
		}
		if !checkedAt.Before(nextCheck) {
			checkCtx, cancelCheck := context.WithDeadline(ctx, checkDeadline)
			err := s.service.ValidateAccess(checkCtx, who, claims.AuthVersion, claims.FamilyID)
			checkErr := checkCtx.Err()
			cancelCheck()
			if err != nil || checkErr != nil {
				return
			}
			nextCheck = checkedAt.Add(interval)
		}
		if ctx.Err() != nil {
			return
		}
		if len(events) == 0 {
			if _, err := fmt.Fprint(c.Writer, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
			continue
		}
		for _, event := range events {
			eventID := strings.ReplaceAll(strings.ReplaceAll(event.ID, "\r", ""), "\n", "")
			eventType := strings.ReplaceAll(strings.ReplaceAll(event.Type, "\r", ""), "\n", "")
			if _, err := fmt.Fprintf(c.Writer, "id: %s\nevent: %s\ndata: %s\n\n", eventID, eventType, event.Data); err != nil {
				return
			}
			lastID = event.ID
		}
		flusher.Flush()
	}
}
