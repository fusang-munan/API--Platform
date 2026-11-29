import { afterEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { useAuthStore } from './auth'
import { authAPI } from '../api/auth'
import { APIError, bindSessionRefresh, token } from '../api/client'

vi.mock('../api/auth', () => ({
  authAPI: {
    refresh: vi.fn(),
    me: vi.fn(),
    logout: vi.fn(),
  },
}))

describe('auth store bootstrap', () => {
  afterEach(() => {
    bindSessionRefresh(undefined)
    token.set(null)
    vi.clearAllMocks()
  })

  it('shares one refresh rotation across concurrent bootstrap callers', async () => {
    setActivePinia(createPinia())
    const auth = useAuthStore()
    const user = { id: 'u1', name: 'Teacher', email: 'teacher@example.com', role: 'teacher', status: 'active', created_at: '2026-01-01T00:00:00Z' } as const
    vi.mocked(authAPI.me).mockResolvedValue({ user, identity: 'teacher', identities: ['teacher'] })
    let release!: () => void
    vi.mocked(authAPI.refresh).mockReturnValue(new Promise(resolve => {
      release = () => resolve({ access_token: 'fresh', token_type: 'Bearer', expires_in: 3600, identity: 'teacher', user })
    }))

    const first = auth.bootstrap()
    const second = auth.bootstrap()

    expect(authAPI.refresh).toHaveBeenCalledTimes(1)
    release()
    await Promise.all([first, second])
    expect(authAPI.me).toHaveBeenCalledTimes(1)
    expect(auth.identities).toEqual(['teacher'])
    expect(auth.isAuthenticated).toBe(true)
    expect(auth.ready).toBe(true)
  })

  it('keeps the workspace until the server confirms logout', async () => {
    setActivePinia(createPinia())
    const auth = useAuthStore()
    const user = { id: 'u1', name: 'Student', email: 'student@example.test', role: 'student', status: 'active', created_at: '' } as const
    vi.mocked(authAPI.refresh).mockResolvedValue({ access_token: 'fresh', token_type: 'Bearer', expires_in: 300, identity: 'student', identities: ['student'], user })
    vi.mocked(authAPI.logout).mockRejectedValueOnce(new APIError('logout unavailable', 503, 'DEPENDENCY_UNAVAILABLE')).mockResolvedValueOnce()
    await auth.bootstrap()
    await expect(auth.logout()).rejects.toMatchObject({ status: 503 })
    expect(auth.user).toEqual(user)
    expect(auth.isAuthenticated).toBe(true)
    await auth.logout()
    expect(auth.user).toBeNull()
    expect(auth.isAuthenticated).toBe(false)
  })
})
