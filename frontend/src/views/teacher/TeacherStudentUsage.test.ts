import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import type {
  TeacherStudentUsageCall, TeacherStudentUsageDetail, TeacherStudentUsagePage, TeacherStudentUsageRow, TeacherUsageMetrics,
} from '../../api/teacherUsage'
import type { CallTurn } from '../../api/types'
import { schoolMonth } from '../../utils/format'
import TeacherStudentUsage from './TeacherStudentUsage.vue'

const route = '/api/v1/teacher/usage/students'
const preciseCredits = '0.000000000000000001'
const student: TeacherStudentUsageRow = {
  user_id: 'student-a', user_name: '学生甲', user_email: 'a@example.test', project_count: 2, key_count: 3,
  credits: preciseCredits, calls: 3, zero_cost_calls: 1, total_tokens: '9007199254740993', completeness: 'partial',
  pending_review_calls: 2, pending_review_credits: '7.000', last_call_at: '2025-02-01T16:00:00Z',
}
const other: TeacherStudentUsageRow = {
  ...student, user_id: 'student-b', user_name: '学生乙', user_email: null, total_tokens: null, completeness: 'unknown',
  last_call_at: null,
}
const metrics: TeacherUsageMetrics = {
  calls: 3, zero_cost_calls: 1, pending_review_calls: 2, pending_review_credits: '7.000', completeness: 'partial',
  tokens: { total: '130', input: null, output: '4', cache_read: null, cache_write: null },
  token_coverage: { calls: 5, known_calls: 2, complete_calls: 0, unclassified_tokens: '126' },
  cache_hit_rate: null, cache_hit_coverage: { sample_calls: 0, cache_read_tokens: null, input_with_cache_read_tokens: null },
}
const model = { ...metrics, id: 'model-1', name: '模型甲', credits: preciseCredits }
const detail: TeacherStudentUsageDetail = {
  user_id: student.user_id, user_name: student.user_name, user_email: student.user_email,
  month: '2025-02', totals: { ...metrics, credits: preciseCredits, calls: 3 }, models: [model],
  projects: [{
    ...metrics, project_id: 'project-a', project_name: '课程项目', quota: '10.000', used: preciseCredits, pending: '0.000',
    available: '9.999999999999999999', in_flight_credits: '0.000', calls: 3,
    keys: [{
      ...metrics, id: 'key-1', name: '历史 Key', status: 'inactive', used: preciseCredits, pending: '0.000',
      in_flight_credits: '0.000', pending_calls: 2, calls: 3, models: [model],
    }],
  }],
}
const upstream = { rows: 3, debit_rows: 2, balance_debit: '0.000000000000000002' }
const projects = [{ id: 'project-a', name: '课程项目', status: 'inactive' }]

function json(data: unknown) {
  return new Response(JSON.stringify({ data }))
}

function page(url: URL, items: TeacherStudentUsageRow[], total = items.length) {
  const data: TeacherStudentUsagePage = {
    month: url.searchParams.get('month') ?? schoolMonth(), items, total,
    page: Number(url.searchParams.get('page')), page_size: 20, unattributed_upstream: upstream,
  }
  return json(data)
}

function failure(message: string) {
  return new Response(JSON.stringify({ error: { code: 'DEPENDENCY_UNAVAILABLE', message } }), { status: 503 })
}

function endpoint(path: string) {
  return new URL(path, 'http://localhost')
}

