package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	netmail "net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/cache"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikey"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikeyaudit"
	inframail "github.com/starprince1234/Nebula-api/internal/infrastructure/mail"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type Config struct {
	AccessTTL                        time.Duration
	RefreshTTL                       time.Duration
	VerificationTTL                  time.Duration
	SendCooldown                     time.Duration
	MaxAttempts                      int
	Lockout                          time.Duration
	InvitationTTL                    time.Duration
	PublicAppURL                     string
	ExposeVerificationCodeInResponse bool
}

type Service struct {
	db       *ent.Client
	sqlDB    *sql.DB
	usage    *usage.Store
	beichen  *beichen.Service
	cache    *cache.Store
	security *security.Manager
	mailer   inframail.Sender
	config   Config
	now      func() time.Time
}

type Identity struct {
	UserID uuid.UUID
	Role   string
}

func NewService(db *ent.Client, sqlDB *sql.DB, cacheStore *cache.Store, securityManager *security.Manager, mailer inframail.Sender, cfg Config) *Service {
	service := &Service{
		db: db, sqlDB: sqlDB, usage: usage.NewStore(sqlDB), cache: cacheStore, security: securityManager, mailer: mailer,
		config: cfg, now: time.Now,
	}
	service.beichen = beichen.New(sqlDB, securityManager)
	return service
}

func (s *Service) Beichen() *beichen.Service {
	return s.beichen
}

func NormalizeEmail(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	address, err := netmail.ParseAddress(value)
	if err != nil || address.Address != value || len(value) > 254 {
		return "", domain.NewError(domain.CodeValidation, "invalid email")
	}
	return value, nil
}

func ValidateName(value string, maxLength int) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len([]rune(value)) > maxLength {
		return "", domain.NewError(domain.CodeValidation, "invalid name")
	}
	return value, nil
}

func ValidateComment(action, value string) (string, error) {
	value = strings.TrimSpace(value)
	if len([]rune(value)) > 1000 {
		return "", domain.NewError(domain.CodeValidation, "comment is too long")
	}
	if err := domain.ValidateAuditComment(action, value); err != nil {
		return "", err
	}
	return value, nil
}

func ValidateBaseURL(value string) (string, error) {
	value = strings.TrimRight(strings.TrimSpace(value), "/")
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", domain.NewError(domain.CodeValidation, "invalid provider base URL")
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return "", domain.NewError(domain.CodeValidation, "provider base URL must use http or https")
	}
	if strings.EqualFold(parsed.Hostname(), "api.beichenapi.com") {
		if parsed.Scheme != "https" || parsed.Port() != "" || (parsed.EscapedPath() != "" && parsed.EscapedPath() != "/v1") {
			return "", domain.NewError(domain.CodeValidation, "北辰接口地址必须为 https://api.beichenapi.com 或 https://api.beichenapi.com/v1")
		}
		return "https://api.beichenapi.com", nil
	}
	return value, nil
}

func UUID(value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, domain.NewError(domain.CodeValidation, "invalid resource ID")
	}
	return id, nil
}

func withKeyViewEdges(query *ent.APIKeyQuery) *ent.APIKeyQuery {
	return query.
		WithOwner().
		WithProject(func(projectQuery *ent.ProjectQuery) {
			projectQuery.WithOrganization()
		}).
		WithAudits(func(auditQuery *ent.APIKeyAuditQuery) {
			auditQuery.Order(ent.Asc(apikeyaudit.FieldCreatedAt), ent.Asc(apikeyaudit.FieldID))
		})
}

func readKeyViewRow(ctx context.Context, query *ent.APIKeyQuery) (*ent.APIKey, error) {
	key, err := withKeyViewEdges(query).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, domain.NewError(domain.CodeNotFound, "API key not found")
	}
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query API key", err)
	}
	return key, nil
}

func (s *Service) keyView(ctx context.Context, query *ent.APIKeyQuery) (APIKeyView, error) {
	key, err := readKeyViewRow(ctx, query)
	if err != nil {
		return APIKeyView{}, err
	}
	return s.buildKeyView(ctx, key, false)
}

