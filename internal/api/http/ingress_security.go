package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/starprince1234/Nebula-api/internal/dataplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/requestbody"
)

type httpsContextKey struct{}

func requestUsesHTTPS(r *http.Request) bool {
	secure, _ := r.Context().Value(httpsContextKey{}).(bool)
	return r.TLS != nil || secure
}

func isRoutePrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func (s *Server) secureIngress(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	control := isRoutePrefix(path, "/api/v1")
	gateway := isRoutePrefix(path, "/v1") || isRoutePrefix(path, "/v1beta") || isRoutePrefix(path, "/v2")
	if isRoutePrefix(path, "/api/v1/auth") || isRoutePrefix(path, "/api/v1/student/api-keys") {
		// Set this before Gin can answer an OPTIONS request, redirect, or miss.
		w.Header().Set("Cache-Control", "private, no-store")
	}
	if control || gateway {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		peer, _ := netip.ParseAddr(host)
		peer = peer.Unmap()
		secure := r.TLS != nil || s.forwardedHTTPS(r, peer)
		switch {
		case secure:
			r = r.WithContext(context.WithValue(r.Context(), httpsContextKey{}, true))
		case s.config.AllowLoopbackHTTP && directLoopbackHTTP(r, peer):
			// The TCP peer and requested host are both local, with no proxy metadata.
		case s.config.AllowLoopbackHTTP && trustedLocalHTTPProxy(r, peer, s.config.TrustedHTTPSProxies):
			// The local front proxy is identified by its fixed Compose address.
		default:
			requestbody.Refuse(w, r)
			id := ingressRequestID(r)
			if gateway {
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("X-Request-ID", id)
				dataplane.WriteHTTPSRequired(w, path)
				return
			}
			s.writeIngressError(w, r, id, http.StatusUpgradeRequired, "HTTPS_REQUIRED", "此接口需要 HTTPS，请更换客户端 Base URL 后重试。")
			return
		}
	}
	if control && requestbody.Present(r) && !s.readControlBody(w, r) {
		return
	}
	if !control && (!gateway || !hasGatewayBodyHandler(r)) {
		requestbody.Refuse(w, r)
	}
	s.engine.ServeHTTP(w, r)
}

func trustedLocalHTTPProxy(r *http.Request, peer netip.Addr, trusted []netip.Prefix) bool {
	if len(r.Header.Values("X-Forwarded-Proto")) != 1 || r.Header.Get("X-Forwarded-Proto") != "http" ||
		len(r.Header.Values("X-Forwarded-Host")) != 0 || !loopbackRequestHost(r.Host) {
		return false
	}
	return trustedProxyAddress(peer, trusted)
}

func trustedProxyAddress(peer netip.Addr, trusted []netip.Prefix) bool {
	for _, proxy := range trusted {
		if proxy.Contains(peer) {
			return true
		}
	}
	return false
}

func hasGatewayBodyHandler(r *http.Request) bool {
	path := r.URL.Path
	v1 := strings.HasPrefix(path, "/v1/")
	return (r.Method == http.MethodGet && v1) ||
		(r.Method == http.MethodPost && (v1 || strings.HasPrefix(path, "/v1beta/") || strings.HasPrefix(path, "/v2/")))
}

func (s *Server) forwardedHTTPS(r *http.Request, peer netip.Addr) bool {
	proto := r.Header.Values("X-Forwarded-Proto")
	if len(proto) != 1 || proto[0] != "https" {
		return false
	}
	return trustedProxyAddress(peer, s.config.TrustedHTTPSProxies)
}

func directLoopbackHTTP(r *http.Request, peer netip.Addr) bool {
	if !peer.IsLoopback() {
		return false
	}
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "X-Real-IP"} {
		if len(r.Header.Values(name)) != 0 {
			return false
		}
	}
	return loopbackRequestHost(r.Host)
}

func loopbackRequestHost(requestHost string) bool {
	host := requestHost
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	address, _ := netip.ParseAddr(strings.Trim(host, "[]"))
	return strings.EqualFold(host, "localhost") || address.IsLoopback()
}

func (s *Server) readControlBody(w http.ResponseWriter, r *http.Request) bool {
	guard := requestbody.Start(w, r, s.config.ControlBodyTimeout)
	defer guard.Close()
	limit := s.config.ControlMaxRequestBytes
	var raw []byte
	var err error
	if r.ContentLength <= limit {
		raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	} else {
		err = &http.MaxBytesError{Limit: limit}
	}
	if err != nil {
		status, code, message := controlBodyError(err, "unable to read request body")
		s.writeIngressError(w, r, ingressRequestID(r), status, code, message)
		return false
	}
	guard.Complete()
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	return true
}

func (s *Server) writeIngressError(w http.ResponseWriter, r *http.Request, id string, status int, code, message string) {
	setCORSHeaders(w.Header(), strings.TrimSpace(r.Header.Get("Origin")), s.config.AllowedOrigin)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Request-ID", id)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(gin.H{"error": gin.H{"code": code, "message": message}, "request_id": id})
}

func controlBodyError(err error, invalidMessage string) (int, string, string) {
	switch requestbody.ErrorStatus(err) {
	case http.StatusRequestEntityTooLarge:
		return http.StatusRequestEntityTooLarge, domain.CodeRequestBodyTooLarge, "request body exceeds the size limit"
	case http.StatusRequestTimeout:
		return http.StatusRequestTimeout, domain.CodeRequestBodyTimeout, "request body was not received before the deadline"
	default:
		return http.StatusBadRequest, domain.CodeValidation, invalidMessage
	}
}
