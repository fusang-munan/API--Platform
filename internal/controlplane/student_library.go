package controlplane

import (
	"context"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/beichen"
	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	entmodel "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/model"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/provider"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/studentmodellibrary"
)

func studentModelPublicationIssue(row *ent.Model) string {
	if row.Status != entmodel.StatusActive {
		return "model is not enabled for students"
	}
	if !catalog.ModelGovernanceConfigured(row) {
		return "model is missing a student price"
	}
	return ""
}

func modelViewEnabledForStudents(item ModelView) bool {
	if item.Status != string(entmodel.StatusActive) || !item.RouteReady || item.CreditMultiplier == nil {
		return false
	}
	return true
}

// modelListingAvailable is the shared display and application-entry rule.
// A Beichen offer is stable only when the same binding has current Key
// coverage, dispatch eligibility, a recent passing probe and a base quote.
// For ordinary suppliers the published multiplier is the existing per-call charge.
func modelListingAvailable(item ModelView) bool {
	if !modelViewEnabledForStudents(item) || item.ModelAvailability == nil ||
		!item.ModelAvailability.Addable() || *item.CreditMultiplier == "0.00" {
		return false
	}
	offers := item.StudentOffers
	if offers == nil {
		return true
	}
	return offers.Status == "stable" && slices.ContainsFunc(offers.Quotes, func(quote catalog.StudentQuote) bool {
		return quote.PriceStatus == "quoted" && item.ModelAvailability.AddableForProtocol(quote.Protocol)
	})
}

func modelListingIncludes(item ModelView) bool {
	return item.Addable != nil && *item.Addable
}

func setModelListingState(item *ModelView, channels []catalog.StudentChannelCatalog, catalogReadOK bool) {
	availability := *item.ModelAvailability
	availability.SetStudentState(item.ModelID, entmodel.Status(item.Status), channels)
	item.setAvailability(availability)
	addable := modelListingAvailable(*item) && (catalogReadOK || item.StudentOffers != nil)
	item.Addable = &addable
}

func modelNeedsOrdinaryPriceFallback(item ModelView) bool {
	return !modelListingIncludes(item) && modelViewEnabledForStudents(item) &&
		*item.CreditMultiplier != "0.00" && item.ModelAvailability.Addable()
}

func modelMatchesStudentQuery(row *ent.Model, query string) bool {
	if query == "" {
		return true
	}
	if strings.Contains(strings.ToLower(row.ModelID), query) {
		return true
	}
	if strings.Contains(strings.ToLower(row.DisplayName), query) {
		return true
	}
	if row.Description != nil && strings.Contains(strings.ToLower(*row.Description), query) {
		return true
	}
	return false
}

func modelCatalogCandidateFromPlatformModel(view ModelView) ModelCatalogCandidate {
	item := ModelCatalogCandidate{
		ModelID:          view.ModelID,
		SchoolModelID:    view.SchoolModelID.String(),
		AllowedProjects:  view.AllowedProjects,
		ProviderName:     view.ProviderName,
		CreditMultiplier: view.CreditMultiplier,
		RawEntry: map[string]any{
			"protocols": view.Protocols, "available_protocols": view.AvailableProtocols,
			"callable_protocols": view.CallableProtocols, "addable_protocols": view.AddableProtocols,
			"recommended_protocol": view.RecommendedProtocol, "probe_state": view.ProbeState,
			"availability": view.Availability, "availability_state": view.AvailabilityState,
			"availability_reason": view.AvailabilityReason, "last_probe_at": view.LastProbeAt,
			"route_ready": view.RouteReady, "addable": modelListingIncludes(view),
		},
	}
	if view.ModelAvailability != nil && view.StudentOffers != nil {
		item.RawEntry["student_offers"] = view.StudentOffers
	} else if modelListingIncludes(view) {
		item.RawEntry["credits_per_call"] = view.CreditMultiplier
	}
	if view.DisplayName != "" {
		displayName := view.DisplayName
		item.DisplayName = &displayName
	}
	if view.Description != nil && *view.Description != "" {
		item.Description = view.Description
	}
	return item
}

func filterStudentVisibleModels(items []ModelView) []ModelView {
	result := make([]ModelView, 0, len(items))
	for _, item := range items {
		if !modelViewEnabledForStudents(item) {
			continue
		}
		result = append(result, item)
	}
	return result
}

