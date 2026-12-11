package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/beichensql"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/modelbinding"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

const probeEvidenceSQL = `jsonb_build_object('checked_at',r.checked_at,
 'last_passed_at',` + BeichenVerifiedLastPassSQL + `,
 'status_code',r.status_code,'error_code',r.error_code)`

const publishedBeichenProviderSQL = `lower(btrim(p.base_url)) IN
 ('https://api.beichenapi.com','https://api.beichenapi.com/','https://api.beichenapi.com/v1','https://api.beichenapi.com/v1/')`

// Resolve the credential with the same Beichen ordering as
// FindActiveCatalogCredential. With an explicit binding only that Key can match.
const publishedProtocolRouteSQL = `(
 SELECT jsonb_build_object('credential_id',c.id,'ciphertext',encode(c.credential_ciphertext,'base64'),
  'upstream_model',k.model_id::text,'beichen',e.credential_id IS NOT NULL,
  'credential_revision',e.revision,'group_id',e.group_id,
  'catalog_error',e.catalog_error,'catalog_grace_at',e.catalog_grace_failure_at,
  'price_snapshot_at',snap.effective_at,'price_upstream_version',price.upstream_version,
  'price_multiplier_version',` + beichensql.DispatchMultiplierVersionSQL + `,'price_school_version',price.school_version,
  'auth_failed',COALESCE(NOT (` + BeichenCatalogAuthReadySQL + `),false),
  'group_blocked',COALESCE(` + BeichenGroupUnavailableSQL + `,false),
  'catalog_pending',COALESCE(e.credential_id IS NOT NULL AND NOT (` + beichensql.WebsiteCatalogBeforeKeySyncSQL + `) AND
     (NOT (` + BeichenGroupAllowsRouteSQL + `) OR NOT (` + BeichenKeyListsModelSQL + `)),false),
  'website_only',e.credential_id IS NOT NULL AND k.catalog_source='website',
  'catalog_blocked',COALESCE((k.catalog_source<>'website' AND k.last_seen_at<e.evidence_since) OR e.group_status='pending',false)
     OR ` + beichenKeyOmittedModelSQL + `,
  'probe_auth_failed',COALESCE(e.credential_id IS NOT NULL AND ` + BeichenProbeAuthFailureSQL + `,false),
  'probe_blocked',COALESCE(` + BeichenProbeBlocksRouteSQL + `,false),
  'probe',CASE WHEN r.protocol IS NOT NULL THEN ` + probeEvidenceSQL + ` END,
  'fixed_price',COALESCE(` + BeichenFixedPriceSQL + `,false),'price_terms',` + BeichenRoutePriceTermsSQL + `%[5]s)
 FROM provider_model_catalog k
 JOIN provider_credentials c ON c.id=k.credential_id AND c.provider_id=k.provider_id AND c.status='active'
 JOIN providers p ON p.id=c.provider_id AND p.status='active'
 LEFT JOIN LATERAL (` + BeichenKeyEvidenceSQL + ` WHERE c.id=k.credential_id AND ` + publishedBeichenProviderSQL + `) e ON true
 LEFT JOIN LATERAL (
   SELECT r.* FROM upstream_probes r
   WHERE ` + BeichenCurrentCatalogProbeSQL + ` AND r.protocol=%[3]s
   ORDER BY r.checked_at DESC,r.model LIMIT 1
 ) r ON true
 ` + BeichenRoutePriceJoinsSQL + `
 WHERE k.provider_id=%[1]s AND (%[2]s IS NULL OR c.id=%[2]s) AND k.status='active'
  AND lower(btrim(k.model_id::text))=lower(btrim(%[4]s))
 ORDER BY c.id LIMIT 1
) AS route_evidence`

type bindingRouteEvidence struct {
	CredentialID           uuid.UUID       `json:"credential_id"`
	Ciphertext             []byte          `json:"ciphertext"`
	UpstreamModel          string          `json:"upstream_model"`
	CredentialRevision     time.Time       `json:"credential_revision"`
	GroupID                *int64          `json:"group_id"`
	CatalogError           string          `json:"catalog_error"`
	CatalogGraceAt         *time.Time      `json:"catalog_grace_at"`
	PriceSnapshotAt        *time.Time      `json:"price_snapshot_at"`
	PriceUpstreamVersion   *int64          `json:"price_upstream_version"`
	PriceMultiplierVersion *int64          `json:"price_multiplier_version"`
	PriceSchoolVersion     *int64          `json:"price_school_version"`
	Beichen                bool            `json:"beichen"`
	AuthFailed             bool            `json:"auth_failed"`
	GroupBlocked           bool            `json:"group_blocked"`
	CatalogPending         bool            `json:"catalog_pending"`
	WebsiteOnly            bool            `json:"website_only"`
	CatalogBlocked         bool            `json:"catalog_blocked"`
	ProbeBlocked           bool            `json:"probe_blocked"`
	ProbeAuthFailed        bool            `json:"probe_auth_failed"`
	Probe                  *ProbeEvidence  `json:"probe"`
	LatestProbe            *ProbeEvidence  `json:"-"`
	FixedPrice             bool            `json:"fixed_price"`
	PriceTerms             json.RawMessage `json:"price_terms"`

	StudentPrice *studentQuoteEvidence `json:"student_price"`
}

