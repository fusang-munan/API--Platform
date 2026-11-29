import { afterEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { APIError, apiErrorMessage, bindSessionRefresh, networkActivity, request, token } from './client'
import { authAPI } from './auth'
import type { Role, Session } from './types'
import { useAuthStore } from '../store/auth'

describe('API client', () => {
  afterEach(() => { vi.unstubAllGlobals(); bindSessionRefresh(undefined); token.set(null); networkActivity.reads = 0; networkActivity.writes = 0 })

  it('parses structured errors', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: { code: 'MODEL_NOT_READY', message: '模型尚未就绪', details: { model_ids: ['m1'] } } }), { status: 409, headers: { 'Content-Type': 'application/json' } })))
    await expect(request('/api/v1/mentor/api-key-reviews/id/approve', { method: 'POST' })).rejects.toMatchObject({ code: 'MODEL_NOT_READY', status: 409 })
  })

  it('turns approval and validation errors into actionable Chinese messages', () => {
    expect(apiErrorMessage(new APIError('mentor already belongs to the project', 409, 'MENTOR_ALREADY_PROJECT_MEMBER'))).toBe('该导师已在项目中')
    expect(apiErrorMessage(new APIError('rejection reason is required', 400, 'REJECTION_REASON_REQUIRED'))).toBe('驳回原因不能为空，请填写具体原因')
    expect(apiErrorMessage(new APIError('request validation failed', 400, 'VALIDATION_ERROR', [{ field: 'body', reason: 'unexpected end of JSON input' }]))).toBe('body：请求内容不完整')
    expect(apiErrorMessage(new APIError('one or more models are not ready', 409, 'MODEL_NOT_READY', { model_ids: ['gpt-4.1', 'embedding-3'] }))).toContain('gpt-4.1、embedding-3')
    expect(apiErrorMessage(new APIError('json: unknown field "confirm"', 400, 'VALIDATION_ERROR', [{ field: 'body', reason: 'json: unknown field "confirm"' }]))).toContain('confirm')
    expect(apiErrorMessage(new APIError('email is already registered', 409, 'EMAIL_ALREADY_REGISTERED'))).toBe('该邮箱已注册，请直接登录')
    expect(apiErrorMessage(new APIError('dependency failure', 503, 'DEPENDENCY_UNAVAILABLE', { operation: 'api_key_approval', state_changed: false }, 'request-123'))).toBe('终审未完成，额度和申请状态均未变更。请联系管理员并提供请求编号 request-123')
  })

  it('registers with only the fields accepted by the server DTO', async () => {
    let body = ''
    vi.stubGlobal('fetch', vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => { body = String(init?.body ?? ''); return new Response(JSON.stringify({ data: {} }), { status: 201, headers: { 'Content-Type': 'application/json' } }) }))
    await authAPI.register({ name: '学生', email: 'student@example.com', password: 'a-secure-password', verification_code: '123456' })
    expect(JSON.parse(body)).toEqual({ name: '学生', email: 'student@example.com', password: 'a-secure-password', verification_code: '123456' })
  })

  it('shares one refresh request across concurrent 401 responses', async () => {
    token.set('expired')
    let refreshes = 0
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/auth/refresh')) { refreshes++; await Promise.resolve(); return new Response(JSON.stringify({ data: { access_token: 'fresh', user: {} } }), { status: 200, headers: { 'Content-Type': 'application/json' } }) }
      const auth = token.get()
      return auth === 'fresh' ? new Response(JSON.stringify({ data: { ok: true } }), { status: 200, headers: { 'Content-Type': 'application/json' } }) : new Response('{}', { status: 401, headers: { 'Content-Type': 'application/json' } })
    })
    vi.stubGlobal('fetch', fetchMock)
    await Promise.all([request<{ok:boolean}>('/api/v1/me'), request<{ok:boolean}>('/api/v1/me')])
    expect(refreshes).toBe(1)
  })

  function fixtureSession(id: string, role: Role, access: string, name = 'Fixture'): Session {
    return {
      identity: role, identities: [role], access_token: access, expires_in: 300, token_type: 'Bearer',
      user: { id, role, name, email: `${id}@example.test`, status: 'active', created_at: '' },
    }
  }

  it('updates the current user and available identities before retrying with the new token', async () => {
    setActivePinia(createPinia())
    const auth = useAuthStore()
    const first = fixtureSession('first', 'student', 'initial')
    const second = { ...fixtureSession('first', 'student', 'fresh', 'Updated'), identities: ['student', 'mentor'] }
    let refreshes = 0
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith('/auth/refresh')) {
        return Response.json({ data: ++refreshes === 1 ? first : second })
      }
      return new Headers(init?.headers).get('Authorization') === 'Bearer fresh'
        ? Response.json({ data: { ok: true } })
        : Response.json({}, { status: 401 })
    })
    vi.stubGlobal('fetch', fetchMock)
    await auth.bootstrap()
    await expect(request('/api/v1/student/usage')).resolves.toEqual({ ok: true })
    expect(auth.user?.name).toBe('Updated')
    expect(auth.identities).toEqual(['student', 'mentor'])
    expect(auth.identity).toBe('student')
  })

  it.each([
    ['another account', 'other', 'student'],
    ['another identity', 'first', 'mentor'],
  ] as const)('keeps an old write from retrying under %s', async (_, id, role) => {
    setActivePinia(createPinia())
    const auth = useAuthStore()
    let refreshes = 0
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).endsWith('/auth/refresh')) {
        return Response.json({ data: ++refreshes === 1
          ? fixtureSession('first', 'student', 'initial')
          : fixtureSession(id, role, 'other-session') })
      }
      return Response.json({}, { status: 401 })
    })
    vi.stubGlobal('fetch', fetchMock)
    await auth.bootstrap()
    const path = '/api/v1/student/api-keys'
    await expect(request(path, { method: 'POST', body: '{}' })).rejects.toMatchObject({ code: 'SESSION_CHANGED' })
    expect(fetchMock.mock.calls.filter(([url]) => url === path)).toHaveLength(1)
    expect(token.get()).toBeNull()
    expect(auth.user).toBeNull()
  })

  it.each([
    [503, 'DEPENDENCY_UNAVAILABLE'], [409, 'REFRESH_IN_PROGRESS'],
  ])('surfaces refresh HTTP %s without discarding the workspace or retrying public login', async (status, code) => {
    setActivePinia(createPinia())
    const auth = useAuthStore()
    let refreshes = 0
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input)
      if (path.endsWith('/auth/refresh')) {
        return ++refreshes === 1 ? Response.json({ data: fixtureSession('first', 'student', 'initial') })
          : Response.json({ error: { code } }, { status })
      }
      if (path.endsWith('/auth/login')) {
        return Response.json({ error: { code: 'INVALID_CREDENTIALS' } }, { status: 401 })
      }
      return Response.json({}, { status: 401 })
    })
    vi.stubGlobal('fetch', fetchMock)
    await auth.bootstrap()
    await expect(request('/api/v1/student/usage')).rejects.toMatchObject({ code })
    expect(auth.user?.id).toBe('first')
    expect(token.get()).toBe('initial')
    await expect(authAPI.login({ email: 'fixture@example.test', password: 'Fixture1234' })).rejects.toMatchObject({ code: 'INVALID_CREDENTIALS' })
    expect(refreshes).toBe(2)
  })

  it('tracks reads and always clears activity after failures', async () => {
    let release!: () => void
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(resolve => {
      release = () => resolve(new Response(JSON.stringify({ error: { code: 'FAILED', message: '失败' } }), { status: 500, headers: { 'Content-Type': 'application/json' } }))
    })))
    const pending = request('/api/v1/models')
    expect(networkActivity.reads).toBe(1)
    release()
    await expect(pending).rejects.toBeInstanceOf(APIError)
    expect(networkActivity.reads).toBe(0)
    expect(networkActivity.writes).toBe(0)
  })
})
