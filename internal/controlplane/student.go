package controlplane

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikey"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/organization"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/project"
)

type SubmitAPIKeyInput struct {
	Name                    string
	OrganizationID          uuid.UUID
	ProjectID               uuid.UUID
	RequestedMonthlyCredits int64
	Models                  []RequestedModelInput // Accepted for older callers and ignored.
}

type RequestedModelInput struct {
	ModelID     string
	DisplayName string
}

type ClaimView struct {
	APIKey    string    `json:"api_key"`
	KeyPrefix string    `json:"key_prefix"`
	ClaimedAt time.Time `json:"claimed_at"`
}

var liveAPIKeyStatuses = []apikey.Status{
	apikey.StatusPendingMentor, apikey.StatusPendingTeacher, apikey.StatusApproved,
	apikey.StatusActive, apikey.StatusInactive,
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

func (s *Service) StudentProjects(ctx context.Context, organizationID uuid.UUID) ([]StudentProjectView, error) {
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
	result := make([]StudentProjectView, 0, len(rows))
	for _, row := range rows {
		result = append(result, studentProjectView(row, len(mentorProjects[row.ID]) > 0))
	}
	return result, nil
}

func (s *Service) StudentModels(ctx context.Context, studentID uuid.UUID) (StudentModelPlazaView, error) {
	return s.StudentModelPlaza(ctx, studentID)
}

func (s *Service) SubmitAPIKey(ctx context.Context, studentID uuid.UUID, input SubmitAPIKeyInput) (APIKeyView, error) {
	name, err := ValidateName(input.Name, 128)
	if err != nil {
		return APIKeyView{}, err
	}
	tx, err := s.db.Tx(ctx)
	if err != nil {
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start API key transaction", err)
	}
	defer func() { _ = tx.Rollback() }()

	orgExists, err := tx.Organization.Query().Where(
		organization.IDEQ(input.OrganizationID),
		organization.StatusEQ(organization.StatusActive),
	).Exist(ctx)
	if err != nil {
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query organization", err)
	}
	if !orgExists {
		return APIKeyView{}, domain.NewError(domain.CodeNotFound, "organization not found")
	}
	targetProject, err := tx.Project.Query().Where(
		project.IDEQ(input.ProjectID),
		project.OrganizationIDEQ(input.OrganizationID),
		project.StatusEQ(project.StatusActive),
	).Only(ctx)
	if ent.IsNotFound(err) {
		return APIKeyView{}, domain.NewError(domain.CodeNotFound, "project not found")
	}
	if err != nil {
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query project", err)
	}
	hasLiveKey, err := tx.APIKey.Query().Where(
		apikey.OwnerUserIDEQ(studentID),
		apikey.ProjectIDEQ(targetProject.ID),
		apikey.StatusIn(liveAPIKeyStatuses...),
	).Exist(ctx)
	if err != nil {
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query existing API key", err)
	}
	if hasLiveKey {
		return APIKeyView{}, domain.NewError(domain.CodeProjectKeyAlreadyExists, "project already has an active API key application")
	}
	hasLiveName, err := tx.APIKey.Query().Where(
		apikey.OwnerUserIDEQ(studentID), apikey.NameEQ(name), apikey.StatusIn(liveAPIKeyStatuses...),
	).Exist(ctx)
	if err != nil {
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query existing API key name", err)
	}
	if hasLiveName {
		return APIKeyView{}, domain.NewError(domain.CodeNameConflict, "API key name is already in use")
	}
	if input.RequestedMonthlyCredits < 0 || input.RequestedMonthlyCredits > targetProject.MonthlyCreditQuotaMilli {
		return APIKeyView{}, domain.NewError(domain.CodeValidation, "requested monthly credits exceed project quota")
	}

	key, err := tx.APIKey.Create().
		SetOwnerUserID(studentID).
		SetProjectID(targetProject.ID).
		SetName(name).
		SetStatus(apikey.StatusPendingMentor).
		SetRequestedMonthlyCreditQuotaMilli(input.RequestedMonthlyCredits).
		Save(ctx)
	if ent.IsConstraintError(err) {
		if strings.Contains(err.Error(), "api_keys_owner_project_live") {
			return APIKeyView{}, domain.NewError(domain.CodeProjectKeyAlreadyExists, "project already has an active API key application")
		}
		return APIKeyView{}, domain.NewError(domain.CodeNameConflict, "API key name is already in use")
	}
	if err != nil {
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create API key application", err)
	}
	if err := tx.Commit(); err != nil {
		return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit API key transaction", err)
	}
	view, err := s.keyView(ctx, s.db.APIKey.Query().Where(
		apikey.IDEQ(key.ID),
		apikey.OwnerUserIDEQ(studentID),
	))
	if err == nil {
		s.publishKeyStatus(ctx, studentID, key.ID, domain.KeyPendingMentor, key.UpdatedAt)
	}
	return view, err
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
		if err := s.setStudentKeyAccess(ctx, row, &view); err != nil {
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
	return result, nil
}

func (s *Service) StudentAPIKey(ctx context.Context, studentID, keyID uuid.UUID) (APIKeyView, error) {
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
	if err := s.setStudentKeyAccess(ctx, key, &view); err != nil {
		return APIKeyView{}, err
	}
	if err := s.populateMemberQuota(ctx, &view); err != nil {
		return APIKeyView{}, err
	}
	if *view.AccessActive || key.Status == apikey.StatusInactive {
		eligible := *view.AccessActive
		if key.Status == apikey.StatusInactive {
			eligible, err = catalog.StudentProjectAccessActive(ctx, s.db, studentID, key.ProjectID)
			if err != nil {
				return APIKeyView{}, domain.WrapError(domain.CodeDependencyUnavailable, "verify inactive API key ownership access", err)
			}
		}
		if eligible {
			s.populateStudentAPIKeySecret(key, &view)
		}
	}
	return view, nil
}

func (s *Service) setStudentKeyAccess(ctx context.Context, key *ent.APIKey, view *APIKeyView) error {
	active, err := catalog.StudentKeyAccessActive(ctx, s.db, key)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "verify student Key project access", err)
	}
	view.AccessActive = &active
	if !active {
		view.RouteReady = false
	}
	return nil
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
