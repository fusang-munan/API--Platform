import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { BeichenReconcile as ReconcileData, BeichenReconcileSide, BeichenUsageRange } from '../../api/types'
import { creditsToYuan } from '../../utils/credits'
import { APIError } from '../../api/client'
import CompareBars from '../../components/CompareBars.vue'
import BeichenReconcile from './BeichenReconcile.vue'

const mocks = vi.hoisted(() => ({
  reconciliation: vi.fn(),
  charts: [] as Array<{ setOption: ReturnType<typeof vi.fn>; resize: ReturnType<typeof vi.fn>; dispose: ReturnType<typeof vi.fn> }>,
}))
vi.mock('../../api/teacher', () => ({ teacherAPI: {
  beichenReconciliation: mocks.reconciliation,
} }))
vi.mock('echarts/core', () => ({
  use: vi.fn(),
  init: vi.fn(() => {
    const chart = { setOption: vi.fn(), resize: vi.fn(), dispose: vi.fn() }
    mocks.charts.push(chart)
    return chart
  }),
}))
vi.mock('echarts/charts', () => ({ BarChart: {}, PieChart: {} }))
vi.mock('echarts/components', () => ({ GridComponent: {}, TooltipComponent: {}, LegendComponent: {}, AriaComponent: {} }))
vi.mock('echarts/renderers', () => ({ SVGRenderer: {} }))

const wrappers: VueWrapper[] = []
let observers: Array<{ observe: ReturnType<typeof vi.fn>; disconnect: ReturnType<typeof vi.fn> }>
type FixtureSide = BeichenReconcileSide & {
  requests: number
  completeness: 'complete' | 'partial' | 'missing'
  tokens_missing: number
  charged_tokens_missing_calls: number
}
type FixtureLine = { local: FixtureSide; upstream: FixtureSide; margin_available: boolean }
type ReconcileFixture = Omit<ReconcileData, 'totals' | 'models' | 'keys'> & {
  coverage: ReconcileData['coverage'] & { comparable_days: number; verified_matched_complete_token_calls: number }
  totals: Pick<FixtureLine, 'local' | 'upstream'> & { money: ReconcileData['totals']['money'] & { margin_available: boolean } }
  models: (ReconcileData['models'][number] & FixtureLine & { credential_id: string; label: string | null })[]
  keys: (ReconcileData['keys'][number] & FixtureLine)[]
}

function side(tokens = 0, credits = '0', overrides: Partial<FixtureSide> = {}): FixtureSide {
  return {
    tokens, credits, input_tokens: tokens, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0,
    requests: 1, completeness: 'complete', tokens_missing: 0, charged_tokens_missing_calls: 0, ...overrides,
  }
}

function absentSide() {
  return side(0, '0', { requests: 0, completeness: 'missing', source: null })
}

function response(range: BeichenUsageRange = 'all'): ReconcileFixture {
  return {
    range, start: range === 'all' ? null : '2026-11-19T16:00:00Z', end: '2026-11-20T16:00:00Z', timezone: 'Asia/Shanghai',
    comparable_only: null, unmatched_upstream: [],
    unmatched_total: 0, unmatched_next_cursor: null, unmatched_scope: 'observed',
    coverage: {
      comparable: true, eligible_dates: [], excluded_days: [], days_expected: 2, days_present: 2, comparable_days: 1, missing_days: [],
      pending_calls: 3, unpriced_calls: 2, multiplier_mixed: true, coverage_kind: 'full',
      verified_matched_calls: 0, verified_matched_complete_token_calls: 0,
    },
    totals: {
      local: side(3000, '165'), upstream: side(2000, '0', { requests: 4 }),
      money: { student_yuan: '1.65', base_yuan: '1.5', actual_yuan: '1.25', margin_yuan: '0.4', margin_rate: '0.242424', margin_available: true },
    },
    models: [
      {
        model: '同名模型', credential_id: 'channel-1', label: '测试渠道', match_status: 'matched', completeness: 'complete', local: side(2000, '110'), upstream: side(1800),
        student_yuan: '1.1', base_yuan: '1', actual_yuan: '1', margin_yuan: '0.1', margin_available: true,
        local_share: '0.666667', upstream_share: '0.9', school_absorbed_credits: '2.5',
        trial_credits: '1.05', trial_unpriced_calls: 0,
      },
      {
        model: '同名模型', credential_id: 'channel-2', label: '备用渠道', match_status: 'local_only', completeness: 'partial', local: side(1000, '55'), upstream: absentSide(),
        student_yuan: '0.55', base_yuan: '0.5', actual_yuan: null, margin_yuan: null, margin_available: false,
        local_share: '0.333333', upstream_share: '0', school_absorbed_credits: '0',
      },
      {
        model: '北辰独有模型', credential_id: 'channel-1', label: '测试渠道', match_status: 'upstream_only', completeness: 'partial', local: absentSide(), upstream: side(200),
        student_yuan: '0', base_yuan: '0', actual_yuan: '0.25', margin_yuan: '-0.25', margin_available: true,
        local_share: '0', upstream_share: '0.1', school_absorbed_credits: null,
      },
    ],
    keys: [{
      credential_id: 'channel-1', label: '测试渠道', completeness: 'complete', local: side(3000, '165'), upstream: side(2000),
      student_yuan: '1.65', base_yuan: '1.5', actual_yuan: '1.25', margin_yuan: '0.4', margin_available: true, school_absorbed_credits: '2.5',
    }],
  }
}

function unmatchedRow(index: number): ReconcileData['unmatched_upstream'][number] {
  return {
    upstream_user_id: '1', row_id: String(index), occurred_at: '2026-11-20T12:00:00+08:00', model: '分页模型',
    credential_id: 'channel-1', label: '测试渠道', input_tokens: index, output_tokens: 0,
    cache_read_tokens: 0, cache_write_tokens: 0, request_id: null, receipt_id: null,
    local_status: null, local_source: null,
  }
}

