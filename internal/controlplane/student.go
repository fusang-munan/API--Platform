package controlplane

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/starprince1234/Nebula-api/internal/access"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikey"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/organization"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/project"
)

type SubmitAPIKeyInput struct {
	Name           string
	OrganizationID uuid.UUID
	ProjectID      uuid.UUID
}

type ClaimView struct {
	APIKey    string    `json:"api_key"`
	KeyPrefix string    `json:"key_prefix"`
	ClaimedAt time.Time `json:"claimed_at"`
}

func (s *Service) StudentOrganizations(ctx context.Context) ([]OrganizationView, error) {
	rows, err := s.db.Organization.Query().
		Where(organization.StatusEQ(organization.StatusActive)).
		Order(ent.Asc(organization.FieldName)).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list organizations", err)
	}
	result := make([]OrganizationView, 0, len(rows))
	for _, row := range rows {
		result = append(result, organizationView(row))
	}
	return result, nil
}

func (s *Service) StudentProjects(ctx context.Context, studentID, organizationID uuid.UUID, forModel bool) ([]StudentProjectView, error) {
	orgExists, err := s.db.Organization.Query().Where(
		organization.IDEQ(organizationID),
		organization.StatusEQ(organization.StatusActive),
	).Exist(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query organization", err)
	}
	if !orgExists {
		return nil, domain.NewError(domain.CodeNotFound, "organization not found")
	}
	rows, err := s.db.Project.Query().
		Where(project.OrganizationIDEQ(organizationID)).
		Order(ent.Asc(project.FieldName)).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list projects", err)
	}
	projectIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		projectIDs = append(projectIDs, row.ID)
	}
	mentorProjects, err := s.projectMentorsByProjectIDs(ctx, projectIDs)
	if err != nil {
		return nil, err
	}
	var memberships map[uuid.UUID]bool
	if forModel && len(projectIDs) > 0 {
		memberships, err = s.activeStudentProjectMemberships(ctx, studentID, projectIDs)
		if err != nil {
			return nil, err
		}
	}
	result := make([]StudentProjectView, 0, len(rows))
	for _, row := range rows {
		view := studentProjectView(row, false)
		view.Mentors = []ReviewMentor{}
		if row.Status == project.StatusActive {
			for _, mentor := range mentorProjects[row.ID] {
				id, err := uuid.Parse(mentor.ID)
				if err == nil && (forModel || id != studentID) {
					view.Mentors = append(view.Mentors, ReviewMentor{ID: id, Name: mentor.Name, IsSelf: id == studentID})
				}
			}
			view.HasMentor = len(view.Mentors) > 0
		}
		view.CanApply = view.HasMentor
		switch {
		case row.Status != project.StatusActive:
			view.ApplyBlockedReason = "PROJECT_INACTIVE"
		case forModel && !memberships[row.ID]:
			view.CanApply = false
			view.ApplyBlockedReason = "STUDENT_PROJECT_ACCESS_INACTIVE"
		case !view.HasMentor:
			view.ApplyBlockedReason = domain.CodeProjectNoMentor
		}
		result = append(result, view)
	}
	return result, nil
}

func (s *Service) activeStudentProjectMemberships(ctx context.Context, studentID uuid.UUID, projectIDs []uuid.UUID) (map[uuid.UUID]bool, error) {
	rows, err := s.sqlDB.QueryContext(ctx, `SELECT p.id `+access.StudentProjectScope+
		` WHERE p.id=ANY($1) AND u.id=$2 AND `+access.ActiveStudentProject, projectIDs, studentID)
	if err != nil {
		return nil, accessOperationError(err)
	}
	defer rows.Close()
	memberships := make(map[uuid.UUID]bool)
	for rows.Next() {
		var projectID uuid.UUID
		if err := rows.Scan(&projectID); err != nil {
			return nil, accessOperationError(err)
		}
		memberships[projectID] = true
	}
	return memberships, accessOperationError(rows.Err())
}

func (s *Service) StudentModels(ctx context.Context, studentID uuid.UUID) (StudentModelPlazaView, error) {
	return s.StudentModelPlaza(ctx, studentID)
}

