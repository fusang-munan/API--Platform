package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func monthQuery(c *gin.Context) (time.Time, error) {
	return usage.ParseMonth(strings.TrimSpace(c.Query("month")), time.Now())
}

func quotaMonthInput(value string) (time.Time, error) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, domain.NewError(domain.CodeValidation, "month is required")
	}
	now := time.Now()
	month, err := usage.ParseMonth(strings.TrimSpace(value), now)
	if err != nil {
		return time.Time{}, err
	}
	if !month.Equal(usage.Month(now)) {
		return time.Time{}, domain.NewError(domain.CodeInvalidTransition, "账月已变化，请读取本月额度后重试")
	}
	return month, nil
}

func respondProjectList[T any](c *gin.Context, rows controlplane.ProjectReadResult[T]) {
	c.JSON(http.StatusOK, gin.H{
		"data": rows.Items, "request_id": requestID(c),
		"meta": gin.H{"next_cursor": nil, "partial": len(rows.Errors) > 0, "errors": rows.Errors},
	})
}

func reportRangeQuery(c *gin.Context) (string, bool) {
	value := c.DefaultQuery("range", "all")
	if value == "" {
		value = "all"
	}
	switch value {
	case "day", "month", "all":
		return value, true
	default:
		// 区间参数沿用统一错误 envelope，但按报表契约使用 422。
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
			"error": gin.H{"code": domain.CodeValidation, "message": "range 须为 day、month 或 all",
				"details": []gin.H{{"field": "range", "reason": "invalid_enum"}}},
			"request_id": requestID(c),
		})
		return "", false
	}
}

func (s *Server) teacherModelUsage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	value, ok := reportRangeQuery(c)
	if !ok {
		return
	}
	var providerID *uuid.UUID
	if raw := c.Query("provider_id"); raw != "" {
		id, err := controlplane.UUID(raw)
		if err != nil {
			writeError(c, err)
			return
		}
		providerID = &id
	}
	view, err := s.service.Beichen().ModelUsage(c.Request.Context(), providerID, value, time.Now())
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, view)
}

func (s *Server) studentUsage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	month, err := monthQuery(c)
	if err != nil {
		writeError(c, err)
		return
	}
	v, err := s.service.StudentUsage(c.Request.Context(), identity(c).UserID, month)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, v)
}

func studentRecentRangeQuery(c *gin.Context) (string, bool) {
	value := c.DefaultQuery("range", "today")
	if value == "" {
		value = "today"
	}
	switch value {
	case "today", "month", "all":
		return value, true
	default:
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
			"error": gin.H{"code": domain.CodeValidation, "message": "range 须为 today、month 或 all",
				"details": []gin.H{{"field": "range", "reason": "invalid_enum"}}},
			"request_id": requestID(c),
		})
		return "", false
	}
}

func (s *Server) studentRecentCalls(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	value, ok := studentRecentRangeQuery(c)
	if !ok {
		return
	}
	limit := 20
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > 100 {
			writeError(c, domain.NewError(domain.CodeValidation, "limit must be between 1 and 100"))
			return
		}
		limit = parsed
	}
	cursor, err := usage.DecodeStudentRecentCursor(c.Query("cursor"))
	if err != nil {
		writeError(c, err)
		return
	}
	windowRange := value
	var start, end *time.Time
	if cursor != nil && cursor.Range != "" {
		windowRange, start, end = cursor.Range, cursor.RangeStart, cursor.RangeEnd
	} else {
		anchor := time.Now()
		if cursor != nil {
			// Legacy cursors identify a call from the first page. Rebuild that
			// page's Beijing day/month so upgrades during pagination stay stable.
			anchor = cursor.CreatedAt
		}
		start, end, err = usage.StudentRecentBounds(value, anchor)
		if err != nil {
			writeError(c, err)
			return
		}
	}
	v, err := s.service.StudentRecentCallsWindow(c.Request.Context(), identity(c).UserID, windowRange, start, end, cursor, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, v)
}

func (s *Server) studentCallReceipt(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	v, err := s.service.StudentCallReceipt(c.Request.Context(), identity(c).UserID, c.Param("request_id"))
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, v)
}

func (s *Server) mentorProjectUsage(c *gin.Context) {
	id, ok := pathID(c, "project_id")
	if !ok {
		return
	}
	month, err := monthQuery(c)
	if err != nil {
		writeError(c, err)
		return
	}
	v, err := s.service.MentorProjectUsage(c.Request.Context(), identity(c).UserID, id, month)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, v)
}

func (s *Server) updateMentorKeyQuota(c *gin.Context) {
	id, ok := pathID(c, "api_key_id")
	if !ok {
		return
	}
	change, ok := bindMemberQuotaChange(c)
	if !ok {
		return
	}
	if err := s.service.UpdateMentorKeyQuota(c.Request.Context(), identity(c).UserID, id, change); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) updateTeacherMemberQuota(c *gin.Context) {
	s.updateProjectMemberQuota(c, true)
}

func (s *Server) updateMentorMemberQuota(c *gin.Context) {
	s.updateProjectMemberQuota(c, false)
}

