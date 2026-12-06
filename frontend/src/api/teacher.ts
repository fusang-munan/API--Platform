import { del, get, page, patch, post, request } from './client'
import type { BeichenModelAlias, BeichenModelAliasUpdate, BeichenRebindPlan } from './types'
import type { BeichenWebsiteKeyInventory } from './types'
import { accessPageQuery, type ReviewReassignment } from './projectAccess'
import type { KeyReview, LegacyProjectModelGrant, ModelReview, ProjectAccessAudit, TeacherMemberQuotaUpdate } from './types'
import type { BeichenAccount, BeichenAccountLogin, BeichenBatchEnableResult, BeichenCapabilities, BeichenCrawlSummary, BeichenImport, BeichenModelPriceResult, BeichenModelPriceUpdate, BeichenModelUsage, BeichenOverview, BeichenPriceUpdate, BeichenProbeRun, BeichenProbes, BeichenReceiptPage, BeichenReconcile, BeichenUsageRange } from './types'
import type { Application, Binding, BindingCreate, BindingRouteProbeEndpoint, BindingRouteProbeStep, BindingUpdate, MentorCandidate, Model, ModelCatalogPage, ModelCreate, ModelUpdate, Organization, OrganizationCreate, OrganizationUpdate, ProbeEndpoint, ProbeResponse, Project, ProjectBudget, ProjectBudgetUpdate, ProjectCreate, ProjectUpdate, Provider, ProviderCatalogSyncView, ProviderCreate, ProviderCredential, ProviderCredentialCreate, ProviderCredentialUpdate, ProviderUpdate, ProjectUsage, StudentAccount } from './types'
interface BeichenPanelStatus { configured: boolean; group_id?: number; upstream_key_id?: number }

export const beichenSchoolChannels = ['CC1', 'G3', 'GM1', 'Gemini'] as const
export type BeichenSchoolChannel = typeof beichenSchoolChannels[number]
type CreateProviderCredential = ProviderCredentialCreate & (
  | { channel: BeichenSchoolChannel; replaces_credential_id?: never }
  | { channel?: never; replaces_credential_id?: string }
)

let modelListRequest: Promise<Model[]> | undefined

function teacherModels() {
  modelListRequest ??= get<Model[]>('/api/v1/teacher/models').finally(() => { modelListRequest = undefined })
  return modelListRequest
}

