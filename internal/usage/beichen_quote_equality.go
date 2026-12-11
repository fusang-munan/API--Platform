package usage

import (
	"encoding/json"
	"maps"
)

// BeichenTokenQuotesEquivalent compares usable website quotes using the same
// decoded rates and interval rules as settlement.
func BeichenTokenQuotesEquivalent(left, right json.RawMessage) bool {
	a, b := decodeBeichenConditions(left), decodeBeichenConditions(right)
	if a == nil || b == nil || !a.usesTokenBilling() || !b.usesTokenBilling() ||
		a.tierBaseFallback != b.tierBaseFallback ||
		!sameBeichenTokenRates(a.beichenPanelRates, b.beichenPanelRates) ||
		!maps.EqualFunc(a.EffortMultiplier, b.EffortMultiplier, sameBeichenPrice) ||
		len(a.Intervals) != len(b.Intervals) {
		return false
	}
	bRates := make(map[tokenRange]beichenPanelRates, len(b.Intervals))
	for _, tier := range b.Intervals {
		bounds, ok := tier.tokenRange()
		if !ok {
			return false
		}
		bRates[bounds] = tier.beichenPanelRates
	}
	for _, tier := range a.Intervals {
		bounds, valid := tier.tokenRange()
		rates, found := bRates[bounds]
		if !valid || !found || !sameBeichenTokenRates(tier.beichenPanelRates, rates) {
			return false
		}
	}
	return true
}

func sameBeichenTokenRates(a, b beichenPanelRates) bool {
	// Settlement treats implicit and explicit token modes identically.
	return a.usesTokenBilling() && b.usesTokenBilling() &&
		sameBeichenPrice(a.Input, b.Input) && sameBeichenPrice(a.Output, b.Output) &&
		sameBeichenPrice(a.CacheRead, b.CacheRead) && sameBeichenPrice(a.CacheWrite, b.CacheWrite) &&
		sameBeichenPrice(a.CacheWrite1h, b.CacheWrite1h) && sameBeichenPrice(a.CacheWrite12h, b.CacheWrite12h)
}

func sameBeichenPrice(a, b *json.Number) bool {
	// A missing cache rate leaves positive or unconfirmed usage unpriced.
	// An explicit zero can settle that usage, including timed writes.
	if a == nil || b == nil {
		return a == b
	}
	left, right := beichenPriceDecimal(a), beichenPriceDecimal(b)
	if left == nil || right == nil {
		return *a == *b
	}
	return left.Cmp(right) == 0
}
