package requestbody

import (
	"errors"
	"net"
	"net/http"
	"time"
)

const (
	ControlBytes   = 1 << 20
	GatewayBytes   = 100 << 20
	ControlTimeout = 15 * time.Second
	GatewayTimeout = 120 * time.Second
)

func Present(r *http.Request) bool {
	return r.Body != nil && r.Body != http.NoBody
}

// Guard bounds the read phase without imposing a deadline on the response.
type Guard struct {
	controller *http.ResponseController
	header     http.Header
	connection string
}

func Start(w http.ResponseWriter, r *http.Request, timeout time.Duration) Guard {
	if !Present(r) {
		return Guard{}
	}
	guard := Guard{controller: http.NewResponseController(w)}
	_ = guard.controller.SetReadDeadline(time.Now().Add(timeout))
	if r.ProtoMajor == 1 {
		guard.header = w.Header()
		guard.connection = guard.header.Get("Connection")
		// net/http would otherwise drain an unread body before sending an early error.
		guard.header.Set("Connection", "close")
	}
	return guard
}

func (g *Guard) Complete() {
	if g.controller == nil {
		return
	}
	_ = g.controller.SetReadDeadline(time.Time{})
	if g.header != nil {
		if g.connection == "" {
			g.header.Del("Connection")
		} else {
			g.header.Set("Connection", g.connection)
		}
	}
	g.controller = nil
}

func (g *Guard) Close() {
	if g.controller != nil && g.header != nil {
		// Stop the final HTTP/1 body drain after an early response.
		_ = g.controller.SetReadDeadline(time.Now())
	}
}

func Refuse(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor == 1 && Present(r) {
		w.Header().Set("Connection", "close")
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	}
}

func ErrorStatus(err error) int {
	var tooLarge *http.MaxBytesError
	var networkError net.Error
	switch {
	case errors.As(err, &tooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.As(err, &networkError) && networkError.Timeout():
		return http.StatusRequestTimeout
	default:
		return http.StatusBadRequest
	}
}