export const teacherAPI = {
  beichenPanelStatus: (provider: string, credential: string) => get<BeichenPanelStatus>(`/api/v1/teacher/providers/${provider}/beichen/access/${credential}`),
  setBeichenPanelAccess: (provider: string, credential: string, body: { enabled: boolean; group_id?: number; upstream_key_id?: number; token?: string }) =>
    patch<BeichenPanelStatus>(`/api/v1/teacher/providers/${provider}/beichen/access/${credential}`, body),
  invite: (email: string) => post<{ invited: boolean }>('/api/v1/teacher/invitations', { email }),
  students: (query = '') => get<StudentAccount[]>(`/api/v1/teacher/students${query ? `?q=${encodeURIComponent(query)}` : ''}`),
  grantMentor: (studentId: string) => post<StudentAccount>(`/api/v1/teacher/students/${studentId}/mentor-profile`),
  revokeMentor: (studentId: string) => post<StudentAccount>(`/api/v1/teacher/students/${studentId}/mentor-profile/revoke`),
  organizations: () => get<Organization[]>('/api/v1/teacher/organizations'),
  createOrganization: (body: OrganizationCreate) => post<Organization>('/api/v1/teacher/organizations', body),
  updateOrganization: (id: string, body: OrganizationUpdate) => patch<Organization>(`/api/v1/teacher/organizations/${id}`, body),
  projectMentorCandidates: (project: string, query = '', cursor = '', limit = 20) => page<MentorCandidate[]>(`/api/v1/teacher/projects/${project}/mentor-candidates?${new URLSearchParams({ q: query, ...(cursor ? { cursor } : {}), limit: String(limit) })}`),
  assignProjectMentor: (project: string, mentor: string) => post<void>(`/api/v1/teacher/projects/${project}/mentors/${mentor}`),
  removeProjectMentor: (project: string, mentor: string) => del(`/api/v1/teacher/projects/${project}/mentors/${mentor}`),
  projects: (filters: { organization_id?: string; status?: string } = {}) => { const query = new URLSearchParams(filters); return get<Project[]>(`/api/v1/teacher/projects${query.size ? `?${query}` : ''}`) },
  projectBudgets: (query = '') => page<ProjectBudget[]>(`/api/v1/teacher/project-budgets${query ? `?${query}` : ''}`),
  updateProjectBudget: (id: string, body: ProjectBudgetUpdate) => patch<ProjectBudget>(`/api/v1/teacher/project-budgets/${id}`, body),
  projectSpend: (query = '') => page<ProjectUsage[]>(`/api/v1/teacher/project-spend${query ? `?${query}` : ''}`),
  projectUsage: (id: string, month?: string) => get<ProjectUsage>(`/api/v1/teacher/projects/${id}/usage${month ? `?month=${month}` : ''}`),
  updateMemberQuota: (project: string, user: string, body: TeacherMemberQuotaUpdate) =>
    patch<void>(`/api/v1/teacher/projects/${encodeURIComponent(project)}/members/${encodeURIComponent(user)}/monthly-credit-quota`, body),
  keyReviews: (before = '') => get<KeyReview[]>(`/api/v1/teacher/api-key-reviews?${accessPageQuery(before)}`),
  keyReview: (id: string) => get<KeyReview>(`/api/v1/teacher/api-key-reviews/${id}`),
  decideKeyReview: (id: string, action: 'approve' | 'reject', comment: string, monthlyCredits?: string) =>
    post<void>(`/api/v1/teacher/api-key-reviews/${id}/${action}`, { comment, ...(monthlyCredits === undefined ? {} : { monthly_credits: monthlyCredits }) }),
  reassignKeyReview: (id: string, body: ReviewReassignment) => post<void>(`/api/v1/teacher/api-key-reviews/${id}/reassign`, body),
  modelReviews: (before = '') => get<ModelReview[]>(`/api/v1/teacher/model-reviews?${accessPageQuery(before)}`),
  modelReview: (id: string) => get<ModelReview>(`/api/v1/teacher/model-reviews/${id}`),
  decideModelReview: (id: string, action: 'approve' | 'reject', comment: string) =>
    post<void>(`/api/v1/teacher/model-reviews/${id}/${action}`, { comment }),
  reassignModelReview: (id: string, body: ReviewReassignment) => post<void>(`/api/v1/teacher/model-reviews/${id}/reassign`, body),
  projectAccessAudits: (id: string, before = '') =>
    get<ProjectAccessAudit[]>(`/api/v1/teacher/projects/${id}/access-audits?${accessPageQuery(before)}`),
  legacyProjectModelGrants: (id: string, before = '') =>
    get<LegacyProjectModelGrant[]>(`/api/v1/teacher/projects/${id}/legacy-model-grants?${accessPageQuery(before)}`),
  createProject: (body: ProjectCreate) => post<Project>('/api/v1/teacher/projects', body),
  updateProject: (id: string, body: ProjectUpdate) => patch<Project>(`/api/v1/teacher/projects/${id}`, body),
  mentorApplications: (status = 'pending') => get<Application[]>(`/api/v1/teacher/mentor-project-applications?status=${status}`),
  reviewMentor: (id: string, approve: boolean, comment?: string) => post<void>(`/api/v1/teacher/mentor-project-applications/${id}/${approve ? 'approve' : 'reject'}`, comment ? { comment } : undefined),
  providers: () => get<Provider[]>('/api/v1/teacher/providers'),
  createProvider: (body: ProviderCreate) => post<Provider>('/api/v1/teacher/providers', body),
  updateProvider: (id: string, body: ProviderUpdate) => patch<Provider>(`/api/v1/teacher/providers/${id}`, body),
  deleteProvider: (id: string) => del(`/api/v1/teacher/providers/${id}`),
  providerCredentials: (providerId: string) => get<ProviderCredential[]>(`/api/v1/teacher/providers/${providerId}/credentials`),
  createProviderCredential: (providerId: string, body: CreateProviderCredential) => post<ProviderCredential>(`/api/v1/teacher/providers/${providerId}/credentials`, body),
  updateProviderCredential: (providerId: string, credentialId: string, body: ProviderCredentialUpdate) => patch<ProviderCredential>(`/api/v1/teacher/providers/${providerId}/credentials/${credentialId}`, body),
  deleteProviderCredential: (providerId: string, credentialId: string) => del(`/api/v1/teacher/providers/${providerId}/credentials/${credentialId}`),
  resetProviderCatalog: (id: string) => post<ProviderCatalogSyncView>(`/api/v1/teacher/providers/${id}/reset-catalog`),
  beichenOverview: (id: string, day: string) => get<BeichenOverview>(`/api/v1/teacher/providers/${id}/beichen?${new URLSearchParams({ day })}`),
  beichenCapabilities: (id: string) => get<BeichenCapabilities>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/capabilities`),
  beichenProbes: (id: string) => get<BeichenProbes>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/probes`),
  requestBeichenProbes: (id: string) => post<BeichenProbeRun>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/probes`),
  beichenAccount: (id: string) => get<BeichenAccount>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/account`),
  beichenWebsiteKeys: (id: string) =>
    get<BeichenWebsiteKeyInventory>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/keys`),
  refreshBeichenWebsiteKeys: (id: string) =>
    post<BeichenWebsiteKeyInventory>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/keys/refresh`),
  loginBeichenAccount: (id: string, body: BeichenAccountLogin) =>
    post<BeichenAccount>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/account/login`, body),
  verifyBeichenAccount: (id: string) =>
    post<BeichenAccount>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/account/verify`),
  clearBeichenAccount: (id: string) =>
    del<BeichenAccount | null>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/account`),
  crawlBeichen: (id: string) =>
    post<BeichenCrawlSummary>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/crawl`),
  beichenReceipts: (id: string, day: string, cursor: string | null, signal: AbortSignal) => {
    const query = new URLSearchParams({ day })
    if (cursor) query.set('cursor', cursor)
    return request<BeichenReceiptPage>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/receipts?${query}`, { signal })
  },
  enableBeichenModel: (id: string, model: string, schoolModel?: string) =>
    post<{ model_id: string; status: 'active' }>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/models/enable`,
      { model, ...(schoolModel && schoolModel !== model ? { school_model: schoolModel } : {}) }),
  enableBeichenModelsBatch: (id: string, models: string[], upstreamModels?: Record<string, string>) =>
    post<BeichenBatchEnableResult>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/models/enable-batch`,
      { models, ...(upstreamModels && Object.keys(upstreamModels).length ? { upstream_models: upstreamModels } : {}) }),
  setBeichenModelPrice: (id: string, body: BeichenModelPriceUpdate) =>
    patch<BeichenModelPriceResult>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/models/price`, body),
  modelUsage: (range: BeichenUsageRange, providerID?: string) => {
    const query = new URLSearchParams({ range, ...(providerID ? { provider_id: providerID } : {}) })
    return get<BeichenModelUsage>(`/api/v1/teacher/model-usage?${query}`)
  },
  beichenReconciliation: (id: string, range: BeichenUsageRange,
    options?: { unmatchedScope?: 'observed' | 'comparable'; unmatchedCursor?: string; signal?: AbortSignal }) => {
    const query = new URLSearchParams({ range })
    if (options?.unmatchedScope) query.set('unmatched_scope', options.unmatchedScope)
    if (options?.unmatchedCursor) query.set('unmatched_cursor', options.unmatchedCursor)
    return request<BeichenReconcile>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/reconciliation?${query}`, { signal: options?.signal })
  },
  syncBeichen: (id: string, credentialId?: string) =>
    post<{ synced: boolean }>(`/api/v1/teacher/providers/${id}/beichen/sync`, credentialId ? { credential_id: credentialId } : undefined),
  beichenAliases: (id: string) =>
    get<BeichenModelAlias[]>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/aliases`),
  putBeichenAlias: (id: string, body: BeichenModelAliasUpdate) =>
    request<{ saved: boolean }>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/aliases`,
      { method: 'PUT', body: JSON.stringify(body) }),
  previewBeichenRebind: (id: string) =>
    post<BeichenRebindPlan>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/rebind`, { preview: true }),
  applyBeichenRebind: (id: string, token: string) =>
    post<BeichenRebindPlan>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/rebind`, { preview: false, preview_token: token }),
  rescanBeichenCatalog: (id: string, credentialId: string) =>
    post<{ synced: boolean }>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/catalog/rescan`, { credential_id: credentialId }),
  refreshBeichenKeyUsage: (id: string, body: { credential_id: string; target_multiplier?: string; expect_claude?: boolean }) =>
    post<{ synced: boolean }>(`/api/v1/teacher/providers/${encodeURIComponent(id)}/beichen/key-usage`, body),
  setBeichenPrice: (id: string, body: BeichenPriceUpdate) => patch<{ saved: boolean }>(`/api/v1/teacher/providers/${id}/beichen/price`, body),
  importBeichen: (id: string, body: BeichenImport) => post<{ imported: boolean }>(`/api/v1/teacher/providers/${id}/beichen/import`, body),
  models: teacherModels,
  createModel: (body: ModelCreate) => post<Model>('/api/v1/teacher/models', body),
  updateModel: (body: ModelUpdate) => patch<Model>('/api/v1/teacher/models/configuration', body),
  model: (modelID: string, credentialID?: string) => get<{ model: Model; bindings: Binding[] }>(`/api/v1/teacher/models/detail?${new URLSearchParams({ model_id: modelID, ...(credentialID ? { credential_id: credentialID } : {}) })}`),
  createBinding: (modelID: string, body: BindingCreate) => post<Binding>('/api/v1/teacher/model-bindings', {model_id:modelID,...body}),
  probeBindingRoute: (body: { provider_id: string; upstream_model_name: string; endpoint: BindingRouteProbeEndpoint }) => post<BindingRouteProbeStep>('/api/v1/teacher/model-binding-route-probes', body),
  updateBinding: (id: string, body: BindingUpdate) => patch<Binding>(`/api/v1/teacher/model-bindings/${id}`, body),
  providerCatalogCandidates:(providerId:string,query='',pageNumber=1,pageSize=20)=>get<ModelCatalogPage>(`/api/v1/teacher/provider-catalog-candidates?${new URLSearchParams({provider_id:providerId,q:query,page:String(pageNumber),page_size:String(pageSize)})}`),
  probeModel:(body:{provider_id?:string;base_url?:string;credential?:string;upstream_model_name:string;endpoints:ProbeEndpoint[]})=>post<ProbeResponse>('/api/v1/teacher/model-probes',body),
}