let widget: VueWrapper | undefined
afterEach(() => {
  widget?.unmount()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

it('按已应用条件分页，并以相同的月份和项目参数加载学生、项目、Key、模型明细', async () => {
  const requests = vi.fn(async (path: string) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname === `${route}/${student.user_id}`) {
      expect(Object.fromEntries(url.searchParams)).toEqual({ month: '2025-02', project_id: 'project-a' })
      return json(detail)
    }
    expect(url.pathname).toBe(route)
    if (url.searchParams.get('month') === '2025-02') {
      expect(Object.fromEntries(url.searchParams)).toEqual({
        month: '2025-02', project_id: 'project-a', search: 'A+标签@example.test', sort: 'tokens', page: '1', page_size: '20',
      })
      return page(url, [student])
    }
    return page(url, url.searchParams.get('page') === '1' ? [student] : [other], 21)
  })
  vi.stubGlobal('fetch', requests)
  const view = widget = mount(TeacherStudentUsage)
  expect(view.text()).toContain('正在加载学生用量')
  await flushPromises()
  expect(view.get('.student-row').text()).toContain('学生甲')
  expect(view.get('.student-row').text()).toContain(preciseCredits)
  expect(view.get('.student-row').text()).toContain('9007199254740993')
  expect(view.get('.student-row').text()).toContain('扣费 2 · 零额 1')
  expect(view.get('.student-row').text()).toContain('部分')
  expect(view.get('time').text()).toMatch(/2025\/2\/2.*00:00/)
  expect(view.get('.upstream-summary').text()).toContain(upstream.balance_debit)
  expect(requests.mock.calls.filter(([path]) => endpoint(path).pathname.includes(`${route}/`))).toHaveLength(0)

  const buttons = () => view.get('.usage-pagination').findAll('button')
  expect(buttons()[0].attributes('disabled')).toBeDefined()
  await buttons()[1].trigger('click')
  await flushPromises()
  expect(view.get('.student-row').text()).toContain('学生乙')
  expect(view.get('.student-row').text()).toContain('未知')
  expect(view.get('.usage-pagination').text()).toContain('第 2 / 2 页')
  expect(buttons()[1].attributes('disabled')).toBeDefined()
  await buttons()[0].trigger('click')
  await flushPromises()
  expect(view.get('.student-row').text()).toContain('学生甲')
  await buttons()[1].trigger('click')
  await flushPromises()

  await view.get('input[type="month"]').setValue('2025-02')
  expect(view.findAll('select')[0].text()).toContain('课程项目（已停用）')
  await view.findAll('select')[0].setValue('project-a')
  await view.get('input[type="search"]').setValue(' A+标签@example.test ')
  await view.findAll('select')[1].setValue('tokens')
  await view.get('form').trigger('submit')
  await flushPromises()
  expect(view.get('.usage-pagination').text()).toContain('共 1 位学生 · 第 1 / 1 页')
  const expand = view.get('.student-button')
  expect(expand.attributes('aria-expanded')).toBe('false')
  await view.get('.student-row').trigger('click')
  await flushPromises()
  expect(expand.attributes('aria-expanded')).toBe('true')
  view.get('.key-detail').element.setAttribute('open', '')
  expect(view.get('.key-detail > summary').text()).toContain('历史 Key')
  expect(view.get('.key-detail > summary').text()).toContain('课程项目')
  expect(view.get('.model-list').text()).toContain('模型甲')
  expect(view.get('.model-list').text()).toContain('待核预留 7.000 积分')
  expect(view.get('.model-list').text()).toContain('缓存读 未回报')
  await expand.trigger('click')
  expect(view.find('.detail-row').exists()).toBe(false)
})

