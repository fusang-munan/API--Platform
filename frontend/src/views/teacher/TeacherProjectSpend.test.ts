import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import type { ProjectUsage, UsageSlice } from '../../api/types'
import TeacherProjectSpend from './TeacherProjectSpend.vue'
import spendSource from './TeacherProjectSpend.vue?raw'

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
  AppDialog: {
    props: ['open', 'title'],
    emits: ['update:open'],
    template: `<section v-if="open" role="dialog">
      <h2>{{ title }}</h2>
      <button type="button" aria-label="关闭" @click="$emit('update:open', false)">关闭</button>
      <slot />
    </section>`,
  },
}
let widget: VueWrapper | undefined
afterEach(() => {
  widget?.unmount()
  widget = undefined
  vi.useRealTimers()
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
  expect(widget.get('.page-lead').text()).toBe('已扣积分按校内账目显示，北辰实扣只计已匹配的回执。')
  expect(widget.text()).not.toMatch(/1\.10|入账倍率|充值等值/)
  const projectTable = widget.get('.project-spend-table')
  expect(projectTable.get('.project-amounts strong').text()).toBe('0.000000000000000001 / 20')
  expect(projectTable.get('.project-amounts small').text()).toBe('可用 19.999999999999999999 积分')
  expect(projectTable.find('.quota-progress').exists()).toBe(false)
  expect(projectTable.findAll('credit-donut-stub')).toHaveLength(2)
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
  expect(widget.get('.member-detail-hero').text()).toContain('已用 1.001')
  expect(widget.get('.member-model-table').text()).toContain('历史免费模型')
  expect(widget.get('.member-model-table').text()).toContain('未匹配回执 未知')
  await widget.get('.project-spend-table button').trigger('click')
  expect(widget.get('.spend-member-grid').text()).toContain('已停用')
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
  let failRefresh = false
  const request = vi.fn(async (url: string) => {
    if (url === '/api/v1/teacher/organizations') return Response.json({ data: [] })
    const params = new URL(url, 'http://nebula.test').searchParams
    if (failRefresh) return Response.json({ error: { message: '刷新失败', code: 'DEPENDENCY_UNAVAILABLE' } }, { status: 503 })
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
  expect(widget.get('[role="alert"]').text()).toContain('学生小计仅含已读取项目')
  expect(widget.get('.student-summary').text()).toContain('汇总当前查询范围内已读取项目')
  expect(widget.get('.project-spend-table').text()).toContain('可用 15 积分')
  expect(widget.get('.project-spend-table').text()).not.toContain('待核')
  await widget.get('.project-spend-table button').trigger('click')
  const stats = widget.get('.usage-dialog-summary')
  expect(stats.text()).toContain('可用额度15')
  expect(stats.text()).toContain('在途 1')
  expect(stats.text()).toContain('待核预留 3 积分')
  oldResponse?.(Response.json({ data: [firstProject] }))
  await flushPromises()
  expect(widget.get('.project-spend-table').text()).toContain('项目乙')
  expect(widget.get('.project-spend-table').text()).not.toContain('项目甲')
  expect(widget.get('[role="dialog"] h2').text()).toContain('项目乙')
  failRefresh = true
  await widget.get('.filter-actions .secondary').trigger('click')
  await flushPromises()
  const alerts = widget.findAll('[role="alert"]').map(alert => alert.text())
  expect(alerts).toHaveLength(2)
  expect(alerts[0]).toContain('刷新失败')
  expect(alerts[1]).toContain('学生小计仅含已读取项目')
  expect(widget.get('.project-spend-table').text()).toContain('项目乙')
})

it('成员详情与项目显示同笔预留，切到历史月后能区分零预留和未知金额', async () => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-03-15T08:00:00Z'))
  const reserve = {
    pending: '10.200', in_flight_credits: '0.200', pending_review_credits: '10.000',
    pending_review_calls: 1, pending_review_tokens: '1250', pending_review: true,
  }
  const pendingKey = { ...first.keys[0], used: '1.2504', pending_review: true, pending_review_credits: '10.000' }
  const current: ProjectUsage = {
    ...project('甲', [{
      ...first, ...reserve, quota: '15.000', credits: '1.2504', available: '3.5496', keys: [pendingKey],
    }]),
    ...reserve, allocated: '15.000', available: '5.000', charged: '1.2504', spendable: '8.5496',
  }
  const zero: Member = {
    ...legacy, pending_review: true, pending_review_calls: 1, pending_review_credits: '0.000',
    keys: [{ ...pendingKey, used: '0.000', pending_review_credits: '0.000' }],
  }
  const history = {
    ...project('甲', [zero]), month: '2026-02', pending: '7.000',
    pending_review_credits: '7.000', pending_review: true, pending_review_calls: 2,
    members: [zero, {
      ...first, pending_review: true, pending_review_calls: 1, pending_review_credits: null,
      keys: [{ ...first.keys[1], pending_review: true }],
    }],
  }
  const requestedMonths: (string | null)[] = []
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
    const target = new URL(url, 'http://nebula.test')
    if (target.pathname.endsWith('/organizations')) return Response.json({ data: [] })
    const selectedMonth = target.searchParams.get('month')
    requestedMonths.push(selectedMonth)
    return Response.json({ data: [selectedMonth === history.month ? history : current] })
  }))
  widget = mount(TeacherProjectSpend, { global: { stubs: spendStubs } })
  await flushPromises()
  await widget.get('.project-spend-table button').trigger('click')
  expect(widget.get('.usage-dialog-summary').text()).toContain('待核预留 10.000 积分')
  await widget.get('.member-detail-btn').trigger('click')
  const stats = widget.get('.member-hero-stats')
  expect(stats.text()).toContain('已用 1.2504')
  expect(stats.text()).toContain('剩余 3.5496')
  expect(stats.text()).toContain('有调用待核账 · 待核预留 10.000 积分')
  expect(widget.get('.member-key-head').text()).toContain('待核预留 10.000 积分')

  await widget.get('.filter-toolbar input[type="month"]').setValue(history.month)
  await flushPromises()
  expect(widget.find('.member-hero-stats').exists()).toBe(false)
  expect(requestedMonths).toEqual(['2026-03', history.month])
  await widget.get('.project-spend-table button').trigger('click')
  const [zeroMember, unknownMember] = widget.findAll('.member-detail-btn')
  await zeroMember.trigger('click')
  expect(widget.get('.member-hero-stats').text()).toContain('有调用待核账 · 待核预留 0.000 积分')
  expect(widget.get('.member-key-head').text()).toContain('待核预留 0.000 积分')
  await widget.findAll('[role="dialog"]').at(-1)!.get('[aria-label="关闭"]').trigger('click')
  await unknownMember.trigger('click')
  expect(widget.get('.member-hero-stats').text()).toContain('有调用待核账 · 待核预留 未知')
  expect(widget.get('.member-key-head').text()).toContain('待核预留 未知')
})