func (s *Service) buildKeyView(ctx context.Context, key *ent.APIKey, includeStudentOffers bool) (APIKeyView, error) {
	var models []*ent.Model
	if keyShowsMemberQuota(string(key.Status)) && (!includeStudentOffers || key.Status == apikey.StatusActive) {
		var err error
		models, err = s.db.Model.Query().Where(catalog.ProjectModelGrant(key.OwnerUserID, key.ProjectID)).Order(ent.Asc("model_id")).All(ctx)
		if err != nil {
			return APIKeyView{}, accessOperationError(err)
		}
	}
	modelIDs := make([]uuid.UUID, 0, len(models))
	for _, model := range models {
		modelIDs = append(modelIDs, model.ID)
	}
	loadProtocols := catalog.LoadPublishedProtocols
	if includeStudentOffers {
		loadProtocols = catalog.LoadPublishedProtocolsWithStudentOffers
	}
	protocols, err := loadProtocols(ctx, s.db, modelIDs, s.security)
	var fallbackDetail error
	if err != nil && includeStudentOffers {
		// A student-price snapshot can fail on one upstream row. The Key list
		// still needs route availability, so retry without the optional quote
		// evidence instead of failing the whole page.
		quoteErr := err
		slog.Warn("student model quotes unavailable; using route availability only", "error", err)
		protocols, err = catalog.LoadPublishedProtocols(ctx, s.db, modelIDs, s.security)
		if err != nil && len(modelIDs) > 1 {
			// A single model's route evidence must not hide every other model.
			slog.Warn("bulk route availability failed; retrying per model", "error", err)
			merged := make(map[uuid.UUID][]catalog.ProtocolCapability, len(modelIDs))
			for _, modelID := range modelIDs {
				one, oneErr := catalog.LoadPublishedProtocols(ctx, s.db, []uuid.UUID{modelID}, s.security)
				if oneErr != nil {
					slog.Warn("route availability unavailable for model", "model_id", modelID, "error", oneErr)
					continue
				}
				for id, options := range one {
					merged[id] = options
				}
			}
			protocols, err = merged, nil
		}
		if err != nil {
			// Temporary diagnostic for 0.30.2: include both failed attempts so the
			// page shows the SQL/decryption cause; remove after diagnosis.
			fallbackDetail = fmt.Errorf("学生报价读取失败：%v；线路可用性读取失败：%v", quoteErr, err)
		}
	}
	if err != nil {
		message := "query API key model availability"
		if fallbackDetail != nil {
			message = fmt.Sprintf("%s：%v", message, fallbackDetail)
		}
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, message, err)
	}
	view := makeAPIKeyView(key, models, protocols)
	var reviewer uuid.NullUUID
	var reviewerName sql.NullString
	err = s.sqlDB.QueryRowContext(ctx, `SELECT mentor.id,mentor.name,
		p.status='active' AND o.status='active' AND EXISTS(
			SELECT 1 FROM active_project_mentors am WHERE am.project_id=p.id AND am.user_id<>k.owner_user_id)
		FROM api_keys k JOIN projects p ON p.id=k.project_id JOIN organizations o ON o.id=p.organization_id
		LEFT JOIN users mentor ON mentor.id=k.review_mentor_id WHERE k.id=$1`, key.ID).
		Scan(&reviewer, &reviewerName, &view.Project.HasMentor)
	if err != nil {
		return APIKeyView{}, accessOperationError(err)
	}
	if reviewer.Valid {
		view.ReviewMentor = &ReviewMentor{ID: reviewer.UUID, Name: reviewerName.String}
	}
	return view, nil
}

func makeAPIKeyView(key *ent.APIKey, models []*ent.Model, protocols map[uuid.UUID][]catalog.ProtocolCapability) APIKeyView {
	view := APIKeyView{
		ID: key.ID.String(), Name: key.Name, Status: string(key.Status),
		Type: "key", AllowedActions: []string{},
		KeyPrefix: key.KeyPrefix, ClaimedAt: key.ClaimedAt,
		CreatedAt: key.CreatedAt, UpdatedAt: key.UpdatedAt,
		RequestedMonthlyCredits: domain.FormatCredits(key.RequestedMonthlyCreditQuotaMilli),
		Models:                  make([]ModelView, 0, len(models)),
	}
	if key.MentorMonthlyCreditQuotaMilli != nil {
		value := domain.FormatCredits(*key.MentorMonthlyCreditQuotaMilli)
		view.MentorMonthlyCredits = &value
	}
	if key.MonthlyCreditQuotaMilli != nil {
		value := domain.FormatCredits(*key.MonthlyCreditQuotaMilli)
		view.MonthlyCredits = &value
	}
	if key.Edges.Owner != nil {
		view.Applicant = userView(key.Edges.Owner)
	}
	if key.Edges.Project != nil {
		view.Project = projectView(key.Edges.Project, false)
		if key.Edges.Project.Edges.Organization != nil {
			view.Organization = organizationView(key.Edges.Project.Edges.Organization)
		}
	}
	for _, row := range models {
		item := modelView(row)
		item.setAvailability(catalog.SummarizeModelAvailability(row.ModelID, row.Status, protocols[row.ID]))
		view.RouteReady = view.RouteReady || item.RouteReady
		view.Models = append(view.Models, item)
	}
	for _, audit := range key.Edges.Audits {
		item := AuditView{
			Action: string(audit.Action), ActorUserID: audit.ActorUserID.String(), Comment: audit.Comment, CreatedAt: audit.CreatedAt,
		}
		item.ActorRole, _, _ = strings.Cut(item.Action, "_")
		view.Audits = append(view.Audits, item)
	}
	view.Progress = progressForStatus(view.Status, view.Audits)
	return view
}