func (s *Service) enrichStudentModelView(ctx context.Context, item ModelView, platformModelID uuid.UUID) (ModelView, error) {
	binding, err := s.db.ModelBinding.Query().
		Where(
			modelbinding.ModelIDEQ(platformModelID),
			modelbinding.StatusEQ(modelbinding.StatusActive),
		).
		WithProvider().
		Order(ent.Asc(modelbinding.FieldPriority), ent.Asc(modelbinding.FieldID)).
		First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return item, domain.WrapError(domain.CodeDependencyUnavailable, "query model binding", err)
	}
	setStudentModelPrimaryBinding(&item, binding)
	if item.ModelAvailability == nil {
		protocols := s.loadModelListingProtocols(ctx, []uuid.UUID{platformModelID})
		item.setAvailability(catalog.SummarizeModelAvailability(item.ModelID, entmodel.Status(item.Status), protocols[platformModelID]))
	}
	return item, nil
}

func setStudentModelPrimaryBinding(item *ModelView, binding *ent.ModelBinding) {
	if binding != nil && binding.Edges.Provider != nil {
		item.ProviderID = binding.Edges.Provider.ID.String()
		item.ProviderName = binding.Edges.Provider.Name
		item.PrimaryAdapter = string(binding.Adapter)
	}
}

func (s *Service) setStudentModelStates(ctx context.Context, groups ...[]ModelView) error {
	return s.applyModelListingStates(ctx, true, groups...)
}

func (s *Service) applyModelListingStates(ctx context.Context, retryUnavailableQuotes bool, groups ...[]ModelView) error {
	ids := make([]string, 0)
	for _, group := range groups {
		for _, item := range group {
			if item.ModelAvailability != nil && item.Status == string(entmodel.StatusActive) {
				ids = append(ids, item.ModelID)
			}
		}
	}
	channels, err := beichen.ReadStudentModelCatalog(ctx, s.sqlDB, ids)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// The published binding read already checked Key evidence. Keep
		// verified quotes when the additional explanation cannot be loaded.
		slog.Warn("student model catalog explanations unavailable")
	}
	fallback := make(map[uuid.UUID][]*ModelView)
	for _, group := range groups {
		for i := range group {
			item := &group[i]
			if item.ModelAvailability != nil {
				setModelListingState(item, channels[item.ModelID], err == nil)
				if modelNeedsOrdinaryPriceFallback(*item) {
					fallback[item.SchoolModelID] = append(fallback[item.SchoolModelID], item)
				}
			}
		}
	}
	if retryUnavailableQuotes {
		// Key reads can fall back to loading routes without any quotes. Retry
		// rejected models in isolation so a bad row can't hide priced peers.
		var missing []uuid.UUID
		for id, options := range fallback {
			if offer := options[0].StudentOffers; offer != nil && offer.Reason == "route_unavailable" {
				missing = append(missing, id)
			}
		}
		for batch := range slices.Chunk(missing, modelListingProtocolBatch) {
			for id, protocols := range s.loadModelListingProtocols(ctx, batch) {
				for _, item := range fallback[id] {
					availability := catalog.SummarizeModelAvailability(item.ModelID, entmodel.Status(item.Status), protocols)
					item.setAvailability(availability)
					setModelListingState(item, channels[item.ModelID], err == nil)
				}
				if modelListingIncludes(*fallback[id][0]) {
					delete(fallback, id)
				}
			}
		}
	}
	return s.setOrdinaryPriceFallback(ctx, s.db, fallback, true)
}

