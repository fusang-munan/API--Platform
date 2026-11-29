package catalog

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	entmodel "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/model"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
)

// MaterializeProviderModels upserts platform models from upstream catalog entries.
// When resetGovernance is true (Reset Catalog), multiplier/common/status are cleared.
// Candidate refreshes leave existing governed models and all bindings alone.
func MaterializeProviderModels(ctx context.Context, client *ent.Client, providerID uuid.UUID, entries []ProviderEntry, resetGovernance, touchBindings bool) error {
	return materializeProviderEntries(ctx, client, providerID, uuid.Nil, entries, resetGovernance, touchBindings)
}

// MaterializeCredentialModels applies one Key catalog without merging other Keys.
func MaterializeCredentialModels(ctx context.Context, client *ent.Client, providerID, credentialID uuid.UUID, entries []ProviderEntry, resetGovernance, touchBindings bool) error {
	if credentialID == uuid.Nil {
		return MaterializeProviderModels(ctx, client, providerID, entries, resetGovernance, touchBindings)
	}
	return materializeProviderEntries(ctx, client, providerID, credentialID, entries, resetGovernance, touchBindings)
}

func materializeProviderEntries(ctx context.Context, client *ent.Client, providerID, credentialID uuid.UUID, entries []ProviderEntry, resetGovernance, touchBindings bool) error {
	if resetGovernance && touchBindings {
		if err := deactivateRemovedCatalogModels(ctx, client, providerID, credentialID, entries); err != nil {
			return err
		}
	}
	candidateOnly := !touchBindings && !resetGovernance
	for _, entry := range entries {
		modelID := strings.TrimSpace(entry.ID)
		if modelID == "" || len([]rune(modelID)) > 256 {
			continue
		}
		displayName := ProviderDisplayName(entry)
		upstream := cloneRawEntry(entry.Raw)
		explicit := ParseUpstreamMetadata(upstream)
		description := strings.TrimSpace(entry.Description)
		row, queryErr := client.Model.Query().Where(entmodel.ModelIDEQ(modelID)).Only(ctx)
		if ent.IsNotFound(queryErr) {
			builder := client.Model.Create().
				SetModelID(modelID).
				SetDisplayName(displayName).
				SetUpstreamMetadata(upstream).
				SetStatus(entmodel.StatusPendingConfiguration)
			applyExplicitMetadataCreate(builder, explicit, description)
			row, queryErr = builder.Save(ctx)
			if candidateOnly && ent.IsConstraintError(queryErr) {
				if exists, err := client.Model.Query().Where(entmodel.ModelIDEQ(modelID)).Exist(ctx); err == nil && exists {
					continue
				}
			}
		} else if queryErr != nil {
			return queryErr
		} else {
			if candidateOnly && row.Status != entmodel.StatusPendingConfiguration {
				continue
			}
			update := row.Update().
				SetDisplayName(displayName).
				SetUpstreamMetadata(upstream)
			if candidateOnly {
				update.Where(entmodel.StatusEQ(entmodel.StatusPendingConfiguration))
			}
			if resetGovernance {
				update.ClearCreditMultiplierMilli().SetIsCommon(false).SetStatus(entmodel.StatusPendingConfiguration)
			}
			if row.Status == entmodel.StatusPendingConfiguration {
				applyExplicitMetadataUpdate(update, explicit, description)
			} else if description != "" {
				update.SetDescription(description)
			}
			row, queryErr = update.Save(ctx)
			if candidateOnly && ent.IsNotFound(queryErr) {
				continue
			}
		}
		if queryErr != nil {
			return queryErr
		}
		if touchBindings {
			if err := syncCredentialBindings(ctx, client, row.ID, providerID, credentialID, modelID, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func upstreamNameSet(entries []ProviderEntry) map[string]struct{} {
	activeNames := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		modelID := strings.TrimSpace(entry.ID)
		if modelID == "" {
			continue
		}
		activeNames[strings.ToLower(modelID)] = struct{}{}
	}
	return activeNames
}

// Reset retires missing routes without changing their IDs, permissions or
// accounting history. Call with the new directory snapshot in the same transaction.
func deactivateRemovedCatalogModels(ctx context.Context, client *ent.Client, providerID, credentialID uuid.UUID, entries []ProviderEntry) error {
	scope := modelbinding.ProviderIDEQ(providerID)
	if credentialID != uuid.Nil {
		scope = modelbinding.And(scope, modelbinding.Or(modelbinding.CredentialIDEQ(credentialID), modelbinding.CredentialIDIsNil()))
	}
	models, err := client.Model.Query().Where(entmodel.HasBindingsWith(scope)).
		Order(ent.Asc(entmodel.FieldID)).ForUpdate().All(ctx)
	if err != nil {
		return err
	}
	bindings, err := client.ModelBinding.Query().Where(scope).All(ctx)
	if err != nil {
		return err
	}
	activeNames := upstreamNameSet(entries)
	affected := make(map[uuid.UUID]bool)
	for _, binding := range bindings {
		name := normalizeUpstreamModelID(binding.UpstreamModelName)
		if _, ok := activeNames[name]; ok {
			continue
		}
		if credentialID != uuid.Nil && binding.CredentialID == nil {
			// A floating legacy binding can still belong to a different Key.
			_, found, err := FindActiveCatalogCredential(ctx, client, providerID, name, uuid.Nil)
			if err != nil {
				return err
			}
			if found {
				continue
			}
		}
		affected[binding.ModelID] = true
		if binding.Status == modelbinding.StatusActive {
			if err := binding.Update().SetStatus(modelbinding.StatusInactive).Exec(ctx); err != nil {
				return err
			}
		}
	}
	for _, row := range models {
		if !affected[row.ID] || row.Status == entmodel.StatusInactive {
			continue
		}
		ready, err := ModelHasActiveRoute(ctx, client, row.ID)
		if err != nil {
			return err
		}
		if !ready {
			if err := row.Update().SetStatus(entmodel.StatusInactive).Exec(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

func syncCredentialBindings(
	ctx context.Context,
	client *ent.Client,
	modelUUID uuid.UUID,
	providerID uuid.UUID,
	credentialID uuid.UUID,
	upstreamModelID string,
	entry ProviderEntry,
) error {
	if credentialID == uuid.Nil {
		return syncProviderBindings(ctx, client, modelUUID, providerID, upstreamModelID, entry)
	}
	expected := AdaptersFromUpstream(entry)
	expectedSet := make(map[modelbinding.Adapter]struct{}, len(expected))
	for _, adapter := range expected {
		expectedSet[adapter] = struct{}{}
		exists, err := client.ModelBinding.Query().Where(
			modelbinding.ModelIDEQ(modelUUID),
			modelbinding.ProviderIDEQ(providerID),
			modelbinding.AdapterEQ(adapter),
		).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			create := client.ModelBinding.Create().
				SetModelID(modelUUID).
				SetProviderID(providerID).
				SetCredentialID(credentialID).
				SetUpstreamModelName(upstreamModelID).
				SetAdapter(adapter).
				SetPriority(DefaultBindingPriority(adapter)).
				SetStatus(modelbinding.StatusActive)
			if _, err := create.Save(ctx); err != nil && !ent.IsConstraintError(err) {
				return err
			}
			continue
		}
	}
	existing, err := client.ModelBinding.Query().Where(
		modelbinding.ModelIDEQ(modelUUID),
		modelbinding.ProviderIDEQ(providerID),
		modelbinding.CredentialIDEQ(credentialID),
	).All(ctx)
	if err != nil {
		return err
	}
	return deactivateUnsupportedBindings(ctx, client, existing, expectedSet, upstreamModelID)
}

func syncProviderBindings(
	ctx context.Context,
	client *ent.Client,
	modelUUID uuid.UUID,
	providerID uuid.UUID,
	upstreamModelID string,
	entry ProviderEntry,
) error {
	expected := AdaptersFromUpstream(entry)
	expectedSet := make(map[modelbinding.Adapter]struct{}, len(expected))
	for _, adapter := range expected {
		expectedSet[adapter] = struct{}{}
		exists, err := client.ModelBinding.Query().Where(
			modelbinding.ModelIDEQ(modelUUID),
			modelbinding.ProviderIDEQ(providerID),
			modelbinding.AdapterEQ(adapter),
		).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			create := client.ModelBinding.Create().
				SetModelID(modelUUID).
				SetProviderID(providerID).
				SetUpstreamModelName(upstreamModelID).
				SetAdapter(adapter).
				SetPriority(DefaultBindingPriority(adapter)).
				SetStatus(modelbinding.StatusActive)
			if credentialID := lookupCatalogCredential(ctx, client, providerID, upstreamModelID); credentialID != nil {
				create.SetCredentialID(*credentialID)
			}
			if _, err := create.Save(ctx); err != nil && !ent.IsConstraintError(err) {
				return err
			}
			continue
		}
	}
	existing, err := client.ModelBinding.Query().Where(
		modelbinding.ModelIDEQ(modelUUID),
		modelbinding.ProviderIDEQ(providerID),
	).All(ctx)
	if err != nil {
		return err
	}
	return deactivateUnsupportedBindings(ctx, client, existing, expectedSet, upstreamModelID)
}

func deactivateUnsupportedBindings(ctx context.Context, client *ent.Client, existing []*ent.ModelBinding,
	expected map[modelbinding.Adapter]struct{}, upstreamModelID string) error {
	_, hasNativeGemini := expected[modelbinding.AdapterGoogleGeminiV1beta]
	for _, binding := range existing {
		if _, ok := expected[binding.Adapter]; ok || binding.Status != modelbinding.StatusActive ||
			!strings.EqualFold(strings.TrimSpace(binding.UpstreamModelName), upstreamModelID) {
			continue
		}
		// Native Gemini evidence adds a route alongside existing Chat/Responses.
		if hasNativeGemini && IsChatGatewayAdapter(binding.Adapter) &&
			strings.EqualFold(strings.TrimSpace(binding.UpstreamModelName), upstreamModelID) {
			continue
		}
		if err := client.ModelBinding.UpdateOne(binding).SetStatus(modelbinding.StatusInactive).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func applyExplicitMetadataCreate(builder *ent.ModelCreate, meta UpstreamMetadata, description string) {
	if description != "" {
		builder.SetDescription(description)
	}
	if meta.Category != nil {
		builder.SetCategory(*meta.Category)
	}
	if len(meta.Capabilities) > 0 {
		builder.SetCapabilities(meta.Capabilities)
	}
	if len(meta.InputModalities) > 0 {
		builder.SetInputModalities(meta.InputModalities)
	}
	if len(meta.OutputModalities) > 0 {
		builder.SetOutputModalities(meta.OutputModalities)
	}
	if meta.ContextWindow != nil {
		builder.SetContextWindow(*meta.ContextWindow)
	}
	if meta.MaxInputTokens != nil {
		builder.SetMaxInputTokens(*meta.MaxInputTokens)
	}
	if meta.MaxOutputTokens != nil {
		builder.SetMaxOutputTokens(*meta.MaxOutputTokens)
	}
}

func applyExplicitMetadataUpdate(update *ent.ModelUpdateOne, meta UpstreamMetadata, description string) {
	if description != "" {
		update.SetDescription(description)
	}
	if meta.Category != nil {
		update.SetCategory(*meta.Category)
	}
	if len(meta.Capabilities) > 0 {
		update.SetCapabilities(meta.Capabilities)
	}
	if len(meta.InputModalities) > 0 {
		update.SetInputModalities(meta.InputModalities)
	}
	if len(meta.OutputModalities) > 0 {
		update.SetOutputModalities(meta.OutputModalities)
	}
	if meta.ContextWindow != nil {
		update.SetContextWindow(*meta.ContextWindow)
	}
	if meta.MaxInputTokens != nil {
		update.SetMaxInputTokens(*meta.MaxInputTokens)
	}
	if meta.MaxOutputTokens != nil {
		update.SetMaxOutputTokens(*meta.MaxOutputTokens)
	}
}

func cloneRawEntry(raw map[string]any) map[string]any {
	if raw == nil {
		return map[string]any{}
	}
	cloned := make(map[string]any, len(raw))
	for key, value := range raw {
		cloned[key] = value
	}
	return cloned
}

func lookupCatalogCredential(ctx context.Context, client *ent.Client, providerID uuid.UUID, upstreamModelID string) *uuid.UUID {
	credentialID, found, err := FindActiveCatalogCredential(ctx, client, providerID, upstreamModelID, uuid.Nil)
	if err != nil || !found {
		return nil
	}
	return credentialID
}
