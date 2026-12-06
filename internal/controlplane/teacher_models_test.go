package controlplane

import (
	"testing"

	"github.com/starprince1234/Nebula-api/internal/catalog"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/provider"
)

func TestModelListingUsesPublishedKeyCoverageAndCurrentPrice(t *testing.T) {
	t.Parallel()
	multiplier := "1.00"
	quote := catalog.StudentQuote{Protocol: "openai_responses", PriceStatus: "quoted"}
	for _, tc := range []struct {
		name, status string
		covered      bool
		offers       *catalog.StudentOffers
		want         bool
	}{
		{name: "ordinary per-call price", status: "active", covered: true, want: true},
		{name: "draft", status: "pending_configuration", covered: true},
		{name: "catalog only", status: "active"},
		{name: "price missing", status: "active", covered: true, offers: &catalog.StudentOffers{Status: "temporarily_unavailable"}},
		{name: "other route's price", status: "active", covered: true, offers: &catalog.StudentOffers{
			Status: "stable", Quotes: []catalog.StudentQuote{{Protocol: "anthropic", PriceStatus: "quoted"}},
		}},
		{name: "qualified backup", status: "active", covered: true, offers: &catalog.StudentOffers{
			Status: "stable", Quotes: []catalog.StudentQuote{quote},
		}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := ModelView{Status: tc.status, RouteReady: true, CreditMultiplier: &multiplier,
				ModelAvailability: &catalog.ModelAvailability{StudentOffers: tc.offers}}
			if tc.covered {
				view.AddableProtocols = []string{"openai_responses"}
			}
			if got := modelListingAvailable(view); got != tc.want {
				t.Fatalf("model listing availability = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestShouldSyncProviderCatalogWhenProviderBecomesActive(t *testing.T) {
	t.Parallel()
	before := &ent.Provider{Status: provider.StatusInactive}
	after := &ent.Provider{Status: provider.StatusActive}
	if !shouldSyncProviderCatalog(before, after, ProviderInput{}) {
		t.Fatal("expected catalog sync when provider becomes active")
	}
}
