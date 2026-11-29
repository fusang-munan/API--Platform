import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import type { ProjectUsage, UsageSlice } from '../../api/types'
import TeacherProjectSpend from './TeacherProjectSpend.vue'

type Member = ProjectUsage['members'][number]
const noPending = { pending: '0', in_flight_credits: '0', pending_review_credits: '0', pending_review_calls: 0, pending_review_tokens: null }
const firstModel = {
  id: 'm', name: '模型甲', credits: '0.000000000000000001', calls: 3,
  beichen_actual_cost: '9007199254740992.000000000000001', beichen_unmatched_calls: 1,
}
const free: UsageSlice = { id: 'm', name: '模型甲', credits: '0.000', calls: 2 }
const first: Member = {
  ...noPending, is_student: true, student_status: 'active',
  user_id: 'student-a', user_name: '同名学生', quota: '10', available: '9', credits: '0.000000000000000002',
  beichen_actual_cost: '9007199254740992.000000000000002', beichen_unmatched_calls: 3,
  keys: [
    { id: 'key-one', name: '甲 Key', status: 'inactive', used: firstModel.credits, models: [firstModel] },
    { id: 'key-two', name: '乙 Key', status: 'active', used: firstModel.credits, models: [
      { ...firstModel, beichen_actual_cost: '0.000000000000001', beichen_unmatched_calls: 2 },
    ] },
  ], free_models: [free],
}
const legacy: Member = {
  ...noPending, is_student: false, student_status: 'disabled',
  user_id: 'student-b', user_name: '同名学生', quota: '20', available: '19', credits: '1.001',
  keys: [], free_models: [{ ...free, name: '历史免费模型' }],
}
function project(id: string, members: Member[]): ProjectUsage {
  return {
    month: '2026-03', project_id: id, project_name: '项目' + id, members, models: [firstModel], free_models: [free],
    quota: '20', allocated: '10', charged: firstModel.credits, spendable: '19.999999999999999999', available: '10', ...noPending,
  }
}
const spendStubs = {
  CreditDonut: true,
  AppDialog: { props: ['open', 'title'], template: '<section v-if="open" role="dialog"><h2>{{ title }}</h2><slot /></section>' },
}
let widget: VueWrapper
afterEach(() => {
  widget?.unmount()
  vi.unstubAllGlobals()
})

it('按身份合计筛选范围的学生开销，进入对应项目与 Key，并保留回执精度及历史未知值', async () => {
  const projects = [
    project('甲', [first, legacy]),
    project('乙', [{ ...first, credits: '0.000000000000000003', beichen_actual_cost: '0.000000000000001', beichen_unmatched_calls: 0,
      keys: [{ ...first.keys[0], models: [{ ...firstModel, beichen_actual_cost: '0', beichen_unmatched_calls: 0 }] }],
    }]),
  ]
  const request = vi.fn(async (url: string) => {
    if (url === '/api/v1/teacher/organizations') return new Response(JSON.stringify({ data: [] }))
    if (!url.startsWith('/api/v1/teacher/project-spend?month=')) throw Error('不应读取其他接口')
    const data = url.includes('q=') ? projects.slice(1) : projects
    return new Response(JSON.stringify({ data }))
  })
  vi.stubGlobal('fetch', request)
  widget = mount(TeacherProjectSpend, { global: { stubs: spendStubs } })
  await flushPromises()
  const summary = widget.get('.student-summary')
  const students = summary.findAll('tbody tr')
  expect(students).toHaveLength(2)
  expect(students[0].text()).toContain('0.000000000000000005')
  expect(students[0].text()).toContain('北辰实扣 9007199254740992.000000000000003 余额单位')
  expect(students[0].text()).toContain('未匹配回执 3 笔')
  expect(students[1].text()).toContain('北辰实扣 未知')
  expect(students[1].text()).toContain('未匹配回执 未知')
  await students[0].get('button').trigger('click')
  expect(widget.get('[role="dialog"] h2').text()).toContain('同名学生 · 项目甲')
  const total = widget.get('.member-model-table tbody tr')
  expect(total.findAll('td').map(cell => cell.text())).toEqual([
    '0.000000000000000002', '6', expect.stringContaining('9007199254740992.000000000000002'),
  ])
  expect(total.text()).toContain('未匹配回执 3 笔')
  expect(widget.get('.key-model-table').text()).toContain(firstModel.beichen_actual_cost)

  await students[1].get('button').trigger('click')
  expect(widget.get('.member-model-table').text()).toContain('历史免费模型')
  expect(widget.get('.member-model-table').text()).toContain('未匹配回执 未知')
  await widget.get('.project-spend-table button').trigger('click')
  expect(widget.get('.project-model-table').text()).toContain(firstModel.beichen_actual_cost)
  const search = widget.get('input[placeholder="输入项目名称"]')
  await search.setValue('乙')
  await search.trigger('keyup.enter')
  await flushPromises()
  const filtered = widget.get('.student-summary')
  expect(filtered.findAll('tbody tr')).toHaveLength(1)
  expect(filtered.text()).toContain('0.000000000000000003')
  expect(filtered.text()).not.toContain('项目甲')
  expect(widget.find('[role="dialog"]').exists()).toBe(false)
  await filtered.get('button').trigger('click')
  expect(widget.get('.key-model-table').text()).toContain('北辰实扣 0 余额单位')
  expect(widget.get('.key-model-table').text()).toContain('未匹配回执 0 笔')
  expect(request.mock.calls.filter(([url]) => url.includes('project-spend'))).toHaveLength(2)
})