// An ordinary supplier can still provide its known per-call price when
// Beichen lacks a current quote. Only advertise protocols that cannot dispatch
// to Beichen, so a request at that price cannot encounter a token-priced route.
func (s *Service) setOrdinaryPriceFallback(ctx context.Context, client *ent.Client, candidates map[uuid.UUID][]*ModelView, isolateFailures bool) error {
	if len(candidates) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(candidates))
	for id := range candidates {
		ids = append(ids, id)
	}
	for batch := range slices.Chunk(ids, modelListingProtocolBatch) {
		bindings, err := client.ModelBinding.Query().Where(
			modelbinding.ModelIDIn(batch...), modelbinding.StatusEQ(modelbinding.StatusActive),
			modelbinding.HasProviderWith(provider.StatusEQ(provider.StatusActive)),
		).WithProvider().All(ctx)
		if err != nil {
			if !isolateFailures {
				return err
			}
			slog.Warn("ordinary model fallback bindings unavailable")
			continue
		}
		byID := make(map[uuid.UUID][]*ent.ModelBinding, len(batch))
		for _, binding := range bindings {
			if binding.Edges.Provider != nil {
				byID[binding.ModelID] = append(byID[binding.ModelID], binding)
			}
		}
		ordinaryIDs := make([]uuid.UUID, 0, len(byID))
		for id, modelBindings := range byID {
			if slices.ContainsFunc(modelBindings, func(binding *ent.ModelBinding) bool {
				return !catalog.IsBeichenBaseURL(binding.Edges.Provider.BaseURL)
			}) {
				ordinaryIDs = append(ordinaryIDs, id)
			}
		}
		routes, err := catalog.LoadModelRoutes(ctx, client, ordinaryIDs, s.security)
		if err != nil {
			if !isolateFailures {
				return err
			}
			routes = make(map[uuid.UUID]catalog.ModelRoute)
			for _, id := range ordinaryIDs {
				one, err := catalog.LoadModelRoutes(ctx, client, []uuid.UUID{id}, s.security)
				if err != nil {
					continue
				}
				for bindingID, route := range one {
					routes[bindingID] = route
				}
			}
		}
		for _, id := range ordinaryIDs {
			north := make(map[string]bool)
			ordinary := make(map[string]bool)
			for _, binding := range byID[id] {
				if routes[binding.ID].DispatchCredential() == "" {
					continue
				}
				if catalog.IsBeichenBaseURL(binding.Edges.Provider.BaseURL) {
					north[string(binding.Adapter)] = true
				} else {
					ordinary[string(binding.Adapter)] = true
				}
			}
			for _, item := range candidates[id] {
				protocols := slices.DeleteFunc(slices.Clone(item.AddableProtocols), func(protocol string) bool {
					return !ordinary[protocol] || north[protocol]
				})
				if len(protocols) != 0 {
					item.AddableProtocols = protocols
					item.StudentOffers = nil
					*item.Addable = true
				}
			}
		}
	}
	return nil
}

func (s *Service) loadModelListingProtocols(ctx context.Context, ids []uuid.UUID) map[uuid.UUID][]catalog.ProtocolCapability {
	protocols, err := catalog.LoadPublishedProtocolsWithStudentOffers(ctx, s.db, ids, s.security)
	if err == nil || ctx.Err() != nil {
		return protocols
	}
	// A bad price row must never erase known-good quotes for other models.
	if len(ids) == 1 {
		slog.Warn("model listing evidence unavailable", "model_id", ids[0])
		return nil
	}
	mid := len(ids) / 2
	protocols = s.loadModelListingProtocols(ctx, ids[:mid])
	if protocols == nil {
		protocols = make(map[uuid.UUID][]catalog.ProtocolCapability)
	}
	for id, options := range s.loadModelListingProtocols(ctx, ids[mid:]) {
		protocols[id] = options
	}
	return protocols
}

func (s *Service) readModelListingViews(ctx context.Context, rows []*ent.Model) ([]ModelView, error) {
	views := make([]ModelView, 0, len(rows))
	for batch := range slices.Chunk(rows, modelListingProtocolBatch) {
		ids := make([]uuid.UUID, 0, len(batch))
		for _, row := range batch {
			ids = append(ids, row.ID)
		}
		protocols := s.loadModelListingProtocols(ctx, ids)
		for _, row := range batch {
			view := modelView(row)
			view.setAvailability(catalog.SummarizeModelAvailability(row.ModelID, row.Status, protocols[row.ID]))
			views = append(views, view)
		}
	}
	return views, s.applyModelListingStates(ctx, false, views)
}