func progressForStatus(status string, audits []AuditView) ProgressView {
	switch status {
	case domain.KeyPendingMentor:
		return ProgressView{Current: "mentor_review", CompletedSteps: []string{"submitted"}}
	case domain.KeyPendingTeacher:
		return ProgressView{Current: "mentor_review", CompletedSteps: []string{"submitted"}}
	case domain.KeyApproved:
		return ProgressView{Current: "claim", CompletedSteps: []string{"submitted", "mentor_review"}}
	case domain.KeyActive:
		return ProgressView{Current: "active", CompletedSteps: []string{"submitted", "mentor_review", "claimed"}}
	case domain.KeyRejected:
		for _, audit := range audits {
			if audit.Action == string(apikeyaudit.ActionStudentWithdrawn) {
				return ProgressView{Current: "withdrawn", CompletedSteps: []string{"submitted"}}
			}
			if audit.Action == string(apikeyaudit.ActionTeacherRejected) {
				return ProgressView{Current: "rejected_teacher", CompletedSteps: []string{"submitted", "mentor_review"}}
			}
		}
		return ProgressView{Current: "rejected", CompletedSteps: []string{"submitted"}}
	case domain.KeyInactive:
		return ProgressView{Current: "inactive", CompletedSteps: []string{"submitted", "mentor_review", "claimed"}}
	default:
		return ProgressView{Current: status}
	}
}

func (s *Service) publishKeyStatus(ctx context.Context, ownerID uuid.UUID, keyID uuid.UUID, status string, updatedAt time.Time, action ...string) {
	if s.cache == nil {
		return
	}
	data := map[string]any{
		"api_key_id": keyID.String(),
		"status":     status,
		"updated_at": updatedAt.UTC(),
	}
	if len(action) > 0 {
		data["action"] = action[0]
	}
	_ = s.cache.PublishUserEvent(ctx, ownerID.String(), "api_key.status_changed", data)
}

func keyStatus(status string) (apikey.Status, error) {
	switch status {
	case domain.KeyPendingMentor:
		return apikey.StatusPendingMentor, nil
	case domain.KeyPendingTeacher:
		return apikey.StatusPendingTeacher, nil
	case domain.KeyApproved:
		return apikey.StatusApproved, nil
	case domain.KeyActive:
		return apikey.StatusActive, nil
	case domain.KeyRejected:
		return apikey.StatusRejected, nil
	case domain.KeyInactive:
		return apikey.StatusInactive, nil
	default:
		return "", fmt.Errorf("unknown API key status %q", status)
	}
}

func (s *Service) StudentUsage(ctx context.Context, userID uuid.UUID, month time.Time) (usage.StudentUsage, error) {
	return s.usage.StudentUsage(ctx, userID, month)
}

func (s *Service) StudentCallReceipt(ctx context.Context, userID uuid.UUID, requestID string) (usage.StudentCallReceipt, error) {
	return s.usage.StudentCallReceipt(ctx, userID, requestID)
}

func (s *Service) StudentRecentCalls(ctx context.Context, userID uuid.UUID, start *time.Time, cursor *usage.Cursor, limit int) (usage.Page[usage.StudentRecentCall], error) {
	return s.usage.StudentRecentCalls(ctx, userID, start, cursor, limit)
}

