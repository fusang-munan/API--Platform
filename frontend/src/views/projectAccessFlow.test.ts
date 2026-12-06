import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { KeyReview, ModelReview, Project, ProjectModelGrant, ProjectUsage, User } from '../api/types'
import { useAuthStore } from '../store/auth'
import { schoolMonth } from '../utils/format'
import MentorProjects from './mentor/MentorProjects.vue'
import MentorReviews from './mentor/MentorReviews.vue'
import TeacherProjects from './teacher/TeacherProjects.vue'

const created = '2026-12-01T05:00:00Z'
const organization = { id: 'org', name: '学校', status: 'active' as const }
const mentor = { id: 'mentor', name: '李导师', email: 'mentor@example.test' }
const student = { id: 'student', name: '林同学', email: 'student@example.test', role: 'student', status: 'active', created_at: created } satisfies User
const nextMentor = { id: 'next-mentor', name: '周导师', email: 'next@example.test' }
const testMentor = { id: 'test-mentor', name: 'Test Mentor', email: 'test-mentor@example.test' }
const outsideMentor = { id: 'outside-mentor', name: '另一项目导师', email: 'outside@example.test' }
const project: Project = {
  id: 'project', organization_id: organization.id, name: '实验项目', status: 'active', has_mentor: true, is_responsible: true,
  mentors: [mentor, testMentor, nextMentor, student], monthly_credit_quota: '100.000', updated_at: created,
}
const key: KeyReview = {
  id: 'key-review', type: 'key', name: '训练 Key', status: 'pending_mentor', review_mentor: mentor, allowed_actions: ['approve', 'reject'],
  route_ready: false, progress: { current: 'mentor_review', completed_steps: ['submitted'] },
  applicant: student, organization, project, models: [], requested_monthly_credits: '900.000', created_at: created, updated_at: created,
}
const model: ModelReview = {
  id: 'model-review', type: 'model', student_id: student.id, student_name: student.name, mentor, project,
  school_model_id: '018a0000-0000-7000-8000-000000000001', model_id: 'model-alpha', display_name: '模型甲',
  status: 'pending_mentor', request_note: '课程实验', decision_note: null, reviewed_at: null, reviewed_by: null,
  created_at: created, updated_at: created, needs_reassignment: false, allowed_actions: ['approve', 'reject'],
}
const baseGrants: ProjectModelGrant[] = [{
  id: 'grant-id', school_model_id: model.school_model_id, model_id: model.model_id,
  display_name: model.display_name, granted_at: created, revoked_at: null, effective: true,
}]
const pending = {
  pending: '3', in_flight_credits: '1', pending_review_credits: '2', pending_review_calls: 1, pending_review_tokens: null,
}
const baseUsage: ProjectUsage = {
  ...pending, project_id: project.id, project_name: project.name, month: '2026-12',
  quota: '100', allocated: '80', charged: '17', spendable: '80', available: '10', models: [], free_models: [],
  members: [
    { ...pending, user_id: student.id, user_name: student.name, quota: '12', credits: '2', available: '7', is_student: true,
      student_status: 'active', teacher_quota_ceiling: '25', keys: [], free_models: [] },
    { ...pending, user_id: mentor.id, user_name: mentor.name, quota: '5', credits: '1', available: '1', is_student: true,
      student_status: 'active', keys: [], free_models: [] },
  ],
}
const stubs = {
  AppDialog: {
    props: ['open', 'title'], emits: ['update:open'],
    template: '<section v-if="open" role="dialog"><h2>{{ title }}</h2><button aria-label="关闭" @click="$emit(\'update:open\', false)">关闭</button><slot /></section>',
  },
  CreditDonut: true,
}
const wrappers: VueWrapper[] = []
let grants: ProjectModelGrant[]
let usage: ProjectUsage
let keyStatus: KeyReview['status']
let modelStatus: ModelReview['status']
let writes: Array<{ path: string; body: unknown }>