// ModelRoute is the stored qualification for a single binding.
type ModelRoute struct {
	ModelID                uuid.UUID
	CredentialID           uuid.UUID
	ProviderID             uuid.UUID
	RouteRef               string
	PriceModel             string
	CredentialRevision     time.Time
	GroupID                *int64
	PriceSnapshotAt        *time.Time
	PriceUpstreamVersion   *int64
	PriceMultiplierVersion *int64
	PriceSchoolVersion     *int64
	ProbeGrace             bool
	credential             string
	option                 ProtocolCapability
}

func (r ModelRoute) DispatchCredential() string {
	if !r.option.canDispatch() {
		return ""
	}
	return r.credential
}

func (r ModelRoute) MatchesBinding(binding *ent.ModelBinding) bool {
	return r.option.Protocol == string(binding.Adapter) &&
		strings.EqualFold(r.option.upstream, strings.TrimSpace(binding.UpstreamModelName)) &&
		(binding.CredentialID == nil || r.CredentialID == *binding.CredentialID)
}

func (e bindingRouteEvidence) access(modelID uuid.UUID, adapter, credential string) ModelRoute {
	option := protocolCapability(adapter, e.UpstreamModel, credential != "", e.Probe)
	option.catalogPending = e.CatalogPending
	option.websiteOnly = e.WebsiteOnly
	option.beichen = e.Beichen
	option.credentialID = e.CredentialID
	option.ProbeGrace = e.Beichen && !e.ProbeBlocked && beichenPriorPass(e.LatestProbe)
	switch {
	case e.GroupBlocked:
		option.blockState, option.blockReason = "channel_unavailable", "渠道目录未列出该模型，或渠道分组权限已失效。"
	case e.AuthFailed:
		option.blockState, option.blockReason = "probe_failed", "渠道 Key 未通过上游认证。"
	case e.ProbeBlocked:
		option.blockState = "probe_failed"
		_, option.blockReason = availabilityProbeFailure(*e.Probe)
	case credential == "":
		option.blockState, option.blockReason = AvailabilityMaintenance, "学校服务无法读取渠道 Key。"
	case e.CatalogError != "" && e.CatalogGraceAt == nil:
		option.blockState, option.blockReason = AvailabilityUnverified, catalogPendingReason
	case e.CatalogPending:
		option.blockState, option.blockReason = AvailabilityUnverified, catalogPendingReason
	case e.CatalogBlocked:
		option.blockState, option.blockReason = AvailabilityUnverified, catalogPendingReason
	case option.ProbeState == probeFailed && !recentlyProvenAvailable([]ProtocolCapability{option}, time.Now()):
		// Keep the probe diagnostic when a failing route also lacks a price.
	case e.Beichen && !e.FixedPrice:
		if _, reason := usage.BeichenPanelQuoteBlocker(e.PriceTerms); reason != "" {
			option.blockState, option.blockReason = "price_missing", reason
		}
	}
	priceModel := ""
	if e.Beichen {
		priceModel = e.UpstreamModel
	}
	return ModelRoute{ModelID: modelID, CredentialID: e.CredentialID, PriceModel: priceModel,
		CredentialRevision: e.CredentialRevision, GroupID: e.GroupID, PriceSnapshotAt: e.PriceSnapshotAt,
		PriceUpstreamVersion: e.PriceUpstreamVersion, PriceMultiplierVersion: e.PriceMultiplierVersion,
		PriceSchoolVersion: e.PriceSchoolVersion, ProbeGrace: option.ProbeGrace,
		credential: credential, option: option}
}

// LoadModelRoutes reads the same evidence for the student catalog, grant
// transaction, teacher guard and actual gateway dispatch.
func LoadModelRoutes(ctx context.Context, client *ent.Client, modelIDs []uuid.UUID, manager *security.Manager) (map[uuid.UUID]ModelRoute, error) {
	return loadModelRoutes(ctx, client, modelIDs, manager, false)
}