it('使用北京时间账月，应用组织和搜索后按同一范围切月并刷新，超额保留精确值', async () => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-03-31T16:00:00Z'))
  const over: ProjectUsage = { ...project('甲', []), quota: '10.999', charged: '11.000000000000000001', spendable: '0.000' }
  const requested: Record<string, string>[] = []
  vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
    expect(init?.method ?? 'GET').toBe('GET')
    const target = new URL(url, 'http://nebula.test')
    if (target.pathname === '/api/v1/teacher/organizations') {
      return Response.json({ data: [{ id: 'org', name: '教学组织', status: 'active' }] })
    }
    expect(target.pathname).toBe('/api/v1/teacher/project-spend')
    requested.push(Object.fromEntries(target.searchParams))
    return Response.json({ data: [{ ...over, month: target.searchParams.get('month') }] })
  }))
  widget = mount(TeacherProjectSpend, { global: { stubs: spendStubs } })
  await flushPromises()
  const toolbar = widget.get('.filter-toolbar')
  const month = toolbar.get<HTMLInputElement>('input[type="month"]')
  expect(month.element.value).toBe('2026-04')
  expect(widget.get('.project-amounts').text()).toContain('11.000000000000000001 / 10.999')
  expect(widget.get('.project-amounts .muted').text()).toBe('可用 0.000 积分')
  expect(widget.get('.over-quota').text()).toBe('超额 0.001000000000000001 积分')

  const query = toolbar.get('input[placeholder="输入项目名称"]')
  await toolbar.get('select').setValue('org')
  await query.setValue(' 甲 ')
  await query.trigger('keyup.enter')
  await flushPromises()
  await query.setValue('未应用的新搜索')
  await month.setValue('2026-02')
  await flushPromises()
  await toolbar.get('.secondary').trigger('click')
  await flushPromises()
  expect(requested).toEqual([
    { month: '2026-04' },
    { month: '2026-04', organization_id: 'org', q: '甲' },
    { month: '2026-02', organization_id: 'org', q: '甲' },
    { month: '2026-02', organization_id: 'org', q: '甲' },
  ])
})

