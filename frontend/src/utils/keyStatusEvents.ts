import type { ApiKey, ApiKeyStatus } from '../api/types'

export type ApiKeyStatusEvent = {
  api_key_id: string
  status: ApiKeyStatus | 'withdrawn'
  action?: string
}

const apiKeyStatuses = new Set<string>([
  'pending_mentor',
  'pending_teacher',
  'approved',
  'active',
  'rejected',
  'inactive',
  'withdrawn',
])

export function parseApiKeyStatusEvent(value: unknown): ApiKeyStatusEvent | null {
  if (!value || typeof value !== 'object') return null
  const event = value as Record<string, unknown>
  if (typeof event.api_key_id !== 'string' || typeof event.status !== 'string') return null
  if (!apiKeyStatuses.has(event.status)) return null
  return {
    api_key_id: event.api_key_id,
    status: event.status as ApiKeyStatusEvent['status'],
    action: typeof event.action === 'string' ? event.action : undefined,
  }
}

export function changedApiKeyID(keys: ApiKey[], value: unknown): string | null {
  const event = parseApiKeyStatusEvent(value)
  if (!event) return null
  const current = keys.find(key => key.id === event.api_key_id)
  if (!current) return null
  return event.status === 'withdrawn'
    ? current.progress?.current !== 'withdrawn' ? current.id : null
    : current.status !== event.status ? current.id : null
}