func LoadModelRoutesWithStudentOffers(ctx context.Context, client *ent.Client, modelIDs []uuid.UUID, manager *security.Manager) (map[uuid.UUID]ModelRoute, error) {
	return loadModelRoutes(ctx, client, modelIDs, manager, true)
}

func loadModelRoutes(ctx context.Context, client *ent.Client, modelIDs []uuid.UUID, manager *security.Manager, includeStudentPrice bool) (map[uuid.UUID]ModelRoute, error) {
	result := make(map[uuid.UUID]ModelRoute)
	if len(modelIDs) == 0 {
		return result, nil
	}
	var rows []struct {
		BindingID     uuid.UUID `sql:"id"`
		ModelID       uuid.UUID `sql:"model_id"`
		ProviderID    uuid.UUID `sql:"provider_id"`
		Adapter       string
		Priority      int
		UpdatedAt     time.Time `sql:"updated_at"`
		RouteEvidence []byte    `sql:"route_evidence"`
	}
	fields := []string{modelbinding.FieldID, modelbinding.FieldModelID, modelbinding.FieldProviderID, modelbinding.FieldAdapter}
	if includeStudentPrice {
		fields = append(fields, modelbinding.FieldPriority, modelbinding.FieldUpdatedAt)
	}
	err := client.ModelBinding.Query().Where(
		modelbinding.ModelIDIn(modelIDs...),
		modelbinding.StatusEQ(modelbinding.StatusActive),
	).Select(fields...).
		Aggregate(func(s *entsql.Selector) string {
			quoteSQL := ""
			if includeStudentPrice {
				quoteSQL = fmt.Sprintf(publishedStudentQuoteSQL, `EXISTS (
					SELECT FROM models WHERE id=`+s.C(modelbinding.FieldModelID)+`
					AND status='active' AND credit_multiplier_milli>0
				)`)
			}
			return fmt.Sprintf(publishedProtocolRouteSQL, s.C(modelbinding.FieldProviderID), s.C(modelbinding.FieldCredentialID),
				s.C(modelbinding.FieldAdapter), s.C(modelbinding.FieldUpstreamModelName), quoteSQL)
		}).Scan(ctx, &rows)
	if err != nil {
		return nil, err
	}
	credentials := make(map[uuid.UUID]string)
	for _, row := range rows {
		if len(row.RouteEvidence) == 0 {
			continue
		}
		var route bindingRouteEvidence
		if err := json.Unmarshal(row.RouteEvidence, &route); err != nil {
			return nil, err
		}
		qualified := route.access(row.ModelID, row.Adapter, route.readCredential(credentials, manager))
		qualified.ProviderID = row.ProviderID
		if route.StudentPrice != nil {
			offer := route.studentOffer(qualified.option, row.BindingID, row.Priority, row.UpdatedAt)
			qualified.option.studentOffer = offer
			qualified.option.providerID = row.ProviderID
			qualified.RouteRef = offer.RouteRef
		}
		result[row.BindingID] = qualified
	}
	return result, nil
}

func LoadPublishedProtocols(ctx context.Context, client *ent.Client, modelIDs []uuid.UUID, manager *security.Manager) (map[uuid.UUID][]ProtocolCapability, error) {
	return loadPublishedProtocols(ctx, client, modelIDs, manager, false)
}

// LoadPublishedProtocolsWithStudentOffers adds display quotes to the route
// evidence used by student read endpoints.
func LoadPublishedProtocolsWithStudentOffers(ctx context.Context, client *ent.Client, modelIDs []uuid.UUID, manager *security.Manager) (map[uuid.UUID][]ProtocolCapability, error) {
	return loadPublishedProtocols(ctx, client, modelIDs, manager, true)
}

func loadPublishedProtocols(ctx context.Context, client *ent.Client, modelIDs []uuid.UUID, manager *security.Manager, includeStudentPrice bool) (map[uuid.UUID][]ProtocolCapability, error) {
	routes, err := loadModelRoutes(ctx, client, modelIDs, manager, includeStudentPrice)
	if err != nil {
		return nil, err
	}
	result := make(map[uuid.UUID][]ProtocolCapability)
	for _, route := range routes {
		result[route.ModelID] = append(result[route.ModelID], route.option)
	}
	return result, nil
}

func (e bindingRouteEvidence) readCredential(credentials map[uuid.UUID]string, manager *security.Manager) string {
	credential, checked := credentials[e.CredentialID]
	if !checked {
		if manager != nil {
			clear, err := manager.DecryptCredential(e.Ciphertext)
			if err == nil && strings.TrimSpace(clear) != "" {
				credential = clear
			}
		}
		credentials[e.CredentialID] = credential
	}
	return credential
}
