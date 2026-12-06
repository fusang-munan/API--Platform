import { get, post, request } from './client'
import { currentCatalogModel } from './modelAvailability'
import type {
  ApiKey, BeichenStudentOffers, KeyUsage, ModelCatalogCandidate, ModelCatalogPage, Organization, StudentProject,
  StudentProjectUsage, StudentUsage, StudentUsageMetrics, SubmitApiKey,
} from './types'

export type StudentAllowedProject = { id: string; name: string; organization_id: string }
type StudentReviewMentor = { id: string; name: string; is_self?: boolean }
export type StudentApplicationProject = StudentProject & {
  can_apply: boolean
  apply_blocked_reason?: string
  mentors: StudentReviewMentor[]
}
export type StudentModelCandidate = ModelCatalogCandidate & {
  school_model_id?: string
  allowed_projects?: StudentAllowedProject[]
  addable?: boolean
  raw_entry: ModelCatalogCandidate['raw_entry'] & {
    addable?: boolean
    credits_per_call?: string
    student_offers?: BeichenStudentOffers
  }
}
export type StudentModelCatalogPage = Omit<ModelCatalogPage, 'items'> & {
  items: StudentModelCandidate[]
  directory?: { models: StudentModelCandidate[]; unavailable_grants?: StudentModelCandidate[] }
}
function currentKeyModels<T extends StudentKey>(key: T): T {
  return {
    ...key,
    models: (key.models ?? []).filter(model => model.addable !== false).map(model =>
      model.addable && !model.student_offers && model.addable_protocols
        ? { ...model, available_protocols: model.addable_protocols } : model),
  }
}
export type StudentKey = Omit<ApiKey, 'api_key'> & {
  type: 'key'
  review_mentor: StudentReviewMentor | null
  allowed_actions: string[]
}
export type StudentKeyConnection = StudentKey & {
  api_key?: string | null
  connection: {
    can_view_key: boolean
    can_regenerate: boolean
    credential_unavailable_reason?: string
  }
}
export type StudentModelApplicationStatus = 'pending_mentor' | 'approved' | 'rejected' | 'withdrawn'
export type StudentModelApplication = {
  id: string
  type: 'model'
  project: StudentAllowedProject
  student_id?: string
  mentor: StudentReviewMentor
  school_model_id: string
  model_id: string
  display_name: string
  status: StudentModelApplicationStatus
  request_note: string | null
  decision_note: string | null
  reviewed_by?: string | null
  reviewed_role?: 'mentor' | 'teacher'
  reviewed_at: string | null
  created_at: string
  updated_at: string
  needs_reassignment: boolean
  approval_blocked_reason?: string
  allowed_actions: string[]
}
type SubmitStudentModelApplication = {
  project_id: string
  mentor_id: string
  school_model_id: string
  note?: string
}

// A frontend rollout can receive either version of the student usage response.
export type StudentUsageFields = Partial<StudentUsageMetrics> & {
  pending_review?: boolean
}
export type StudentModelUsageFields = StudentUsageFields & { credits: string; calls?: number }
export type StudentModelUsage = StudentModelUsageFields & { id: string; name: string }
type StudentUsageBalance = StudentUsageFields & { calls?: number; in_flight_credits?: string }
export type StudentKeyUsage = Omit<KeyUsage, 'models'> & StudentUsageBalance & {
  available_effective?: string
  project_member_available?: string
  pending_calls?: number
  models: StudentModelUsage[]
}
export type StudentProjectUsageRow = Omit<StudentProjectUsage, 'keys'> & StudentUsageBalance & {
  keys: StudentKeyUsage[]
}
export type StudentUsageSnapshot = Omit<StudentUsage, 'projects'> & {
  projects: StudentProjectUsageRow[]
  models?: StudentModelUsage[] | null
  totals?: (StudentModelUsageFields & { calls: number }) | null
}

export type StudentRecentRange = 'today' | 'month' | 'all'
export type StudentRecentCall = {
  id: string
  request_id: string
  model_id: string
  model_name: string
  project_name: string
  input_tokens: number | null
  output_tokens: number | null
  cache_read_tokens: number | null
  cache_write_tokens: number | null
  credits: string | null
  status: string
  billing_state: string
  created_at: string
  tokens: { input: string | null; output: string | null; cache_read: string | null; cache_write: string | null; total: string | null }
}
type StudentRecentPage = {
  items: StudentRecentCall[]
  next_cursor: string | null
  range?: StudentRecentRange
  range_start?: string | null
  range_end?: string | null
}

