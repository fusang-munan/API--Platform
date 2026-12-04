package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/controlplane"
	"github.com/starprince1234/Nebula-api/internal/domain"
)

func (s *Server) registerModelReviewAndGrantRoutes(group *gin.RouterGroup, role string) {
	group.GET("/model-reviews", privateNoStore, s.modelApplications(role))
	group.GET("/model-reviews/:application_id", privateNoStore, s.modelApplication(role))
	group.POST("/model-reviews/:application_id/approve", s.changeModelApplication(role, "approve"))
	group.POST("/model-reviews/:application_id/reject", s.changeModelApplication(role, "reject"))
	if role == "teacher" {
		group.POST("/model-reviews/:application_id/reassign", s.changeModelApplication(role, "reassign"))
	}
	grants := group.Group("/projects/:project_id/members/:user_id/model-grants", privateNoStore)
	grants.GET("", s.projectModelGrants(role == "teacher"))
	grants.POST("/:school_model_id/grant", s.setProjectModelGrant(role == "teacher", true))
	grants.POST("/:school_model_id/revoke", s.setProjectModelGrant(role == "teacher", false))
}

func applicationPage(c *gin.Context) (uuid.UUID, int, bool) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 100 {
		writeError(c, domain.NewError(domain.CodeValidation, "limit 须为 1 到 100 之间的整数"))
		return uuid.Nil, 0, false
	}
	var before uuid.UUID
	if value := c.Query("before"); value != "" {
		before, err = controlplane.UUID(value)
		if err != nil {
			writeError(c, err)
			return uuid.Nil, 0, false
		}
	}
	return before, limit, true
}

func (s *Server) submitModelApplication(c *gin.Context) {
	var input struct {
		ProjectID     uuid.UUID `json:"project_id" binding:"required"`
		MentorID      uuid.UUID `json:"mentor_id" binding:"required"`
		SchoolModelID uuid.UUID `json:"school_model_id" binding:"required"`
		Note          string    `json:"note"`
	}
	if !bindJSON(c, &input) {
		return
	}
	view, err := s.service.SubmitModelApplication(c.Request.Context(), identity(c).UserID, controlplane.ModelApplicationInput(input))
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusCreated, view)
}

func (s *Server) modelApplications(role string) gin.HandlerFunc {
	return func(c *gin.Context) {
		before, limit, ok := applicationPage(c)
		if !ok {
			return
		}
		rows, err := s.service.ModelApplications(c.Request.Context(), identity(c).UserID, role, before, limit)
		if err != nil {
			writeError(c, err)
			return
		}
		respondList(c, rows)
	}
}

func (s *Server) modelApplication(role string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c, "application_id")
		if !ok {
			return
		}
		view, err := s.service.ModelApplication(c.Request.Context(), identity(c).UserID, id, role)
		if err != nil {
			writeError(c, err)
			return
		}
		respond(c, http.StatusOK, view)
	}
}

func (s *Server) changeModelApplication(role, action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := pathID(c, "application_id")
		if !ok {
			return
		}
		var mentorID uuid.UUID
		var comment string
		if action == "reassign" {
			var input reviewReassignment
			if !bindJSON(c, &input) {
				return
			}
			mentorID, comment = input.MentorID, input.Comment
		} else {
			var input struct {
				Comment string `json:"comment"`
			}
			if c.Request.ContentLength != 0 && !bindJSON(c, &input) {
				return
			}
			comment = input.Comment
		}
		if err := s.service.ChangeModelApplication(c.Request.Context(), identity(c).UserID, id, role, action, comment, mentorID); err != nil {
			writeError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

func (s *Server) projectModelGrants(asTeacher bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		project, ok := pathID(c, "project_id")
		if !ok {
			return
		}
		student, ok := pathID(c, "user_id")
		if !ok {
			return
		}
		rows, err := s.service.ProjectModelGrants(c.Request.Context(), identity(c).UserID, project, student, asTeacher)
		if err != nil {
			writeError(c, err)
			return
		}
		respondList(c, rows)
	}
}

func (s *Server) setProjectModelGrant(asTeacher, grant bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		project, ok := pathID(c, "project_id")
		if !ok {
			return
		}
		student, ok := pathID(c, "user_id")
		if !ok {
			return
		}
		model, ok := pathID(c, "school_model_id")
		if !ok {
			return
		}
		var input struct {
			Comment string `json:"comment"`
		}
		if c.Request.ContentLength != 0 && !bindJSON(c, &input) {
			return
		}
		if err := s.service.SetProjectModelGrant(c.Request.Context(), identity(c).UserID, student, project, model, asTeacher, grant, input.Comment); err != nil {
			writeError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

type reviewReassignment struct {
	MentorID uuid.UUID `json:"mentor_id" binding:"required"`
	Comment  string    `json:"comment" binding:"required"`
}

func (s *Server) reassignKeyReview(c *gin.Context) {
	id, ok := pathID(c, "api_key_id")
	if !ok {
		return
	}
	var input reviewReassignment
	if !bindJSON(c, &input) {
		return
	}
	if err := s.service.ReassignKeyReview(c.Request.Context(), identity(c).UserID, id, input.MentorID, input.Comment); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) teacherKeyReviews(c *gin.Context) {
	before, limit, ok := applicationPage(c)
	if !ok {
		return
	}
	rows, err := s.service.TeacherKeyReviews(c.Request.Context(), before, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	respondList(c, rows)
}

func (s *Server) teacherKeyReview(c *gin.Context) {
	id, ok := pathID(c, "api_key_id")
	if !ok {
		return
	}
	view, err := s.service.TeacherKeyReview(c.Request.Context(), id)
	if err != nil {
		writeError(c, err)
		return
	}
	respond(c, http.StatusOK, view)
}

func (s *Server) projectAccessAudits(c *gin.Context) {
	id, ok := pathID(c, "project_id")
	if !ok {
		return
	}
	before, limit, ok := applicationPage(c)
	if !ok {
		return
	}
	rows, err := s.service.ProjectAccessAudits(c.Request.Context(), id, before, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	respondList(c, rows)
}

func (s *Server) legacyProjectModelGrants(c *gin.Context) {
	id, ok := pathID(c, "project_id")
	if !ok {
		return
	}
	before, limit, ok := applicationPage(c)
	if !ok {
		return
	}
	rows, err := s.service.LegacyProjectModelGrants(c.Request.Context(), id, before, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	respondList(c, rows)
}
