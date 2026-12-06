package controlplane

import (
	"errors"
	"testing"

	"github.com/starprince1234/Nebula-api/internal/catalog"
)

func TestResolveQuoteProviderIDMarksReadFailureUnknown(t *testing.T) {
	view := ModelView{ModelAvailability: &catalog.ModelAvailability{StudentOffers: &catalog.StudentOffers{
		Quotes: []catalog.StudentQuote{{Protocol: "openai_compatible", RouteRef: "route-a"}},
	}}}
	if got := resolveQuoteProviderID(view, nil, nil, errors.New("route read failed")); got != quoteProviderUnknown {
		t.Fatalf("failed route read returned %q, want %q", got, quoteProviderUnknown)
	}
	if got := resolveQuoteProviderID(view, nil, nil, nil); got != quoteProviderUnknown {
		t.Fatalf("unmatched route returned %q, want %q", got, quoteProviderUnknown)
	}
}