export type StudentCallReceipt = {
  request_id: string
  model_id: string
  model_name: string
  created_at: string
  channel: string
  billing_state: string
  base_credits: string | null
  base_source: string | null
  school_multiplier: string | null
  charged_credits: string | null
  pending_credits: string | null
  settlement_state: string
  settlement_source: string | null
  reason_code: string | null
  recheck_state: string
  actual_cost: string | null
  amount_source?: string | null
  receipt_applied: boolean | null
  usage_state?: string
  usage_reason: string | null
  input_tokens: string | null
  output_tokens: string | null
  cache_read_tokens: string | null
  cache_write_tokens: string | null
  total_tokens: string | null
}

export const studentAPI = {
  organizations: (signal?: AbortSignal) => request<Organization[]>('/api/v1/student/organizations', { signal }),
  projects: (org: string, signal?: AbortSignal, purpose?: 'model') =>
    request<StudentApplicationProject[]>(`/api/v1/student/organizations/${encodeURIComponent(org)}/projects${purpose ? '?purpose=model' : ''}`, { signal }),
  modelCatalog: async (query = '', page = 1, pageSize = 20, signal?: AbortSignal) => {
    const response = await request<StudentModelCatalogPage>(`/api/v1/student/model-catalog?${new URLSearchParams({ q: query, page: String(page), page_size: String(pageSize) })}`, { signal })
    if (!Array.isArray(response.directory?.models)) return response
    // Older backends can include unpriced and historical models in the plaza.
    return { ...response, directory: { ...response.directory, models: response.directory.models.filter(currentCatalogModel) } }
  },
  modelApplications: (limit: number, before?: string, signal?: AbortSignal) => {
    const query = new URLSearchParams({ limit: String(limit) })
    if (before) query.set('before', before)
    return request<StudentModelApplication[]>(`/api/v1/student/model-applications?${query}`, { signal })
  },
  submitModelApplication: (body: SubmitStudentModelApplication) =>
    post<StudentModelApplication>('/api/v1/student/model-applications', body),
  withdrawModelApplication: (id: string, comment: string) =>
    post<void>(`/api/v1/student/model-applications/${encodeURIComponent(id)}/withdraw`, { comment }),
  usage: (month?: string) => get<StudentUsageSnapshot>(`/api/v1/student/usage${month ? `?month=${month}` : ''}`),
  recentCalls: (range: StudentRecentRange, cursor: string | null, signal: AbortSignal) => {
    const query = new URLSearchParams({ range, limit: '20' })
    if (cursor) query.set('cursor', cursor)
    return request<StudentRecentPage>(`/api/v1/student/usage/recent?${query}`, { signal })
  },
  callReceipt: (requestID: string) => get<StudentCallReceipt>(
    `/api/v1/student/usage/calls/${encodeURIComponent(requestID)}`,
  ),
  keys: (signal?: AbortSignal) => request<StudentKey[]>('/api/v1/student/api-keys', { signal }).then(rows => rows.map(currentKeyModels)),
  keyReview: (id: string, signal?: AbortSignal) =>
    request<StudentKey>(`/api/v1/student/api-keys/${encodeURIComponent(id)}/review`, { signal, cache: 'no-store' }).then(currentKeyModels),
  keyConnection: (id: string, signal?: AbortSignal) =>
    request<StudentKeyConnection>(`/api/v1/student/api-keys/${encodeURIComponent(id)}`, { signal, cache: 'no-store' }).then(currentKeyModels),
  submit: (body: SubmitApiKey) => post<StudentKey>('/api/v1/student/api-keys', body),
  claim: (id: string) => post<{ api_key: string; key_prefix: string; claimed_at: string }>(`/api/v1/student/api-keys/${id}/claim`),
  regenerate: (id: string) => post<{ api_key: string; key_prefix: string; claimed_at: string }>(`/api/v1/student/api-keys/${id}/regenerate`),
  withdraw: (id: string, reason: string) => post<{ withdrawn: boolean }>(`/api/v1/student/api-keys/${id}/withdraw`, { reason }),
}
