package catalog

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/beichensql"
)

const (
	studentOfferStable      = "stable"
	studentOfferUnavailable = "temporarily_unavailable"
)

// StudentOffers is the school-wide display contract for one published model.
// Teacher route evidence is kept outside this structure.
type StudentOffers struct {
	ModelID             string         `json:"model_id"`
	Scope               string         `json:"scope"`
	Status              string         `json:"status"`
	Reason              string         `json:"reason_code,omitempty"`
	RecommendedProtocol string         `json:"recommended_protocol,omitempty"`
	Quotes              []StudentQuote `json:"quotes"`
}

type StudentQuote struct {
	Protocol     string                `json:"protocol"`
	RouteRef     string                `json:"route_ref"`
	Version      string                `json:"quote_version"`
	QuotedAt     time.Time             `json:"quoted_at"`
	EffectiveAt  time.Time             `json:"effective_at"`
	ValidUntil   *time.Time            `json:"valid_until"`
	Unit         string                `json:"unit"`
	Source       string                `json:"source"`
	PriceStatus  string                `json:"price_status"`
	ProbeGrace   bool                  `json:"probe_grace,omitempty"`
	Bands        []StudentQuoteBand    `json:"bands"`
	FollowOption *StudentQuoteFallback `json:"follow_fallback,omitempty"`
}

type StudentRouteDiagnostic struct {
	RefreshGrace
	BindingID          uuid.UUID     `json:"binding_id"`
	CredentialID       uuid.UUID     `json:"credential_id"`
	CredentialRevision time.Time     `json:"credential_revision"`
	EvidenceSince      time.Time     `json:"evidence_since"`
	GroupID            *int64        `json:"group_id"`
	Priority           int           `json:"priority"`
	Protocol           string        `json:"protocol"`
	RouteRef           string        `json:"route_ref,omitempty"`
	DispatchEligible   bool          `json:"dispatch_eligible"`
	ProbeState         string        `json:"probe_state"`
	ProbeGrace         bool          `json:"probe_grace,omitempty"`
	ProbeCheckedAt     *time.Time    `json:"probe_checked_at"`
	Stable             bool          `json:"stable"`
	Reasons            []string      `json:"reason_codes"`
	Quote              *StudentQuote `json:"quote,omitempty"`
}

// Use the dispatch snapshot's price integers, terms and multiplier versions.
// The published route query separately supplies the current identity checks.
const publishedStudentQuoteSQL = `,
  'student_price',CASE WHEN e.credential_id IS NOT NULL AND %s THEN jsonb_build_object(
    'read_at',statement_timestamp(),'credential_revision',e.revision,
    'evidence_since',e.evidence_since,'group_id',e.group_id,
    'catalog_last_success_at',` + beichenModelCatalogGraceAtSQL + `,
    'snapshot',` + beichensql.DispatchSnapshotSQL + `,
    'follow_current',COALESCE(` + BeichenFollowPriceCurrentSQL + `
      AND (version.source NOT IN ('billing','csv') OR version.effective_at>=e.evidence_since),false),
    'panel_current',COALESCE(` + BeichenPanelQuoteCurrentSQL + `,false),
    'panel_at',snap.effective_at,'panel_until',snap.expires_at,
    'fixed_at',GREATEST(version.effective_at,(SELECT effective_at FROM beichen_multiplier_versions
      WHERE id=price.multiplier_version)),
    'school_channel',EXISTS (SELECT FROM beichen_provision_channels school WHERE school.credential_id=c.id),
    'manual_at',CASE WHEN price.mode='manual' THEN COALESCE(
      (SELECT effective_at FROM beichen_price_versions WHERE id=price.school_version),
      (SELECT d.effective_at FROM beichen_model_price_defaults d
       WHERE d.provider_id=c.provider_id AND d.model=k.model_id
         AND d.effective_at<=c.created_at AND d.effective_at<=statement_timestamp()
       ORDER BY d.effective_at DESC,d.id DESC LIMIT 1)
    ) END
  ) END`