function firstUnmatchedPage(cursor: string, range?: BeichenUsageRange): ReconcileFixture {
  return {
    ...response(range), unmatched_upstream: Array.from({ length: 50 }, (_, index) => unmatchedRow(index + 1)),
    unmatched_total: 51, unmatched_next_cursor: cursor,
  }
}

function emptyResponse(): ReconcileFixture {
  return {
    ...response(), models: [], keys: [],
    totals: {
      local: absentSide(), upstream: absentSide(),
      money: { student_yuan: '0', base_yuan: '0', actual_yuan: null, margin_yuan: null, margin_rate: null, margin_available: false },
    },
    coverage: {
      comparable: false, eligible_dates: [], excluded_days: [], days_expected: 0, days_present: 0, missing_days: [], pending_calls: 0, unpriced_calls: 0, multiplier_mixed: false,
      coverage_kind: 'none', comparable_days: 0, verified_matched_calls: 0, verified_matched_complete_token_calls: 0,
    },
  }
}

function button(view: VueWrapper, text: string) {
  const found = view.findAll('button').find(item => item.text() === text)
  if (!found) throw new Error(`没有找到按钮：${text}`)
  return found
}

function mountView() {
  const view = mount(BeichenReconcile, { props: { providerId: 'beichen' } })
  wrappers.push(view)
  return view
}

async function openModels(view: VueWrapper) {
  const disclosure = view.get('details.model-reconciliation')
  const element = disclosure.element as HTMLDetailsElement
  element.open = true
  await disclosure.trigger('toggle')
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((done, fail) => { resolve = done; reject = fail })
  return { promise, resolve, reject }
}

it('用公开日账对账时保留 USD 金额、来源和模型覆盖率', async () => {
  const data = response()
  const upstream = side(32598, '0', {
    requests: 13, unit: 'USD', actual_cost: '0.004670784', source: 'key_usage', website_key_ids: [41, 42],
  })
  data.totals.upstream = upstream
  Object.assign(data.totals.money, { actual_yuan: null, margin_yuan: null, margin_available: false })
  data.keys[0].upstream = {
    ...upstream,
    website_keys: [
      { website_key_id: 41, requests: 12, amounts: [{ actual_cost: '0.0032', unit: 'USD' }] },
      { website_key_id: 42, requests: 1, amounts: [{ actual_cost: '0.001470784', unit: 'USD' }] },
    ],
  }
  data.models[0].upstream = { ...upstream, actual_cost: '0.0032' }
  Object.assign(data.coverage, { key_usage_days: 2, key_usage_model_days: 1, stale_key_usage_days: 1 })
  mocks.reconciliation.mockResolvedValueOnce(data)
  const view = mountView()
  await flushPromises()
  const amount = view.get('[data-kpi="actual-yuan"]')
  expect(amount.text()).toContain('0.004670784')
  expect(amount.text()).toContain('USD')
  expect(amount.text()).not.toContain('元')
  expect(amount.attributes('data-source')).toBe('key_usage')
  expect(view.get('.model-details tbody').text()).toContain('0.0032 USD')
  expect(view.get('.key-details tbody').text()).toContain('0.004670784 USD')
  expect(view.get('.key-details tbody').text()).toContain('官网 Key 41 · 12 笔 · 0.0032 USD')
  expect(view.get('.key-details tbody').text()).toContain('官网 Key 42 · 1 笔 · 0.001470784 USD')
  expect(view.get('[aria-label="范围与覆盖"]').text()).toContain('1 / 2（50%）')
  expect(button(view, '金额对比').attributes('disabled')).toBeDefined()
})

it('USD 与北辰余额单位分项展示，不生成混合合计', async () => {
  const data = response()
  const mixed = side(0, '27.5', {
    unit: null, mixed_units: true, actual_cost: null,
    amounts_by_unit: [
      { unit: 'USD', actual_cost: '3.5346' },
      { unit: 'CNY', actual_cost: '0.25' },
    ],
  })
  data.totals.upstream = mixed
  Object.assign(data.totals.money, { actual_yuan: null, margin_yuan: null, margin_rate: null, margin_available: false })
  data.models[0].upstream = mixed
  mocks.reconciliation.mockResolvedValueOnce(data)
  const view = mountView()
  await flushPromises()
  const amount = view.get('[data-kpi="actual-yuan"]')
  expect(amount.text()).toContain('3.5346 USD')
  expect(amount.text()).toContain('0.25 CNY')
  expect(amount.text()).not.toContain('3.7846')
  expect(view.get('[aria-label="金额与可比状态"]').text()).toContain('差额不可比')
})

beforeEach(() => {
  mocks.reconciliation.mockReset().mockImplementation(async (_id: string, range: BeichenUsageRange) => response(range))
  mocks.charts.length = 0
  observers = []
  vi.stubGlobal('ResizeObserver', class {
    observe = vi.fn()
    disconnect = vi.fn()
    constructor() { observers.push(this) }
  })
  vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: false })))
})

