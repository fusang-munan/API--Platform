package dataplane

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func withGatewayRequestID(w http.ResponseWriter, r *http.Request) *http.Request {
	requestID := usage.SingleSafeRequestID(r.Header.Values("X-Request-ID"))
	if requestID == "" {
		requestID = usage.RequestID(r.Context())
	}
	if !usage.IsSafeRequestID(requestID) {
		requestID = uuid.Must(uuid.NewV7()).String()
	}
	w.Header().Set("X-Request-ID", requestID)
	return r.WithContext(usage.WithRequestID(r.Context(), requestID))
}
