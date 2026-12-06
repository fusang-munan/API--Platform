import { get, patch, post } from './client'
import { accessPageQuery, type ReviewReassignment } from './projectAccess'
import type { ApiKey, Application, CallTurn, KeyReview, MemberQuotaUpdate, ModelReview, Organization, Project, ProjectModelGrant, ProjectUsage } from './types'
export const mentorAPI = {
  organizations: () => get<Organization[]>('/api/v1/mentor/organizations'),
  projects: (org: string) => get<Project[]>(`/api/v1/mentor/organizations/${org}/projects`),
  applications: () => get<Application[]>('/api/v1/mentor/project-applications'),
  apply: (project_id: string) => post<Application>('/api/v1/mentor/project-applications', { project_id }),
  reviews: () => get<KeyReview[]>('/api/v1/mentor/api-key-reviews'),
  review: (id: string) => get<KeyReview>(`/api/v1/mentor/api-key-reviews/${id}`),
  keys: () => get<KeyReview[]>('/api/v1/mentor/api-keys'),
  key: (id: string) => get<KeyReview>(`/api/v1/mentor/api-keys/${id}`),
  approve: (id: string, monthly_credits?: string, comment?: string) => post<void>(`/api/v1/mentor/api-key-reviews/${id}/approve`, { ...(monthly_credits ? { monthly_credits } : {}), ...(comment ? { comment } : {}) }),
  reject: (id: string, comment: string) => post<void>(`/api/v1/mentor/api-key-reviews/${id}/reject`, { comment }),
  activeKeys: (project: string) => get<ApiKey[]>(`/api/v1/mentor/projects/${project}/api-keys`),
  deactivate: (id: string) => post<void>(`/api/v1/mentor/api-keys/${id}/deactivate`, {}),
  activate: (id: string) => post<void>(`/api/v1/mentor/api-keys/${id}/activate`, {}),
  updateQuota: (id: string, body: MemberQuotaUpdate) => patch<void>(`/api/v1/mentor/api-keys/${id}/monthly-credit-quota`, body),
  updateMemberQuota: (project: string, user: string, body: MemberQuotaUpdate) =>
    patch<void>(`/api/v1/mentor/projects/${project}/members/${user}/monthly-credit-quota`, body),
  modelReviews: (before = '') => get<ModelReview[]>(`/api/v1/mentor/model-reviews?${accessPageQuery(before)}`),
  modelReview: (id: string) => get<ModelReview>(`/api/v1/mentor/model-reviews/${id}`),
  decideModelReview: (id: string, action: 'approve' | 'reject', comment: string) =>
    post<void>(`/api/v1/mentor/model-reviews/${id}/${action}`, { comment }),
  reassignModelReview: (id: string, body: ReviewReassignment) => post<void>(`/api/v1/mentor/model-reviews/${id}/reassign`, body),
  projectModelGrants: (project: string, user: string) =>
    get<ProjectModelGrant[]>(`/api/v1/mentor/projects/${project}/members/${user}/model-grants`),
  changeModelGrant: (project: string, user: string, model: string, action: 'grant' | 'revoke', comment: string) =>
    post<void>(`/api/v1/mentor/projects/${project}/members/${user}/model-grants/${model}/${action}`, { comment }),
  usage: (id: string, month?: string) => get<ProjectUsage>(`/api/v1/mentor/projects/${id}/usage${month ? `?month=${month}` : ''}`),
  callTurns: (query = '') => get<{ items: CallTurn[]; next_cursor?: string }>(`/api/v1/mentor/call-turns${query ? `?${query}` : ''}`),
  callTurn: (id: string) => get<CallTurn>(`/api/v1/mentor/call-turns/${id}`),
}
