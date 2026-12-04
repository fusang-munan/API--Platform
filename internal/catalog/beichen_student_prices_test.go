package catalog

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestBeichenStudentPriceNormalizesMultiplierTiers(t *testing.T) {
	at := time.Now().UTC()
	end := at.Add(time.Minute)
	version, group := int64(42), json.Number("0.5")
	evidence := studentQuoteEvidence{ReadAt: at, PanelAt: &at, PanelUntil: &end, PanelCurrent: true,
		Snapshot: dispatchQuote{ConditionVersion: &version, ConditionMultiplier: &group, Terms: json.RawMessage(
			`{"billing_mode":"token","input_price":"0.000001","output_price":"0.000002","cache_read_price":0,
			   "intervals":[{"min_tokens":9,"max_tokens":19,"input_multiplier":"2.5"}]}`,
		)}}
	quote, blocker := evidence.quote("google_gemini_v1beta", "fixture")
	if blocker != "" || quote == nil || len(quote.Bands) != 3 {
		t.Fatalf("expected base pricing in multiplier tier gaps: %+v %s", quote, blocker)
	}
	wantMin, wantMax := []int64{0, 10, 20}, []int64{10, 20, -1}
	wantInput := []string{"50", "125", "50"}
	for i, band := range quote.Bands {
		max := int64(-1)
		if band.MaxInputTokens != nil {
			max = *band.MaxInputTokens
		}
		if band.MinInputTokens != wantMin[i] || max != wantMax[i] ||
			band.Rates.Input == nil || *band.Rates.Input != wantInput[i] ||
			band.Rates.CacheRead == nil || *band.Rates.CacheRead != "0" ||
			band.Rates.CacheWrite != nil || slices.Contains(band.NotApplicable, "cache_write") ||
			!slices.Contains(band.NotApplicable, "cache_write_5m") {
			t.Fatalf("tier %d: %+v", i, band)
		}
	}
}

func TestBeichenStudentPriceRejectsUnsupportedOrUnprovenTerms(t *testing.T) {
	at := time.Now().UTC()
	version, multiplier := int64(42), json.Number("1")
	for _, test := range []struct {
		name, terms, source, protocol, blocker string
	}{
		{"non token", `{"billing_mode":"per_request","per_request_price":1}`, "", "openai_responses", "billing_mode_non_token"},
		{"overlap", `{"intervals":[{"min_tokens":0,"max_tokens":100,"input_price":1,"output_price":2},
			{"min_tokens":99,"input_price":2,"output_price":3}]}`, "", "openai_responses", "tier_range_invalid"},
		{"missing output", `{"intervals":[{"min_tokens":0,"input_price":1}]}`, "", "openai_responses", "tier_missing_output"},
		{"derived", `{"input_price":1,"output_price":2}`, "derived_from_usage", "openai_responses", "derived_price_requires_review"},
		{"unsettled protocol", `{"input_price":1,"output_price":2}`, "", "openai_images", "unsupported_protocol_pricing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			evidence := studentQuoteEvidence{ReadAt: at, PanelAt: &at, PanelCurrent: true,
				Snapshot: dispatchQuote{Terms: json.RawMessage(test.terms), UpstreamSource: test.source,
					ConditionVersion: &version, ConditionMultiplier: &multiplier}}
			if quote, blocker := evidence.quote(test.protocol, "fixture"); blocker != test.blocker || quote != nil {
				t.Fatalf("unsupported price was not rejected: quote=%+v blocker=%q, want %q", quote, blocker, test.blocker)
			}
		})
	}
}