it('区分历史零额计数、已匹配的零额回执与未知回执，历史倍率只在折叠项内', async () => {
  const zeroCall: UsageSlice = { id: 'legacy', name: '历史模型', credits: '0.000', calls: 7 }
  const receiptModel: UsageSlice = {
    id: 'receipt', name: '已有回执', credits: '0.000', calls: 1, beichen_actual_cost: '0',
    beichen_unmatched_calls: 0, beichen_base_credits: '0', beichen_charged_credits: '0',
    beichen_school_multiplier: '1.27', beichen_base_source: 'gateway_usage_price',
  }
  const unknownModel: UsageSlice = {
    id: 'unknown', name: '待核模型', credits: '0.125', calls: 1, beichen_actual_cost: null,
    beichen_unmatched_calls: null, beichen_base_credits: '0.125', beichen_base_source: 'mixed',
  }
  const data = [{ ...project('甲', []), models: [receiptModel, unknownModel], free_models: [zeroCall] }]
  vi.stubGlobal('fetch', vi.fn(async (url: string) => Response.json({ data: url.includes('/organizations') ? [] : data })))
  widget = mount(TeacherProjectSpend, { global: { stubs: spendStubs } })
  await flushPromises()
  expect(widget.text()).not.toMatch(/倍率|零额调用/)
  await widget.get('.project-spend-table button').trigger('click')

  const table = widget.get('.project-model-table')
  const [receipt, unknown, legacyZero] = table.findAll('tbody tr')
  expect(legacyZero.get('th').text()).toContain('零额调用')
  expect(legacyZero.findAll('td').map(cell => cell.text())).toEqual([
    '0.000', '7', expect.stringContaining('北辰实扣 未知'),
  ])
  expect(receipt.text()).toContain('北辰实扣 0 余额单位')
  expect(receipt.text()).toContain('未匹配回执 0 笔')
  const details = receipt.get('details')
  expect(details.element.open).toBe(false)
  expect(details.text()).toContain('基础积分 0 · 入账倍率 1.27×')
  expect(details.text()).toContain('学校已记 0 积分')
  expect(unknown.text()).toContain('北辰实扣 未知')
  expect(unknown.text()).toContain('未匹配回执 未知')
  expect(unknown.get('details').text()).toContain('入账倍率 未知或多种')
  expect(unknown.get('details').text()).toContain('多种来源')
  expect(table.text()).not.toMatch(/0 倍率|免费|证据不足关闭/)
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
  await widget.get('.filter-actions .secondary').trigger('click')
  await flushPromises()
  expect(widget.text()).toContain('暂无项目花费数据')
  expect(widget.find('[role="alert"]').exists()).toBe(false)
})