it('先显示两项目的三把 Key，共用的模型仍各自计费，60 秒后刷新列表和展开的明细', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  const baseProject = detail.projects[0]
  const baseKey = baseProject.keys[0]
  const rows = (first: string): TeacherStudentUsageDetail => ({
    ...detail,
    projects: [{
      ...baseProject,
      keys: [
        { ...baseKey, name: '课程 Key', used: first, calls: 1, models: [{ ...model, credits: first, calls: 1 }] },
        { ...baseKey, id: 'key-2', name: '实验 Key', used: '2.000', calls: 2, models: [{ ...model, credits: '2.000', calls: 2 }] },
      ],
    }, {
      ...baseProject, project_id: 'project-b', project_name: '竞赛项目',
      keys: [{ ...baseKey, id: 'key-3', name: '竞赛 Key', used: '3.000', calls: 1, models: [{ ...model, credits: '3.000', calls: 1 }] }],
    }],
  })
  let listReads = 0
  let detailReads = 0
  vi.stubGlobal('fetch', vi.fn(async (path: string) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    expect(url.searchParams.get('month')).toBe(schoolMonth())
    if (url.pathname === route) return page(url, [{ ...student, credits: ++listReads === 1 ? '6.000' : '9.000' }])
    return json(rows(++detailReads === 1 ? '1.000' : '4.000'))
  }))
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  const keys = view.findAll<HTMLDetailsElement>('.key-detail')
  expect(keys.map(key => key.get('summary').text())).toEqual([
    expect.stringMatching(/课程 Key.*课程项目.*1.000 积分.*1 次.*详情/),
    expect.stringMatching(/实验 Key.*课程项目.*2.000 积分.*2 次.*详情/),
    expect.stringMatching(/竞赛 Key.*竞赛项目.*3.000 积分.*1 次.*详情/),
  ])
  expect(keys.every(key => !key.element.open)).toBe(true)
  keys[1].element.open = true
  expect(keys[1].get('.model-list').text()).toMatch(/模型甲.*2.000 积分.*2 次/)
  expect(keys[1].get('.model-list').text()).not.toContain('3.000 积分')

  await vi.advanceTimersByTimeAsync(60_000)
  await flushPromises()
  expect([listReads, detailReads]).toEqual([2, 2])
  expect(view.get('.student-row').text()).toContain('9.000')
  expect(view.get('.key-detail > summary').text()).toContain('4.000 积分')
  expect(keys[1].element.open).toBe(true)
})

it('学生列表与项目加载失败后各自可重试，空结果仍展示全校未确认流水', async () => {
  let listCalls = 0
  let projectCalls = 0
  vi.stubGlobal('fetch', vi.fn(async (path: string) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') {
      return ++projectCalls === 1 ? failure('项目暂不可用') : json(projects)
    }
    return ++listCalls === 1 ? failure('报表暂不可用') : page(url, [])
  }))
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  expect(view.get('.report-panel [role="alert"]').text()).toContain('报表暂不可用')
  expect(view.get('form [role="alert"]').text()).toContain('项目暂不可用')
  await view.get('form [role="alert"] button').trigger('click')
  await view.get('.report-panel [role="alert"] button').trigger('click')
  await flushPromises()
  expect(view.get('.report-panel').text()).toContain('所选范围内没有学生用量')
  expect(view.find('table').exists()).toBe(false)
  expect(view.get('.upstream-summary').text()).toContain('3 笔已归档未确认流水')
  expect(view.findAll('select')[0].text()).toContain('课程项目')
})

it('明细错误可重试，换筛选时取消并忽略旧明细', async () => {
  let resolveLate: (response: Response) => void = () => {}
  let lateSignal: AbortSignal | null | undefined
  const late = new Promise<Response>(resolve => { resolveLate = resolve })
  let detailCalls = 0
  vi.stubGlobal('fetch', vi.fn(async (path: string, init?: RequestInit) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname.startsWith(`${route}/`)) {
      if (++detailCalls === 1) return failure('明细暂不可用')
      lateSignal = init?.signal
      return late
    }
    return page(url, url.searchParams.get('search') ? [other] : [student])
  }))
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  expect(view.get('.detail-row [role="alert"]').text()).toContain('明细暂不可用')
  await view.get('.detail-row [role="alert"] button').trigger('click')
  expect(view.get('.detail-row [role="status"]').text()).toContain('正在加载')
  await view.get('input[type="search"]').setValue('学生乙')
  await view.get('form').trigger('submit')
  await flushPromises()
  expect(lateSignal?.aborted).toBe(true)
  resolveLate(json(detail))
  await flushPromises()
  expect(view.get('.student-row').text()).toContain('学生乙')
  expect(view.find('.detail-row').exists()).toBe(false)
})

