package catalog

import (
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/predicate"
)

// ProjectModelGrant selects models with a currently effective grant, including
// the student's current project eligibility and school publication status.
func ProjectModelGrant(studentID, projectID uuid.UUID) predicate.Model {
	return func(sel *entsql.Selector) {
		grants := entsql.Table("active_student_project_model_grants")
		sel.Where(entsql.Exists(entsql.Select(grants.C("id")).From(grants).Where(entsql.And(
			entsql.ColumnsEQ(grants.C("model_id"), sel.C("id")),
			entsql.EQ(grants.C("student_id"), studentID),
			entsql.EQ(grants.C("project_id"), projectID),
		))))
	}
}

// KeyModelGrant resolves the authenticated Key's scope in the same read.
func KeyModelGrant(keyID uuid.UUID, keyVersion int64) predicate.Model {
	return func(sel *entsql.Selector) {
		grants := entsql.Table("active_student_project_model_grants")
		keys := entsql.Table("api_keys")
		query := entsql.Select(grants.C("id")).From(grants).Join(keys).
			OnP(entsql.And(
				entsql.ColumnsEQ(grants.C("project_id"), keys.C("project_id")),
				entsql.ColumnsEQ(grants.C("student_id"), keys.C("owner_user_id")),
			))
		sel.Where(entsql.Exists(query.Where(entsql.And(
			entsql.ColumnsEQ(grants.C("model_id"), sel.C("id")),
			entsql.EQ(keys.C("id"), keyID),
			entsql.EQ(keys.C("status"), "active"),
			entsql.EQ(keys.C("key_version"), keyVersion),
		))))
	}
}