afterEach(() => {
  wrappers.splice(0).forEach(view => view.unmount())
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('北辰区间对账', () => {
  it('默认读取总计，依次显示覆盖、两侧各自笔数和 Token、金额、模型及逐笔', async () => {
    const view = mountView()
    expect(view.get('[role="status"]').text()).toContain('正在读取北辰对账')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenCalledWith('beichen', 'all', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(button(view, '总计').attributes('aria-pressed')).toBe('true')
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('3,000')
    expect(view.get('[data-kpi="local-tokens"]').text()).toContain('已记录 1 笔')
    const upstream = view.get('[data-kpi="upstream-tokens"]')
    expect(upstream.get('span').text()).toBe('北辰账单')
    expect(upstream.get('strong').text()).toBe('2,000')
    expect(upstream.text()).toContain('已观察 4 笔')
    expect(view.get('[data-kpi="student-yuan"] strong').text()).toBe('1.65')
    expect(view.get('[data-kpi="student-yuan"] small').text()).toContain('165 积分 ÷ 100 = 1.65 元')
    expect(view.get('[data-kpi="actual-yuan"] strong').text()).toBe('1.25')
    expect(view.get('[data-kpi="margin-yuan"] strong').text()).toBe('+0.4')
    expect(view.get('[data-kpi="margin-yuan"] strong').classes()).toContain('positive')
    expect(view.get('.key-details tbody').text()).toContain('测试渠道')
    expect(view.get('.model-details tbody').text()).toContain('1.05 积分')
    expect(view.text()).toContain('全部已记录数据')
    expect(view.text()).toContain('基础成本 1.5 元（北辰余额单位）')
    expect(view.get('[aria-label="金额与可比状态"]').text()).toContain('差额率 24.2%')
    const ordered = ['[aria-label="范围与覆盖"]', '[aria-label="两侧 Token 与笔数"]', '[aria-label="金额与可比状态"]',
      '.model-details', '.key-details', '[aria-label="尚未关联到已验证扣款的北辰流水"]', '[aria-label="近期逐笔对账"]']
    const sections = view.findAll(ordered.join(', ')).map(section => section.element)
    expect(sections).toEqual(ordered.map(selector => view.get(selector).element))
    const tokens = view.get('[aria-label="两侧 Token 与笔数"]')
    expect(tokens.text()).toContain('汇总 Token 也不能直接相减')
    expect(tokens.findAll('[data-kpi]')).toHaveLength(2)
    expect(view.get('[aria-label="对账结论"]').text()).toContain('金额差额 +0.4')
    expect(view.findAll('details[open] > summary').map(node => node.text())).toEqual([
      '金额与 Token 明细', '模型与渠道明细',
    ])
    expect(view.get('details.model-reconciliation tbody').text()).toContain('同名模型')
    expect(view.get('[aria-label="尚未关联到已验证扣款的北辰流水"]').element.closest('details')?.hasAttribute('open')).toBe(false)
    expect(button(view, '近期逐笔对账').attributes('aria-expanded')).toBe('false')
  })

  it('切换当天和本月时重新请求并显示北京时间区间', async () => {
    const view = mountView()
    await flushPromises()
    await button(view, '当天').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'day', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(button(view, '当天').attributes('aria-pressed')).toBe('true')
    expect(view.text()).toContain('2026-11-20 起')
    expect(view.text()).toContain('截至 2026-11-21 00:00')
    await button(view, '本月').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'month', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(button(view, '本月').attributes('aria-pressed')).toBe('true')
  })

  it('晚到的旧范围响应和错误不能覆盖新的选择', async () => {
    const old = deferred<ReconcileData>()
    mocks.reconciliation.mockReturnValueOnce(old.promise)
    const view = mountView()
    await button(view, '当天').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation.mock.calls[0][2].signal.aborted).toBe(true)
    old.resolve({ ...response(), totals: { ...response().totals, local: side(9999) } })
    await flushPromises()
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('3,000')
    const lateError = deferred<ReconcileData>()
    mocks.reconciliation.mockReturnValueOnce(lateError.promise)
    await button(view, '本月').trigger('click')
    await button(view, '总计').trigger('click')
    await flushPromises()
    lateError.reject(new Error('过期错误'))
    await flushPromises()
    expect(view.find('[role="alert"]').exists()).toBe(false)
    expect(button(view, '总计').attributes('aria-pressed')).toBe('true')
  })

  it('切换供应商时清除旧数据并请求对应的供应商', async () => {
    const view = mountView()
    await flushPromises()
    const next = deferred<ReconcileData>()
    mocks.reconciliation.mockReturnValueOnce(next.promise)
    await view.setProps({ providerId: 'another' })
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('another', 'all', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(view.find('[data-kpi="local-tokens"]').exists()).toBe(false)
    next.resolve(response())
    await flushPromises()
    expect(view.find('[data-kpi="local-tokens"]').exists()).toBe(true)
  })

  it('同名模型按渠道分行，区分双方和单边记录', async () => {
    const view = mountView()
    await flushPromises()
    await openModels(view)
    const rows = view.findAll('.model-details tbody tr')
    expect(rows.map(row => row.get('.status-pill').text())).toEqual(['两边均有记录', '仅本地有记录', '仅北辰有记录'])
    expect(rows[0].get('th').text()).toBe('同名模型测试渠道')
    expect(rows[1].get('th').text()).toBe('同名模型备用渠道')
    expect(view.getComponent(CompareBars).props('categories').slice(0, 2)).toEqual(['同名模型 · 测试渠道', '同名模型 · 备用渠道'])
    expect(view.text()).not.toContain('已匹配')
    expect(view.text()).toContain('可逐笔关联 0 笔')
    expect(rows[0].classes()).not.toContain('unmatched-row')
    expect(rows[1].classes()).toContain('unmatched-row')
    expect(rows[1].get('.status-pill').classes()).toContain('local_only')
    expect(rows[2].get('.status-pill').classes()).toContain('upstream_only')
    expect(rows[0].get('[data-label="记录情况"]').text()).toContain('Token 回报完整')
    expect(rows[1].get('[data-label="记录情况"]').text()).toContain('Token 部分回报')
    expect(rows[0].get('.positive').text()).toBe('+0.1')
    expect(rows[2].get('.negative').text()).toBe('-0.25')
  })

  it('列出全部缺失日期，区间差额不可比，逐笔关联单列', async () => {
    const result = response()
    Object.assign(result.coverage, {
      days_expected: 12, days_present: 2, coverage_kind: 'partial',
      missing_days: Array.from({ length: 10 }, (_, index) => `2026-11-${index + 10}`),
      verified_matched_calls: 7, verified_matched_complete_token_calls: 5,
    })
    result.totals.local.requests = 8
    result.totals.money.margin_available = false
    result.models.forEach(row => { row.margin_available = false })
    result.keys[0].margin_available = false
    mocks.reconciliation.mockResolvedValueOnce(result)
    const view = mountView()
    await flushPromises()
    const card = view.get('[aria-label="范围与覆盖"]')
    const [channelDays, completeDays] = card.findAll('dl > div')
    expect(completeDays.get('dt').text()).toBe('渠道均已同步的日期')
    expect(completeDays.get('dd').text()).toContain('1 天')
    expect(channelDays.get('dt').text()).toContain('渠道账日')
    expect(channelDays.get('dd').text()).toContain('2 / 12')
    const coverage = card.text()
    expect(coverage).toContain('部分同步')
    expect(coverage).toContain('2026-11-10')
    expect(coverage).toContain('2026-11-19')
    expect(coverage).toContain('可逐笔关联 7 笔，其中本地 Token 四项完整 5 笔')
    expect(view.get('[aria-label="金额与可比状态"]').text()).toContain('部分账日尚未同步')
    expect(coverage).not.toContain('%')
    expect(coverage).not.toContain('差额率')
    expect(view.get('[aria-label="金额与可比状态"]').text()).toContain('不能统一按 1.10 倍推算差额')
    const calls = card.get('.coverage-facts').text()
    expect(calls).not.toContain('待核账请求')
    expect(calls).toContain('无报价调用 2 笔')
    expect(view.get('[data-kpi="margin-yuan"] strong').text()).toBe('差额不可比')
    expect(view.findAll('[data-label="金额差额"]').map(cell => cell.text())).toEqual(Array(4).fill('不可比'))
  })

  it('区分同步齐全的自然日和严格视图实际纳入的日期', async () => {
    const result = response()
    const eligibleDates = ['2026-11-19']
    result.coverage.covered_dates = ['2026-11-19', '2026-11-20']
    result.coverage.comparable_days = 2
    result.coverage.eligible_dates = eligibleDates
    result.comparable_only = {
      coverage: { ...result.coverage, covered_dates: eligibleDates, comparable_days: 1 },
      totals: result.totals, models: result.models, keys: result.keys,
    }
    mocks.reconciliation.mockResolvedValueOnce(result).mockResolvedValueOnce({ ...result, unmatched_scope: 'comparable' })
    const view = mountView()
    await flushPromises()
    const card = view.get('[aria-label="范围与覆盖"]')
    expect(card.findAll('dd')[1].text()).toBe('2 天')
    expect(card.text()).toContain('渠道均已同步的日期 2026-11-19、2026-11-20')
    await button(view, '仅完整可比账日').trigger('click')
    await flushPromises()
    expect(card.findAll('dd')[1].text()).toBe('1 天')
    expect(card.text()).toContain('纳入严格汇总的账日（1 天）2026-11-19')
  })

  it('在柱状图下方按模型显示两侧的 Token 百分比和差额', async () => {
    const view = mountView()
    await flushPromises()
    await openModels(view)
    const donuts = view.findAllComponents({ name: 'CreditDonut' })
    expect(donuts).toHaveLength(2)
    expect(donuts[0].props('segments')[0].displayValue).toBe('66.7%')
    expect(donuts[1].props('segments')[0].displayValue).toBe('90%')
    const table = view.get('table.bars-data')
    expect(table.element.parentElement?.classList.contains('sr-only')).toBe(true)
    expect(table.get('caption').text()).toContain('Token')
    expect(table.findAll('tbody tr')).toHaveLength(3)
    expect(table.findAll('tbody tr')[0].text()).toContain('2,000')
    const [first, , third] = view.findAll('.model-details tbody tr')
    expect(first.get('[data-label="本地占比"].numeric-cell').text()).toBe('66.7%')
    expect(first.get('[data-label="北辰占比"].numeric-cell').text()).toBe('90%')
    expect(third.get('[data-label="本地占比"].numeric-cell').text()).toBe('—')
    expect(third.get('[data-label="北辰占比"].numeric-cell').text()).toBe('10%')
    expect(first.get('[data-label="金额差额"].numeric-cell').text()).toBe('+0.1')
  })

  it('学校承担区分超限金额、未触顶和历史未统计', async () => {
    const result = response()
    result.models[0].school_absorbed_credits = '0.000000000001'
    result.keys[0].school_absorbed_credits = result.models[0].school_absorbed_credits
    result.models[2] = { ...result.models[2], match_status: 'matched', local: side(200, '25') }
    mocks.reconciliation.mockResolvedValueOnce(result)
    const view = mountView()
    await flushPromises()
    expect(view.get('.model-details thead').text()).toContain('学校承担')
    expect(view.get('.key-details thead').text()).toContain('学校承担')
    expect(view.findAll('.model-details [data-label="学校承担"].numeric-cell').map(cell => cell.text())).toEqual(['0.00000000000001', '未触顶', '未统计'])
    expect(view.get('.key-details [data-label="学校承担"].numeric-cell').text()).toBe('0.00000000000001')
    expect(view.text()).toContain('学校承担含超过学生额度上限的部分和关账后核实的成本')
  })

  it('金额切换使用元，不重复将后端金额除以一百', async () => {
    const view = mountView()
    await flushPromises()
    await openModels(view)
    expect(view.getComponent(CompareBars).props('left')).toEqual([2000, 1000, null])
    expect(view.getComponent(CompareBars).props('right')).toEqual([1800, null, 200])
    await button(view, '金额对比').trigger('click')
    const bars = view.getComponent(CompareBars)
    expect(bars.props('unit')).toBe('元（北辰余额单位）')
    expect(bars.props('left')).toEqual([1.1, 0.55, 0])
    expect(bars.props('right')).toEqual([1, null, 0.25])
    expect(view.get('table.bars-data caption').text()).toContain('学生已扣与北辰实扣')
    expect(view.get('table.bars-data tbody').text()).toContain('0.25')
    await button(view, '各侧 Token').trigger('click')
    expect(bars.props('unit')).toBe('Token')
    expect(mocks.reconciliation).toHaveBeenCalledTimes(1)
  })

  it('两边均有记录时仍区分真实零 Token 和已扣款但缺项', async () => {
    const result = response()
    result.models[0].local = side()
    result.models[0].upstream = side()
    const incomplete = side(0, '55', { completeness: 'missing', charged_tokens_missing_calls: 1 })
    result.models[1] = { ...result.models[1], match_status: 'matched', local: incomplete, upstream: side(100) }
    result.totals.local = { ...incomplete, requests: 2 }
    result.totals.upstream = side(0, '0', { completeness: 'partial' })
    mocks.reconciliation.mockResolvedValueOnce(result)
    const view = mountView()
    await flushPromises()
    await openModels(view)
    expect(view.getComponent(CompareBars).props('left')).toEqual([0, null, null])
    expect(view.getComponent(CompareBars).props('right')).toEqual([0, 100, 200])
    const [reported, missing] = view.findAll('.model-details tbody tr')
    expect(reported.get('[data-label="本地 Token"]').text()).toBe('0')
    expect(missing.get('[data-label="本地 Token"]').text()).toBe('—')
    expect(missing.get('[data-label="记录情况"]').text()).toContain('已扣款但 Token 不完整 1 笔')
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('—')
    expect(view.get('[data-kpi="upstream-tokens"] strong').text()).toBe('0')
    expect(view.get('[data-kpi="upstream-tokens"]').text()).toContain('已知 Token 小计')
    expect(view.get('[data-kpi="upstream-tokens"]').text()).toContain('Token 部分回报')
  })

  it('407,505 个待归类 Token 已含在 598,363 中', async () => {
    const result = response()
    result.totals.local = side(598363, '0', {
      input_tokens: 190858, tokens_missing: 407505, completeness: 'partial',
    })
    result.coverage.pending_calls = 15
    const previous = response()
    previous.totals.local = side(37, '0', { tokens_missing: 37, completeness: 'partial' })
    mocks.reconciliation.mockResolvedValueOnce(previous).mockResolvedValueOnce(result)
    const view = mountView()
    await flushPromises()
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('37')
    expect(view.get('[data-kpi="local-tokens"]').text()).toContain('已计入本地总量、待归类 37 Token')
    await button(view, '刷新对账').trigger('click')
    await flushPromises()
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('598,363')
    const local = view.get('[data-kpi="local-tokens"]')
    expect(local.text()).toContain('已计入本地总量、待归类 407,505 Token。')
    expect(view.get('.coverage-facts').text()).not.toContain('待核账请求')
  })

  it('按所选账日同时切换汇总、模型和未关联流水，并保留未知与零', async () => {
    const result = response()
    const dates = ['2026-11-19']
    result.coverage.eligible_dates = dates
    result.comparable_only = {
      coverage: { ...result.coverage, eligible_dates: dates, pending_calls: 0 },
      totals: { ...result.totals, local: side(150) }, models: result.models.slice(0, 1), keys: result.keys,
    }
    const receipt: ReconcileData['unmatched_upstream'][number] = {
      upstream_user_id: '1', row_id: '9', occurred_at: '2026-11-19T23:59:59+08:00', model: '原模型',
      credential_id: 'channel-1', label: '测试渠道', input_tokens: 123, output_tokens: null,
      cache_read_tokens: 0, cache_write_tokens: null, request_id: 'client:123', receipt_id: null,
      local_status: 'pending_review', local_source: 'unique_claim',
    }
    result.unmatched_upstream = [receipt, { ...receipt, row_id: '10', occurred_at: '2026-11-20T00:00:00+08:00' }]
    result.unmatched_total = 2
    const strictResult = {
      ...result, unmatched_scope: 'comparable' as const, unmatched_total: 1, unmatched_upstream: [receipt],
    }
    mocks.reconciliation.mockResolvedValueOnce(result).mockResolvedValueOnce(strictResult).mockResolvedValueOnce(result)
    const view = mountView()
    await flushPromises()
    const card = view.get('[aria-label="尚未关联到已验证扣款的北辰流水"]')
    expect(card.findAll('tbody tr')).toHaveLength(2)
    await button(view, '仅完整可比账日').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', { unmatchedScope: 'comparable', signal: expect.any(AbortSignal) })
    expect(card.findAll('tbody tr')).toHaveLength(1)
    expect(card.get('tbody').text()).toContain('2026-11-19 23:59:59')
    expect(card.get('[data-label="输出"]').text()).toBe('—')
    expect(card.get('[data-label="缓存读"]').text()).toBe('0')
    expect(card.findAll('[data-label="本地关联"]')[0].text()).toBe('唯一认领 · 本地待核')
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('150')
    expect(view.get('[aria-label="两侧 Token 与笔数"]').text()).toContain('即使账日完整，汇总 Token 也不能直接相减')
    expect(view.get('[data-kpi="margin-yuan"] strong').text()).toBe('+0.4')
    expect(view.findAll('.model-details tbody tr')).toHaveLength(1)
    expect(view.get('.coverage-facts').text()).not.toContain('待核账请求')
    await button(view, '全部已观察').trigger('click')
    await flushPromises()
    expect(card.findAll('tbody tr')).toHaveLength(2)
  })

  it('未关联流水按服务端游标翻页，前后页不重复', async () => {
    const first = firstUnmatchedPage('next-page')
    const second = { ...response(), unmatched_upstream: [unmatchedRow(51)], unmatched_total: 51 }
    mocks.reconciliation.mockResolvedValueOnce(first).mockResolvedValueOnce(second).mockResolvedValueOnce(first)
    const view = mountView()
    await flushPromises()
    const card = view.get('[aria-label="尚未关联到已验证扣款的北辰流水"]')
    expect(card.findAll('tbody tr')).toHaveLength(50)
    expect(card.get('caption').text()).toContain('已归档未关联 51 笔')
    await card.findAll('button').find(item => item.text() === '下一页')!.trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', {
      unmatchedScope: 'observed', unmatchedCursor: 'next-page', signal: expect.any(AbortSignal),
    })
    expect(card.findAll('tbody tr')).toHaveLength(1)
    expect(card.get('tbody').text()).toContain('51')
    await card.findAll('button').find(item => item.text() === '上一页')!.trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(card.findAll('tbody tr')).toHaveLength(50)
  })

  it('旧翻页仍在读取时切换账期，新账期仍可翻到下一页', async () => {
    const oldPage = deferred<ReconcileData>()
    mocks.reconciliation
      .mockResolvedValueOnce(firstUnmatchedPage('all-next'))
      .mockReturnValueOnce(oldPage.promise)
      .mockResolvedValueOnce(firstUnmatchedPage('month-next', 'month'))
      .mockResolvedValueOnce({ ...response('month'), unmatched_upstream: [unmatchedRow(51)], unmatched_total: 51 })
    const view = mountView()
    await flushPromises()
    await button(view, '下一页').trigger('click')
    expect(button(view, '下一页').attributes('disabled')).toBeDefined()
    await button(view, '本月').trigger('click')
    await flushPromises()
    expect(button(view, '下一页').attributes('disabled')).toBeUndefined()
    await button(view, '下一页').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'month', {
      unmatchedScope: 'observed', unmatchedCursor: 'month-next', signal: expect.any(AbortSignal),
    })
    oldPage.resolve(response())
    await flushPromises()
    expect(view.get('[aria-label="未关联流水翻页"]').text()).toContain('第 2 / 2 页')
    expect(view.get('[aria-label="尚未关联到已验证扣款的北辰流水"] tbody').text()).toContain('51')
  })

  it('下一页失败后重试同一个游标，之后仍可回上一页', async () => {
    const first = firstUnmatchedPage('next-page')
    mocks.reconciliation
      .mockResolvedValueOnce(first)
      .mockRejectedValueOnce(new Error('测试翻页失败'))
      .mockResolvedValueOnce({ ...response(), unmatched_upstream: [unmatchedRow(51)], unmatched_total: 51 })
      .mockResolvedValueOnce(first)
    const view = mountView()
    await flushPromises()
    await button(view, '下一页').trigger('click')
    await flushPromises()
    expect(view.get('[aria-label="未关联流水翻页"]').text()).toContain('第 1 / 2 页')
    await button(view, '重试本页').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', {
      unmatchedScope: 'observed', unmatchedCursor: 'next-page', signal: expect.any(AbortSignal),
    })
    expect(view.get('[aria-label="未关联流水翻页"]').text()).toContain('第 2 / 2 页')
    expect(view.find('[role="alert"]').exists()).toBe(false)
    await button(view, '上一页').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(view.get('[aria-label="未关联流水翻页"]').text()).toContain('第 1 / 2 页')
  })

  it('分页位置失效后从第一页同时刷新归档和汇总', async () => {
    const first = firstUnmatchedPage('outdated-cursor')
    const refreshed = firstUnmatchedPage('current-cursor')
    refreshed.totals.local.tokens = 3_100
    mocks.reconciliation.mockResolvedValueOnce(first)
      .mockRejectedValueOnce(new APIError('', 400, 'VALIDATION_ERROR'))
      .mockResolvedValueOnce(refreshed)
    const view = mountView()
    await flushPromises()
    await button(view, '下一页').trigger('click')
    await flushPromises()
    expect(view.get('[role="alert"]').text()).toContain('分页位置已失效')
    expect(button(view, '下一页').attributes('disabled')).toBeDefined()
    await button(view, '从第一页刷新').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(view.get('[aria-label="未关联流水翻页"]').text()).toContain('第 1 / 2 页')
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('3,100')
    expect(button(view, '下一页').attributes('disabled')).toBeUndefined()
  })

  it.each([
    new APIError('', 401, 'UNAUTHORIZED'),
    new APIError('', 403, 'FORBIDDEN'),
    new APIError('', 409, 'SESSION_CHANGED'),
  ])('翻页发生权限或会话错误时撤下旧逐笔，重试从第一页开始（$code）', async denial => {
    const first = firstUnmatchedPage('next-page')
    first.pending_settlement = workerStatus('running', 1)
    mocks.reconciliation.mockResolvedValueOnce(first).mockRejectedValueOnce(denial).mockResolvedValueOnce(first)
    const view = mountView()
    await flushPromises()
    const card = view.get('[aria-label="尚未关联到已验证扣款的北辰流水"]')
    expect(card.findAll('tbody tr')).toHaveLength(50)
    await button(view, '下一页').trigger('click')
    await flushPromises()
    expect(card.find('tbody').exists()).toBe(false)
    expect(view.find('[aria-label="自动结算状态"]').exists()).toBe(false)
    expect(card.get('[role="alert"]').text()).toContain('重试本页')
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('3,000')
    await button(view, '重试本页').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', { unmatchedScope: 'observed', signal: expect.any(AbortSignal) })
    expect(card.findAll('tbody tr')).toHaveLength(50)
  })

  it('严格视图读取中或失败时不显示空态，重试成功后才显示', async () => {
    const strictPage = deferred<ReconcileData>()
    mocks.reconciliation
      .mockResolvedValueOnce(firstUnmatchedPage('next-page'))
      .mockReturnValueOnce(strictPage.promise)
      .mockResolvedValueOnce({ ...response(), unmatched_scope: 'comparable' })
    const view = mountView()
    await flushPromises()
    const card = view.get('[aria-label="尚未关联到已验证扣款的北辰流水"]')
    await button(view, '仅完整可比账日').trigger('click')
    expect(card.get('[role="status"]').text()).toContain('读取未关联流水中')
    expect(card.text()).not.toContain('暂无未关联记录')
    strictPage.reject(new Error('测试严格视图失败'))
    await flushPromises()
    expect(card.get('[role="alert"]').text()).toContain('北辰未关联流水读取失败')
    expect(card.text()).not.toContain('暂无未关联记录')
    await button(view, '重试本页').trigger('click')
    await flushPromises()
    expect(mocks.reconciliation).toHaveBeenLastCalledWith('beichen', 'all', { unmatchedScope: 'comparable', signal: expect.any(AbortSignal) })
    expect(card.text()).toContain('暂无未关联记录')
  })

  it('严格视图没有入选日期时显示不可比', async () => {
    const result = response()
    result.coverage.excluded_days = [{ date: '2026-11-20', reasons: ['open_day', 'incompatible_unit'] }]
    mocks.reconciliation.mockResolvedValueOnce(result).mockResolvedValueOnce({ ...result, unmatched_scope: 'comparable' })
    const view = mountView()
    await flushPromises()
    await button(view, '仅完整可比账日').trigger('click')
    await flushPromises()
    expect(view.text()).toContain('当前范围无完整可比账日，金额差额不可比')
    expect(view.get('details').text()).toContain('2026-11-20 · 账日尚未结束、金额单位不可比')
    expect(view.find('[data-kpi="margin-yuan"]').exists()).toBe(false)
  })

  it('首屏提示坏行隔离，覆盖详情用中文解释原因', async () => {
    const result = response()
    result.coverage.rejected_rows = 1
    result.coverage.rejection_reasons = ['invalid_actual_cost']
    mocks.reconciliation.mockResolvedValueOnce(result)
    const view = mountView()
    await flushPromises()
    expect(view.get('[aria-label="对账结论"]').text()).toContain('已隔离 1 条异常流水')
    expect(view.get('[aria-label="范围与覆盖"]').text()).toContain('实扣金额格式无效')
    expect(view.text()).not.toContain('invalid_actual_cost')
    expect(view.get('[data-kpi="actual-yuan"] strong').text()).toBe('1.25')
  })

  it('小于一积分的扣费正确换算为元，负差额使用红色', async () => {
    const result = response()
    result.totals.local.credits = '0.5'
    result.totals.money = { student_yuan: '0.005', base_yuan: '0.004545', actual_yuan: '0.006', margin_yuan: '-0.001', margin_rate: '-0.2', margin_available: true }
    mocks.reconciliation.mockResolvedValueOnce(result)
    const view = mountView()
    await flushPromises()
    expect(creditsToYuan('0.5')).toBe('0.005')
    expect(view.get('[data-kpi="student-yuan"] strong').text()).toBe('0.005')
    expect(view.get('[data-kpi="student-yuan"] small').text()).toContain('0.5 积分 ÷ 100 = 0.005 元')
    expect(view.get('[data-kpi="margin-yuan"] strong').text()).toBe('-0.001')
    expect(view.get('[data-kpi="margin-yuan"] strong').classes()).toContain('negative')
  })

  it('读取失败给出重试，重试成功后清除错误', async () => {
    mocks.reconciliation.mockRejectedValueOnce(new Error('测试失败'))
    const view = mountView()
    await flushPromises()
    expect(view.get('[role="alert"]').text()).toContain('北辰对账读取失败')
    expect(view.find('[data-kpi="local-tokens"]').exists()).toBe(false)
    await button(view, '重试').trigger('click')
    await flushPromises()
    expect(view.find('[role="alert"]').exists()).toBe(false)
    expect(view.find('[data-kpi="local-tokens"]').exists()).toBe(true)
  })

  it('空记录保留刷新入口和账日详情，未知金额保留空值', async () => {
    mocks.reconciliation.mockResolvedValueOnce(emptyResponse())
    const view = mountView()
    await flushPromises()
    expect(view.text()).toContain('当前范围暂无对账记录')
    expect(button(view, '刷新对账').exists()).toBe(true)
    expect(view.get('details summary').text()).toBe('账日范围与覆盖')
    expect(view.get('[data-kpi="local-tokens"] strong').text()).toBe('0')
    expect(view.get('[data-kpi="upstream-tokens"] strong').text()).toBe('—')
    expect(view.get('[data-kpi="margin-yuan"] strong').text()).toBe('差额不可比')
    expect(view.text()).toContain('暂无已同步账日')
    expect(mocks.charts).toHaveLength(0)
  })
})

