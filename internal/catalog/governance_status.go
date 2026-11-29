package catalog

import "github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"

// ModelGovernanceConfigured reports whether a teacher already set pricing/governance.
func ModelGovernanceConfigured(row *ent.Model) bool {
	if row == nil {
		return false
	}
	return row.CreditMultiplierMilli != nil && *row.CreditMultiplierMilli > 0
}
