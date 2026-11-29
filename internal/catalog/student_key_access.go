package catalog

import (
	"context"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/apikey"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/organization"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/project"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/projectmember"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/studentprofile"
	"github.com/starprince1234/Nebula-api/internal/infrastructure/db/ent/user"
)

// StudentKeyAccessActive reports the same project and membership eligibility
// required by the gateway's usage transaction, without reserving quota.
func StudentKeyAccessActive(ctx context.Context, client *ent.Client, key *ent.APIKey) (bool, error) {
	if key.Status != apikey.StatusActive {
		return false, nil
	}
	return StudentProjectAccessActive(ctx, client, key.OwnerUserID, key.ProjectID)
}

func StudentProjectAccessActive(ctx context.Context, client *ent.Client, studentID, projectID uuid.UUID) (bool, error) {
	return client.Project.Query().Where(
		project.IDEQ(projectID),
		project.StatusEQ(project.StatusActive),
		project.HasOrganizationWith(organization.StatusEQ(organization.StatusActive)),
		project.HasMembershipsWith(projectmember.UserIDEQ(studentID),
			projectmember.HasUserWith(user.StatusEQ(user.StatusActive),
				user.HasStudentProfileWith(studentprofile.StatusEQ(studentprofile.StatusActive)))),
	).Exist(ctx)
}