func (s *Service) SubmitAPIKey(ctx context.Context, studentID uuid.UUID, input SubmitAPIKeyInput) (_ APIKeyView, err error) {
	defer func() { err = accessOperationError(err) }()
	name, err := ValidateName(input.Name, 128)
	if err != nil {
		return APIKeyView{}, err
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return APIKeyView{}, err
	}
	defer tx.Rollback()
	orgID, err := access.LockActiveProject(ctx, tx, input.ProjectID)
	if err != nil {
		return APIKeyView{}, err
	}
	if orgID != input.OrganizationID {
		return APIKeyView{}, domain.NewError(domain.CodeNotFound, "project not found in organization")
	}
	if err := access.LockActiveStudent(ctx, tx, studentID); err != nil {
		return APIKeyView{}, err
	}
	event := projectAccessAudit{projectID: input.ProjectID, studentID: studentID, actorID: studentID, subjectType: "api_key"}
	available, err := access.IndependentMentorExists(ctx, tx, input.ProjectID, studentID)
	if err != nil {
		return APIKeyView{}, err
	}
	if !available {
		return APIKeyView{}, event.blockSubmission(ctx, tx)
	}
	var projectOccupied, nameOccupied bool
	err = tx.QueryRowContext(ctx, `SELECT
		COALESCE(bool_or(project_id=$2),false),COALESCE(bool_or(name=$3),false)
		FROM api_keys WHERE owner_user_id=$1 AND status IN ('pending_mentor','pending_teacher','approved','active','inactive')`,
		studentID, input.ProjectID, name).Scan(&projectOccupied, &nameOccupied)
	if err != nil {
		return APIKeyView{}, err
	}
	if projectOccupied {
		return APIKeyView{}, domain.NewError(domain.CodeProjectKeyAlreadyExists, "project already has an active API key application")
	}
	if nameOccupied {
		return APIKeyView{}, domain.NewError(domain.CodeNameConflict, "API key name is already in use")
	}
	keyID, now := uuid.Must(uuid.NewV7()), s.now().UTC()
	_, err = tx.ExecContext(ctx, `INSERT INTO api_keys
		(id,owner_user_id,project_id,name,status,requested_monthly_credit_quota_milli,created_at,updated_at)
		VALUES($1,$2,$3,$4,'pending_mentor',0,$5,$5)`, keyID, studentID, input.ProjectID, name, now)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case "api_keys_owner_project_live", "api_key_owner_user_id_project_id":
				return APIKeyView{}, domain.NewError(domain.CodeProjectKeyAlreadyExists, "project already has an active API key application")
			case "api_keys_owner_name_live":
				return APIKeyView{}, domain.NewError(domain.CodeNameConflict, "API key name is already in use")
			}
		}
		return APIKeyView{}, err
	}
	event.subjectID, event.action, event.to = keyID, "submitted", domain.KeyPendingMentor
	if err := event.write(ctx, tx); err != nil {
		return APIKeyView{}, err
	}
	if err := tx.Commit(); err != nil {
		return APIKeyView{}, err
	}
	s.publishKeyStatus(ctx, studentID, keyID, domain.KeyPendingMentor, now)
	return s.StudentKeyReview(ctx, studentID, keyID)
}

func (s *Service) StudentAPIKeys(ctx context.Context, studentID uuid.UUID) ([]APIKeyView, error) {
	rows, err := withKeyViewEdges(s.db.APIKey.Query().
		Where(apikey.OwnerUserIDEQ(studentID)).
		Order(ent.Desc(apikey.FieldCreatedAt))).
		Select(apikey.FieldID, apikey.FieldOwnerUserID, apikey.FieldProjectID, apikey.FieldName,
			apikey.FieldStatus, apikey.FieldKeyPrefix, apikey.FieldClaimedAt, apikey.FieldCreatedAt, apikey.FieldUpdatedAt,
			apikey.FieldRequestedMonthlyCreditQuotaMilli, apikey.FieldMentorMonthlyCreditQuotaMilli, apikey.FieldMonthlyCreditQuotaMilli).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list API keys", err)
	}
	projectIDs := make([]uuid.UUID, 0, len(rows))
	projectsWithQuota := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		if keyShowsMemberQuota(string(row.Status)) && !projectsWithQuota[row.ProjectID] {
			projectIDs = append(projectIDs, row.ProjectID)
			projectsWithQuota[row.ProjectID] = true
		}
	}
	balances, err := s.usage.MemberMonthCredits(ctx, studentID, projectIDs, s.now())
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query student Key member quotas", err)
	}
	result := make([]APIKeyView, 0, len(rows))
	models := make([][]ModelView, 0, len(rows))
	for _, row := range rows {
		view, err := s.buildKeyView(ctx, row, true)
		if err != nil {
			return nil, err
		}
		if err := s.populateKeyAvailability(ctx, &view); err != nil {
			return nil, err
		}
		if _, err := s.setStudentKeyAccess(ctx, row, &view); err != nil {
			return nil, err
		}
		if balance, found := balances[row.ProjectID]; found && keyShowsMemberQuota(view.Status) {
			setKeyMemberQuota(&view, balance)
		}
		// 列表只返回前缀；完整密钥必须通过单把 Key 详情主动查看，避免一次请求解密全部明文。
		result = append(result, view)
		models = append(models, view.Models)
	}
	if err := s.setStudentModelStates(ctx, models...); err != nil {
		return nil, err
	}
	for i := range result {
		result[i].Models, result[i].UnavailableModels = splitStudentListingModels(result[i].Models)
	}
	return result, nil
}