describe('分组柱状图', () => {
  it('使用 SVG 与受限提示框，响应 resize 并在卸载时释放图表', async () => {
    const remove = vi.spyOn(window, 'removeEventListener')
    const view = mount(CompareBars, { props: { categories: ['模型一'], left: [1234], right: [1200], leftLabel: '本地', rightLabel: '北辰', unit: 'Token' } })
    wrappers.push(view)
    const chart = mocks.charts[0]
    expect(chart.setOption).toHaveBeenCalledWith(expect.objectContaining({
      aria: expect.objectContaining({ enabled: true }),
      tooltip: expect.objectContaining({ confine: true }),
      series: [expect.objectContaining({ type: 'bar', name: '本地', data: [1234] }), expect.objectContaining({ type: 'bar', name: '北辰', data: [1200] })],
    }), true)
    const before = chart.resize.mock.calls.length
    window.dispatchEvent(new Event('resize'))
    expect(chart.resize).toHaveBeenCalledTimes(before + 1)
    await view.setProps({ unit: '元', left: [0.005], valueFormatter: (value: number) => String(value) })
    expect(view.get('table caption').text()).toContain('元')
    expect(view.get('tbody td').text()).toBe('0.005')
    view.unmount()
    wrappers.splice(wrappers.indexOf(view), 1)
    expect(chart.dispose).toHaveBeenCalledOnce()
    expect(observers[0].disconnect).toHaveBeenCalledOnce()
    expect(remove).toHaveBeenCalledWith('resize', expect.any(Function))
  })

  it('空数据不初始化图表，有数据后创建图表且缺失值不显示为零', async () => {
    const view = mount(CompareBars, { props: { categories: [], left: [], right: [], leftLabel: '本地', rightLabel: '北辰' } })
    wrappers.push(view)
    expect(view.get('[role="status"]').text()).toContain('暂无可比较的数据')
    expect(mocks.charts).toHaveLength(0)
    await view.setProps({ categories: ['缺失模型'], left: [null], right: [10] })
    await flushPromises()
    expect(mocks.charts).toHaveLength(1)
    expect(view.findAll('tbody td').map(cell => cell.text())).toEqual(['—', '10'])
    await view.setProps({ categories: [], left: [], right: [] })
    await flushPromises()
    expect(mocks.charts[0].dispose).toHaveBeenCalledOnce()
  })
})

