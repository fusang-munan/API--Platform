package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const (
	requestIDKey    = "request_id"
	identityKey     = "identity"
	accessClaimsKey = "access_claims"
)

func (s *Server) requestContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		requestID := ingressRequestID(c.Request)
		c.Set(requestIDKey, requestID)
		c.Request = c.Request.WithContext(usage.WithRequestID(c.Request.Context(), requestID))
		c.Header("X-Request-ID", requestID)
		c.Next()
	}
}

func ingressRequestID(r *http.Request) string {
	if id := usage.SingleSafeRequestID(r.Header.Values("X-Request-ID")); id != "" {
		return id
	}
	return uuid.Must(uuid.NewV7()).String()
}

func (s *Server) recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				slog.Error("panic recovered",
					"request_id", requestID(c),
					"panic_type", fmt.Sprintf("%T", recovered),
					"stack", string(debug.Stack()),
				)
				writeError(c, domain.NewError("INTERNAL_ERROR", "internal server error"))
				c.Abort()
			}
		}()
		c.Next()
	}
}

func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Next()
	}
}

func cors(allowedOrigin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := strings.TrimSpace(c.GetHeader("Origin"))
		setCORSHeaders(c.Writer.Header(), origin, allowedOrigin)
		if c.Request.Method == http.MethodOptions {
			if origin == allowedOrigin && origin != "" {
				c.Status(http.StatusNoContent)
			} else {
				c.Status(http.StatusForbidden)
			}
			c.Abort()
			return
		}
		c.Next()
	}
}

func setCORSHeaders(h http.Header, origin, allowedOrigin string) {
	if origin == "" || origin != allowedOrigin {
		return
	}
	h.Set("Access-Control-Allow-Origin", allowedOrigin)
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID")
	h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	h.Set("Access-Control-Expose-Headers", "X-Request-ID")
	h.Set("Vary", "Origin")
}

func (s *Server) checkAuthOrigin(c *gin.Context) {
	r := c.Request
	origins := r.Header.Values("Origin")
	sites := r.Header.Values("Sec-Fetch-Site")
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	site := r.Header.Get("Sec-Fetch-Site")
	scheme := "http"
	if requestUsesHTTPS(r) {
		scheme = "https"
	}
	sameOrigin := origin == scheme+"://"+r.Host
	trustedOrigin := origin != "" && origin == strings.TrimRight(s.config.AllowedOrigin, "/")
	if len(origins) > 1 || len(sites) > 1 ||
		(len(origins) != 0 && !sameOrigin && !trustedOrigin) ||
		(site != "" && site != "same-origin" && !(site == "same-site" && trustedOrigin)) {
		writeError(c, domain.NewError(domain.CodeForbidden, "authentication request origin is not allowed"))
		return
	}
	c.Next()
}

func (s *Server) authenticate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.security != nil && !s.security.AccessTokensConfigured() {
			writeError(c, domain.NewError(domain.CodeDependencyUnavailable, "access token verification is unavailable"))
			return
		}
		authorization := strings.TrimSpace(c.GetHeader("Authorization"))
		if len(authorization) <= 7 || !strings.EqualFold(authorization[:7], "Bearer ") {
			writeError(c, domain.NewError(domain.CodeAuthenticationRequired, "access token is required"))
			c.Abort()
			return
		}
		claims, err := s.security.ParseAccessToken(strings.TrimSpace(authorization[7:]))
		if err != nil {
			writeError(c, domain.NewError(domain.CodeTokenExpired, "access token is invalid or expired"))
			c.Abort()
			return
		}
		userID, err := uuid.Parse(claims.Subject)
		if err != nil {
			writeError(c, domain.NewError(domain.CodeAuthenticationRequired, "invalid access token"))
			c.Abort()
			return
		}
		who := controlplane.Identity{UserID: userID, Role: claims.Role}
		if err := s.service.ValidateAccess(c.Request.Context(), who, claims.AuthVersion, claims.FamilyID); err != nil {
			writeError(c, err)
			c.Abort()
			return
		}
		c.Set(identityKey, who)
		c.Set(accessClaimsKey, claims)
		c.Next()
	}
}

func (s *Server) requireAuthSecurity(c *gin.Context) {
	if s.security != nil && !s.security.AuthConfigured() {
		writeError(c, domain.NewError(domain.CodeDependencyUnavailable, "authentication is unavailable"))
		return
	}
	c.Next()
}

func accessClaims(c *gin.Context) security.AccessClaims {
	value, _ := c.Get(accessClaimsKey)
	return value.(security.AccessClaims)
}

func privateNoStore(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Next()
}

func requireRole(role string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if identity(c).Role != role {
			writeError(c, domain.NewError(domain.CodeForbidden, "role is not allowed"))
			c.Abort()
			return
		}
		c.Next()
	}
}

func (s *Server) requireMentorProfile() gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := s.service.EnsureActiveMentorProfile(c.Request.Context(), identity(c).UserID); err != nil {
			writeError(c, err)
			c.Abort()
			return
		}
		c.Next()
	}
}