func (s *Server) updateProjectMemberQuota(c *gin.Context, asTeacher bool) {
	projectID, ok := pathID(c, "project_id")
	if !ok {
		return
	}
	userID, ok := pathID(c, "user_id")
	if !ok {
		return
	}
	change, ok := bindMemberQuotaChange(c)
	if !ok {
		return
	}
	update := s.service.UpdateMentorMemberQuota
	if asTeacher {
		update = s.service.UpdateTeacherMemberQuota
	}
	if err := update(c.Request.Context(), identity(c).UserID, projectID, userID, change); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func bindMemberQuotaChange(c *gin.Context) (usage.MemberQuotaChange, bool) {
	var input struct {
		MonthlyCredits         string          `json:"monthly_credits" binding:"required"`
		Expected               string          `json:"expected_monthly_credits" binding:"required"`
		Month                  string          `json:"month" binding:"required"`
		Reason                 string          `json:"quota_change_reason" binding:"max=1000"`
		IncreaseOnly           bool            `json:"increase_only"`
		ExpectedTeacherCeiling json.RawMessage `json:"expected_teacher_quota_ceiling"`
	}
	var change usage.MemberQuotaChange
	if !bindJSON(c, &input) {
		return change, false
	}
	var err error
	change.Quota, err = domain.ParseCredits(input.MonthlyCredits)
	if err == nil {
		change.Expected, err = domain.ParseCredits(input.Expected)
	}
	if err == nil {
		change.Month, err = quotaMonthInput(input.Month)
	}
	if err == nil && len(input.ExpectedTeacherCeiling) != 0 {
		change.CheckTeacherCeiling = true
		var expected *string
		if json.Unmarshal(input.ExpectedTeacherCeiling, &expected) != nil {
			err = domain.NewError(domain.CodeValidation, "导师额度上限须为积分字符串或 null")
		} else if expected != nil {
			value, parseErr := domain.ParseCredits(*expected)
			change.ExpectedTeacherCeiling, err = &value, parseErr
		}
	}
	if err != nil {
		writeError(c, err)
		return change, false
	}
	change.Reason, change.IncreaseOnly = input.Reason, input.IncreaseOnly
	return change, true
}
func parseLogFilter(c *gin.Context) (usage.LogFilter, error) {
	f := usage.LogFilter{Status: strings.TrimSpace(c.Query("status")), Limit: 50}
	if raw := c.Query("limit"); raw != "" {
		if _, err := fmt.Sscan(raw, &f.Limit); err != nil {
			return f, domain.NewError(domain.CodeValidation, "invalid limit")
		}
	}
	cur, err := usage.DecodeCursor(c.Query("cursor"))
	if err != nil {
		return f, err
	}
	f.Cursor = cur
	for name, destination := range map[string]**time.Time{"start": &f.Start, "end": &f.End} {
		if raw := strings.TrimSpace(c.Query(name)); raw != "" {
			parsed, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr != nil {
				return f, domain.NewError(domain.CodeValidation, name+" must use RFC3339")
			}
			*destination = &parsed
		}
	}
	for name, dst := range map[string]**uuid.UUID{"project_id": &f.ProjectID, "user_id": &f.UserID, "api_key_id": &f.APIKeyID} {
		if raw := strings.TrimSpace(c.Query(name)); raw != "" {
			id, err := controlplane.UUID(raw)
			if err != nil {
				return f, err
			}
			*dst = &id
		}
	}
	if raw := strings.TrimSpace(c.Query("model_id")); raw != "" {
		f.ModelID = &raw
	}
	return f, nil
}
func (s *Server) mentorCallLogs(c *gin.Context) {
	f, err := parseLogFilter(c)
	if err != nil {
		writeError(c, err)
		return
	}
	v, err := s.service.MentorCallLogs(c.Request.Context(), identity(c).UserID, f)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, v)
}
func (s *Server) mentorCallLog(c *gin.Context) {
	id, ok := pathID(c, "call_id")
	if !ok {
		return
	}
	v, err := s.service.MentorCallLog(c.Request.Context(), identity(c).UserID, id)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, v)
}
func (s *Server) mentorCallTurns(c *gin.Context) {
	f, err := parseLogFilter(c)
	if err != nil {
		writeError(c, err)
		return
	}
	v, err := s.service.MentorCallTurns(c.Request.Context(), identity(c).UserID, f)
	if err != nil {
		writeError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	respond(c, http.StatusOK, v)
}
func (s *Server) mentorCallTurn(c *gin.Context) {
	id, ok := pathID(c, "turn_id")
	if !ok {
		return
	}
	v, err := s.service.MentorCallTurn(c.Request.Context(), identity(c).UserID, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	respond(c, http.StatusOK, v)
}
func (s *Server) mentorInputs(c *gin.Context) {
	f, err := parseLogFilter(c)
	if err != nil {
		writeError(c, err)
		return
	}
	v, err := s.service.MentorInputs(c.Request.Context(), identity(c).UserID, usage.InputFilter{LogFilter: f, Query: c.Query("q")})
	if err != nil {
		writeError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	respond(c, http.StatusOK, v)
}
func (s *Server) mentorInput(c *gin.Context) {
	id, ok := pathID(c, "call_id")
	if !ok {
		return
	}
	v, err := s.service.MentorInput(c.Request.Context(), identity(c).UserID, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	respond(c, http.StatusOK, v)
}
func (s *Server) teacherProjectUsage(c *gin.Context) {
	id, ok := pathID(c, "project_id")
	if !ok {
		return
	}
	month, err := monthQuery(c)
	if err != nil {
		writeError(c, err)
		return
	}
	v, err := s.service.TeacherProjectUsage(c.Request.Context(), id, month)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, v)
}

func (s *Server) teacherProjectSpend(c *gin.Context) {
	month, err := monthQuery(c)
	if err != nil {
		writeError(c, err)
		return
	}
	rows, err := s.service.TeacherProjectSpend(c.Request.Context(), month, c.Query("organization_id"), c.Query("q"))
	if err != nil {
		writeError(c, err)
		return
	}
	respondProjectList(c, rows)
}