it('窗口聚焦使用已应用范围，查询后忽略旧响应并标明未读项目', async () => {
  const firstProject = project('甲', [first])
  const secondProject: ProjectUsage = {
    ...project('乙', [legacy]), pending: '4', in_flight_credits: '1', pending_review_credits: '3',
    pending_review_calls: 1, pending_review: true, spendable: '15',
  }
  let oldResponse: ((response: Response) => void) | undefined
  let pauseRefresh = false
  const request = vi.fn(async (url: string) => {
    if (url === '/api/v1/teacher/organizations') return Response.json({ data: [] })
    const params = new URL(url, 'http://nebula.test').searchParams
    if (params.has('q')) {
      return Response.json({ data: [secondProject], meta: { partial: true, errors: [
        { project_id: 'failed', project_name: '读取失败项目', code: 'DEPENDENCY_UNAVAILABLE', message: '请重试' },
      ] } })
    }
    if (pauseRefresh) return new Promise<Response>(resolve => { oldResponse = resolve })
    return Response.json({ data: [firstProject] })
  })
  vi.stubGlobal('fetch', request)
  widget = mount(TeacherProjectSpend, { global: { stubs: spendStubs } })
  await flushPromises()
  await widget.get('.project-spend-table button').trigger('click')
  const field = widget.get('input[placeholder="输入项目名称"]')
  await field.setValue('乙')
  pauseRefresh = true
  window.dispatchEvent(new Event('focus'))
  await flushPromises()
  expect(request.mock.calls.filter(([url]) => url.includes('project-spend')).at(-1)?.[0]).not.toContain('q=')
  expect(widget.get('[role="dialog"] h2').text()).toContain('项目甲')
  await field.trigger('keyup.enter')
  await flushPromises()
  expect(widget.find('[role="dialog"]').exists()).toBe(false)
  expect(widget.get('[role="alert"]').text()).toContain('读取失败项目')
  expect(widget.get('.project-spend-table').text()).toContain('可用 15 credits')
  expect(widget.get('.project-spend-table').text()).toContain('待核 1 笔 · 预留 3')
  oldResponse?.(Response.json({ data: [firstProject] }))
  await flushPromises()
  expect(widget.get('.project-spend-table').text()).toContain('项目乙')
  expect(widget.get('.project-spend-table').text()).not.toContain('项目甲')
})

it('只有成功读到空报表才显示空态', async () => {
  let finish!: (response: Response) => void
  let succeed = false
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
    if (url === '/api/v1/teacher/organizations') return Response.json({ data: [] })
    if (succeed) return Response.json({ data: [], meta: { partial: false, errors: [] } })
    return new Promise<Response>(resolve => { finish = resolve })
  }))
  widget = mount(TeacherProjectSpend, { global: { stubs: spendStubs } })
  await flushPromises()
  expect(widget.get('[role="status"]').text()).toContain('正在加载项目花费')
  expect(widget.text()).not.toContain('暂无项目花费数据')
  finish(Response.json({ error: { message: '读取失败', code: 'DEPENDENCY_UNAVAILABLE' } }, { status: 503 }))
  await flushPromises()
  expect(widget.get('[role="alert"]').text()).toContain('读取失败')
  expect(widget.text()).not.toContain('暂无项目花费数据')
  succeed = true
  await widget.get('.heading-actions button').trigger('click')
  await flushPromises()
  expect(widget.text()).toContain('暂无项目花费数据')
  expect(widget.find('[role="alert"]').exists()).toBe(false)
})