func (s *Server) requireStudentProfile() gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := s.service.EnsureActiveStudentProfile(c.Request.Context(), identity(c).UserID); err != nil {
			writeError(c, err)
			c.Abort()
			return
		}
		c.Next()
	}
}

func bindJSON(c *gin.Context, destination any) bool {
	if err := c.ShouldBindJSON(destination); err != nil {
		writeError(c, &domain.Error{
			Code: domain.CodeValidation, Message: "request validation failed",
			Details: []map[string]string{{"field": "body", "reason": err.Error()}},
		})
		return false
	}
	return true
}

func bindOptionalComment(c *gin.Context) (string, bool) {
	if c.Request.Body == nil {
		return "", true
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		writeError(c, &domain.Error{Code: domain.CodeValidation, Message: "request validation failed", Details: []map[string]string{{"field": "body", "reason": "unable to read request body"}}})
		return "", false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", true
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	var input struct {
		Comment string `json:"comment"`
	}
	if !bindJSON(c, &input) {
		return "", false
	}
	return input.Comment, true
}

func respond(c *gin.Context, status int, data any) {
	c.JSON(status, gin.H{"data": data, "request_id": requestID(c)})
}

func respondList(c *gin.Context, data any) {
	respondPage(c, data, nil)
}

func respondPage(c *gin.Context, data any, nextCursor *string) {
	c.JSON(http.StatusOK, gin.H{
		"data": data, "meta": gin.H{"next_cursor": nextCursor}, "request_id": requestID(c),
	})
}

func writeError(c *gin.Context, err error) {
	var appErr *domain.Error
	auth := isRoutePrefix(c.Request.URL.Path, "/api/v1/auth")
	if !errors.As(err, &appErr) {
		if auth {
			slog.Error("unhandled authentication error", "request_id", requestID(c))
		} else {
			slog.Error("unhandled request error", "request_id", requestID(c), "error", err)
		}
		appErr = domain.NewError("INTERNAL_ERROR", "internal server error")
	} else if appErr.Cause != nil {
		if auth {
			slog.Error("authentication request failed", "request_id", requestID(c), "code", appErr.Code)
		} else {
			slog.Error("request failed", "request_id", requestID(c), "code", appErr.Code, "error", appErr.Cause)
		}
	}
	status := errorStatus(appErr.Code)
	payload := gin.H{"code": appErr.Code, "message": appErr.Message}
	if appErr.Details != nil {
		payload["details"] = appErr.Details
	}
	c.AbortWithStatusJSON(status, gin.H{"error": payload, "request_id": requestID(c)})
}

func errorStatus(code string) int {
	switch code {
	case domain.CodeValidation, domain.CodeRejectionReasonRequired:
		return http.StatusBadRequest
	case domain.CodeAuthenticationRequired, domain.CodeInvalidCredentials, domain.CodeTokenExpired:
		return http.StatusUnauthorized
	case domain.CodeForbidden, domain.CodeAccountDisabled:
		return http.StatusForbidden
	case domain.CodeNotFound:
		return http.StatusNotFound
	case domain.CodeStudentModelWriteRetired:
		return http.StatusGone
	case domain.CodeRequestBodyTooLarge:
		return http.StatusRequestEntityTooLarge
	case domain.CodeRequestBodyTimeout:
		return http.StatusRequestTimeout
	case domain.CodePendingAuditChanged, domain.CodeEmailRegistered, domain.CodeNameConflict, domain.CodeInvalidTransition, domain.CodeRefreshInProgress,
		domain.CodeProjectNoMentor, domain.CodeMentorNotInOrganization, domain.CodeMentorAlreadyProjectMember, domain.CodeMentorNotProjectMember,
		domain.CodeModelNotReady, domain.CodeModelRoutingRequired,
		domain.CodeKeyAlreadyClaimed, domain.CodeProjectKeyAlreadyExists, domain.CodeProjectQuotaAllocation:
		return http.StatusConflict
	case domain.CodeVerificationInvalid, domain.CodeVerificationExpired, domain.CodeInvitationInvalid:
		return http.StatusUnprocessableEntity
	case domain.CodeRateLimited, domain.CodeVerificationLocked:
		return http.StatusTooManyRequests
	case domain.CodeAPIKeyQuotaExceeded, domain.CodeProjectQuotaExceeded:
		return http.StatusTooManyRequests
	case domain.CodeDependencyUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func requestID(c *gin.Context) string {
	value, _ := c.Get(requestIDKey)
	requestID, _ := value.(string)
	return requestID
}

func identity(c *gin.Context) controlplane.Identity {
	value, _ := c.Get(identityKey)
	identity, _ := value.(controlplane.Identity)
	return identity
}

func pathID(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := controlplane.UUID(c.Param(name))
	if err != nil {
		writeError(c, err)
		return uuid.Nil, false
	}
	return id, true
}
