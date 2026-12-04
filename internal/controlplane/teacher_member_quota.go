package controlplane

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/domain"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func (s *Service) UpdateTeacherMemberQuota(ctx context.Context, teacherID, projectID, userID uuid.UUID, change usage.MemberQuotaChange) error {
	err := s.usage.UpdateStudentQuotaAsTeacher(ctx, teacherID, projectID, userID, change)
	var appErr *domain.Error
	if err != nil && !errors.As(err, &appErr) {
		return domain.WrapError(domain.CodeDependencyUnavailable, "update student monthly quota", err)
	}
	return err
}

func (s *Service) UpdateMentorMemberQuota(ctx context.Context, mentorID, projectID, userID uuid.UUID, change usage.MemberQuotaChange) error {
	return accessOperationError(s.usage.UpdateMemberQuota(ctx, mentorID, projectID, userID, change))
}
