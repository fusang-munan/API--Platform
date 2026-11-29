package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	refreshCookieName        = "nebula_refresh_token"
	loginChallengeCookieName = "nebula_login_challenge"
)

func (s *Server) sendVerificationCode(c *gin.Context) {
	var input struct {
		Email   string `json:"email" binding:"required"`
		Purpose string `json:"purpose" binding:"required"`
	}
	if !bindJSON(c, &input) {
		return
	}
	devCode, err := s.service.SendRegistrationCode(c.Request.Context(), input.Email, input.Purpose)
	if err != nil {
		writeError(c, err)
		return
	}
	payload := gin.H{"sent": true}
	if devCode != "" {
		payload["verification_code"] = devCode
	}
	respond(c, http.StatusAccepted, payload)
}

func (s *Server) register(role string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var input struct {
			Name             string `json:"name" binding:"required"`
			Email            string `json:"email" binding:"required"`
			Password         string `json:"password" binding:"required"`
			VerificationCode string `json:"verification_code" binding:"required"`
		}
		if !bindJSON(c, &input) {
			return
		}
		user, err := s.service.Register(c.Request.Context(), role, input.Name, input.Email, input.Password, input.VerificationCode)
		if err != nil {
			writeError(c, err)
			return
		}
		respond(c, http.StatusCreated, user)
	}
}

func (s *Server) login(c *gin.Context) {
	var input struct {
		Email    string `json:"email" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if !bindJSON(c, &input) {
		return
	}
	challenge, token, err := s.service.Login(c.Request.Context(), input.Email, input.Password)
	if err != nil {
		writeError(c, err)
		return
	}
	s.setLoginChallengeCookie(c, token)
	respond(c, http.StatusOK, challenge)
}

func (s *Server) createSession(c *gin.Context) {
	var input struct {
		Identity string `json:"identity" binding:"required"`
	}
	if !bindJSON(c, &input) {
		return
	}
	token, _ := c.Cookie(loginChallengeCookieName)
	session, err := s.service.CreateSession(c.Request.Context(), token, input.Identity)
	if err != nil {
		writeError(c, err)
		return
	}
	s.clearLoginChallengeCookie(c)
	s.setRefreshCookie(c, session.RefreshToken)
	respond(c, http.StatusOK, session)
}

func (s *Server) refresh(c *gin.Context) {
	token, _ := c.Cookie(refreshCookieName)
	session, err := s.service.Refresh(c.Request.Context(), token)
	if err != nil {
		writeError(c, err)
		return
	}
	// Commit the rotation before the successor cookie or status can be sent.
	completionContext, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 2*time.Second)
	defer cancel()
	if err := s.service.CompleteRefresh(completionContext, token); err != nil {
		writeError(c, err)
		return
	}
	s.setRefreshCookie(c, session.RefreshToken)
	respond(c, http.StatusOK, session)
}

func (s *Server) logout(c *gin.Context) {
	token, _ := c.Cookie(refreshCookieName)
	var family string
	if token == "" {
		header := strings.TrimSpace(c.GetHeader("Authorization"))
		if len(header) > 7 && strings.EqualFold(header[:7], "Bearer ") {
			if claims, err := s.security.ParseAccessToken(strings.TrimSpace(header[7:])); err == nil {
				family = claims.FamilyID
			}
		}
	}
	if err := s.service.Logout(c.Request.Context(), token, family); err != nil {
		writeError(c, err)
		return
	}
	s.clearRefreshCookie(c)
	c.Status(http.StatusNoContent)
}

func (s *Server) forgotPassword(c *gin.Context) {
	var input struct {
		Email string `json:"email" binding:"required"`
	}
	if !bindJSON(c, &input) {
		return
	}
	if err := s.service.ForgotPassword(c.Request.Context(), input.Email); err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusAccepted, gin.H{"accepted": true})
}

func (s *Server) resetPassword(c *gin.Context) {
	var input struct {
		Email            string `json:"email" binding:"required"`
		VerificationCode string `json:"verification_code" binding:"required"`
		NewPassword      string `json:"new_password" binding:"required"`
	}
	if !bindJSON(c, &input) {
		return
	}
	if err := s.service.ResetPassword(c.Request.Context(), input.Email, input.VerificationCode, input.NewPassword); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) activateTeacher(c *gin.Context) {
	var input struct {
		Token    string `json:"token" binding:"required"`
		Name     string `json:"name" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if !bindJSON(c, &input) {
		return
	}
	user, err := s.service.ActivateTeacher(c.Request.Context(), input.Token, input.Name, input.Password)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusCreated, user)
}

func (s *Server) me(c *gin.Context) {
	view, err := s.service.Me(c.Request.Context(), identity(c))
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, view)
}

func (s *Server) setRefreshCookie(c *gin.Context, token string) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(
		refreshCookieName,
		token,
		int(s.config.RefreshTTL.Seconds()),
		"/api/v1/auth",
		"",
		s.config.CookieSecure || requestUsesHTTPS(c.Request),
		true,
	)
}

func (s *Server) clearRefreshCookie(c *gin.Context) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(refreshCookieName, "", -1, "/api/v1/auth", "", s.config.CookieSecure || requestUsesHTTPS(c.Request), true)
	c.Header("Expires", time.Unix(1, 0).UTC().Format(http.TimeFormat))
}

func (s *Server) setLoginChallengeCookie(c *gin.Context, token string) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(
		loginChallengeCookieName,
		token,
		300,
		"/api/v1/auth",
		"",
		s.config.CookieSecure || requestUsesHTTPS(c.Request),
		true,
	)
}

func (s *Server) clearLoginChallengeCookie(c *gin.Context) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(loginChallengeCookieName, "", -1, "/api/v1/auth", "", s.config.CookieSecure || requestUsesHTTPS(c.Request), true)
}
