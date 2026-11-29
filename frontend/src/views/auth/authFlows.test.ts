import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import App from '../../App.vue'
import router from '../../router'
import { bindSessionRefresh, token } from '../../api/client'

enableAutoUnmount(afterEach)

afterEach(() => {
  bindSessionRefresh(undefined)
  token.set(null)
  vi.unstubAllGlobals()
})

async function open(path: string) {
  const pinia = createPinia()
  const wrapper = mount(App, {
    global: {
      plugins: [pinia, router],
      stubs: { LoginPlanet: true, Transition: true, Teleport: true },
    },
  })
  await router.replace(path)
  await flushPromises()
  return wrapper
}

describe('public authentication pages', () => {
  it('opens the original teacher invitation link and submits the token only in the activation body', async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) =>
      Response.json({ data: { id: 'teacher', role: 'teacher' } }, { status: 201 }))
    vi.stubGlobal('fetch', fetchMock)
    const view = await open('/activate-teacher#token=fixture-invite')
    expect(view.text()).toContain('激活教师账号')
    expect(fetchMock).not.toHaveBeenCalled()
    await view.get('input[autocomplete="name"]').setValue('Teacher')
    for (const field of view.findAll('input[type="password"]')) await field.setValue('Fixture1234')
    await view.get('form').trigger('submit')
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [path, init] = fetchMock.mock.calls[0]
    expect(path).toBe('/api/v1/auth/teacher-invitations/activate')
    expect(JSON.parse(String(init?.body))).toEqual({ token: 'fixture-invite', name: 'Teacher', password: 'Fixture1234' })
    expect(router.currentRoute.value.fullPath).toBe('/login')
  })

  it('shows registered success and returns to login when automatic login is unavailable', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input)
      if (path.endsWith('/verification-codes')) return Response.json({ data: { verification_code: '012345' } }, { status: 202 })
      if (path.endsWith('/register/student')) return Response.json({ data: { id: 'student' } }, { status: 201 })
      if (path.endsWith('/auth/login')) {
        return Response.json({ error: { code: 'DEPENDENCY_UNAVAILABLE' } }, { status: 503 })
      }
      throw new Error('unexpected URL')
    })
    vi.stubGlobal('fetch', fetchMock)
    const view = await open('/register')
    await view.get('input[type=email]').setValue('student@example.test')
    await view.get('button[type=button]').trigger('click')
    await flushPromises()
    await view.get('input[maxlength="64"]').setValue('Student')
    for (const field of view.findAll('input[type="password"]')) await field.setValue('Fixture1234')
    await view.get('form').trigger('submit')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/login')
    expect(view.text()).toContain('注册成功，请登录')
    expect(view.text()).not.toContain('注册失败')
    expect(fetchMock.mock.calls.map(([path]) => String(path))).toEqual([
      '/api/v1/auth/verification-codes', '/api/v1/auth/register/student', '/api/v1/auth/login',
    ])
  })
})
