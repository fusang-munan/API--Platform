package dataplane

import (
	"errors"
	"net/http"
	"os"

	"github.com/starprince1234/Nebula-api/internal/requestbody"
)

func WriteHTTPSRequired(w http.ResponseWriter, path string) {
	writeProtocolError(w, path, http.StatusUpgradeRequired, "invalid_request_error", "https_required",
		"此接口需要 HTTPS，请更换客户端 Base URL 后重试。", "")
}

func writeGatewayBodyError(w http.ResponseWriter, path string, err error) {
	status := requestbody.ErrorStatus(err)
	switch status {
	case http.StatusRequestEntityTooLarge:
		writeProtocolError(w, path, status, "invalid_request_error", "request_body_too_large", "Request body exceeds the size limit.", "")
	case http.StatusRequestTimeout:
		writeProtocolError(w, path, status, "invalid_request_error", "request_body_timeout", "Request body was not received before the deadline.", "")
	default:
		var diskError *os.PathError
		if errors.As(err, &diskError) {
			writeProtocolError(w, path, http.StatusServiceUnavailable, "server_error", "request_spool_unavailable", "Upload storage is unavailable.", "")
			return
		}
		writeProtocolError(w, path, status, "invalid_request_error", "invalid_request_body", "Unable to read request body.", "")
	}
}