func (s *Service) StudentModelPlaza(ctx context.Context, studentID uuid.UUID) (StudentModelPlazaView, error) {
	commonAll, err := s.readStudentCommonModels(ctx)
	if err != nil {
		return StudentModelPlazaView{}, err
	}
	libraryAll, err := s.readStudentModelLibrary(ctx, studentID)
	if err != nil {
		return StudentModelPlazaView{}, err
	}
	commonModels, _ := splitStudentListingModels(commonAll)
	libraryModels, _ := splitStudentListingModels(libraryAll)
	commonIDs := make(map[string]struct{}, len(commonModels))
	for _, item := range commonModels {
		commonIDs[strings.ToLower(item.ModelID)] = struct{}{}
	}
	libraryOnly := make([]ModelView, 0, len(libraryModels))
	for _, item := range libraryModels {
		if _, exists := commonIDs[strings.ToLower(item.ModelID)]; exists {
			continue
		}
		libraryOnly = append(libraryOnly, item)
	}
	grants, err := s.studentAllowedProjects(ctx, studentID)
	if err != nil {
		return StudentModelPlazaView{}, err
	}
	unavailable := make(map[string]ModelView)
	for _, models := range [][]ModelView{commonAll, libraryAll} {
		for i := range models {
			setAllowedProjects(&models[i], grants)
			if !modelListingIncludes(models[i]) && len(*models[i].AllowedProjects) > 0 {
				unavailable[strings.ToLower(models[i].ModelID)] = models[i]
			}
		}
	}
	unavailableGrants := make([]ModelView, 0, len(unavailable))
	for _, item := range unavailable {
		unavailableGrants = append(unavailableGrants, item)
	}
	sort.Slice(unavailableGrants, func(i, j int) bool { return unavailableGrants[i].ModelID < unavailableGrants[j].ModelID })
	return StudentModelPlazaView{
		CommonModels:      commonModels,
		LibraryModels:     libraryOnly,
		UnavailableGrants: unavailableGrants,
	}, nil
}

func splitStudentListingModels(items []ModelView) (available, unavailable []ModelView) {
	available = make([]ModelView, 0, len(items))
	unavailable = make([]ModelView, 0)
	for _, item := range items {
		if modelListingIncludes(item) {
			available = append(available, item)
		} else {
			unavailable = append(unavailable, item)
		}
	}
	return available, unavailable
}

func mergeStudentPlazaModels(plaza StudentModelPlazaView) []ModelView {
	seen := make(map[string]struct{}, len(plaza.CommonModels)+len(plaza.LibraryModels))
	result := make([]ModelView, 0, len(plaza.CommonModels)+len(plaza.LibraryModels))
	for _, item := range append(plaza.CommonModels, plaza.LibraryModels...) {
		key := strings.ToLower(item.ModelID)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ModelID < result[j].ModelID
	})
	return result
}

func (s *Service) StudentModelLibrary(ctx context.Context, studentID uuid.UUID) ([]ModelView, error) {
	all, err := s.readStudentModelLibrary(ctx, studentID)
	if err != nil {
		return nil, err
	}
	available, _ := splitStudentListingModels(all)
	return available, nil
}

func (s *Service) readStudentModelLibrary(ctx context.Context, studentID uuid.UUID) ([]ModelView, error) {
	hasProvider, err := s.hasActiveProvider(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query active providers", err)
	}
	if !hasProvider {
		return []ModelView{}, nil
	}
	links, err := s.db.StudentModelLibrary.Query().
		Where(studentmodellibrary.UserIDEQ(studentID)).
		WithModel().
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list student model library", err)
	}
	result := make([]ModelView, 0, len(links))
	for _, link := range links {
		if link.Edges.Model == nil {
			continue
		}
		item := modelView(link.Edges.Model)
		item, err = s.enrichStudentModelView(ctx, item, link.Edges.Model.ID)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ModelID < result[j].ModelID
	})
	result = filterStudentVisibleModels(result)
	return result, s.setStudentModelStates(ctx, result)
}

func (s *Service) StudentCommonModels(ctx context.Context) ([]ModelView, error) {
	all, err := s.readStudentCommonModels(ctx)
	if err != nil {
		return nil, err
	}
	available, _ := splitStudentListingModels(all)
	return available, nil
}

func (s *Service) readStudentCommonModels(ctx context.Context) ([]ModelView, error) {
	hasProvider, err := s.hasActiveProvider(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "query active providers", err)
	}
	if !hasProvider {
		return []ModelView{}, nil
	}
	rows, err := s.publishedModels().Where(entmodel.IsCommonEQ(true)).
		Order(ent.Asc(entmodel.FieldModelID)).
		All(ctx)
	if err != nil {
		return nil, domain.WrapError(domain.CodeDependencyUnavailable, "list common models", err)
	}
	result := make([]ModelView, 0, len(rows))
	for _, row := range rows {
		item := modelView(row)
		item, err = s.enrichStudentModelView(ctx, item, row.ID)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	result = filterStudentVisibleModels(result)
	return result, s.setStudentModelStates(ctx, result)
}