function workerStatus(state: NonNullable<ReconcileData['pending_settlement']>['state'] = 'running',
  pending = 0): NonNullable<ReconcileData['pending_settlement']> {
  return {
    state, pending_calls: pending, overdue_calls: 0, retrying_calls: 0, window_seconds: 72 * 3600,
    terminal_policy_paused: false, next_retry_at: null, last_scan_at: '2026-11-20T04:00:00Z',
  }
}

describe('自动结算状态', () => {
  it.each([0, 3])('有 %i 笔待处理时首屏只给只读结论和一处后台状态', async pending => {
    const result = pending ? response() : emptyResponse()
    result.pending_settlement = workerStatus('running', pending)
    mocks.reconciliation.mockResolvedValue(result)
    const view = mountView()
    await flushPromises()

    const summaries = view.findAll('[aria-label="自动结算状态"]')
    expect(summaries).toHaveLength(1)
    expect(summaries[0].attributes('role')).toBe('status')
    expect(summaries[0].text()).toContain(pending ? '校内待结算 3 笔' : '当前无校内待结算调用')
    expect(summaries[0].find('button').exists()).toBe(false)
    expect(view.get('.reconcile-header').findAll('button').map(node => node.text())).toEqual(['刷新对账'])
    expect(view.findAll('details[open] > summary').map(node => node.text())).toEqual(
      pending ? ['金额与 Token 明细', '模型与渠道明细'] : ['金额与 Token 明细'],
    )
    expect(view.get('[aria-label="尚未关联到已验证扣款的北辰流水"]').element.closest('details')?.hasAttribute('open')).toBe(false)
    expect(button(view, '近期逐笔对账').attributes('aria-expanded')).toBe('false')
    expect(view.find('details details').exists()).toBe(false)
    expect(view.get('[aria-label="对账结论"]').text()).toContain(pending ? '金额差额 +0.4' : '当前范围暂无对账记录')
    expect(view.text()).not.toMatch(/只读回放|查看下一批|确认扣款|立即处理缺终态|待核账请求/)
    expect(view.findComponent(CompareBars).exists()).toBe(Boolean(pending))
    expect(mocks.reconciliation).toHaveBeenCalledTimes(1)
  })

  it('持续失败时就地告警，查看覆盖可追溯期限与排期，刷新后只显示最新状态', async () => {
    const failed = response()
    failed.pending_settlement = {
      ...workerStatus('retrying', 3), overdue_calls: 2, retrying_calls: 1, next_retry_at: '2026-11-20T04:03:00Z',
    }
    mocks.reconciliation.mockResolvedValueOnce(failed).mockResolvedValueOnce({ ...response(), pending_settlement: workerStatus() })
    const view = mountView()
    await flushPromises()

    const status = view.get('[aria-label="自动结算状态"]')
    expect(status.attributes('role')).toBe('alert')
    expect(status.text()).toContain('后台将重试 1 笔')
    expect(status.text()).toContain('到期未结 2 笔')
    expect(status.text()).not.toContain('最早重试')
    const coverage = view.get('[aria-label="范围与覆盖"]')
    expect(coverage.text()).toContain('证据等待期 72 小时')
    expect(coverage.get('time[datetime="2026-11-20T04:03:00Z"]').text()).toBe('2026-11-20 12:03')
    await button(view, '刷新对账').trigger('click')
    await flushPromises()
    const recovered = view.get('[aria-label="自动结算状态"]')
    expect(recovered.attributes('role')).toBe('status')
    expect(recovered.text()).toContain('当前无校内待结算调用')
    expect(recovered.text()).not.toMatch(/重试|到期未结/)
  })

  it.each([
    ['paused', '自动收口已暂停'], ['configuration_error', '证据等待期限配置无效'],
    ['stale', '未收到近期扫描状态'], ['failed', '最近一轮扫描失败'],
  ] as const)('状态 %s 不会显示为运行中', async (state, message) => {
    mocks.reconciliation.mockResolvedValueOnce({ ...response(), pending_settlement: workerStatus(state) })
    const view = mountView()
    await flushPromises()
    const status = view.get('[aria-label="自动结算状态"]')
    expect(status.attributes('role')).toBe('alert')
    expect(status.text()).toContain(message)
  })
})