const json = (data: unknown) => new Response(JSON.stringify({ data }))
const denied = (message: string) => new Response(JSON.stringify({ error: { code: 'FORBIDDEN', message } }), { status: 403 })
const noContent = () => new Response(null, { status: 204 })

async function fixture(url: string, init?: RequestInit): Promise<Response> {
  const { pathname: path, searchParams } = new URL(url, 'https://fixture.test')
  if (init?.method === 'POST' || init?.method === 'PATCH') {
    const body = JSON.parse(String(init.body))
    writes.push({ path, body })
    if (path.endsWith('/key-review/approve')) keyStatus = 'approved'
    if (path.endsWith('/model-review/approve')) modelStatus = 'approved'
    if (path.endsWith('/model-review/reject')) modelStatus = 'rejected'
    if (path.endsWith('/grant')) grants = grants.map(row => ({ ...row, revoked_at: null, effective: true }))
    if (path.endsWith('/revoke')) grants = grants.map(row => ({ ...row, revoked_at: created, effective: false }))
    return noContent()
  }
  if (path === '/api/v1/mentor/api-key-reviews') return json(keyStatus === 'pending_mentor' ? [key] : [])
  if (path === '/api/v1/mentor/api-key-reviews/key-review') return json(key)
  if (path === '/api/v1/mentor/api-keys/key-review') return json({ ...key, status: keyStatus, allowed_actions: [] })
  if (path === '/api/v1/mentor/api-keys') return json([{ ...key, name: '导师本人的 Key', status: 'active', applicant: { ...student, ...mentor }, allowed_actions: [] }])
  if (path === '/api/v1/mentor/model-reviews' || path === '/api/v1/mentor/model-reviews/model-review') {
    const item = { ...model, status: modelStatus, allowed_actions: modelStatus === 'pending_mentor' ? model.allowed_actions : [] }
    return json(path.endsWith('/model-review') ? item : [item])
  }
  if (path.endsWith('/organizations')) return json([organization])
  if (path === '/api/v1/teacher/projects') return json([project, { ...project, id: 'other', mentors: [outsideMentor] }])
  if (path.endsWith('/projects')) return json([project])
  if (path.endsWith('/project-applications') || path.endsWith('/mentor-project-applications')) return json([])
  if (path.endsWith('/project-budgets')) return json([{ ...usage, ...project }])
  if (path.endsWith('/usage')) return json({ ...usage, month: searchParams.get('month') ?? usage.month })
  if (path.endsWith('/model-grants')) return json(grants)
  if (path === '/api/v1/teacher/api-key-reviews') return json([{ ...key, allowed_actions: ['reassign'] }, {
    ...key, id: 'other-key', name: '另一项目 Key', project: { ...project, id: 'other' }, allowed_actions: ['reassign'],
  }])
  if (path === '/api/v1/teacher/api-key-reviews/key-review') return json({ ...key, allowed_actions: ['reassign'] })
  if (path === '/api/v1/teacher/model-reviews' || path === '/api/v1/teacher/model-reviews/model-review') {
    const item = { ...model, allowed_actions: ['reassign'], needs_reassignment: true, reassignment_mentors: project.mentors }
    return json(path.endsWith('/model-review') ? item : [item])
  }
  if (path === '/api/v1/teacher/projects/project/access-audits') return json([{
    id: 'audit-record', student_id: student.id, actor_user_id: 'teacher', action: 'reassigned',
    subject_type: 'model_application', subject_id: model.id, reason: '更换负责导师', mentor_id: nextMentor.id, created_at: created,
  }, {
    id: 'dual-role-audit', student_id: student.id, actor_user_id: student.id, actor_role: 'mentor', action: 'approved',
    subject_type: 'model_application', subject_id: model.id, mentor_id: student.id, created_at: created,
  }])
  if (path === '/api/v1/teacher/projects/project/legacy-model-grants') return json([])
  throw new Error(`未预期的请求 ${path}`)
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-12-03T05:00:00Z'))
  grants = structuredClone(baseGrants)
  usage = structuredClone(baseUsage)
  keyStatus = 'pending_mentor'
  modelStatus = 'pending_mentor'
  writes = []
  vi.stubGlobal('fetch', vi.fn(fixture))
})

afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

async function render(component: typeof MentorReviews, role: 'mentor' | 'teacher' = 'mentor') {
  const pinia = createPinia()
  const auth = useAuthStore(pinia)
  auth.user = role === 'mentor'
    ? { ...student, ...mentor }
    : { ...student, id: 'teacher', name: '陈老师', role: 'teacher' }
  auth.identity = role
  const wrapper = mount(component, { attachTo: document.body, global: { plugins: [pinia], stubs } })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

function button(wrapper: Pick<VueWrapper, 'findAll'>, label: string) {
  const item = wrapper.findAll('button').find(button => button.text() === label)
  if (!item) throw new Error(`找不到按钮 ${label}`)
  return item
}

describe('B1 项目申请与授权', () => {
  it('导师按项目账和导师上限审批 Key，模型授权使用单独接口和校内 ID', async () => {
    const page = await render(MentorReviews)
    expect(page.get('.queue-row').findAll('button')).toHaveLength(1)
    expect(page.get('.queue-row').text()).not.toContain('900')
    await button(page, '查看详情').trigger('click')
    await flushPromises()
    let detail = page.get('[role="dialog"]')
    const summary = detail.get('.project-quota-summary')
    expect(summary.findAll('dt').map(node => node.text())).toEqual(['项目月预算', '已分配', '可再分配', '已扣', '在途预留', '待核承诺'])
    expect(detail.text()).toContain('导师设定的上限 25')
    const input = detail.get<HTMLInputElement>('input[inputmode="decimal"]')
    expect(input.element.value).toBe('')
    await input.setValue('26')
    expect(detail.text()).toContain('导师设定的上限为 25 积分')
    await detail.get('form.review-form').trigger('submit')
    await input.setValue('23')
    expect(detail.text()).toContain('增加的额度超过项目可再分配的 10 积分')
    await detail.get('form.review-form').trigger('submit')
    await input.setValue('4.999')
    expect(detail.text()).toContain('至少需 5 积分')
    expect(writes).toEqual([])

    await input.setValue('20')
    await detail.get('form.review-form').trigger('submit')
    await flushPromises()
    expect(writes).toEqual([{ path: '/api/v1/mentor/api-key-reviews/key-review/approve', body: { monthly_credits: '20' } }])
    detail = page.get('[role="dialog"]')
    expect(detail.text()).toContain('学生可以领取')
    await button(detail, '撤销授权').trigger('click')
    await detail.get('.grant-confirm').trigger('submit')
    expect(writes).toHaveLength(1)
    await detail.get('.grant-confirm textarea').setValue('本期实验结束')
    await detail.get('.grant-confirm').trigger('submit')
    await flushPromises()
    expect(writes.at(-1)).toEqual({
      path: `/api/v1/mentor/projects/project/members/student/model-grants/${model.school_model_id}/revoke`, body: { comment: '本期实验结束' },
    })
    await button(detail, '恢复授权').trigger('click')
    await detail.get('.grant-confirm').trigger('submit')
    await flushPromises()
    expect(writes.at(-1)?.path).toBe(`/api/v1/mentor/projects/project/members/student/model-grants/${model.school_model_id}/grant`)
  })

  it('保留明确零上限，尚未入项的学生先审批 Key，关联到该学生的模型申请', async () => {
    usage.members[0].teacher_quota_ceiling = '0.000'
    const page = await render(MentorReviews)
    await button(page, '查看详情').trigger('click')
    await flushPromises()
    expect(page.text()).toContain('导师设定的上限 0')
    await page.get('[role="dialog"] input[inputmode="decimal"]').setValue('1')
    expect(button(page, '通过 Key 审批').attributes('disabled')).toBeDefined()
    await button(page, '关闭').trigger('click')
    usage.members = []
    await button(page, '查看详情').trigger('click')
    await flushPromises()
    expect(page.text()).toContain('学生取得项目成员资格后可批准模型授权')
    await button(page, '查看该学生的模型申请').trigger('click')
    await flushPromises()
    expect(button(page, '模型申请').attributes('aria-pressed')).toBe('true')
    expect(page.get<HTMLSelectElement>('.queue-selects > div:last-child select').element.value).toBe(student.id)
    expect(page.get('.queue-row').text()).toContain('模型甲')
  })

  it('模型审核尊重服务端动作和阻断原因，权限失败可读取最新，自己的 Key 无管理入口', async () => {
    const blocked = { ...model, approval_blocked_reason: 'MODEL_NOT_READY', allowed_actions: ['reject'] }
    const fetch = vi.mocked(globalThis.fetch)
    fetch.mockImplementation(async (url, init) => {
      if (String(url) === '/api/v1/mentor/model-reviews/model-review' && !init?.method) return json(blocked)
      if (String(url).endsWith('/model-review/reject')) return denied('需要有效的项目导师指派')
      return fixture(String(url), init)
    })
    const page = await render(MentorReviews)
    await button(page, '模型申请').trigger('click')
    await flushPromises()
    await button(page, '查看详情').trigger('click')
    await flushPromises()
    const detail = page.get('[role="dialog"]')
    expect(detail.text()).toContain('校内模型尚未发布或已停用')
    expect(detail.text()).not.toContain('批准模型授权')
    expect(detail.text()).not.toContain('确认改派')
    await detail.get('textarea').setValue('暂时不可用')
    await button(detail, '驳回').trigger('click')
    await flushPromises()
    expect(detail.get('[role="alert"]').text()).toContain('需要有效的项目导师指派')
    expect(button(detail, '读取最新资料').exists()).toBe(true)
    await button(detail, '关闭').trigger('click')
    await button(page, 'Key 申请').trigger('click')
    await button(page, '历史记录').trigger('click')
    await flushPromises()
    expect(page.get('.queue-row').text()).toContain('请用学生身份管理')
    expect(page.get('.queue-row').findAll('button')).toHaveLength(0)
  })

  it('导师可批准分配给自己的模型申请并在历史中回读', async () => {
    const page = await render(MentorReviews)
    await button(page, '模型申请').trigger('click')
    await flushPromises()
    await button(page, '查看详情').trigger('click')
    await flushPromises()
    const detail = page.get('[role="dialog"]')
    expect(detail.text()).toContain('李导师（你）')
    await detail.get('form.review-form').trigger('submit')
    await flushPromises()
    expect(writes).toEqual([{ path: '/api/v1/mentor/model-reviews/model-review/approve', body: { comment: '' } }])
    expect(page.text()).toContain('暂无待审核申请')
    await button(page, '历史记录').trigger('click')
    await flushPromises()
    expect(page.get('.queue-row').text()).toContain('已通过')
  })

  it('双身份导师接手本人申请后以导师身份审批，历史保留身份', async () => {
    let assignee = nextMentor
    vi.mocked(globalThis.fetch).mockImplementation(async (url, init) => {
      const path = String(url)
      if (path.endsWith('/model-review/reassign') && init?.method === 'POST') assignee = mentor
      if ((!init?.method || init.method === 'GET') && path.startsWith('/api/v1/mentor/model-reviews')) {
        const row = {
          ...model, student_id: mentor.id, student_name: mentor.name, mentor: assignee,
          status: modelStatus, allowed_actions: modelStatus !== 'pending_mentor' ? []
            : assignee === mentor ? ['reassign', 'approve', 'reject'] : ['reassign'],
          reassignment_mentors: [testMentor, nextMentor, mentor],
          ...(modelStatus === 'approved' ? { reviewed_by: mentor.id, reviewed_role: 'mentor', reviewed_at: created } : {}),
        }
        return json(path.endsWith('/model-review') ? row : [row])
      }
      return fixture(path, init)
    })
    const page = await render(MentorReviews)
    await button(page, '模型申请').trigger('click')
    await flushPromises()
    await button(page, '查看与改派').trigger('click')
    await flushPromises()
    const takeover = page.get('[role="dialog"]')
    expect(takeover.text()).toContain('本人，学生身份')
    expect(takeover.text()).not.toContain('以项目导师身份批准模型授权')
    expect(takeover.get(`option[value="${mentor.id}"]`).text()).toContain('本人，项目导师身份')
    expect(takeover.find(`option[value="${outsideMentor.id}"]`).exists()).toBe(false)
    await takeover.get('select').setValue(mentor.id)
    await takeover.get('textarea').setValue('由本人切换项目导师身份接手')
    await button(takeover, '以项目导师身份接手').trigger('click')
    await flushPromises()
    await button(page, '查看与改派').trigger('click')
    await flushPromises()
    const assigned = page.get('[role="dialog"]')
    await button(assigned, '以项目导师身份批准模型授权').trigger('click')
    await flushPromises()
    expect(writes).toEqual([
      { path: '/api/v1/mentor/model-reviews/model-review/reassign', body: { mentor_id: mentor.id, comment: '由本人切换项目导师身份接手' } },
      { path: '/api/v1/mentor/model-reviews/model-review/approve', body: { comment: '' } },
    ])
    await button(page, '历史记录').trigger('click')
    await flushPromises()
    expect(page.get('.queue-row').text()).toContain('本人以项目导师身份审批')
    await button(page, '查看详情').trigger('click')
    await flushPromises()
    expect(page.get('[role="dialog"]').text()).toContain('本人以项目导师身份审批')
  })

  it('导师给没有 Key 的成员调额，本人可查看授权，历史月份只读', async () => {
    const page = await render(MentorProjects)
    await button(page, '查看额度与授权').trigger('click')
    await flushPromises()
    const projectDialog = page.get('[role="dialog"]')
    expect(projectDialog.text()).toContain('请由其他项目导师调额或变更授权')
    expect(projectDialog.findAll('button').filter(node => node.text() === '调整月额度')).toHaveLength(1)
    await button(projectDialog, '查看模型授权').trigger('click')
    await flushPromises()
    const grantDialog = page.findAll('[role="dialog"]').at(-1)!
    expect(grantDialog.text()).toContain('李导师 · 模型授权')
    expect(grantDialog.text()).toContain('模型甲')
    expect(grantDialog.text()).not.toContain('撤销授权')
    expect(writes).toEqual([])
    await button(grantDialog, '关闭').trigger('click')
    await button(projectDialog, '调整月额度').trigger('click')
    await flushPromises()
    const quotaDialog = page.findAll('[role="dialog"]').at(-1)!
    await quotaDialog.get('input').setValue('13')
    await quotaDialog.get('form').trigger('submit')
    await flushPromises()
    expect(writes).toEqual([{
      path: '/api/v1/mentor/projects/project/members/student/monthly-credit-quota',
      body: { monthly_credits: '13', expected_monthly_credits: '12', month: schoolMonth() },
    }])
    await projectDialog.get('input[type="month"]').setValue('2026-11')
    await flushPromises()
    expect(projectDialog.text()).toContain('历史月份仅供查阅')
    expect(projectDialog.text()).not.toContain('调整月额度')
  })

  it.each(['key', 'model'] as const)('教师按项目改派 %s 申请并查看审计', async (kind) => {
    const page = await render(TeacherProjects, 'teacher')
    const row = page.get('.project-entry')
    expect(row.get('.project-entry-line').findAll('button')).toHaveLength(1)
    expect(row.get('.project-entry-actions').isVisible()).toBe(false)
    await button(row, '管理项目').trigger('click')
    await button(row, '学生申请与审计').trigger('click')
    await flushPromises()
    if (kind === 'model') {
      await button(page, '模型申请').trigger('click')
      await flushPromises()
    }
    expect(page.text()).not.toContain('另一项目 Key')
    await button(page, '查看与改派').trigger('click')
    await flushPromises()
    const detail = page.findAll('[role="dialog"]').at(-1)!
    expect(detail.text()).not.toContain('通过 Key 审批')
    expect(detail.text()).not.toContain('批准模型授权')
    expect(detail.findAll('option').map(option => option.attributes('value'))).toEqual(
      kind === 'model' ? ['', testMentor.id, nextMentor.id, student.id] : ['', testMentor.id, nextMentor.id],
    )
    expect(detail.get('select').element.value).toBe('')
    expect(button(detail, '确认改派').attributes('disabled')).toBeDefined()
    await detail.get('select').setValue(nextMentor.id)
    await detail.get('form').trigger('submit')
    expect(writes).toHaveLength(0)
    await detail.get('textarea').setValue('更换负责导师')
    await detail.get('form').trigger('submit')
    await flushPromises()
    expect(writes).toEqual([{
      path: kind === 'key' ? '/api/v1/teacher/api-key-reviews/key-review/reassign' : '/api/v1/teacher/model-reviews/model-review/reassign',
      body: { mentor_id: nextMentor.id, comment: '更换负责导师' },
    }])
    await button(page, '权限审计').trigger('click')
    await flushPromises()
    expect(page.get('.audit-list').text()).toContain('更换负责导师')
    expect(page.get('.audit-list').text()).toContain('本人以项目导师身份审批')
    await button(page, '历史授权回填').trigger('click')
    await flushPromises()
    expect(page.text()).toContain('暂无历史授权回填记录')
  })

  it('服务端允许教师兜底时仍要求审核原因', async () => {
    const unassignedKey = { ...key, review_mentor: null, allowed_actions: ['approve', 'reject'] }
    vi.mocked(globalThis.fetch).mockImplementation(async (url, init) => {
      const path = String(url)
      if (path.startsWith('/api/v1/teacher/api-key-reviews?')) return json(keyStatus === 'pending_mentor' ? [unassignedKey] : [])
      if (path === '/api/v1/teacher/api-key-reviews/key-review') return json(unassignedKey)
      return fixture(path, init)
    })
    const page = await render(TeacherProjects, 'teacher')
    await button(page, '管理项目').trigger('click')
    await button(page, '学生申请与审计').trigger('click')
    await flushPromises()
    await button(page, '查看详情').trigger('click')
    await flushPromises()
    const detail = page.findAll('[role="dialog"]').at(-1)!
    expect(detail.text()).not.toContain('接手项目导师')
    await detail.get('form').trigger('submit')
    expect(detail.get('[role="alert"]').text()).toContain('请填写审核原因')
    expect(writes).toEqual([])
    await detail.get('textarea').setValue('没有可审核的独立导师')
    await detail.get('form').trigger('submit')
    await flushPromises()
    expect(writes).toEqual([{
      path: '/api/v1/teacher/api-key-reviews/key-review/approve',
      body: { comment: '没有可审核的独立导师' },
    }])
  })

  it('列表将权限错误与空态分开并可重试', async () => {
    vi.mocked(globalThis.fetch).mockResolvedValueOnce(denied('需要启用的导师身份')).mockResolvedValueOnce(json([]))
    const page = await render(MentorReviews)
    expect(page.get('[role="alert"]').text()).toBe('需要启用的导师身份')
    expect(page.text()).not.toContain('暂无待审核申请')
    await button(page, '重新加载申请').trigger('click')
    await flushPromises()
    expect(page.text()).toContain('暂无待审核申请')
  })
})