it('项目存在但无成员和模型时，在详情中分别显示空态', async () => {
  const empty = { ...project('空', []), models: [], free_models: [], charged: '0.000', quota: '0.000', spendable: '0.000' }
  vi.stubGlobal('fetch', vi.fn(async (url: string) => Response.json({ data: url.includes('/organizations') ? [] : [empty] })))
  widget = mount(TeacherProjectSpend, { global: { stubs: spendStubs } })
  await flushPromises()
  expect(widget.find('.student-summary').exists()).toBe(false)
  expect(widget.get('.project-amounts strong').text()).toBe('0.000 / 0.000')
  expect(widget.find('.over-quota').exists()).toBe(false)
  await widget.get('.project-spend-table button').trigger('click')
  const detail = widget.get('[role="dialog"]')
  expect(detail.text()).toContain('暂无成员用量')
  expect(detail.text()).toContain('暂无项目模型用量')
  expect(detail.find('.project-model-table').exists()).toBe(false)
})

it('从项目、项目内成员和学生小计打开详情后，关闭回到对应的按钮', async () => {
  vi.stubGlobal('fetch', vi.fn(async (url: string) =>
    Response.json({ data: url.includes('/organizations') ? [] : [project('甲', [first])] })))
  widget = mount(TeacherProjectSpend, { attachTo: document.body, global: { stubs: spendStubs } })
  await flushPromises()
  const projectButton = widget.get('.project-spend-table button')
  await projectButton.trigger('click')
  const memberButton = widget.get('.member-detail-btn')
  await memberButton.trigger('click')
  await widget.findAll('[role="dialog"]').at(-1)!.get('[aria-label="关闭"]').trigger('click')
  expect(widget.findAll('[role="dialog"]')).toHaveLength(1)
  expect(document.activeElement).toBe(memberButton.element)
  await widget.get('[role="dialog"] [aria-label="关闭"]').trigger('click')
  expect(widget.find('[role="dialog"]').exists()).toBe(false)
  expect(document.activeElement).toBe(projectButton.element)

  const studentSummary = widget.get<HTMLDetailsElement>('details.student-summary')
  studentSummary.element.open = true
  const studentButton = studentSummary.get('tbody button')
  await studentButton.trigger('click')
  await widget.get('[role="dialog"] [aria-label="关闭"]').trigger('click')
  expect(document.activeElement).toBe(studentButton.element)
})

it('窄屏筛选可单列排列，主表可收缩，明细的横向滚动限制在表区', () => {
  const singleFileComponent = new DOMParser().parseFromString(spendSource, 'text/html')
  const style = document.createElement('style')
  style.textContent = singleFileComponent.querySelector('style[scoped]')!.textContent
  document.head.append(style)
  try {
    // jsdom checks the layout rules. A browser check measures the actual widths.
    const rules = Array.from(style.sheet!.cssRules)
    const narrow = rules.find((rule): rule is CSSMediaRule =>
      rule instanceof CSSMediaRule && rule.conditionText === '(max-width: 560px)')
    expect(narrow).toBeDefined()
    const layout = Array.from(narrow!.cssRules).filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule)
    expect(layout.find(rule => rule.selectorText === '.filter-toolbar')?.style.getPropertyValue('grid-template-columns'))
      .toBe('minmax(0, 1fr)')
    expect(layout.find(rule => rule.selectorText === '.project-spend-table')?.style.getPropertyValue('table-layout')).toBe('fixed')
    expect(layout.find(rule => rule.selectorText === '.project-name-cell')?.style.getPropertyValue('flex-direction')).toBe('column')
    const shared = rules.filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule)
    expect(shared.find(rule => rule.selectorText === '.project-amounts')?.style.getPropertyValue('overflow-wrap')).toBe('anywhere')
    expect(shared.find(rule => rule.selectorText === '.table-scroll')?.style.getPropertyValue('overflow-x')).toBe('auto')
  } finally {
    style.remove()
  }
})
