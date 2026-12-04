import { describe, expect, it, vi } from 'vitest'
import type { RouteRecordRaw } from 'vue-router'
import router, { routes } from './index'

const auth = vi.hoisted(() => ({
  isAuthenticated: true, identity: 'student', bootstrap: vi.fn().mockResolvedValue(undefined), canAccess: vi.fn().mockReturnValue(true),
}))
vi.mock('../store/auth', () => ({ useAuthStore: () => auth }))

function namedRouteNames(records: RouteRecordRaw[]): string[] {
  return records.flatMap(route => [
    ...(route.name ? [String(route.name)] : []),
    ...('children' in route && route.children ? namedRouteNames(route.children) : []),
  ])
}

describe('console router', () => {
  it('keeps every named route unique and resolves both project management pages', () => {
    const names = namedRouteNames(routes)

    expect(new Set(names).size).toBe(names.length)
    expect(router.resolve('/mentor/projects').matched.at(-1)?.name).toBe('mentor-projects')
    expect(router.resolve('/teacher/projects').matched.at(-1)?.name).toBe('teacher-projects')
  })

  it('uses route metadata for localized workspace titles', () => {
    expect(router.resolve('/mentor/projects').meta.title).toBe('项目管理')
    expect(router.resolve('/mentor/reviews').meta.title).toBe('申请与密钥')
    expect(router.resolve('/teacher/projects').meta.title).toBe('项目管理')
  })

  it('registers student usage as a teacher workspace route', () => {
    const route = router.resolve('/teacher/student-usage')
    expect(route.name).toBe('teacher-student-usage')
    expect(route.meta).toMatchObject({ title: '学生用量', role: 'teacher' })
  })

  it('丢弃模型广场旧 key 参数，保留其他导航参数', async () => {
    await router.push('/student/models?key=legacy-key-id&from=bookmarks')
    expect(router.currentRoute.value.fullPath).toBe('/student/models?from=bookmarks')
  })

  it('未登录的旧模型链接也不会把 key 参数传给登录页', async () => {
    auth.isAuthenticated = false
    try {
      await router.push('/student/models?key=legacy-key-id')
      expect(router.currentRoute.value.path).toBe('/login')
      expect(router.currentRoute.value.query.redirect).toBe('/student/models')
    } finally {
      auth.isAuthenticated = true
    }
  })
})