const (
	studentCatalogMaxQueryRunes = 128
	studentCatalogMaxPage       = 10_000
	studentCatalogMaxPageSize   = 50
	modelListingProtocolBatch   = 1_024
)

type StudentCatalogPage struct {
	ModelCatalogPage
	Directory *studentCatalogDirectory `json:"directory,omitempty"`
}

type studentCatalogDirectory struct {
	Models            []studentCatalogDirectoryModel `json:"models"`
	UnavailableGrants []studentCatalogDirectoryModel `json:"unavailable_grants,omitempty"`
}

type studentCatalogDirectoryModel struct {
	ModelCatalogCandidate
	WithGrant    string `json:"with_grant"`
	WithoutGrant string `json:"without_grant"`
	Addable      bool   `json:"addable"`
}

// Directory availability and the caller's current project grants are separate
// fields so changes in upstream health do not hide a project authorization.
func studentDirectoryModel(model ModelView) studentCatalogDirectoryModel {
	item := studentCatalogDirectoryModel{
		ModelCatalogCandidate: modelCatalogCandidateFromPlatformModel(model),
		Addable:               modelListingIncludes(model),
	}
	if !item.Addable {
		item.WithGrant, item.WithoutGrant = "historical", "maintenance"
		return item
	}
	switch model.AvailabilityState {
	case catalog.AvailabilityAvailable, catalog.AvailabilityDegraded:
		item.WithGrant = "callable"
		if item.Addable {
			item.WithoutGrant = "addable"
		} else {
			item.WithoutGrant = "maintenance"
		}
	case catalog.AvailabilityUnverified:
		item.WithGrant, item.WithoutGrant = "unverified", "unverified"
		if item.Addable {
			item.WithoutGrant = "addable"
		}
	default:
		item.WithGrant, item.WithoutGrant = "historical", "maintenance"
	}
	return item
}

func (s *Service) StudentCatalogSearch(ctx context.Context, studentID uuid.UUID, query string, page, pageSize int) (StudentCatalogPage, error) {
	if !utf8.ValidString(query) || utf8.RuneCountInString(query) > studentCatalogMaxQueryRunes || strings.ContainsRune(query, 0) {
		return StudentCatalogPage{}, domain.NewError(domain.CodeValidation, "q 须为 128 字以内的有效文本")
	}
	if page < 1 || page > studentCatalogMaxPage {
		return StudentCatalogPage{}, domain.NewError(domain.CodeValidation, "page 须为 1 到 10000 之间的整数")
	}
	if pageSize < 1 || pageSize > studentCatalogMaxPageSize {
		return StudentCatalogPage{}, domain.NewError(domain.CodeValidation, "page_size 须为 1 到 50 之间的整数")
	}
	query = strings.ToLower(strings.TrimSpace(query))
	result := StudentCatalogPage{ModelCatalogPage: ModelCatalogPage{Items: []ModelCatalogCandidate{}, Page: page, PageSize: pageSize}}
	if query == "" && page == 1 {
		result.Directory = &studentCatalogDirectory{Models: []studentCatalogDirectoryModel{}}
	}
	grants, err := s.studentAllowedProjects(ctx, studentID)
	if err != nil {
		return StudentCatalogPage{}, err
	}
	rows, err := s.publishedModels().
		Order(ent.Asc(entmodel.FieldModelID)).
		All(ctx)
	if err != nil {
		return StudentCatalogPage{}, domain.WrapError(domain.CodeDependencyUnavailable, "list enabled models", err)
	}
	matches := slices.DeleteFunc(rows, func(row *ent.Model) bool {
		return !modelMatchesStudentQuery(row, query)
	})
	views, err := s.readModelListingViews(ctx, matches)
	if err != nil {
		return StudentCatalogPage{}, err
	}
	models := make([]ModelView, 0, len(views))
	for _, view := range views {
		setAllowedProjects(&view, grants)
		if modelListingIncludes(view) {
			models = append(models, view)
			if result.Directory != nil {
				result.Directory.Models = append(result.Directory.Models, studentDirectoryModel(view))
			}
		} else if result.Directory != nil && len(*view.AllowedProjects) > 0 {
			result.Directory.UnavailableGrants = append(result.Directory.UnavailableGrants, studentDirectoryModel(view))
		}
	}
	result.Total = len(models)
	// The validated bounds keep this multiplication below 500,000.
	start := (page - 1) * pageSize
	if start >= result.Total {
		return result, nil
	}
	entries := models[start : start+min(pageSize, result.Total-start)]
	ids := make([]uuid.UUID, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.SchoolModelID)
	}
	bindings, err := s.db.ModelBinding.Query().
		Where(modelbinding.ModelIDIn(ids...), modelbinding.StatusEQ(modelbinding.StatusActive)).
		WithProvider().
		Order(ent.Asc(modelbinding.FieldPriority), ent.Asc(modelbinding.FieldID)).
		All(ctx)
	if err != nil {
		return StudentCatalogPage{}, domain.WrapError(domain.CodeDependencyUnavailable, "query model bindings", err)
	}
	primary := make(map[uuid.UUID]*ent.ModelBinding, len(entries))
	for _, binding := range bindings {
		if primary[binding.ModelID] == nil {
			primary[binding.ModelID] = binding
		}
	}
	for _, view := range entries {
		setStudentModelPrimaryBinding(&view, primary[view.SchoolModelID])
		result.Items = append(result.Items, modelCatalogCandidateFromPlatformModel(view))
	}
	return result, nil
}