it('按学生、Key、模型读取单笔账目，展示金额依据和净输入并隔离失败调用', async () => {
  const successful: TeacherStudentUsageCall = {
    id: 'call-ok', request_id: 'req_ok_1', project_name: '课程项目', api_key_name: '历史 Key',
    model_id: 'model-1', model_name: '模型甲', outcome: 'succeeded', billing_state: 'charged',
    created_at: '2025-02-01T16:00:00Z', charged_credits: '1.100', pending_credits: null,
    base_credits: '1.000', base_source: 'receipt_actual_cost', school_multiplier: '1.10',
    actual_cost: '0.011', amount_source: 'receipt_actual_cost', receipt_applied: true,
   settlement_state: 'charged', settlement_source: 'receipt_actual_cost', reason_code: null, recheck_state: 'completed',
    usage_state: 'reported', usage_reason: null,
    tokens: { input: '70', output: '20', cache_read: '30', cache_write: null, total: '120' },
  }
  const failed: TeacherStudentUsageCall = {
    ...successful, id: 'call-failed', request_id: 'req_failed_1', outcome: 'upstream_failed',
    billing_state: 'failed', charged_credits: null, receipt_applied: null,
   settlement_state: 'released', settlement_source: null, reason_code: null, recheck_state: 'none',
    tokens: { input: null, output: null, cache_read: null, cache_write: null, total: null },
  }
  const pending: TeacherStudentUsageCall = {
    ...successful, id: 'call-pending', request_id: 'req_pending_1', outcome: 'pending_review',
    billing_state: 'pending_review', charged_credits: null, pending_credits: '7.000', receipt_applied: null,
   settlement_state: 'pending_review', settlement_source: null, reason_code: 'missing_terminal_usage', recheck_state: 'automatic',
  }
  const closed: TeacherStudentUsageCall = {
    ...successful, id: 'call-closed', request_id: 'req_closed_1', charged_credits: '0',
    base_credits: null, base_source: null, amount_source: 'insufficient_evidence_closed',
    receipt_applied: false, settlement_source: 'legacy',
  }
  vi.stubGlobal('fetch', vi.fn(async (path: string) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname === route) return page(url, [student])
    if (url.pathname === `${route}/${student.user_id}`) return json(detail)
    expect(url.pathname).toBe(`${route}/${student.user_id}/calls`)
    expect(Object.fromEntries(url.searchParams)).toEqual({
      month: '2025-02', project_id: 'project-a', key_id: 'key-1', model_id: 'model-1', limit: '20',
    })
    return json({ items: [successful, failed, pending, closed], next_cursor: null })
  }))
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  await view.get('.call-toggle').trigger('click')
  await flushPromises()
  expect(view.get('.call-rows').text()).toContain('1.100 积分')
  expect(view.get('.call-rows').text()).toContain('未扣费')
  expect(view.get('.call-rows').text()).toContain('待核 · 预留 7.000 积分')
  expect(view.get('.call-rows').text()).toContain('0 积分 · 证据不足关闭')
  await view.get('.call-row').trigger('click')
  await flushPromises()
  const receipt = document.body.querySelector('[data-testid="teacher-call-receipt"]')
  expect(receipt?.textContent).toContain('基础积分1.000')
  expect(receipt?.textContent).toContain('学校倍率1.10')
  expect(receipt?.textContent).toContain('北辰实扣（余额单位）0.011')
  expect(receipt?.textContent).toContain('金额来源北辰实扣回执折算')
  expect(receipt?.textContent).toContain('普通输入（净输入）70')
  expect(receipt?.textContent).toContain('缓存写未回报')
})