it('类别筛选走服务端，归档总数、学校探活费用和状态读取故障可独立呈现', async () => {
  const row = { ...unmatchedRow(1), category: 'conflict', reason_codes: ['duplicate_archive_rows'], actual_cost: '0' }
  const initial = {
    ...response(), unmatched_total: 1534, unmatched_upstream: [row],
    unmatched_category_counts: { conflict: 1, missing_evidence: 1533 },
    pending_settlement: workerStatus('paused'),
    school_probe_expenses: { rows: 2, known_actual_cost: '0.019', unknown_cost_rows: 1 },
  }
  const filtered = {
    ...initial, unmatched_category: 'conflict', unmatched_filtered_total: 1,
    pending_settlement: { ...workerStatus(), state: 'unavailable' },
  }
  mocks.reconciliation.mockResolvedValueOnce(initial)
  const fetchFilter = vi.fn().mockResolvedValue(new Response(JSON.stringify({ data: filtered })))
  vi.stubGlobal('fetch', fetchFilter)
  const view = mountView()
  await flushPromises()

  expect(view.get('[aria-label="自动结算状态"]').text()).toContain('当前无校内待结算调用')
  expect(view.get('[aria-label="北辰流水待对账"]').text()).toContain('1,534 笔')
  expect(view.get('[aria-label="学校探活费用"]').text()).toContain('已知实扣 0.019 余额单位')
  expect(view.get('[aria-label="学校探活费用"]').text()).toContain('实扣未知 1 笔')
  const unmatched = view.get('[aria-label="尚未关联到已验证扣款的北辰流水"]')
  expect(unmatched.get('option[value="conflict"]').text()).toContain('冲突（1 笔）')
  await unmatched.get('select').setValue('conflict')
  await flushPromises()
  expect(fetchFilter.mock.calls[0][0]).toContain('unmatched_category=conflict')
  expect(unmatched.get('caption').text()).toContain('已归档未关联 1 笔')
  expect(unmatched.get('tbody').text()).toContain('时间窗内存在多条同号流水')
  expect(unmatched.get('tbody').text()).toContain('0 余额单位')
  expect(view.get('[aria-label="自动结算状态"]').text()).toContain('自动收口状态暂不可读')
  expect(view.get('[aria-label="自动结算状态"]').text()).not.toContain('当前无校内待结算调用')
  expect(view.get('[aria-label="北辰流水待对账"]').text()).toContain('1,534 笔')
})