func setAllowedProjects(view *ModelView, grants map[uuid.UUID][]AllowedProject) {
	projects := grants[view.SchoolModelID]
	if projects == nil {
		projects = []AllowedProject{}
	}
	view.AllowedProjects = &projects
}

func (s *Service) AddStudentModel(ctx context.Context, studentID uuid.UUID, publicModelID string) (ModelView, error) {
	modelID, err := normalizeSingleModelID(publicModelID)
	if err != nil {
		return ModelView{}, err
	}
	row, err := s.db.Model.Query().Where(entmodel.ModelIDEQ(modelID)).Only(ctx)
	if ent.IsNotFound(err) {
		return ModelView{}, domain.NewError(domain.CodeNotFound, "model not found in platform catalog")
	}
	if err != nil {
		return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query model", err)
	}
	if issue := studentModelPublicationIssue(row); issue != "" {
		return ModelView{}, domain.NewError(domain.CodeValidation, issue)
	}
	view, err := s.enrichStudentModelView(ctx, modelView(row), row.ID)
	if err != nil {
		return ModelView{}, err
	}
	if !view.RouteReady {
		return ModelView{}, domain.NewError(domain.CodeValidation, "model has no usable route")
	}
	exists, err := studentHasModelInLibrary(ctx, s.db, studentID, row.ID)
	if err != nil {
		return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "query student model library", err)
	}
	if !exists {
		if _, err := s.db.StudentModelLibrary.Create().
			SetUserID(studentID).
			SetModelID(row.ID).
			Save(ctx); err != nil && !ent.IsConstraintError(err) {
			return ModelView{}, domain.WrapError(domain.CodeDependencyUnavailable, "add student model", err)
		}
	}
	return view, nil
}

func (s *Service) RemoveStudentModel(ctx context.Context, studentID uuid.UUID, publicModelID string) error {
	modelID, err := normalizeSingleModelID(publicModelID)
	if err != nil {
		return err
	}
	row, err := s.db.Model.Query().Where(entmodel.ModelIDEQ(modelID)).Only(ctx)
	if ent.IsNotFound(err) {
		return domain.NewError(domain.CodeNotFound, "model not found")
	}
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "query model", err)
	}
	deleted, err := s.db.StudentModelLibrary.Delete().
		Where(
			studentmodellibrary.UserIDEQ(studentID),
			studentmodellibrary.ModelIDEQ(row.ID),
		).
		Exec(ctx)
	if err != nil {
		return domain.WrapError(domain.CodeDependencyUnavailable, "remove student model", err)
	}
	if deleted == 0 {
		return domain.NewError(domain.CodeNotFound, "model is not in your library")
	}
	return nil
}

func studentHasModelInLibrary(ctx context.Context, client *ent.Client, studentID, platformModelID uuid.UUID) (bool, error) {
	return client.StudentModelLibrary.Query().
		Where(
			studentmodellibrary.UserIDEQ(studentID),
			studentmodellibrary.ModelIDEQ(platformModelID),
		).
		Exist(ctx)
}