it('逐笔下一页超时后保留已读调用并显示可重试状态', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] })
  const call: TeacherStudentUsageCall = {
    id: 'call-first-page', request_id: 'req_first_page', project_name: '课程项目', api_key_name: '历史 Key',
    model_id: 'model-1', model_name: '模型甲', outcome: 'succeeded', billing_state: 'charged',
    created_at: '2025-02-01T16:00:00Z', charged_credits: '1.100', pending_credits: null,
    base_credits: '1.000', base_source: 'receipt_actual_cost', school_multiplier: '1.10',
    actual_cost: '0.011', amount_source: 'receipt_actual_cost', receipt_applied: true,
   settlement_state: 'charged', settlement_source: 'receipt_actual_cost', reason_code: null, recheck_state: 'completed',
    usage_state: 'reported', usage_reason: null,
    tokens: { input: '70', output: '20', cache_read: '30', cache_write: null, total: '120' },
  }
  let callReads = 0
  let nextPageSignal: AbortSignal | null | undefined
  const fetcher = vi.fn(async (path: string, init?: RequestInit) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname === route) return page(url, [student])
    if (url.pathname === `${route}/${student.user_id}`) return json(detail)
    if (url.pathname === `${route}/${student.user_id}/calls`) {
      if (++callReads === 1) return json({ items: [call], next_cursor: 'older-calls' })
      nextPageSignal = init?.signal
      return new Promise<Response>((_resolve, reject) => {
        nextPageSignal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      })
    }
    throw new Error(`unexpected request ${path}`)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  await view.get('.call-toggle').trigger('click')
  await flushPromises()
  expect(view.get('.call-rows').text()).toContain('req_first_page')

  await view.get('.call-list > .button').trigger('click')
  await flushPromises()
  expect(nextPageSignal?.aborted).toBe(false)
  await vi.advanceTimersByTimeAsync(8_000)
  await flushPromises()
  expect(nextPageSignal?.aborted).toBe(true)
  expect(view.get('.call-list [role="alert"]').text()).toContain('单笔记录陈旧：单笔记录查询超时')
  expect(view.get('.call-rows').text()).toContain('req_first_page')
  expect(view.get('.student-row').text()).toContain(student.user_name)
})

it('明细自动刷新超时后保留旧内容并标陈旧，学生列表继续更新', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] })
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  let listReads = 0
  let detailReads = 0
  let refreshSignal: AbortSignal | null | undefined
  const fetcher = vi.fn(async (path: string, init?: RequestInit) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname === route) return page(url, [{ ...student, credits: ++listReads === 1 ? '1.000' : '2.000' }])
    if (url.pathname === `${route}/${student.user_id}`) {
      if (++detailReads === 1) return json(detail)
      refreshSignal = init?.signal
      return new Promise<Response>((_resolve, reject) => {
        refreshSignal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      })
    }
    throw new Error(`unexpected request ${path}`)
  })
  vi.stubGlobal('fetch', fetcher)
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  expect(view.get('.key-detail').text()).toContain('历史 Key')

  await vi.advanceTimersByTimeAsync(60_000)
  await flushPromises()
  expect(detailReads).toBe(2)
  expect(view.get('.student-row').text()).toContain('2.000')
  expect(refreshSignal?.aborted).toBe(false)

  await vi.advanceTimersByTimeAsync(8_000)
  await flushPromises()
  expect(refreshSignal?.aborted).toBe(true)
  expect(view.get('.detail-stale').text()).toContain('明细陈旧')
  expect(view.get('.detail-stale').text()).toContain('重试更新明细')
  expect(view.get('.key-detail').text()).toContain('历史 Key')
  expect(view.get('.model-list').text()).toContain('模型甲')
  expect(view.get('.student-row').text()).toContain('2.000')
})

it('列表自动刷新失败时保留旧结果并显示列表陈旧和数据时间，同时保留明细', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] })
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  let listReads = 0
  vi.stubGlobal('fetch', vi.fn(async (path: string) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname === route) {
      if (++listReads === 1) return page(url, [{ ...student, credits: '16.500' }])
      return failure('列表暂不可用')
    }
    return json(detail)
  }))
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  expect(view.get('.student-row').text()).toContain('16.500')
  expect(view.get('.key-detail').text()).toContain('历史 Key')

  await vi.advanceTimersByTimeAsync(60_000)
  await flushPromises()
  expect(listReads).toBe(2)
  expect(view.get('.student-row').text()).toContain('16.500')
  expect(view.get('.key-detail').text()).toContain('历史 Key')
  const stale = view.get('.report-panel [role="alert"]')
  expect(stale.text()).toContain('列表刷新失败')
  expect(stale.text()).toContain('列表暂不可用')
  expect(stale.text()).toContain('数据时间（北京时间）')
  expect(stale.text()).toContain('重试刷新列表')
})