func (s *Service) MentorProjectUsage(ctx context.Context, mentorID, projectID uuid.UUID, month time.Time) (usage.ProjectUsage, error) {
	var organizationID uuid.UUID
	err := s.sqlDB.QueryRowContext(ctx, `
		SELECT p.organization_id FROM projects p JOIN organizations o ON o.id=p.organization_id
		WHERE p.id=$1 AND p.status='active' AND o.status='active'`, projectID).Scan(&organizationID)
	if errors.Is(err, sql.ErrNoRows) {
		return usage.ProjectUsage{}, domain.NewError(domain.CodeNotFound, "project not found")
	}
	if err != nil {
		return usage.ProjectUsage{}, domain.WrapError(domain.CodeDependencyUnavailable, "query project organization", err)
	}
	allowed, err := s.hasMentorOrganizationAccess(ctx, mentorID, organizationID)
	if err != nil {
		return usage.ProjectUsage{}, err
	}
	if !allowed {
		return usage.ProjectUsage{}, domain.NewError(domain.CodeMentorNotInOrganization, "mentor does not belong to the organization")
	}
	responsible, err := access.HasProjectMentor(ctx, s.sqlDB, projectID, mentorID)
	if err != nil {
		return usage.ProjectUsage{}, domain.WrapError(domain.CodeDependencyUnavailable, "query mentor responsibility", err)
	}
	if !responsible {
		return usage.ProjectUsage{}, domain.NewError(domain.CodeNotFound, "project not found")
	}
	return s.usage.ProjectUsage(ctx, projectID, month)
}

func (s *Service) MentorCallLogs(ctx context.Context, mentorID uuid.UUID, filter usage.LogFilter) (usage.Page[usage.CallLog], error) {
	return s.usage.MentorCallLogs(ctx, mentorID, filter)
}
func (s *Service) MentorCallTurns(ctx context.Context, mentorID uuid.UUID, filter usage.LogFilter) (usage.Page[usage.CallTurn], error) {
	return s.usage.MentorCallTurns(ctx, mentorID, filter)
}
func (s *Service) MentorCallTurn(ctx context.Context, mentorID, turnID uuid.UUID) (usage.CallTurn, error) {
	return s.usage.MentorCallTurn(ctx, mentorID, turnID)
}
func (s *Service) MentorCallLog(ctx context.Context, mentorID, callID uuid.UUID) (usage.CallLog, error) {
	return s.usage.MentorCallLog(ctx, mentorID, callID)
}
func (s *Service) MentorInputs(ctx context.Context, mentorID uuid.UUID, filter usage.InputFilter) (usage.Page[usage.InputMonitorItem], error) {
	return s.usage.MentorInputs(ctx, mentorID, filter)
}
func (s *Service) MentorInput(ctx context.Context, mentorID, callID uuid.UUID) (usage.InputMonitorItem, error) {
	return s.usage.MentorInput(ctx, mentorID, callID)
}

func (s *Service) UpdateMentorKeyQuota(ctx context.Context, mentorID, keyID uuid.UUID, change usage.MemberQuotaChange) error {
	if err := s.usage.UpdateKeyQuota(ctx, mentorID, keyID, change); err != nil {
		var appErr *domain.Error
		if errors.As(err, &appErr) {
			return err
		}
		return domain.WrapError(domain.CodeDependencyUnavailable, "update API key quota", err)
	}
	return nil
}

func (s *Service) populateMemberQuota(ctx context.Context, view *APIKeyView) error {
	if !keyShowsMemberQuota(view.Status) || view.Applicant.ID == "" || view.Project.ID == "" {
		return nil
	}
	ownerID, err := uuid.Parse(view.Applicant.ID)
	if err != nil {
		return domain.NewError(domain.CodeValidation, "invalid applicant ID")
	}
	projectID, err := uuid.Parse(view.Project.ID)
	if err != nil {
		return domain.NewError(domain.CodeValidation, "invalid project ID")
	}
	balances, err := s.usage.MemberMonthCredits(ctx, ownerID, []uuid.UUID{projectID}, s.now())
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query member quota", err)
	}
	if balance, found := balances[projectID]; found {
		setKeyMemberQuota(view, balance)
	}
	return nil
}

func keyShowsMemberQuota(status string) bool {
	return status == domain.KeyApproved || status == domain.KeyActive || status == domain.KeyInactive
}

func setKeyMemberQuota(view *APIKeyView, balance usage.MemberMonthBalance) {
	view.TeacherQuotaCeiling = balance.TeacherCeiling
	view.MemberMonthlyCredits = &balance.Quota
	view.MemberUsedCredits = &balance.Charged
	view.MemberPendingCredits = &balance.Pending
	view.AvailableEffective = &balance.Available
}

func (s *Service) TeacherProjectUsage(ctx context.Context, projectID uuid.UUID, month time.Time) (usage.ProjectUsage, error) {
	return s.usage.ProjectUsage(ctx, projectID, month)
}

func (s *Service) TeacherProjectSpend(ctx context.Context, month time.Time, organizationID, query string) (ProjectReadResult[usage.ProjectUsage], error) {
	return readProjectList(ctx, s.db, month, organizationID, query, func(p *ent.Project) (usage.ProjectUsage, error) {
		return s.usage.ProjectUsage(ctx, p.ID, month)
	})
}
