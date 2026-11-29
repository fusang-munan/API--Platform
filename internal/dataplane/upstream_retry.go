package dataplane

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	upstreamRetryAttempts  = 3
	upstreamRetryBaseDelay = 400 * time.Millisecond
	upstreamRetryMaxDelay  = 5 * time.Second
)

func upstreamHTTPRetryable(status int) bool {
	return status == http.StatusTooManyRequests
}

// upstreamRouteRejection identifies a response that rejects the request before
// the upstream could accept or execute it. These are the only HTTP responses
// that may be replayed on another route: authentication/model authorization
// failures do not create a generation and cannot have billed usage.
func upstreamRouteRejection(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

func upstreamRetryDelay(attempt int, retryAfter string, now time.Time) time.Duration {
	delay := upstreamRetryBaseDelay * time.Duration(attempt)
	if seconds, err := strconv.ParseInt(strings.TrimSpace(retryAfter), 10, 64); err == nil && seconds >= 0 {
		if seconds > int64(upstreamRetryMaxDelay/time.Second) {
			return upstreamRetryMaxDelay + time.Second
		}
		return max(delay, time.Duration(seconds)*time.Second)
	}
	if date, err := http.ParseTime(retryAfter); err == nil {
		return max(delay, date.Sub(now))
	}
	return delay
}

func sleepUpstreamRetry(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