it('展示项目合计、跨 Key 同模型合计和在途积分', async () => {
  const rollupDetail: TeacherStudentUsageDetail = {
    ...detail,
    totals: { ...detail.totals, credits: '16.500', calls: 4 },
    models: [{ ...model, id: 'shared-model', name: '共享模型', credits: '16.500', calls: 4 }],
    projects: [
      { ...detail.projects[0], used: '13.200', in_flight_credits: '2.300', calls: 3 },
      {
        ...detail.projects[0], project_id: 'project-b', project_name: '竞赛项目', used: '3.300',
        in_flight_credits: '0.000', calls: 1, keys: [],
      },
    ],
  }
  vi.stubGlobal('fetch', vi.fn(async (path: string) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname === route) return page(url, [{ ...student, credits: '16.500' }])
    return json(rollupDetail)
  }))
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  const rollups = view.get('.usage-rollups')
  expect(rollups.get('[aria-label="项目合计"]').text()).toContain('课程项目')
  expect(rollups.get('[aria-label="项目合计"]').text()).toContain('13.200 积分 · 3 次 · 在途 2.300 积分')
  expect(rollups.get('[aria-label="项目合计"]').text()).toContain('竞赛项目')
  expect(rollups.get('[aria-label="跨 Key 同模型合计"]').text()).toContain('共享模型')
  expect(rollups.get('[aria-label="跨 Key 同模型合计"]').text()).toContain('16.500 积分 · 4 次')
})

it('历史只读轮次并列展示提示词、积分、Token 与现存调用数', async () => {
  const historical: CallTurn[] = [
    {
      id: 'turn-pruned', project_id: 'project-a', project_name: '课程项目', user_id: student.user_id,
      user_name: student.user_name, api_key_id: 'key-1', api_key_name: '历史 Key', model_id: 'model-1',
      model_name: '模型甲', root_prompt: '历史提示词：无调用证据的旧轮次',
      root_prompt_preview: '历史提示词：无调用证据的旧轮次', root_prompt_bytes: 42,
      call_count: 1, linked_call_count: 0, credits: '1.250', prompt_tokens: 3, completion_tokens: 12,
      total_tokens: 15, outcome: 'succeeded', history_read_only: true, history_scope_unknown: true,
      started_at: '2025-11-28T02:00:00Z',
    },
    {
      id: 'turn-partial', project_id: 'project-a', project_name: '课程项目', user_id: student.user_id,
      user_name: student.user_name, api_key_id: 'key-1', api_key_name: '历史 Key', model_id: 'model-1',
      model_name: '模型甲', root_prompt: '历史提示词：仍有一笔现存调用',
      root_prompt_preview: '历史提示词：仍有一笔现存调用', root_prompt_bytes: 42,
      call_count: 2, linked_call_count: 1, credits: '2.500', prompt_tokens: 7, completion_tokens: 23,
      total_tokens: 30, outcome: 'succeeded', history_read_only: true, history_scope_unknown: true,
      started_at: '2025-11-28T02:00:00Z',
    },
  ]
  vi.stubGlobal('fetch', vi.fn(async (path: string) => {
    const url = endpoint(path)
    if (url.pathname === '/api/v1/teacher/projects') return json(projects)
    if (url.pathname === route) return page(url, [student])
    return json({ ...detail, historical_turns: historical })
  }))
  const view = widget = mount(TeacherStudentUsage)
  await flushPromises()
  await view.get('.student-button').trigger('click')
  await flushPromises()
  const section = view.get('.historical-turns')
  expect(section.get('h4').text()).toBe('历史只读轮次')
  expect(section.text()).toContain('不随账月筛选')
  const rows = section.findAll('li')
  expect(rows).toHaveLength(2)
  expect(rows[0].text()).toContain('1.250 积分')
  expect(rows[0].text()).toContain('15 Token')
  expect(rows[0].text()).toContain('历史 1 次 · 现存 0 笔')
  expect(rows[0].text()).toContain('历史只读 / 归属待核')
  expect(rows[0].get('pre').text()).toBe(historical[0].root_prompt)
  expect(rows[1].text()).toContain('2.500 积分')
  expect(rows[1].text()).toContain('30 Token')
  expect(rows[1].text()).toContain('历史 2 次 · 现存 1 笔')
  expect(rows[1].text()).toContain('历史只读 / 归属待核')
  expect(rows[1].get('pre').text()).toBe(historical[1].root_prompt)
})
