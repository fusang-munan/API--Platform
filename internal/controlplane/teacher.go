package controlplane

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/mentorprojectapplication"
	entmodel "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/model"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/organization"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/project"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/provider"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/providercredential"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/providermodelcatalog"
)

type OrganizationInput struct {
	Name              string
	Description       *string
	Status            *string
	ExpectedUpdatedAt time.Time
}

type ProjectInput struct {
	OrganizationID          uuid.UUID
	Name                    string
	Description             *string
	Status                  *string
	MonthlyCreditQuotaMilli *int64
	QuotaChangeReason       string
	ExpectedUpdatedAt       time.Time
	QuotaMonth              time.Time
}

type ProviderInput struct {
	Name        string
	BaseURL     string
	Credential  *string
	Status      *string
	Credentials []ProviderCredentialChange
}

type ModelInput struct {
	ModelID                string
	DisplayName            string
	Description            *string
	Category               string
	Capabilities           []string
	InputModalities        []string
	OutputModalities       []string
	ContextWindow          *int
	ContextWindowSet       bool
	MaxInputTokens         *int
	MaxInputTokensSet      bool
	MaxOutputTokens        *int
	MaxOutputTokensSet     bool
	IsCommon               *bool
	Status                 *string
	CreditMultiplierMilli  *int64
	MultiplierChangeReason string
}

type MentorCandidateCursor struct {
	Name string    `json:"name"`
	ID   uuid.UUID `json:"id"`
}

func DecodeMentorCandidateCursor(value string) (*MentorCandidateCursor, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, domain.NewError(domain.CodeValidation, "invalid cursor")
	}
	var cursor MentorCandidateCursor
	if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Name == "" || cursor.ID == uuid.Nil {
		return nil, domain.NewError(domain.CodeValidation, "invalid cursor")
	}
	return &cursor, nil
}