// ReadBeichenStudentOffers uses the same binding selection and evidence as
// LoadPublishedProtocols, inside the teacher overview's read snapshot.
func ReadBeichenStudentOffers(ctx context.Context, tx *sql.Tx, modelIDs []uuid.UUID, manager *security.Manager) (map[uuid.UUID][]StudentRouteDiagnostic, error) {
	result := make(map[uuid.UUID][]StudentRouteDiagnostic)
	if len(modelIDs) == 0 {
		return result, nil
	}
	offerSQL := fmt.Sprintf(publishedStudentQuoteSQL, "m.status='active' AND m.credit_multiplier_milli>0")
	evidenceSQL := fmt.Sprintf(publishedProtocolRouteSQL, "b.provider_id", "b.credential_id", "b.adapter", "b.upstream_model_name", offerSQL)
	rows, err := tx.QueryContext(ctx, `
SELECT b.id,b.model_id,b.adapter,b.priority,b.updated_at,
       m.status='active' AND COALESCE(m.credit_multiplier_milli>0,false), `+evidenceSQL+`
FROM model_bindings b
JOIN models m ON m.id=b.model_id
JOIN providers p ON p.id=b.provider_id
WHERE b.model_id=ANY($1::uuid[]) AND b.status='active' AND `+publishedBeichenProviderSQL+`
ORDER BY b.priority,b.id`, modelIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	credentials := make(map[uuid.UUID]string)
	for rows.Next() {
		var bindingID, modelID uuid.UUID
		var protocol string
		var priority int
		var revision time.Time
		var published bool
		var raw []byte
		if err := rows.Scan(&bindingID, &modelID, &protocol, &priority, &revision, &published, &raw); err != nil {
			return nil, err
		}
		item := StudentRouteDiagnostic{BindingID: bindingID, Protocol: protocol, Priority: priority, ProbeState: probeUnprobed}
		switch {
		case !published:
			item.Reasons = []string{"not_published"}
		case len(raw) == 0:
			item.Reasons = []string{"catalog_or_credential_unavailable"}
		default:
			var evidence bindingRouteEvidence
			if err := json.Unmarshal(raw, &evidence); err != nil {
				item.Reasons = []string{"catalog_or_credential_unavailable"}
				break
			}
			option := evidence.access(modelID, protocol, evidence.readCredential(credentials, manager)).option
			item = *evidence.studentOffer(option, bindingID, priority, revision)
		}
		result[modelID] = append(result[modelID], item)
	}
	return result, rows.Err()
}

func (e bindingRouteEvidence) studentOffer(option ProtocolCapability, bindingID uuid.UUID, priority int, revision time.Time) *StudentRouteDiagnostic {
	price := e.StudentPrice
	item := &StudentRouteDiagnostic{
		BindingID: bindingID, Priority: priority, Protocol: option.Protocol,
		CredentialID: e.CredentialID, CredentialRevision: price.CredentialRevision, EvidenceSince: price.EvidenceSince, GroupID: price.GroupID,
		RouteRef: studentQuoteRef("r", bindingID, option.Protocol, strings.ToLower(e.UpstreamModel), revision.UTC(),
			e.CredentialID, price.CredentialRevision.UTC(), price.EvidenceSince.UTC(), price.GroupID),
		DispatchEligible: option.canDispatchAt(price.ReadAt), ProbeState: option.ProbeState, Reasons: []string{},
		ProbeGrace: option.ProbeGrace,
	}
	if option.BindingReady {
		item.CatalogLastSuccessAt = utcPriceTime(price.CatalogLastSuccessAt)
		item.CatalogGrace = item.CatalogLastSuccessAt != nil
	}
	if e.LatestProbe != nil {
		checkedAt := e.LatestProbe.CheckedAt.UTC()
		item.ProbeCheckedAt = &checkedAt
		if item.ProbeState == probePassed && checkedAt.After(price.ReadAt) {
			item.ProbeState = "stale"
		}
	}
	switch {
	case e.GroupBlocked:
		item.Reasons = append(item.Reasons, "group_blocked")
	case e.AuthFailed:
		item.Reasons = append(item.Reasons, "credential_blocked")
	case e.ProbeAuthFailed:
		item.Reasons = append(item.Reasons, "probe_auth_rejected")
	case !option.BindingReady:
		item.Reasons = append(item.Reasons, "credential_unreadable")
	case e.CatalogPending || e.CatalogBlocked || (e.CatalogError != "" && e.CatalogGraceAt == nil):
		item.Reasons = append(item.Reasons, "catalog_unverified")
	}
	if item.ProbeState != probePassed {
		reason := "probe_" + item.ProbeState
		if item.ProbeState == probeFailed && item.DispatchEligible {
			reason = "probe_degraded"
		}
		item.Reasons = append(item.Reasons, reason)
	} else if item.ProbeGrace {
		item.Reasons = append(item.Reasons, "probe_degraded")
	}
	healthy := item.DispatchEligible && len(item.Reasons) == 0
	quote, blocker := price.quote(option.Protocol, item.RouteRef)
	if quote != nil {
		quote.ProbeGrace = item.ProbeGrace
	}
	item.Quote = quote
	if blocker != "" {
		item.Reasons = append(item.Reasons, blocker)
	}
	item.Stable = healthy && blocker == "" && !item.ProbeGrace
	return item
}

func (route StudentRouteDiagnostic) eligibleForStudentQuote() bool {
	return route.DispatchEligible && route.Quote != nil && route.Quote.PriceStatus == "quoted" &&
		(route.Stable || (route.ProbeGrace && slices.Equal(route.Reasons, []string{"probe_degraded"})))
}

func (route StudentRouteDiagnostic) quoteRank() int {
	switch {
	case route.Stable && route.eligibleForStudentQuote():
		return 3
	case route.eligibleForStudentQuote():
		return 2
	case route.DispatchEligible && route.Quote != nil && slices.Equal(route.Reasons, []string{"limited_price"}):
		return 1
	default:
		return 0
	}
}

func SummarizeBeichenStudentOffers(modelID string, routes []StudentRouteDiagnostic, defaultReason string) StudentOffers {
	view := StudentOffers{
		ModelID: modelID, Scope: "school_reference", Status: studentOfferUnavailable,
		Reason: defaultReason, Quotes: []StudentQuote{},
	}
	best := make(map[string]StudentRouteDiagnostic)
	for _, route := range routes {
		rank := route.quoteRank()
		if rank == 0 {
			reasons := route.Reasons
			if len(reasons) > 0 && reasons[0] == "probe_degraded" {
				reasons = reasons[1:]
			}
			if defaultReason == "route_unavailable" &&
				(slices.Equal(reasons, []string{"price_missing"}) || slices.Equal(reasons, []string{"price_expired"})) {
				view.Reason = "price_missing"
			}
			continue
		}
		old, seen := best[route.Protocol]
		oldRank := old.quoteRank()
		if !seen || rank > oldRank || (rank == oldRank && routeHasPriority(route, old)) {
			best[route.Protocol] = route
		}
	}
	for _, route := range best {
		view.Quotes = append(view.Quotes, *route.Quote)
	}
	slices.SortFunc(view.Quotes, func(a, b StudentQuote) int {
		if rank := cmp.Compare(best[b.Protocol].quoteRank(), best[a.Protocol].quoteRank()); rank != 0 {
			return rank
		}
		if rank := cmp.Compare(protocolFamilyRank(modelID, b.Protocol), protocolFamilyRank(modelID, a.Protocol)); rank != 0 {
			return rank
		}
		return cmp.Compare(a.Protocol, b.Protocol)
	})
	if len(view.Quotes) > 0 {
		protocol := view.Quotes[0].Protocol
		if best[protocol].eligibleForStudentQuote() {
			view.Status, view.Reason, view.RecommendedProtocol = studentOfferStable, "", protocol
		} else {
			view.Reason = "limited_price"
		}
	}
	return view
}

func routeHasPriority(a, b StudentRouteDiagnostic) bool {
	if a.Priority != b.Priority {
		return a.Priority < b.Priority
	}
	return slices.Compare(a.BindingID[:], b.BindingID[:]) < 0
}

func studentQuoteRef(prefix string, values ...any) string {
	encoded, err := json.Marshal(values)
	if err != nil {
		// The callers supply time stamps, IDs and the fixed quote schema.
		panic(err)
	}
	return fmt.Sprintf("%s_%x", prefix, sha256.Sum256(encoded))
}