func (s *Service) StudentAPIKey(ctx context.Context, studentID, keyID uuid.UUID) (APIKeyView, error) {
	return s.studentAPIKey(ctx, studentID, keyID, true)
}

func (s *Service) StudentKeyReview(ctx context.Context, studentID, keyID uuid.UUID) (APIKeyView, error) {
	return s.studentAPIKey(ctx, studentID, keyID, false)
}

func (s *Service) studentAPIKey(ctx context.Context, studentID, keyID uuid.UUID, includeCredential bool) (APIKeyView, error) {
	key, err := readKeyViewRow(ctx, s.db.APIKey.Query().Where(
		apikey.IDEQ(keyID),
		apikey.OwnerUserIDEQ(studentID),
	))
	if err != nil {
		return APIKeyView{}, err
	}
	view, err := s.buildKeyView(ctx, key, true)
	if err != nil {
		return APIKeyView{}, err
	}
	if err := s.populateKeyAvailability(ctx, &view); err != nil {
		return APIKeyView{}, err
	}
	if err := s.setStudentModelStates(ctx, view.Models); err != nil {
		return APIKeyView{}, err
	}
	view.Models, view.UnavailableModels = splitStudentListingModels(view.Models)
	eligible, err := s.setStudentKeyAccess(ctx, key, &view)
	if err != nil {
		return APIKeyView{}, err
	}
	if err := s.populateMemberQuota(ctx, &view); err != nil {
		return APIKeyView{}, err
	}
	if !includeCredential {
		return view, nil
	}
	issued := key.Status == apikey.StatusActive || key.Status == apikey.StatusInactive
	view.Connection = &KeyConnectionView{CanRegenerate: eligible && issued}
	switch {
	case !issued:
		view.Connection.CredentialUnavailableReason = "not_issued"
	case !eligible:
		view.Connection.CredentialUnavailableReason = "project_access_inactive"
	default:
		s.populateStudentAPIKeySecret(key, &view)
		view.Connection.CanViewKey = view.APIKey != nil
		if !view.Connection.CanViewKey {
			view.Connection.CredentialUnavailableReason = "credential_unavailable"
		}
	}
	return view, nil
}

func (s *Service) setStudentKeyAccess(ctx context.Context, key *ent.APIKey, view *APIKeyView) (bool, error) {
	var eligible bool
	if keyShowsMemberQuota(view.Status) {
		var err error
		eligible, err = catalog.StudentProjectAccessActive(ctx, s.db, key.OwnerUserID, key.ProjectID)
		if err != nil {
			return false, domain.WrapError(domain.CodeDependencyUnavailable, "verify student Key project access", err)
		}
	}
	active := eligible && key.Status == apikey.StatusActive
	view.AccessActive = &active
	if !active {
		view.RouteReady = false
		view.Models = []ModelView{}
		view.UnavailableModels = []ModelView{}
	}
	switch {
	case view.Status == domain.KeyPendingMentor || view.Status == domain.KeyPendingTeacher:
		view.AllowedActions = append(view.AllowedActions, "withdraw")
	case eligible && key.Status == apikey.StatusApproved:
		view.AllowedActions = append(view.AllowedActions, "claim")
	case eligible:
		view.AllowedActions = append(view.AllowedActions, "regenerate")
	}
	return eligible, nil
}

func (s *Service) populateStudentAPIKeySecret(key *ent.APIKey, view *APIKeyView) {
	if key.KeyHash == nil || key.KeyCiphertext == nil || len(*key.KeyCiphertext) == 0 {
		return
	}
	secret, err := s.security.DecryptAPIKey(*key.KeyCiphertext)
	if err != nil || !s.security.MatchesAPIKeyHash(secret, *key.KeyHash) {
		return
	}
	view.APIKey = &secret
}