func encodeMentorCandidateCursor(name string, id uuid.UUID) string {
	raw, _ := json.Marshal(MentorCandidateCursor{Name: name, ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

type BindingInput struct {
	ProviderID               uuid.UUID
	UpstreamModelName        string
	Adapter                  string
	Priority                 int
	Status                   string
	ProbedAdapters           []string
	ExpectedBindingRevisions map[string]string
}

func (s *Service) TeacherOrganizations(ctx context.Context) ([]OrganizationView, error) {
	rows, err := s.db.Organization.Query().Order(ent.Asc(organization.FieldName)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list organizations", err)
	}
	result := make([]OrganizationView, 0, len(rows))
	for _, row := range rows {
		result = append(result, organizationView(row))
	}
	return result, nil
}

func (s *Service) CreateOrganization(ctx context.Context, input OrganizationInput) (OrganizationView, error) {
	name, err := ValidateName(input.Name, 128)
	if err != nil {
		return OrganizationView{}, err
	}
	status, err := resourceStatus(input.Status, string(organization.StatusActive))
	if err != nil {
		return OrganizationView{}, err
	}
	builder := s.db.Organization.Create().SetName(name).SetStatus(organization.Status(status)).
		SetUpdatedAt(s.now().UTC().Truncate(time.Microsecond))
	if input.Description != nil && strings.TrimSpace(*input.Description) != "" {
		builder.SetDescription(strings.TrimSpace(*input.Description))
	}
	row, err := builder.Save(ctx)
	if ent.IsConstraintError(err) {
		return OrganizationView{}, domain.NewError(domain.CodeNameConflict, "organization name already exists")
	}
	if err != nil {
		return OrganizationView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create organization", err)
	}
	return organizationView(row), nil
}

func (s *Service) UpdateOrganization(ctx context.Context, id uuid.UUID, input OrganizationInput) (OrganizationView, error) {
	edit, err := prepareResourceEdit(input.Name, input.Description, input.Status, input.ExpectedUpdatedAt)
	if err != nil {
		return OrganizationView{}, err
	}
	if edit.name == nil && edit.description == nil && edit.status == nil {
		return OrganizationView{}, domain.NewError(domain.CodeValidation, "at least one organization field is required")
	}
	var view OrganizationView
	err = s.sqlDB.QueryRowContext(ctx, `
		UPDATE organizations SET name=COALESCE($2,name),
			description=CASE WHEN $3::text IS NULL THEN description ELSE NULLIF($3,'') END,
			status=COALESCE($4,status),updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond')
		WHERE id=$1 AND updated_at=$5
		RETURNING id,name,description,status,updated_at`, id, edit.name, edit.description, edit.status, input.ExpectedUpdatedAt).
		Scan(&view.ID, &view.Name, &view.Description, &view.Status, &view.UpdatedAt)
	if err == sql.ErrNoRows {
		exists, err := s.db.Organization.Query().Where(organization.IDEQ(id)).Exist(ctx)
		if err != nil {
			return view, domain.WrapError(domain.CodeDependencyUnavailable, "query organization", err)
		}
		if !exists {
			return view, domain.NewError(domain.CodeNotFound, "organization not found")
		}
		return view, staleResourceEdit()
	}
	return view, resourceEditWriteError(err, "update organization", "组织名称已存在")
}

func (s *Service) TeacherProjects(ctx context.Context, organizationID *uuid.UUID, status *string) ([]ProjectView, error) {
	query := s.db.Project.Query().Order(ent.Asc(project.FieldName))
	if organizationID != nil {
		query.Where(project.OrganizationIDEQ(*organizationID))
	}
	if status != nil {
		parsed, err := resourceStatus(status, "")
		if err != nil {
			return nil, err
		}
		query.Where(project.StatusEQ(project.Status(parsed)))
	}
	rows, err := query.All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list projects", err)
	}
	return s.enrichTeacherProjectViews(ctx, rows)
}

func (s *Service) CreateProject(ctx context.Context, input ProjectInput) (ProjectView, error) {
	name, err := ValidateName(input.Name, 128)
	if err != nil {
		return ProjectView{}, err
	}
	orgExists, err := s.db.Organization.Query().Where(organization.IDEQ(input.OrganizationID)).Exist(ctx)
	if err != nil {
		return ProjectView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query organization", err)
	}
	if !orgExists {
		return ProjectView{}, domain.NewError(domain.CodeNotFound, "organization not found")
	}
	status, err := resourceStatus(input.Status, string(project.StatusActive))
	if err != nil {
		return ProjectView{}, err
	}
	builder := s.db.Project.Create().
		SetOrganizationID(input.OrganizationID).
		SetName(name).
		SetStatus(project.Status(status)).
		SetUpdatedAt(s.now().UTC().Truncate(time.Microsecond))
	if input.MonthlyCreditQuotaMilli == nil {
		return ProjectView{}, domain.NewError(domain.CodeValidation, "monthly credit quota is required")
	}
	builder.SetMonthlyCreditQuotaMilli(*input.MonthlyCreditQuotaMilli)
	if input.Description != nil && strings.TrimSpace(*input.Description) != "" {
		builder.SetDescription(strings.TrimSpace(*input.Description))
	}
	row, err := builder.Save(ctx)
	if ent.IsConstraintError(err) {
		return ProjectView{}, domain.NewError(domain.CodeNameConflict, "project name already exists in this organization")
	}
	if err != nil {
		return ProjectView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create project", err)
	}
	return projectView(row, false), nil
}

func (s *Service) UpdateProject(ctx context.Context, actorID, id uuid.UUID, input ProjectInput) (ProjectView, error) {
	view, _, err := s.editProject(ctx, actorID, id, input, false)
	return view, err
}

func (s *Service) TeacherMentorApplications(ctx context.Context, status *string) ([]MentorProjectApplicationView, error) {
	query := s.db.MentorProjectApplication.Query().Order(ent.Desc(mentorprojectapplication.FieldCreatedAt))
	if status != nil {
		parsed, err := mentorApplicationStatus(*status)
		if err != nil {
			return nil, err
		}
		query.Where(mentorprojectapplication.StatusEQ(parsed))
	}
	rows, err := query.All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list mentor project applications", err)
	}
	result := make([]MentorProjectApplicationView, 0, len(rows))
	for _, row := range rows {
		item, err := s.mentorApplication(ctx, row.ID, uuid.Nil)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

func (s *Service) ReviewMentorApplication(
	ctx context.Context,
	teacherID, applicationID uuid.UUID,
	approve bool,
	comment string,
) error {
	comment = strings.TrimSpace(comment)
	if !approve && comment == "" {
		return domain.NewError(domain.CodeRejectionReasonRequired, "rejection reason is required")
	}
	if len([]rune(comment)) > 1000 {
		return domain.NewError(domain.CodeValidation, "comment is too long")
	}
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "start project application transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	var projectID, mentorID uuid.UUID
	err = tx.QueryRowContext(ctx, `
		SELECT project_id,mentor_id FROM mentor_project_applications WHERE id=$1 AND status='pending'
	`, applicationID).Scan(&projectID, &mentorID)
	if err == sql.ErrNoRows {
		return domain.NewError(domain.CodeInvalidTransition, "project application is no longer pending")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query project application", err)
	}
	status := mentorprojectapplication.StatusRejected
	var orgID uuid.UUID
	if approve {
		orgID, err = lockActiveProject(ctx, tx, projectID)
		if domain.ErrorCode(err) == domain.CodeNotFound {
			return domain.NewError(domain.CodeInvalidTransition, "项目或组织已经停用，无法批准申请")
		}
		if err != nil {
			return err
		}
		allowed, err := lockMentorOrganization(ctx, tx, orgID, mentorID)
		if err != nil {
			return err
		}
		if !allowed {
			return domain.NewError(domain.CodeInvalidTransition, "导师已失去该组织的申请资格，无法批准申请")
		}
		status = mentorprojectapplication.StatusApproved
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE mentor_project_applications
		SET status=$2,reviewed_by=$3,review_comment=COALESCE(NULLIF($4,''),review_comment),reviewed_at=$5
		WHERE id=$1 AND status='pending'
	`, applicationID, status, teacherID, comment, s.now().UTC())
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "review project application", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "check project application status", err)
	}
	if count == 0 {
		return domain.NewError(domain.CodeInvalidTransition, "project application is no longer pending")
	}
	if approve {
		if _, err := addProjectMentor(ctx, tx, projectID, orgID, mentorID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "commit project application review", err)
	}
	return nil
}

func (s *Service) TeacherProviders(ctx context.Context) ([]ProviderView, error) {
	rows, err := s.db.Provider.Query().
		WithCredentials(func(query *ent.ProviderCredentialQuery) {
			query.Order(ent.Asc(providercredential.FieldLabel))
		}).
		Order(ent.Asc(provider.FieldName)).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list providers", err)
	}
	result := make([]ProviderView, 0, len(rows))
	for _, row := range rows {
		result = append(result, providerViewWithCredentials(row, row.Edges.Credentials))
	}
	return result, nil
}

func (s *Service) CreateProvider(ctx context.Context, input ProviderInput) (ProviderView, error) {
	return s.writeProvider(ctx, uuid.Nil, input, true)
}

func (s *Service) TeacherProvider(ctx context.Context, id uuid.UUID) (ProviderView, error) {
	row, err := s.db.Provider.Query().
		Where(provider.IDEQ(id)).
		WithCredentials(func(query *ent.ProviderCredentialQuery) {
			query.Order(ent.Asc(providercredential.FieldLabel))
		}).
		Only(ctx)
	if ent.IsNotFound(err) {
		return ProviderView{}, domain.NewError(domain.CodeNotFound, "provider not found")
	}
	if err != nil {
		return ProviderView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query provider", err)
	}
	return providerViewWithCredentials(row, row.Edges.Credentials), nil
}

func (s *Service) UpdateProvider(ctx context.Context, id uuid.UUID, input ProviderInput) (ProviderView, error) {
	return s.writeProvider(ctx, id, input, true)
}

func (s *Service) DeleteProvider(ctx context.Context, id uuid.UUID) error {
	tx, err := s.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "start provider delete transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	client := ent.ClientForSQLTx(tx)
	owner, err := lockProvider(ctx, client, id)
	if err != nil {
		return err
	}
	protected, err := s.lockProviderDispatchableModels(ctx, client, id)
	if err != nil {
		return err
	}
	north := catalog.IsBeichenBaseURL(owner.BaseURL)
	if north {
		keys, err := owner.QueryCredentials().Order(ent.Asc(providercredential.FieldID)).IDs(ctx)
		if err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "读取北辰 Key 失败", err)
		}
		for _, key := range keys {
			if err := retireBeichenCredential(ctx, tx, key); err != nil {
				return err
			}
		}
		if owner.Status == provider.StatusActive {
			if err := owner.Update().SetStatus(provider.StatusInactive).Exec(ctx); err != nil {
				return domain.WrapError(domain.CodeDependencyUnavailable, "停用北辰供应商失败", err)
			}
		}
	} else if _, err := client.ModelBinding.Delete().Where(modelbinding.ProviderIDEQ(id)).Exec(ctx); err != nil {
		return providerDeleteError(err, "delete provider bindings")
	}
	if err := s.requireRemainingModelRoutes(ctx, client, protected); err != nil {
		return err
	}
	if !north {
		if err := client.Provider.DeleteOneID(id).Exec(ctx); err != nil {
			return providerDeleteError(err, "delete provider")
		}
	}
	if err := tx.Commit(); err != nil {
		return providerDeleteError(err, "commit provider delete")
	}
	return nil
}

func (s *Service) TeacherModels(ctx context.Context) ([]ModelView, error) {
	activeProviders, err := s.providersWithActiveCredentials().
		Order(ent.Asc(provider.FieldName)).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list active providers", err)
	}
	result := make([]ModelView, 0)
	listed := make(map[string]bool)
	for _, providerRow := range activeProviders {
		lines, lineErr := s.teacherModelLinesForProvider(ctx, providerRow)
		if lineErr != nil {
			return nil, lineErr
		}
		for _, line := range lines {
			listed[strings.ToLower(line.ModelID)] = true
		}
		result = append(result, lines...)
	}
	// Keep standalone drafts and retired ordinary models reachable even when
	// their public model ID is absent from current provider catalogs.
	models, err := s.db.Model.Query().Where(entmodel.StatusIn(entmodel.StatusPendingConfiguration, entmodel.StatusInactive)).
		WithBindings(func(q *ent.ModelBindingQuery) { q.WithProvider() }).
		Order(ent.Asc(entmodel.FieldModelID)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list unpublished models", err)
	}
	for _, row := range models {
		if listed[strings.ToLower(row.ModelID)] {
			continue
		}
		if row.Status == entmodel.StatusInactive && len(row.Edges.Bindings) > 0 &&
			!slices.ContainsFunc(row.Edges.Bindings, func(binding *ent.ModelBinding) bool {
				return binding.Edges.Provider != nil && !catalog.IsBeichenBaseURL(binding.Edges.Provider.BaseURL)
			}) {
			continue // Retired Beichen-only models have their own view.
		}
		result = append(result, modelView(row))
	}
	return result, nil
}

func (s *Service) teacherModelLinesForProvider(ctx context.Context, providerRow *ent.Provider) ([]ModelView, error) {
	credentials, err := s.db.ProviderCredential.Query().
		Where(
			providercredential.ProviderIDEQ(providerRow.ID),
			providercredential.StatusEQ(providercredential.StatusActive),
		).
		Order(ent.Asc(providercredential.FieldLabel)).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list provider credentials", err)
	}
	var evidence map[uuid.UUID]map[string]catalog.ModelCapability
	if catalog.IsBeichenBaseURL(providerRow.BaseURL) {
		snapshot, err := catalog.ReadBeichenCapabilities(ctx, s.sqlDB, providerRow.ID, s.security)
		if err != nil {
			return nil, err
		}
		evidence = make(map[uuid.UUID]map[string]catalog.ModelCapability)
		for _, row := range snapshot.Capabilities {
			if row.CredentialID == nil {
				continue
			}
			if evidence[*row.CredentialID] == nil {
				evidence[*row.CredentialID] = make(map[string]catalog.ModelCapability)
			}
			evidence[*row.CredentialID][strings.ToLower(row.Model)] = row
		}
	}
	result := make([]ModelView, 0)
	for _, credential := range credentials {
		lines, lineErr := s.teacherModelLinesForCredential(ctx, credential, providerRow, evidence[credential.ID], evidence != nil)
		if lineErr != nil {
			return nil, lineErr
		}
		result = append(result, lines...)
	}
	return result, nil
}

func (s *Service) teacherModelLinesForCredential(
	ctx context.Context,
	credential *ent.ProviderCredential,
	providerRow *ent.Provider,
	evidence map[string]catalog.ModelCapability,
	beichenProvider bool,
) ([]ModelView, error) {
	catalogRows, err := s.db.ProviderModelCatalog.Query().
		Where(
			providermodelcatalog.CredentialIDEQ(credential.ID),
			providermodelcatalog.StatusEQ(providermodelcatalog.StatusActive),
		).
		Order(ent.Asc(providermodelcatalog.FieldModelID)).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list provider catalog", err)
	}
	if len(catalogRows) == 0 {
		return []ModelView{}, nil
	}
	uniqueCatalogRows := dedupeCatalogRows(catalogRows)
	publicModelIDs := make([]string, 0, len(uniqueCatalogRows))
	for _, row := range uniqueCatalogRows {
		publicModelIDs = append(publicModelIDs, row.ModelID)
		for _, binding := range evidence[strings.ToLower(row.ModelID)].Bindings {
			publicModelIDs = append(publicModelIDs, binding.SchoolModel)
		}
	}
	modelByPublicID, err := s.modelsByPublicID(ctx, publicModelIDs)
	if err != nil {
		return nil, err
	}
	result := make([]ModelView, 0, len(uniqueCatalogRows))
	for _, catalogRow := range uniqueCatalogRows {
		modelID := strings.TrimSpace(catalogRow.ModelID)
		item := teacherModelLineView(catalogRow, credential, providerRow, modelByPublicID[modelID])
		if beichenProvider {
			row, current := evidence[strings.ToLower(modelID)]
			if !current {
				continue
			}
			var bound []catalog.ProtocolCapability
			for _, binding := range row.Bindings {
				if school := modelByPublicID[binding.SchoolModel]; school != nil && school.IsCommon {
					item.IsCommon = true
				}
				if binding.Published && modelByPublicID[modelID] == nil {
					item.Status = string(entmodel.StatusActive)
				}
				if binding.BindingReady {
					bound = append(bound, binding.ProtocolCapability)
				}
			}
			availability := catalog.SummarizeModelAvailability(modelID, entmodel.StatusActive, bound)
			availability.Availability, availability.AvailabilityReason = row.Availability, row.AvailabilityReason
			availability.RecommendedProtocol, availability.ProbeState = row.RecommendedProtocol, row.ProbeState
			item.setAvailability(availability)
			item.SupportedProtocols = row.SupportedProtocols
		} else if modelRow := modelByPublicID[modelID]; modelRow != nil {
			ready, readyErr := s.modelHasDispatchRoute(ctx, s.db, modelRow.ID, credential.ID)
			if readyErr != nil {
				return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query model route", readyErr)
			}
			item.RouteReady = ready
		}
		result = append(result, item)
	}
	return result, nil
}

func (s *Service) modelsByPublicID(ctx context.Context, publicModelIDs []string) (map[string]*ent.Model, error) {
	if len(publicModelIDs) == 0 {
		return map[string]*ent.Model{}, nil
	}
	modelRows, err := s.db.Model.Query().Where(entmodel.ModelIDIn(publicModelIDs...)).All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list models", err)
	}
	modelByPublicID := make(map[string]*ent.Model, len(modelRows))
	for _, row := range modelRows {
		modelByPublicID[row.ModelID] = row
	}
	return modelByPublicID, nil
}

func teacherModelLineView(
	catalogRow *ent.ProviderModelCatalog,
	credential *ent.ProviderCredential,
	providerRow *ent.Provider,
	modelRow *ent.Model,
) ModelView {
	if modelRow != nil {
		view := modelView(modelRow)
		view.ProviderID = providerRow.ID.String()
		view.ProviderName = providerRow.Name
		view.CredentialID = credential.ID.String()
		view.CredentialLabel = credential.Label
		return view
	}
	displayName := catalogRow.ModelID
	if catalogRow.DisplayName != nil && strings.TrimSpace(*catalogRow.DisplayName) != "" {
		displayName = strings.TrimSpace(*catalogRow.DisplayName)
	}
	view := ModelView{
		ModelID:         catalogRow.ModelID,
		DisplayName:     displayName,
		Category:        string(entmodel.DefaultCategory),
		Status:          string(entmodel.StatusPendingConfiguration),
		ProviderID:      providerRow.ID.String(),
		ProviderName:    providerRow.Name,
		CredentialID:    credential.ID.String(),
		CredentialLabel: credential.Label,
	}
	if catalogRow.Description != nil && strings.TrimSpace(*catalogRow.Description) != "" {
		description := strings.TrimSpace(*catalogRow.Description)
		view.Description = &description
	}
	return view
}

func dedupeCatalogRows(rows []*ent.ProviderModelCatalog) []*ent.ProviderModelCatalog {
	seen := make(map[string]struct{}, len(rows))
	result := make([]*ent.ProviderModelCatalog, 0, len(rows))
	for _, row := range rows {
		modelID := strings.TrimSpace(row.ModelID)
		if modelID == "" {
			continue
		}
		if _, ok := seen[modelID]; ok {
			continue
		}
		seen[modelID] = struct{}{}
		result = append(result, row)
	}
	return result
}

func (s *Service) CreateModel(ctx context.Context, input ModelInput) (ModelView, error) {
	if err := validateModelCreditMultiplier(input.CreditMultiplierMilli); err != nil {
		return ModelView{}, err
	}
	modelID, err := normalizeSingleModelID(input.ModelID)
	if err != nil {
		return ModelView{}, err
	}
	displayName, err := ValidateName(input.DisplayName, 256)
	if err != nil {
		return ModelView{}, err
	}
	category, err := modelCategory(input.Category)
	if err != nil {
		return ModelView{}, err
	}
	status := entmodel.StatusPendingConfiguration
	if input.Status != nil {
		status, err = modelStatus(*input.Status)
		if err != nil {
			return ModelView{}, err
		}
		if status == entmodel.StatusActive {
			return ModelView{}, domain.NewError(domain.CodeModelNotReady, "create a binding before activating the model")
		}
	}
	capabilities, err := modelCapabilities(input.Capabilities)
	if err != nil {
		return ModelView{}, err
	}
	builder := s.db.Model.Create().
		SetModelID(modelID).
		SetDisplayName(displayName).
		SetCategory(category).
		SetCapabilities(capabilities).
		SetInputModalities(cleanStringList(input.InputModalities)).
		SetOutputModalities(cleanStringList(input.OutputModalities)).
		SetStatus(status)
	if input.CreditMultiplierMilli != nil {
		builder.SetCreditMultiplierMilli(*input.CreditMultiplierMilli)
	}
	if input.Description != nil && strings.TrimSpace(*input.Description) != "" {
		builder.SetDescription(strings.TrimSpace(*input.Description))
	}
	if input.ContextWindow != nil {
		builder.SetContextWindow(*input.ContextWindow)
	}
	if input.MaxInputTokens != nil {
		builder.SetMaxInputTokens(*input.MaxInputTokens)
	}
	if input.MaxOutputTokens != nil {
		builder.SetMaxOutputTokens(*input.MaxOutputTokens)
	}
	if input.IsCommon != nil {
		builder.SetIsCommon(*input.IsCommon)
	}
	row, err := builder.Save(ctx)
	if ent.IsConstraintError(err) {
		return ModelView{}, domain.NewError(domain.CodeNameConflict, "model ID already exists")
	}
	if err != nil {
		return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create model", err)
	}
	if row.IsCommon && row.Status == entmodel.StatusActive {
		_ = s.cache.PublishGlobalEvent(ctx, "models.common_changed", map[string]any{"revision": uuid.Must(uuid.NewV7()).String()})
	}
	return modelView(row), nil
}

func (s *Service) TeacherModel(ctx context.Context, publicModelID string, credentialID *uuid.UUID) (ModelView, []BindingView, error) {
	modelID, err := normalizeSingleModelID(publicModelID)
	if err != nil {
		return ModelView{}, nil, err
	}
	row, err := s.db.Model.Query().Where(entmodel.ModelIDEQ(modelID)).Only(ctx)
	if ent.IsNotFound(err) {
		return ModelView{}, nil, domain.NewError(domain.CodeNotFound, "model not found")
	}
	if err != nil {
		return ModelView{}, nil, domain.WrapError(domain.CodeDependencyUnavailable, "query model", err)
	}
	var resolved map[uuid.UUID]catalog.ModelRoute
	if credentialID != nil {
		resolved, err = catalog.LoadModelRoutes(ctx, s.db, []uuid.UUID{row.ID}, s.security)
		if err != nil {
			return ModelView{}, nil, domain.WrapError(domain.CodeDependencyUnavailable, "read legacy model bindings", err)
		}
	}
	bindings, err := s.db.ModelBinding.Query().Where(modelbinding.ModelIDEQ(row.ID)).
		Order(ent.Asc(modelbinding.FieldPriority), ent.Asc(modelbinding.FieldID)).All(ctx)
	if err != nil {
		return ModelView{}, nil, domain.WrapError(domain.CodeDependencyUnavailable, "query model bindings", err)
	}
	result := make([]BindingView, 0, len(bindings))
	for _, binding := range bindings {
		if credentialID != nil {
			id := resolved[binding.ID].CredentialID
			if binding.CredentialID != nil {
				id = *binding.CredentialID
			}
			if id != *credentialID {
				continue
			}
		}
		result = append(result, s.bindingView(ctx, binding))
	}
	view := modelView(row)
	view.BindingRevisions = bindingRevisions(bindings)
	if credentialID != nil {
		view.CredentialID = credentialID.String()
		if credentialRow, credErr := s.db.ProviderCredential.Get(ctx, *credentialID); credErr == nil {
			view.CredentialLabel = credentialRow.Label
			if providerRow, provErr := s.db.Provider.Get(ctx, credentialRow.ProviderID); provErr == nil {
				view.ProviderID = providerRow.ID.String()
				view.ProviderName = providerRow.Name
			}
		}
		view.RouteReady, err = s.modelHasDispatchRoute(ctx, s.db, row.ID, *credentialID)
	} else {
		view.RouteReady, err = s.modelHasActiveRoute(ctx, row.ID)
	}
	if err != nil {
		return ModelView{}, nil, err
	}
	return view, result, nil
}

func (s *Service) UpdateModel(ctx context.Context, actorID uuid.UUID, publicModelID string, input ModelInput) (ModelView, error) {
	if err := validateModelCreditMultiplier(input.CreditMultiplierMilli); err != nil {
		return ModelView{}, err
	}
	modelID, normalizeErr := normalizeSingleModelID(publicModelID)
	if normalizeErr != nil {
		return ModelView{}, normalizeErr
	}
	tx, err := s.db.Tx(ctx)
	if err != nil {
		return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start model update transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	current, err := tx.Model.Query().Where(entmodel.ModelIDEQ(modelID)).ForUpdate().Only(ctx)
	if ent.IsNotFound(err) {
		return ModelView{}, domain.NewError(domain.CodeNotFound, "model not found")
	}
	if err != nil {
		return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query model", err)
	}
	status := current.Status
	if input.Status != nil {
		status, err = modelStatus(*input.Status)
		if err != nil {
			return ModelView{}, err
		}
	}
	multiplier := current.CreditMultiplierMilli
	if input.CreditMultiplierMilli != nil {
		multiplier = input.CreditMultiplierMilli
	}
	if status == entmodel.StatusActive {
		if err := domain.ValidatePublishedMultiplier(multiplier); err != nil {
			return ModelView{}, err
		}
	}
	builder := current.Update()
	multiplierChanged := input.CreditMultiplierMilli != nil && (current.CreditMultiplierMilli == nil || *current.CreditMultiplierMilli != *input.CreditMultiplierMilli)
	if input.CreditMultiplierMilli != nil && multiplierChanged {
		builder.SetCreditMultiplierMilli(*input.CreditMultiplierMilli)
	}
	if input.DisplayName != "" {
		name, err := ValidateName(input.DisplayName, 256)
		if err != nil {
			return ModelView{}, err
		}
		builder.SetDisplayName(name)
	}
	if input.Description != nil {
		if strings.TrimSpace(*input.Description) == "" {
			builder.ClearDescription()
		} else {
			builder.SetDescription(strings.TrimSpace(*input.Description))
		}
	}
	if input.Category != "" {
		category, err := modelCategory(input.Category)
		if err != nil {
			return ModelView{}, err
		}
		builder.SetCategory(category)
	}
	if input.Capabilities != nil {
		capabilities, err := modelCapabilities(input.Capabilities)
		if err != nil {
			return ModelView{}, err
		}
		builder.SetCapabilities(capabilities)
	}
	if input.InputModalities != nil {
		builder.SetInputModalities(cleanStringList(input.InputModalities))
	}
	if input.OutputModalities != nil {
		builder.SetOutputModalities(cleanStringList(input.OutputModalities))
	}
	if input.ContextWindowSet {
		if input.ContextWindow == nil {
			builder.ClearContextWindow()
		} else {
			if *input.ContextWindow <= 0 {
				return ModelView{}, domain.NewError(domain.CodeValidation, "context_window must be positive")
			}
			builder.SetContextWindow(*input.ContextWindow)
		}
	}
	if input.MaxInputTokensSet {
		if input.MaxInputTokens == nil {
			builder.ClearMaxInputTokens()
		} else {
			if *input.MaxInputTokens <= 0 {
				return ModelView{}, domain.NewError(domain.CodeValidation, "max_input_tokens must be positive")
			}
			builder.SetMaxInputTokens(*input.MaxInputTokens)
		}
	}
	if input.MaxOutputTokensSet {
		if input.MaxOutputTokens == nil {
			builder.ClearMaxOutputTokens()
		} else {
			if *input.MaxOutputTokens <= 0 {
				return ModelView{}, domain.NewError(domain.CodeValidation, "max_output_tokens must be positive")
			}
			builder.SetMaxOutputTokens(*input.MaxOutputTokens)
		}
	}
	if input.IsCommon != nil {
		builder.SetIsCommon(*input.IsCommon)
	}
	if input.Status != nil {
		if status == entmodel.StatusActive {
			ready, err := s.modelHasDispatchRoute(ctx, tx.Client(), current.ID, uuid.Nil)
			if err != nil {
				return ModelView{}, err
			}
			if !ready {
				appErr := domain.NewError(domain.CodeModelRoutingRequired, "model requires an active binding and provider")
				appErr.Details = map[string]any{"model_ids": []string{current.ModelID}}
				return ModelView{}, appErr
			}
		}
		builder.SetStatus(status)
	}
	row, err := builder.Save(ctx)
	if err != nil {
		return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "update model", err)
	}
	if multiplierChanged && current.CreditMultiplierMilli != nil {
		reason := strings.TrimSpace(input.MultiplierChangeReason)
		if reason == "" {
			reason = "update"
		}
		audit := tx.ModelMultiplierAudit.Create().SetModelID(current.ID).SetActorUserID(actorID).SetNewMultiplierMilli(*input.CreditMultiplierMilli).SetReason(reason)
		audit.SetOldMultiplierMilli(*current.CreditMultiplierMilli)
		if _, err := audit.Save(ctx); err != nil {
			return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create model multiplier audit", err)
		}
	}
	commonWasVisible := current.IsCommon && current.Status == entmodel.StatusActive
	commonIsVisible := row.IsCommon && row.Status == entmodel.StatusActive
	if err := tx.Commit(); err != nil {
		return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit model update", err)
	}
	if commonWasVisible != commonIsVisible {
		_ = s.cache.PublishGlobalEvent(ctx, "models.common_changed", map[string]any{"revision": uuid.Must(uuid.NewV7()).String()})
	}
	return modelView(row), nil
}

func validateModelCreditMultiplier(multiplier *int64) error {
	if multiplier != nil {
		return domain.ValidateConfiguredMultiplier(*multiplier)
	}
	return nil
}

func (s *Service) CreateBinding(ctx context.Context, publicModelID string, input BindingInput) (BindingView, error) {
	normalized, normalizeErr := normalizeSingleModelID(publicModelID)
	if normalizeErr != nil {
		return BindingView{}, normalizeErr
	}
	modelRow, err := s.db.Model.Query().Where(entmodel.ModelIDEQ(normalized)).Only(ctx)
	if ent.IsNotFound(err) {
		return BindingView{}, domain.NewError(domain.CodeNotFound, "model not found")
	} else if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query model", err)
	}
	if err := validateBindingInput(input); err != nil {
		return BindingView{}, err
	}
	expected, err := readBindingRevisions(ctx, s.db, modelRow.ID, input.ExpectedBindingRevisions)
	if err != nil {
		return BindingView{}, err
	}
	providerExists, err := s.db.Provider.Query().Where(provider.IDEQ(input.ProviderID)).Exist(ctx)
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query provider", err)
	}
	if !providerExists {
		return BindingView{}, domain.NewError(domain.CodeNotFound, "provider not found")
	}
	probed, err := probedAdaptersFromInput(input)
	if err != nil {
		return BindingView{}, err
	}
	credentialID, err := s.resolveProbeCredentialID(ctx, input.ProviderID, input.UpstreamModelName, probed)
	if err != nil {
		return BindingView{}, err
	}
	adapters := catalog.ExpandChatGatewayAdapters(modelRow.ModelID, probed)
	tx, err := s.db.Tx(ctx)
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start model binding transaction", err)
	}
	defer tx.Rollback()
	if _, err := lockProvider(ctx, tx.Client(), input.ProviderID); err != nil {
		return BindingView{}, err
	}
	modelRow, err = tx.Model.Query().Where(entmodel.IDEQ(modelRow.ID)).ForUpdate().Only(ctx)
	if ent.IsNotFound(err) {
		return BindingView{}, domain.NewError(domain.CodeNotFound, "model not found")
	}
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "lock binding model", err)
	}
	if err := checkBindingRevisions(ctx, tx.Client(), modelRow.ID, expected, adapters...); err != nil {
		return BindingView{}, err
	}
	protected, err := s.modelsWithDispatchRoutes(ctx, tx.Client(), []*ent.Model{modelRow})
	if err != nil {
		return BindingView{}, err
	}
	var primary *ent.ModelBinding
	for _, adapter := range adapters {
		exists, err := tx.ModelBinding.Query().Where(
			modelbinding.ModelIDEQ(modelRow.ID),
			modelbinding.ProviderIDEQ(input.ProviderID),
			modelbinding.AdapterEQ(adapter),
		).Only(ctx)
		if err == nil {
			update := exists.Update().
				SetUpstreamModelName(strings.TrimSpace(input.UpstreamModelName)).
				SetPriority(catalog.DefaultBindingPriority(adapter)).
				SetStatus(modelbinding.Status(input.Status))
			if credentialID != nil {
				update.SetCredentialID(*credentialID)
			}
			row, saveErr := update.Save(ctx)
			if saveErr != nil {
				return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "update model binding", saveErr)
			}
			if modelbinding.Status(input.Status) == modelbinding.StatusActive {
				if err := catalog.EnforceSingleActiveBinding(ctx, tx.Client(), modelRow.ID, adapter, row.ID); err != nil {
					return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "enforce single active binding", err)
				}
			}
			if primary == nil {
				primary = row
			}
			continue
		}
		if !ent.IsNotFound(err) {
			return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query model binding", err)
		}
		builder := tx.ModelBinding.Create().
			SetModelID(modelRow.ID).
			SetProviderID(input.ProviderID).
			SetUpstreamModelName(strings.TrimSpace(input.UpstreamModelName)).
			SetAdapter(adapter).
			SetPriority(catalog.DefaultBindingPriority(adapter)).
			SetStatus(modelbinding.Status(input.Status))
		if credentialID != nil {
			builder.SetCredentialID(*credentialID)
		}
		row, saveErr := builder.Save(ctx)
		if ent.IsConstraintError(saveErr) {
			return BindingView{}, domain.NewError(domain.CodeNameConflict, "model binding already exists")
		}
		if saveErr != nil {
			return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "create model binding", saveErr)
		}
		if modelbinding.Status(input.Status) == modelbinding.StatusActive {
			if err := catalog.EnforceSingleActiveBinding(ctx, tx.Client(), modelRow.ID, adapter, row.ID); err != nil {
				return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "enforce single active binding", err)
			}
		}
		if primary == nil {
			primary = row
		}
	}
	if primary == nil {
		return BindingView{}, domain.NewError(domain.CodeDependencyUnavailable, "create model binding")
	}
	if err := s.requireRemainingModelRoutes(ctx, tx.Client(), protected); err != nil {
		return BindingView{}, err
	}
	if err := tx.Commit(); err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit model binding", err)
	}
	return s.bindingView(ctx, primary), nil
}

type BindingRouteProbeInput struct {
	ProviderID        uuid.UUID
	UpstreamModelName string
	Endpoint          string
}

func (s *Service) ProbeModelBindingRoute(ctx context.Context, input BindingRouteProbeInput) (catalog.RouteProbeStep, error) {
	endpoint := catalog.BindingRouteProbeEndpoint(strings.TrimSpace(input.Endpoint))
	switch endpoint {
	case catalog.BindingRouteProbeChatCompletions, catalog.BindingRouteProbeResponses, catalog.BindingRouteProbeMessages, catalog.BindingRouteProbeImagesGenerations,
		catalog.BindingRouteProbeGenerateContent, catalog.BindingRouteProbeStreamGenerateContent, catalog.BindingRouteProbeEmbedContent:
	default:
		return catalog.RouteProbeStep{}, domain.NewError(domain.CodeValidation, "invalid binding route probe endpoint")
	}
	upstreamModelName := strings.TrimSpace(input.UpstreamModelName)
	if upstreamModelName == "" {
		return catalog.RouteProbeStep{}, domain.NewError(domain.CodeValidation, "upstream_model_name is required")
	}
	providerRow, err := s.db.Provider.Query().Where(provider.IDEQ(input.ProviderID)).Only(ctx)
	if ent.IsNotFound(err) {
		return catalog.RouteProbeStep{}, domain.NewError(domain.CodeNotFound, "provider not found")
	}
	if err != nil {
		return catalog.RouteProbeStep{}, domain.WrapError(domain.CodeDependencyUnavailable, "query provider", err)
	}
	credentialPlain, key, err := s.catalogProbeCredential(ctx, providerRow, upstreamModelName,
		catalog.ProbeProtocolsForEndpoints([]catalog.BindingRouteProbeEndpoint{endpoint})...)
	if err != nil {
		return catalog.RouteProbeStep{}, err
	}
	probe := catalog.NewRouteProbe(providerRow.BaseURL, credentialPlain)
	attempt := s.beginSchoolProbe(ctx, providerRow.BaseURL, key, upstreamModelName, endpoint)
	step, err := probe.ProbeStep(ctx, upstreamModelName, endpoint)
	s.beichen.FinishProbeReceipt(ctx, attempt, step.ResponseID, step.HTTPStatus, step.FailureCode)
	return step, err
}

func probedAdaptersFromInput(input BindingInput) ([]modelbinding.Adapter, error) {
	if len(input.ProbedAdapters) == 0 {
		return nil, domain.NewError(domain.CodeValidation, "probed_adapters is required; run route probe before saving bindings")
	}
	seen := map[modelbinding.Adapter]struct{}{}
	result := make([]modelbinding.Adapter, 0, len(input.ProbedAdapters))
	for _, raw := range input.ProbedAdapters {
		adapter := modelbinding.Adapter(strings.TrimSpace(raw))
		if !validBindingAdapter(string(adapter)) {
			return nil, domain.NewError(domain.CodeValidation, "invalid probed adapter")
		}
		if _, ok := seen[adapter]; ok {
			continue
		}
		seen[adapter] = struct{}{}
		result = append(result, adapter)
	}
	if len(result) == 0 {
		return nil, domain.NewError(domain.CodeValidation, "probed_adapters is required; run route probe before saving bindings")
	}
	return result, nil
}

func (s *Service) resolveProbeCredentialID(ctx context.Context, providerID uuid.UUID, upstreamModelName string, probed []modelbinding.Adapter) (*uuid.UUID, error) {
	baseURL, err := s.db.Provider.Query().Where(provider.IDEQ(providerID)).Select(provider.FieldBaseURL).String(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query provider", err)
	}
	if catalog.IsBeichenBaseURL(baseURL) {
		protocols := make([]string, 0, len(probed))
		for _, adapter := range probed {
			protocols = append(protocols, string(adapter))
		}
		row, err := catalog.FindProbeCatalogCredential(ctx, s.sqlDB, s.db, providerID, baseURL, upstreamModelName, protocols...)
		if err != nil {
			return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query probe model catalog", err)
		}
		if row == nil {
			return nil, domain.NewError(domain.CodeValidation, "模型渠道待核，未找到同时声明所测协议的唯一 Key")
		}
		return &row.ID, nil
	}
	return s.ResolveCredentialForUpstream(ctx, providerID, upstreamModelName)
}

func (s *Service) UpdateBinding(ctx context.Context, bindingID uuid.UUID, input BindingInput) (BindingView, error) {
	if input.Adapter != "" && !validBindingAdapter(input.Adapter) {
		return BindingView{}, domain.NewError(domain.CodeValidation, "invalid binding adapter")
	}
	current, err := s.db.ModelBinding.Get(ctx, bindingID)
	if ent.IsNotFound(err) {
		return BindingView{}, domain.NewError(domain.CodeNotFound, "model binding not found")
	}
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query model binding", err)
	}
	expected, err := readBindingRevisions(ctx, s.db, current.ModelID, input.ExpectedBindingRevisions)
	if err != nil {
		return BindingView{}, err
	}
	previousAdapter := current.Adapter
	tx, err := s.db.Tx(ctx)
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "start binding update transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	model, err := tx.Model.Query().Where(entmodel.IDEQ(current.ModelID)).ForUpdate().Only(ctx)
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "lock binding model", err)
	}
	current, err = tx.ModelBinding.Query().Where(modelbinding.IDEQ(bindingID)).ForUpdate().Only(ctx)
	if ent.IsNotFound(err) {
		return BindingView{}, domain.NewError(domain.CodeNotFound, "model binding not found")
	}
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "lock model binding", err)
	}
	adapters := []modelbinding.Adapter{previousAdapter, current.Adapter}
	if input.Adapter != "" {
		adapters = append(adapters, modelbinding.Adapter(input.Adapter))
	}
	if err := checkBindingRevisions(ctx, tx.Client(), current.ModelID, expected, adapters...); err != nil {
		return BindingView{}, err
	}
	var protected []*ent.Model
	if model.Status == entmodel.StatusActive {
		protected, err = s.modelsWithDispatchRoutes(ctx, tx.Client(), []*ent.Model{model})
		if err != nil {
			return BindingView{}, err
		}
	}
	builder := current.Update()
	if input.UpstreamModelName != "" {
		builder.SetUpstreamModelName(strings.TrimSpace(input.UpstreamModelName))
	}
	if input.Adapter != "" {
		builder.SetAdapter(modelbinding.Adapter(input.Adapter))
	}
	if input.Priority >= 0 {
		builder.SetPriority(input.Priority)
	}
	if input.Status != "" {
		if input.Status != string(modelbinding.StatusActive) && input.Status != string(modelbinding.StatusInactive) {
			return BindingView{}, domain.NewError(domain.CodeValidation, "invalid binding status")
		}
		builder.SetStatus(modelbinding.Status(input.Status))
	}
	row, err := builder.Save(ctx)
	if ent.IsConstraintError(err) {
		return BindingView{}, domain.NewError(domain.CodeNameConflict, "model binding already exists")
	}
	if err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "update model binding", err)
	}
	if row.Status == modelbinding.StatusActive && (current.Status != row.Status || current.Adapter != row.Adapter) {
		if err := catalog.EnforceSingleActiveBinding(ctx, tx.Client(), current.ModelID, row.Adapter, row.ID); err != nil {
			return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "enforce single active binding", err)
		}
	}
	if err := s.requireRemainingModelRoutes(ctx, tx.Client(), protected); err != nil {
		return BindingView{}, err
	}
	if err := tx.Commit(); err != nil {
		return BindingView{}, domain.WrapError(domain.CodeDependencyUnavailable, "commit binding update", err)
	}
	return s.bindingView(ctx, row), nil
}

func (s *Service) populateRouteReadiness(ctx context.Context, view *APIKeyView) error {
	for i := range view.Models {
		modelRow, err := s.db.Model.Query().Where(entmodel.ModelIDEQ(view.Models[i].ModelID)).Only(ctx)
		if ent.IsNotFound(err) {
			view.Models[i].setAvailability(catalog.SummarizeModelAvailability(view.Models[i].ModelID, entmodel.StatusInactive, nil))
			continue
		}
		if err != nil {
			return domain.WrapError(domain.CodeDependencyUnavailable, "query model route identity", err)
		}
		enriched, err := s.enrichStudentModelView(ctx, view.Models[i], modelRow.ID)
		if err != nil {
			return err
		}
		view.Models[i] = enriched
	}
	return nil
}

func (s *Service) populateKeyAvailability(ctx context.Context, view *APIKeyView) error {
	hasProvider, err := s.hasActiveProvider(ctx)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query active providers", err)
	}
	if !hasProvider {
		view.RouteReady = false
		for i := range view.Models {
			view.Models[i].RouteReady = false
		}
		return nil
	}
	if err := s.populateRouteReadiness(ctx, view); err != nil {
		return err
	}
	view.RouteReady = false
	for _, model := range view.Models {
		if model.Status == string(entmodel.StatusActive) && model.RouteReady {
			view.RouteReady = true
			return nil
		}
	}
	return nil
}

func (s *Service) modelHasActiveRoute(ctx context.Context, modelID uuid.UUID) (bool, error) {
	return s.modelHasDispatchRoute(ctx, s.db, modelID, uuid.Nil)
}

func (s *Service) modelHasDispatchRoute(ctx context.Context, client *ent.Client, id, credential uuid.UUID) (bool, error) {
	routes, err := catalog.LoadModelRoutes(ctx, client, []uuid.UUID{id}, s.security)
	if err != nil {
		return false, domain.WrapError(domain.CodeDependencyUnavailable, "read dispatchable model routes", err)
	}
	for _, route := range routes {
		if (credential == uuid.Nil || route.CredentialID == credential) && route.DispatchCredential() != "" {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) modelsWithDispatchRoutes(ctx context.Context, client *ent.Client, models []*ent.Model) ([]*ent.Model, error) {
	models, err := catalog.DispatchableModels(ctx, client, models, s.security)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "read dispatchable model routes", err)
	}
	return models, nil
}

func (s *Service) lockProviderDispatchableModels(ctx context.Context, client *ent.Client, providerID uuid.UUID) ([]*ent.Model, error) {
	models, err := catalog.LockProviderDispatchableModels(ctx, client, providerID, s.security)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "lock affected model routes", err)
	}
	return models, nil
}

func (s *Service) requireRemainingModelRoutes(ctx context.Context, client *ent.Client, before []*ent.Model) error {
	err := catalog.RequireRemainingModelRoutes(ctx, client, before, s.security)
	if err != nil && domain.ErrorCode(err) != domain.CodeModelRoutingRequired {
		return domain.WrapError(domain.CodeDependencyUnavailable, "check affected model routes", err)
	}
	return err
}

func credentialIDString(value *uuid.UUID) *string {
	if value == nil {
		return nil
	}
	text := value.String()
	return &text
}

func providerView(row *ent.Provider) ProviderView {
	return ProviderView{
		ID: row.ID.String(), Name: row.Name, BaseURL: row.BaseURL,
		CredentialConfigured: false,
		Status:               string(row.Status), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func providerViewWithCredentials(row *ent.Provider, credentials []*ent.ProviderCredential) ProviderView {
	view := providerView(row)
	view.Credentials = make([]ProviderCredentialView, 0, len(credentials))
	for _, credential := range credentials {
		view.Credentials = append(view.Credentials, providerCredentialView(credential))
		if credential.Status == providercredential.StatusActive && len(credential.CredentialCiphertext) > 0 {
			view.CredentialConfigured = true
		}
	}
	return view
}

func (s *Service) bindingView(ctx context.Context, row *ent.ModelBinding) BindingView {
	publicModelID := ""
	if modelRow, err := s.db.Model.Get(ctx, row.ModelID); err == nil {
		publicModelID = modelRow.ModelID
	}
	view := BindingView{
		ID: row.ID.String(), ModelID: publicModelID, ProviderID: row.ProviderID.String(),
		CredentialID:      credentialIDString(row.CredentialID),
		UpstreamModelName: row.UpstreamModelName, Adapter: string(row.Adapter),
		Priority: row.Priority, Status: string(row.Status),
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if row.CredentialID != nil {
		if cred, err := s.db.ProviderCredential.Get(ctx, *row.CredentialID); err == nil {
			view.CredentialLabel = cred.Label
		}
	}
	return view
}

var allowedModelCapabilities = map[string]struct{}{"reasoning": {}, "vision": {}, "tool_calling": {}, "structured_output": {}, "web_search": {}, "coding": {}, "embeddings": {}, "rerank": {}, "realtime": {}, "image_generation": {}, "video_generation": {}, "speech_to_text": {}, "text_to_speech": {}}

func modelCapabilities(values []string) ([]string, error) {
	cleaned := cleanStringList(values)
	for _, value := range cleaned {
		if _, ok := allowedModelCapabilities[value]; !ok {
			return nil, domain.NewError(domain.CodeValidation, "invalid model capability")
		}
	}
	return cleaned, nil
}

func resourceStatus(value *string, fallback string) (string, error) {
	if value == nil {
		return fallback, nil
	}
	normalized := strings.ToLower(strings.TrimSpace(*value))
	if normalized != "active" && normalized != "inactive" {
		return "", domain.NewError(domain.CodeValidation, "invalid resource status")
	}
	return normalized, nil
}

func mentorApplicationStatus(value string) (mentorprojectapplication.Status, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case string(mentorprojectapplication.StatusPending):
		return mentorprojectapplication.StatusPending, nil
	case string(mentorprojectapplication.StatusApproved):
		return mentorprojectapplication.StatusApproved, nil
	case string(mentorprojectapplication.StatusRejected):
		return mentorprojectapplication.StatusRejected, nil
	case string(mentorprojectapplication.StatusCancelled):
		return mentorprojectapplication.StatusCancelled, nil
	default:
		return "", domain.NewError(domain.CodeValidation, "invalid project application status")
	}
}

func modelCategory(value string) (entmodel.Category, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", string(entmodel.CategoryText):
		return entmodel.CategoryText, nil
	case string(entmodel.CategoryImage):
		return entmodel.CategoryImage, nil
	case string(entmodel.CategoryAudio):
		return entmodel.CategoryAudio, nil
	case string(entmodel.CategoryVideo):
		return entmodel.CategoryVideo, nil
	case string(entmodel.CategoryMultimodal):
		return entmodel.CategoryMultimodal, nil
	case string(entmodel.CategoryEmbedding):
		return entmodel.CategoryEmbedding, nil
	case string(entmodel.CategoryRerank):
		return entmodel.CategoryRerank, nil
	default:
		return "", domain.NewError(domain.CodeValidation, "invalid model category")
	}
}

func modelStatus(value string) (entmodel.Status, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case string(entmodel.StatusPendingConfiguration):
		return entmodel.StatusPendingConfiguration, nil
	case string(entmodel.StatusActive):
		return entmodel.StatusActive, nil
	case string(entmodel.StatusInactive):
		return entmodel.StatusInactive, nil
	default:
		return "", domain.NewError(domain.CodeValidation, "invalid model status")
	}
}

func validateBindingInput(input BindingInput) error {
	if input.ProviderID == uuid.Nil {
		return domain.NewError(domain.CodeValidation, "provider_id is required")
	}
	if strings.TrimSpace(input.UpstreamModelName) == "" || len(input.UpstreamModelName) > 256 {
		return domain.NewError(domain.CodeValidation, "invalid upstream_model_name")
	}
	if !validBindingAdapter(input.Adapter) {
		return domain.NewError(domain.CodeValidation, "invalid binding adapter")
	}
	if input.Priority < 0 {
		return domain.NewError(domain.CodeValidation, "priority must be non-negative")
	}
	if input.Status != string(modelbinding.StatusActive) && input.Status != string(modelbinding.StatusInactive) {
		return domain.NewError(domain.CodeValidation, "invalid binding status")
	}
	return nil
}

func validBindingAdapter(value string) bool {
	switch modelbinding.Adapter(value) {
	case modelbinding.AdapterOpenaiCompatible,
		modelbinding.AdapterOpenaiResponses,
		modelbinding.AdapterOpenaiEmbeddings,
		modelbinding.AdapterOpenaiImages,
		modelbinding.AdapterOpenaiAudio,
		modelbinding.AdapterOpenaiVideo,
		modelbinding.AdapterOpenaiRealtime,
		modelbinding.AdapterOpenaiModerations,
		modelbinding.AdapterAnthropic,
		modelbinding.AdapterCohereRerankV2,
		modelbinding.AdapterGoogleGeminiV1beta:
		return true
	default:
		return false
	}
}

func normalizeSingleModelID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len([]rune(value)) > 256 {
		return "", domain.NewError(domain.CodeValidation, "invalid model ID")
	}
	return value, nil
}

func cleanStringList(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, value)
	}
	return result
}
