import { DOMWrapper, enableAutoUnmount, flushPromises, mount, RouterLinkStub } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { readFileSync } from 'node:fs'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '../../api/client'
import type { BeichenActivationDiagnostics, BeichenBatchEnableResult, BeichenModelUsage, BeichenPriceConditions, BeichenProbeResult, BeichenProbes, BeichenRebindPlan, BeichenStudentRouteDiagnostic, BeichenUsageRange, BeichenUsageTotals, BeichenWebsiteKey, BeichenWebsiteKeyInventory } from '../../api/types'
import BeichenModelUsageDrawer from '../../components/BeichenModelUsageDrawer.vue'
import BeichenPriceDrawer from '../../components/BeichenPriceDrawer.vue'
import BeichenSchoolModels from './BeichenSchoolModels.vue'
import { indexWebsiteKeyGroups, schoolCatalog, schoolTokenPriceAt, type TeacherBoundRoute, type TeacherCatalogModel, type TeacherOverview } from '../../utils/beichenModels'
import componentSource from './BeichenSchoolModels.vue?raw'
const beichenStyleSource = readFileSync('src/styles-beichen.css', 'utf8')

const api = vi.hoisted(() => ({
  models: vi.fn(),
  beichenOverview: vi.fn(), beichenWebsiteKeys: vi.fn(), refreshBeichenWebsiteKeys: vi.fn(),
  modelUsage: vi.fn(), enableBeichenModelsBatch: vi.fn(), enableBeichenModel: vi.fn(),
  updateModel: vi.fn(), syncBeichen: vi.fn(), setBeichenModelPrice: vi.fn(),
  requestBeichenProbes: vi.fn(), beichenProbes: vi.fn(),
  previewBeichenRebind: vi.fn(), applyBeichenRebind: vi.fn(),
  beichenCapabilities: vi.fn(),
}))
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }))
vi.mock('../../api/teacher', () => ({ teacherAPI: api }))
vi.mock('../../composables/useToast', () => ({ useToast: () => toast }))
const Dialog = defineComponent({ props: ['open', 'title'], template: '<section v-if="open" role="dialog" :aria-label="title"><h2>{{ title }}</h2><slot /></section>' })
const stubs = { AppDialog: Dialog, RouterLink: RouterLinkStub }
enableAutoUnmount(afterEach)
type Entry = { model: string; active?: boolean; priced?: boolean; canEnable?: boolean; manual?: boolean; catalog?: Partial<TeacherCatalogModel> }
function overview(entries: Entry[]): TeacherOverview {
  return {
    datasets: [], comparison: [],
    school_multipliers: Object.fromEntries(entries.flatMap(entry => [
      ['key-' + entry.model, '1.10'], ...(entry.catalog?.bound_routes ?? []).map(route => [route.credential_id, '1.10']),
      ...(entry.catalog?.credential_ids ?? []).map(id => [id, '1.10']),
    ])),
    models: entries.map(entry => ({
      model: entry.model, credential_id: 'key-' + entry.model, mode: entry.manual ? 'manual' : 'follow',
      price_status: entry.priced === false ? 'not_listed' : 'confirmed',
      price_conditions_exact: entry.priced === false ? null : { billing_mode: 'token', input_price: '0.00001', output_price: '0.00002', cache_read_price: '0', cache_write_price: '0' },
      upstream_rates: entry.priced === false ? null : { input: 1000000, output: 2000000, cache_read: 0, cache_write: 0 },
      school_rates: entry.priced === false ? null : { input: 100000000, output: 200000000, cache_read: 0, cache_write: 0 },
    })),
    model_catalog: entries.map(entry => ({
      model: entry.model, school_status: entry.active ? 'active' : 'not_configured', can_enable: entry.canEnable ?? !entry.active,
      preferred_routes: [{ school_model: entry.model, provider_id: 'north', credential_id: 'key-' + entry.model,
        credential_label: '教学 Key', adapter: 'openai_responses', priority: 1, state: entry.active ? 'ready' : 'candidate', effective_multiplier_text: '0.1' }],
      ...entry.catalog,
    })),
  }
}
type WebsiteKeyGroup = Pick<BeichenWebsiteKey, 'credential_id' | 'group_id' | 'group_name' | 'rate'> & {
  enabled?: boolean
  observed_at?: string
  match_status?: BeichenWebsiteKey['match_status']
}
function websiteKeys(...groups: WebsiteKeyGroup[]): BeichenWebsiteKeyInventory {
  const lastSeen = '2026-11-21T13:08:00Z'
  return {
    status: 'current', last_seen: lastSeen,
    keys: groups.map((group, index) => ({
      id: index + 1, name: '官网测试 Key', key_prefix: null, status: 'active',
      created_at: null, last_seen: lastSeen, match_status: 'matched', ...group,
      enabled: group.enabled ?? true,
    })),
  }
}
function total(credits = '11', tokens = 1000): BeichenUsageTotals {
  return { credits, tokens, input_tokens: tokens - 400, output_tokens: 200, cache_read_tokens: 100, cache_write_tokens: 100, calls: 4, pending_calls: 1 }
}
function usage(range: BeichenUsageRange = 'month'): BeichenModelUsage {
  return {
    range, start: null, end: '2026-11-20T12:00:00+08:00', timezone: 'Asia/Shanghai',
    totals: { ...total('33.00000000000000000001', 2000), cache_hit_rate: 0.125, pending_calls: 3, completeness: 'partial', students: 2, keys: 2 },
    models: [{ model: 'lab/a', ...total() }, { model: 'lab/b', ...total('22', 1000) }],
    students: [
      { ...total('33', 2000), calls: 8, user_id: 'student-a', user_name: '学生甲', project_id: 'project', project_name: '教学项目',
        models: [{ model: 'lab/a', ...total() }, { model: 'lab/b', ...total('22', 1000) }] },
      { ...total('0', 0), calls: 1, user_id: 'student-b', user_name: '学生乙', project_id: 'project', project_name: '教学项目',
        models: [{ model: 'lab/b', ...total('0', 0), calls: 1 }] },
    ],
    keys: [{ ...total('33', 2000), calls: 8, api_key_id: 'school-key', api_key_name: '学校 Key 甲', user_id: 'student-a', user_name: '学生甲', project_name: '教学项目' }],
  }
}
function pricedLocation(id: number, name: string, rate: string, input: string, output: string,
  channel?: string, complete = true, priceScope?: 'platform' | 'group') {
  return {
    name: 'model', platform: 'test', observed_at: '2026-11-21T12:00:00Z',
    groups: [{ id, name, status: 'active', rate_multiplier: rate }],
    has_price: true, price_complete: complete,
    price_conditions_exact: { billing_mode: 'token', input_price: input, output_price: output },
    ...(channel ? { channel } : {}),
    ...(priceScope ? { price_scope: priceScope } : {}),
  }
}
function mountModelPage(props: { providerId?: string; query?: string; commonIds?: Set<string>; retiredOnly?: boolean } = {}) {
  return mount(BeichenSchoolModels, { props: { providerId: 'north', ...props }, global: { stubs } })
}
function button(root: Pick<DOMWrapper<Element>, 'findAll'>, label: string) {
  const target = root.findAll('button').find(node => node.text() === label)
  if (!target) throw new Error('没有找到按钮 ' + label)
  return target
}
function currentGroupAmounts(row: Pick<DOMWrapper<Element>, 'get'>, key: string) {
  return row.get('.current-group-prices table').findAll(`tbody [data-price="${key}"]`).map(cell => cell.text())
}
function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((done, fail) => { resolve = done; reject = fail })
  return { promise, resolve, reject }
}
function boundRoute(model: string, key: string, group: number, overrides: Partial<TeacherBoundRoute> = {}): TeacherBoundRoute {
  return {
    school_model: model, upstream_model: model, credential_id: key, credential_label: key,
    priority: 10, published: true, key_enabled: true, group_id: group, group_status: 'assigned',
    protocol: 'openai_responses', catalog_state: 'key_listed', price_state: 'confirmed', price_covered: true,
    binding_ready: true, probe_state: 'passed', ...overrides,
  }
}
function studentRoute(id: string, overrides: Partial<BeichenStudentRouteDiagnostic> = {}): BeichenStudentRouteDiagnostic {
  const protocol = overrides.protocol ?? 'openai_responses'
  const time = '2026-11-21T12:00:00Z'
  return {
    binding_id: id, credential_id: id, credential_revision: time, evidence_since: time, group_id: 2,
    priority: 1, protocol, route_ref: 'route-' + id, dispatch_eligible: true,
    probe_state: 'passed', probe_checked_at: time, stable: true, reason_codes: [],
    quote: { protocol, route_ref: 'route-' + id, quote_version: 'quote-' + id, quoted_at: time, effective_at: time,
      valid_until: null, unit: 'credits_per_million_tokens', source: 'follow', price_status: 'quoted',
      bands: [{ min_input_tokens: 0, max_input_tokens: null,
        rates: { input: '2.123456', output: '8', cache_read: '0', cache_write: '0', cache_write_5m: '0', cache_write_1h: null, cache_write_12h: null } }] },
    ...overrides,
  }
}

async function view(props?: Parameters<typeof mountModelPage>[0]) {
  const wrapper = mountModelPage(props)
  await flushPromises()
  const available = wrapper.find('button[data-model-group="available"]')
  const unavailable = wrapper.find('button[data-model-group="unavailable"]')
  if (available.exists() && unavailable.exists() && /\b0$/.test(available.text()) && !/\b0$/.test(unavailable.text())) {
    await unavailable.trigger('click')
  }
  return wrapper
}

async function readModelDiagnosis(wrapper: ReturnType<typeof mountModelPage>, row: Pick<DOMWrapper<Element>, 'attributes' | 'findAll'>) {
  const shown = wrapper.find('[data-diagnostic-model]')
  if (shown.exists() && shown.attributes('data-diagnostic-model') === row.attributes('data-catalog-key')) return shown
  await button(row, '型号诊断').trigger('click')
  return wrapper.get('[data-diagnostic-model]')
}

function group(root: ReturnType<typeof mountModelPage>, id: 'available' | 'unavailable') {
  return root.get('button[data-model-group="' + id + '"]')
}
const responsesAvailable = {
  availability: 'available', protocols: ['openai_responses'], available_protocols: ['openai_responses'],
  recommended_protocol: 'openai_responses',
}
const noCandidateDiagnostics: BeichenActivationDiagnostics = {
  rows: 5, available: 3, catalog_current: 2, alias_missing: 1, target_missing: 0,
  key_listed: 2, group_allowed: 0, candidate_rows: 0, matching_school: 0, fallback_school: 0,
  schools: 1, north_ready: false, ambiguous: false, catalog_blocked: true, foreign_active: false,
  multiplier_set: true, writes: 0, routes: 0,
}
const probeDiagnostics: BeichenActivationDiagnostics = {
  rows: 1, available: 1, catalog_current: 1, alias_missing: 0, target_missing: 1,
  key_listed: 1, group_allowed: 1, candidate_rows: 0, matching_school: 0, fallback_school: 0,
  schools: 0, north_ready: false, ambiguous: false, catalog_blocked: false, foreign_active: false,
  multiplier_set: false, writes: 0, routes: 0,
  probe_failures: [{ protocol: 'openai_responses', probe_code: 'model_probe_404', status_code: 404,
    error_code: 'endpoint_unsupported', failure_code: 'endpoint_unsupported',
    checked_at: '2026-11-29T17:03:41Z' }],
  probe_codes: ['model_probe_404'],
}
const conditionalChannels = {
  CC1: { group: 16, groupRate: '0.50', effective_multiplier: 0.5, effective_multiplier_text: '0.60', account_rate_source: 'key_billing' },
  G3: { group: 10, groupRate: '0.20', effective_multiplier: '0.20', account_rate_source: 'group_rate' },
  GM1: { group: 6, groupRate: '0.10', effective_multiplier: 0.08 },
} as const
const conditionalQuoteCases = [
  ['claude-opus-5-5', 'CC1', ['0.000004', '0.000020', '0.000005', '0.000008', '0.0000002'], ['264', '1320', '330', '528', '13.2']],
  ['claude-sonnet-5-5', 'CC1', ['0.000002', '0.000010', '0.0000025', '0.000004', '0.0000001'], ['132', '660', '165', '264', '6.6']],
  ['gpt-6-astra', 'G3', ['0.000010', '0.000050', '0.0000125', null, '0.000001'], ['220', '1100', '275', '—', '22']],
  ['gpt-6.1-sol', 'G3', ['0.000002', '0.000010', '0.0000025', null, '0.0000001'], ['44', '220', '55', '—', '2.2']],
  ['gpt-6.2-astra', 'G3', ['0.000008', '0.000040', '0.000010', '0.000010', '0.0000004'], ['176', '880', '220', '220', '8.8']],
  ['gpt-6.2-sol', 'G3', ['0.000002', '0.000010', '0.0000025', '0.0000025', '0.0000001'], ['44', '220', '55', '55', '2.2']],
  ['deepseek-v4-pro', 'GM1', ['0.000009', '0.000027', null, undefined, '0.0000003'], ['79.2', '237.6', '—', '—', '2.64']],
  ['deepseek-v4.1-flash', 'GM1', ['0.000002', '0.000008', 0, null, '0.00000004'], ['17.6', '70.4', '0', '—', '0.352']],
] as const
const keyObservedAt = '2026-11-21T13:00:00Z'
const quoteObservedAt = '2026-11-21T13:05:00Z'

function routedConditionalQuotes(cases: readonly (typeof conditionalQuoteCases)[number][] = conditionalQuoteCases) {
  const inventory = websiteKeys(...Object.entries(conditionalChannels).map(([key, channel]) => ({
    credential_id: key, group_id: channel.group, group_name: key, rate: channel.groupRate, observed_at: keyObservedAt,
  })))
  const data: TeacherOverview = {
    school_multipliers: { CC1: '1.10', G3: '1.10', GM1: '1.10' },
    comparison: [],
    datasets: Object.entries(conditionalChannels).map(([key, { group, groupRate, ...rates }]) => ({
      kind: 'billing', credential_id: key, group_id: group, group_rate: groupRate, group_status: 'assigned',
      billing_state: 'current', observed_at: keyObservedAt, last_success: quoteObservedAt, ...rates,
    })),
    models: cases.map(([model, channel, [input, output, cache5m, cache1h, cacheRead]]) => ({
      model, credential_id: channel, mode: 'follow', school_status: 'active', route_ready: true,
      price_status: 'conditional', price_covered: true, price_source: 'panel', price_observed_at: quoteObservedAt,
      school_rates: null, upstream_rates: null,
      price_conditions: model === 'gpt-6-astra' ? {
        billing_mode: 'token', input_price: input, output_price: output,
        cache_write_price: cache5m, cache_read_price: cacheRead,
        intervals: [{ min_tokens: '499999', max_tokens: null,
          input_multiplier: 2, output_multiplier: 2, cache_write_multiplier: 2, cache_read_multiplier: 2 }],
      } : { input_price: 0.1, output_price: 0.2 },
      price_conditions_exact: {
        billing_mode: 'token', input_price: input, output_price: output,
        cache_write_price: cache5m, cache_write_1h_price: cache1h, cache_read_price: cacheRead,
        intervals: model === 'gpt-6-astra' ? [{
          min_tokens: '500000', max_tokens: null, input_price: '0.000020', output_price: '0.000100',
          cache_write_price: '0.000025', cache_write_1h_price: null, cache_read_price: '0.000002',
        }] : null,
      },
    })),
    model_catalog: cases.map(([model, channel]) => {
      const { group, groupRate } = conditionalChannels[channel]
      return {
        model, school_model: model, school_status: 'active', activation: 'active', catalog_state: 'key_listed',
        price_state: 'conditional', price_covered: true, ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1,
        bound_routes: [boundRoute(model, channel, group, {
          price_state: 'conditional', group_checked_at: quoteObservedAt,
          protocol: channel === 'CC1' ? 'anthropic' : 'openai_responses',
        })],
        catalog_keys: [{ credential_id: channel, group_id: group, label: channel, state: 'listed', upstream_model: model }],
        // The public directory can show a different quotation for the same group.
        website_locations: model === 'deepseek-v4.1-flash' ? [] : [pricedLocation(group, channel, groupRate, '0.00009', '0.00020')],
      }
    }),
  }
  return { data, inventory }
}

function sharedUpstreamConditionalModels(includeIDs: boolean) {
  const upstream = 'gemini-4-terra'
  const items = [
    { id: '00000000-0000-4000-8000-000000000101', alias: 'terra-cc', key: 'cc',
      label: 'Key CC', group: 2, groupName: 'CC 分组', rate: '0.6',
      input: '0.000010', output: '0.000020', student: '660' },
    { id: '00000000-0000-4000-8000-000000000102', alias: 'terra-g', key: 'g',
      label: 'Key G', group: 3, groupName: 'G 分组', rate: '0.55',
      input: '0.000004', output: '0.000008', student: '242' },
  ] as const
  const credentialIds = items.map(item => item.key)
  const catalogKeys = items.map(item => ({
    credential_id: item.key, group_id: item.group, label: item.label,
    state: 'listed' as const, upstream_model: upstream,
  }))
  const data: TeacherOverview = {
    school_multipliers: Object.fromEntries(catalogKeys.map(key => [key.credential_id, '1.10'])),
    comparison: [],
    datasets: items.map(item => ({
      kind: 'billing', credential_id: item.key, group_id: item.group, group_name: item.groupName,
      group_rate: item.rate, group_status: 'assigned', billing_state: 'current',
      effective_multiplier: item.rate, observed_at: keyObservedAt, last_success: quoteObservedAt,
    })),
    models: items.map(item => ({
      model: upstream, credential_id: item.key, mode: 'follow', school_status: 'active', route_ready: true,
      price_status: 'conditional', price_covered: true, price_source: 'panel',
      price_observed_at: quoteObservedAt, school_rates: null, upstream_rates: null,
      price_conditions: { billing_mode: 'token', input_price: item.input, output_price: item.output },
      price_conditions_exact: { billing_mode: 'token', input_price: item.input, output_price: item.output },
    })),
    model_catalog: items.map(item => ({
      model: upstream,
      ...(includeIDs ? { school_model_id: item.id } : {}),
      school_model: item.alias, school_status: 'active', activation: 'active',
      catalog_state: 'key_listed', source: 'key',
      price_state: 'conditional', price_covered: true,
      credential_ids: credentialIds, route_count: 1, ready_count: 1,
      bound_key_count: 2, covered_bound_key_count: 1,
      bound_routes: [boundRoute(upstream, item.key, item.group, {
        school_model: item.alias, credential_label: item.label,
        price_state: 'conditional', group_checked_at: quoteObservedAt,
      })],
      catalog_keys: catalogKeys,
      route_availability: responsesAvailable,
    })),
  }
  const inventory = websiteKeys(...items.map(item => ({
    credential_id: item.key, group_id: item.group, group_name: item.groupName,
    rate: item.rate, observed_at: keyObservedAt,
  })))
  return { data, inventory, upstream, items }
}

beforeEach(() => {
  for (const fn of Object.values(api)) fn.mockReset()
  toast.success.mockReset(); toast.error.mockReset()
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  vi.stubGlobal('confirm', vi.fn(() => true))
  api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/a' }]))
  api.beichenWebsiteKeys.mockResolvedValue({ status: 'unsynced', last_seen: null, keys: [] })
  api.beichenCapabilities.mockResolvedValue({ capabilities: [], gaps: [] })
  api.modelUsage.mockImplementation(async (range: BeichenUsageRange) => usage(range))
  api.enableBeichenModelsBatch.mockResolvedValue({ enabled: [], skipped: [] })
  api.enableBeichenModel.mockResolvedValue({ model_id: 'school-id', status: 'active' })
  api.updateModel.mockResolvedValue({})
})
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.useRealTimers() })

describe('北辰模型管理', () => {
  it('默认只读取后端判定可用型号，详情显示上游价，线路另有诊断入口', async () => {
    const route = studentRoute('key-lab/ready')
    const data = overview([
      { model: 'lab/ready', active: true, catalog: {
        school_model_id: 'ready', catalog_state: 'key_listed',
        bound_routes: [boundRoute('lab/ready', route.credential_id, 2)], student_offer_routes: [route],
      } },
      { model: 'lab/unpriced', active: true, catalog: { school_model_id: 'unpriced',
        student_offer_routes: [studentRoute('unpriced')], catalog_state: 'key_listed' } },
      { model: 'lab/website', catalog: { catalog_state: 'website_only' } },
    ])
    data.models![0].upstream_rates = { input: '12500', output: '80000', cache_read: '0', cache_write: null }
    api.beichenOverview.mockResolvedValue(data)
    api.models.mockResolvedValue([{
      provider_id: 'north', school_model_id: 'ready', model_id: 'lab/ready', addable: true,
      student_offers: { model_id: 'lab/ready', scope: 'school_reference', status: 'stable',
        recommended_protocol: route.protocol, quotes: [route.quote!] },
    }])
    const wrapper = mountModelPage()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/ready"]')
    expect(wrapper.findAll('.model-table [data-model]')).toHaveLength(1)
    expect(row.get('[data-testid="student-reference"]').text()).toContain('输入 2.123456 · 输出 8 · 缓存命中 0')
    const detail = row.get('.model-row-details')
    expect(detail.get('summary').text()).toBe('上游实际价格')
    expect(detail.findAll('dd').map(cell => cell.text())).toEqual(['0.0125', '0.08', '—', '—', '0'])
    expect(detail.text()).not.toContain('线路与目录')
    await button(row, '型号诊断').trigger('click')
    expect(wrapper.get('[data-diagnostic-model="ready"]').text()).toContain('线路与目录')
    await group(wrapper, 'unavailable').trigger('click')
    expect(wrapper.findAll('.model-table [data-model]').map(card => card.attributes('data-model'))).toEqual(['lab/unpriced'])
  })

  it('单个型号造成概览读取失败时，仍展示成功读到的学校参考价', async () => {
    const route = studentRoute('key-live')
    api.beichenOverview.mockRejectedValue(new APIError('read failed', 503))
    api.models.mockResolvedValue([{
      provider_id: 'north', school_model_id: 'live', model_id: 'lab/live', status: 'active', addable: true,
      student_offers: { model_id: 'lab/live', scope: 'school_reference', status: 'stable', quotes: [route.quote!] },
    }])
    const wrapper = mountModelPage()
    await flushPromises()
    expect(wrapper.get('[data-model="lab/live"] [data-testid="student-reference"]').text()).toContain('缓存命中 0')
    expect(wrapper.get('[data-model="lab/live"] .model-row-details').text()).toContain('实际价格待核对')
  })

  it('备用供应商概览失败时按合格报价的实际供应商恢复模型', async () => {
    const route = studentRoute('key-backup')
    api.beichenOverview.mockRejectedValue(new APIError('read failed', 503))
    api.models.mockResolvedValue([{
      provider_id: 'north', quote_provider_id: 'north-backup', school_model_id: 'backup',
      model_id: 'lab/cross-backup', status: 'active', addable: true,
      student_offers: { model_id: 'lab/cross-backup', scope: 'school_reference', status: 'stable', quotes: [route.quote!] },
    }])
    const wrapper = mountModelPage({ providerId: 'north-backup' })
    await flushPromises()
    expect(wrapper.get('[data-model="lab/cross-backup"] [data-testid="student-reference"]').text()).toContain('输入 2.123456')
  })

  it('报价供应商未知时不把备用价挂到主供应商页', async () => {
    const unknown = studentRoute('key-unknown')
    const known = studentRoute('key-known')
    api.beichenOverview.mockRejectedValue(new APIError('read failed', 503))
    api.models.mockResolvedValue([{
      provider_id: 'north', quote_provider_id: 'unknown', school_model_id: 'unknown-backup',
      model_id: 'lab/unknown-backup', status: 'active', addable: true,
      student_offers: { model_id: 'lab/unknown-backup', scope: 'school_reference', status: 'stable', quotes: [unknown.quote!] },
    }, {
      provider_id: 'north', quote_provider_id: 'north-backup', school_model_id: 'known-backup',
      model_id: 'lab/known-backup', status: 'active', addable: true,
      student_offers: { model_id: 'lab/known-backup', scope: 'school_reference', status: 'stable', quotes: [known.quote!] },
    }])
    const primary = mountModelPage({ providerId: 'north' })
    await flushPromises()
    expect(primary.findAll('.model-table [data-model]')).toHaveLength(0)
    expect(primary.text()).not.toContain('输入 2.123456')

    const backup = mountModelPage({ providerId: 'north-backup' })
    await flushPromises()
    expect(backup.findAll('.model-table [data-model]').map(card => card.attributes('data-model')))
      .toEqual(['lab/known-backup'])
    expect(backup.text()).not.toContain('lab/unknown-backup')
  })

  it('默认行采用更新的 Key 证据，报价路线找不到时撤下主价，全部失效时退出可使用', async () => {
    const primary = studentRoute('key-a')
    primary.quote = { ...primary.quote!, route_ref: 'old-primary-quote' }
    const backup = studentRoute('key-b', { priority: 2 })
    backup.quote = { ...backup.quote!, bands: [{ ...backup.quote!.bands[0],
      rates: { ...backup.quote!.bands[0].rates, input: '9', output: '12' } }] }
    const data = overview([{ model: 'lab/evidence', active: true, catalog: {
      school_model_id: 'evidence', catalog_state: 'key_listed',
      bound_routes: [boundRoute('lab/evidence', 'key-a', 2, { credential_label: '主线路' }),
        boundRoute('lab/evidence', 'key-b', 2, { credential_label: '备用线路', priority: 2 })],
      student_offer_routes: [primary, backup],
    } }])
    data.credentials = [{ credential_id: 'key-a', label: '主线路' }, { credential_id: 'key-b', label: '备用线路' }]
    api.beichenOverview.mockResolvedValue(data)
    api.models.mockResolvedValue([{ provider_id: 'north', school_model_id: 'evidence', model_id: 'lab/evidence', addable: true,
      student_offers: { model_id: 'lab/evidence', scope: 'school_reference', status: 'stable',
        recommended_protocol: primary.protocol, quotes: [primary.quote!] } }])
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'key-a', enabled: false, group_id: 2, group_name: null, rate: '1' },
      { credential_id: 'key-b', group_id: 2, group_name: null, rate: '1' },
    ))
    const wrapper = mountModelPage()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/evidence"]')
    expect(row.get('[data-testid="student-reference"]').text()).toContain('输入 9 · 输出 12')
    expect(row.get('[data-testid="student-reference"]').text()).toContain('备用线路')

    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'key-a', enabled: false, group_id: 2, group_name: null, rate: '1' },
      { credential_id: 'key-b', enabled: false, group_id: 2, group_name: null, rate: '1' },
    ))
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('.model-table [data-model]')).toHaveLength(0)
    await group(wrapper, 'unavailable').trigger('click')
    expect(wrapper.get('[data-model="lab/evidence"] [data-testid="model-group-reason"]').text()).toContain('Key 分组受限')
  })

  it('目录处于宽限时，已过期的报价仍退出可使用分组并保留原因', async () => {
    const model = 'lab/expired-price'
    const oldRoute = studentRoute('G3')
    const expired = {
      ...oldRoute, catalog_grace: true, catalog_last_success_at: oldRoute.probe_checked_at,
      stable: false, reason_codes: ['price_expired'], quote: undefined,
    }
    const data = overview([{ model, active: true, priced: false, catalog: {
      school_model_id: 'expired-price', published: true, price_state: 'missing', price_covered: false,
      bound_routes: [boundRoute(model, 'G3', 2, { price_covered: false, price_state: 'missing' })],
      student_offer_routes: [expired],
    } }])
    data.credentials = [{ credential_id: 'G3', label: 'G3', status: 'active', model_count: 1, priced_model_count: 0 }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'G3', group_id: 2, group_name: 'G3', rate: '1' }))
    api.models.mockResolvedValue([{ provider_id: 'north', model_id: model, school_model_id: 'expired-price', addable: true,
      student_offers: { model_id: model, scope: 'school_reference', status: 'stable', quotes: [oldRoute.quote!] } }])

    const wrapper = mountModelPage()
    await flushPromises()
    expect(group(wrapper, 'available').text()).toMatch(/0$/)
    expect(wrapper.find('[data-model="' + model + '"]').exists()).toBe(false)
    await group(wrapper, 'unavailable').trigger('click')
    const row = wrapper.get('[data-model="' + model + '"]')
    expect(row.get('[data-testid="model-group-reason"]').text()).toBe('报价已过期')
    expect(row.text()).not.toContain('2.123456')
    const diagnostic = wrapper.get('[aria-label="G3 渠道诊断"]')
    expect(diagnostic.text()).toContain('price_expired')
    await button(diagnostic, '查看型号详情').trigger('click')
    expect(wrapper.get('[data-diagnostic-model]').text()).toContain('报价已过期')
  })

  it('两组互斥，按校内 ID 合并，稳定性与学生价取同一条发布线路', async () => {
    const healthyNoPrice = studentRoute('healthy-no-price', { quote: undefined, stable: false, reason_codes: ['price_missing'] })
    const pricedDegraded = studentRoute('priced-degraded', { probe_grace: true, stable: false, reason_codes: ['probe_degraded'] })
    pricedDegraded.quote = { ...pricedDegraded.quote!, probe_grace: true }
    const localManual = studentRoute('manual-key')
    localManual.quote = { ...localManual.quote!, source: 'manual',
      bands: [{ ...localManual.quote!.bands[0], rates: { ...localManual.quote!.bands[0].rates, input: '0', output: '0' } }] }
    const healthyAnthropic = studentRoute('anthropic-key', { protocol: 'anthropic' })
    const limited = studentRoute('high-key', { stable: false, reason_codes: ['limited_price'] })
    limited.quote = { ...limited.quote!, price_status: 'limited',
      bands: [{ ...limited.quote!.bands[0], min_input_tokens: 500000 }] }
    const stale = studentRoute('stale', { stable: false, probe_state: 'stale', reason_codes: ['probe_stale'] })
    const blocked = studentRoute('blocked', { reason_codes: ['group_blocked'] })
    const maintenance = studentRoute('maintenance', { stable: false, dispatch_eligible: false, probe_state: 'failed', reason_codes: ['probe_failed'] })
    const manualCatalog = { school_model: 'lab/zero', school_model_id: 'school-zero', student_offer_routes: [healthyNoPrice, localManual] }
    const data = overview([
      { model: 'lab/manual-primary', active: true, catalog: manualCatalog },
      { model: 'lab/manual-alias', active: true, catalog: manualCatalog },
      { model: 'lab/anthropic', active: true, catalog: { student_offer_routes: [pricedDegraded, healthyAnthropic] } },
      { model: 'lab/crossed', active: true, catalog: { student_offer_routes: [healthyNoPrice, pricedDegraded] } },
      { model: 'lab/higher', active: true, catalog: { student_offer_routes: [limited] } },
      { model: 'lab/stale', active: true, catalog: { student_offer_routes: [stale] } },
      { model: 'lab/blocked', active: true, catalog: { student_offer_routes: [blocked] } },
      { model: 'lab/maintenance', active: true, catalog: { student_offer_routes: [maintenance] } },
      { model: 'lab/unpublished', active: true, catalog: { published: false, student_offer_routes: [localManual] } },
      { model: 'lab/legacy-ready', active: true, catalog: { route_availability: responsesAvailable, probe_state: 'passed' } },
      { model: 'lab/retired', active: true, catalog: { retired: true, student_offer_routes: [localManual] } },
      { model: 'lab/website', catalog: { catalog_state: 'website_only' } },
    ])
    data.model_catalog![3].student_offers = { model_id: 'lab/crossed', scope: 'school_reference', status: 'stable', quotes: [pricedDegraded.quote!] }
    data.credentials = [{ credential_id: 'manual-key', label: '手动价渠道' }, { credential_id: 'anthropic-key', label: 'Anthropic 备用' }]
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = mountModelPage()
    await flushPromises()

    expect(group(wrapper, 'available').text()).toMatch(/^可使用\s*3$/)
    expect(group(wrapper, 'unavailable').text()).toMatch(/^暂不可使用\s*6$/)
    expect(wrapper.findAll('[data-model]')).toHaveLength(3)
    expect(wrapper.find('.model-summary').exists()).toBe(false)
    expect(wrapper.findAll('[data-model-group]')).toHaveLength(2)
    const manual = wrapper.get('[data-catalog-key="school-zero"] [data-testid="student-reference"]')
    expect(manual.text()).toContain('输入 0 · 输出 0')
    expect(manual.text()).toContain('手动价渠道')
    const anthropic = wrapper.get('[data-model="lab/anthropic"] [data-testid="student-reference"]')
    expect(anthropic.text()).toContain('Anthropic Messages')
    expect(anthropic.text()).not.toContain('OpenAI Responses')
    const grace = wrapper.get('[data-model="lab/crossed"]')
    expect(grace.get('[data-testid="model-group-probe-grace"]').text()).toBe('宽限中 · 探活短时异常')
    expect(grace.get('[data-testid="student-reference"]').text()).toContain('OpenAI Responses')
    await wrapper.setProps({ query: 'manual-alias' })
    expect(wrapper.findAll('[data-model]')).toHaveLength(1)
    expect(wrapper.get('.search-count').text()).toContain('1 个型号')
    await wrapper.setProps({ query: '' })

    await group(wrapper, 'unavailable').trigger('click')
    expect(wrapper.findAll('[data-model]')).toHaveLength(6)
    const reason = (name: string) => wrapper.get('[data-model="lab/' + name + '"] [data-testid="model-group-reason"]').text()
    expect(wrapper.find('[data-model="lab/crossed"]').exists()).toBe(false)
    expect(reason('higher')).toContain('仅特定档位有价')
    expect(wrapper.get('[data-model="lab/higher"] [data-testid="student-reference"]').text()).toMatch(/500[\s,]?000/)
    expect(reason('stale')).toContain('探活时间待核对')
    expect(reason('blocked')).toContain('Key 分组受限')
    expect(reason('maintenance')).toBe('线路探活失败')
    expect(reason('unpublished')).toBe('未发布')
    expect(reason('legacy-ready')).toBe('线路状态待核实')
    await group(wrapper, 'available').trigger('click')
    const diagnostics = wrapper.get('.model-diagnostics')
    expect(diagnostics.attributes('open')).toBeUndefined()
    diagnostics.element.setAttribute('open', '')
    await diagnostics.trigger('toggle')
    expect(api.beichenOverview).toHaveBeenCalledTimes(1)
    expect(api.beichenWebsiteKeys).toHaveBeenCalledTimes(1)
    expect(api.modelUsage).toHaveBeenCalledTimes(1)
    for (const request of [api.syncBeichen, api.requestBeichenProbes, api.previewBeichenRebind, api.applyBeichenRebind,
      api.enableBeichenModel, api.enableBeichenModelsBatch, api.setBeichenModelPrice, api.refreshBeichenWebsiteKeys]) {
      expect(request).not.toHaveBeenCalled()
    }
  })

  it('官网清单发现较新的换组，只撤下使用该 Key 的报价并保留独立备用线路', async () => {
    const primary = studentRoute('key-primary')
    const backup = studentRoute('key-backup', { priority: 2 })
    const inventory = websiteKeys(
      { credential_id: 'key-primary', group_id: 7, group_name: null, rate: '1' },
      { credential_id: 'key-backup', group_id: 2, group_name: null, rate: '1' },
    )
    const data = overview([
      { model: 'lab/primary-only', active: true, catalog: { student_offer_routes: [primary] } },
      { model: 'lab/with-backup', active: true, catalog: { student_offer_routes: [primary, backup] } },
    ])
    data.credentials = [{ credential_id: 'key-primary', label: '主线路' }, { credential_id: 'key-backup', label: '备用线路' }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = mountModelPage()
    await flushPromises()

    expect(group(wrapper, 'available').text()).toMatch(/1$/)
    expect(wrapper.get('[data-model="lab/with-backup"] [data-testid="student-reference"]').text()).toContain('备用线路')
    await group(wrapper, 'unavailable').trigger('click')
    expect(wrapper.get('[data-model="lab/primary-only"] [data-testid="model-group-reason"]').text()).toBe('渠道目录待复核')
    expect(wrapper.find('[data-model="lab/with-backup"]').exists()).toBe(false)
  })

  it('诊断区分正常、空清单和读取失败，保留可核对的上次记录及独立重试', async () => {
    const available = { state: 'available', message: '已核实' } as const
    const data = overview([])
    data.credentials = [{ credential_id: 'healthy', label: '正常渠道', status: 'active', health: {
      available_dimensions: 4, credential: available, catalog: available, pricing: available, probe: available,
    } }]
    const saved = websiteKeys({ credential_id: 'healthy', group_id: 2, group_name: '测试分组', rate: '1' })
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValueOnce(saved).mockRejectedValueOnce(new Error('清单暂时不可读'))
      .mockResolvedValueOnce({ ...saved, keys: [] })
    const wrapper = await view()
    await flushPromises()
    const diagnostic = wrapper.get('.model-diagnostics')
    expect(diagnostic.attributes('open')).toBeUndefined()
    expect(diagnostic.get('summary').attributes('aria-label')).toBe('诊断信息 正常')
    expect(diagnostic.get('.diagnostic-overview-full').text()).toBe('正常')
    expect(diagnostic.get('[aria-label="正常渠道 渠道诊断"]').text()).toContain('影响 0 个型号')
    expect(diagnostic.find('[aria-label="全局诊断"]').exists()).toBe(false)

    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    const issues = diagnostic.get('[aria-label="全局诊断"]')
    expect(issues.text()).toContain('官网 Key 清单状态未知')
    expect(issues.text()).toContain('清单最近读取')
    const inventory = diagnostic.get('[aria-label="官网 Key 清单"]')
    expect(inventory.get('table').text()).toContain('测试分组')
    await button(inventory, '重新读取').trigger('click')
    await flushPromises()
    expect(inventory.text()).toContain('此北辰账号的 API 密钥列表为空')
    expect(inventory.find('table').exists()).toBe(false)
    expect(diagnostic.get('[aria-label="全局诊断"]').text()).not.toContain('清单状态未知')
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
    expect(api.beichenWebsiteKeys).toHaveBeenCalledTimes(3)
    expect(api.refreshBeichenWebsiteKeys).not.toHaveBeenCalled()
  })

  it('一个官网故障覆盖四个渠道，保留真实型号差异和报价覆盖，自动项初始收起', async () => {
    const timestamp = '2026-12-07T02:30:00Z'
    const ready = { state: 'available', message: '已核实' } as const
    const health = { available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready }
    const channels = ['CC1', 'G3', 'Gemini', 'GM1']
    const data = overview(Array.from({ length: 6 }, (_, index) => ({ model: 'lab/gemini-' + index })))
    data.credentials = channels.map(credential_id => ({
      credential_id, label: credential_id === 'CC1' ? '课堂备用 Key' : credential_id, status: 'active', health,
      catalog_last_success: timestamp,
    }))
    data.model_catalog![0].catalog_keys = [{ credential_id: 'CC1', label: '课堂备用 Key', school_channel: 'CC1', group_id: 1, state: 'listed' }]
    data.credentials[2] = { ...data.credentials[2], model_count: 6, priced_model_count: 3, health: {
      ...health, probe: { state: 'pending', message: '0/6 个模型至少有一个协议通过' },
    } }
    data.models = data.models!.map((row, index) => ({ ...row, credential_id: 'Gemini', catalog_source: 'key', price_covered: index < 3 }))
    data.datasets = [
      { credential_id: 'Gemini', kind: 'prices', refresh_error: '上游 HTTP 429', last_success: timestamp, effective_multiplier: null },
      { credential_id: 'GM1', kind: 'prices', official_price_missing: true, last_error: '当前 Key 没有有效模型报价', effective_multiplier: null },
    ]
    data.website_directory = { state: 'stale', last_error: '官网目录抓取超时', last_success: timestamp }
    data.catalog_differences = channels.map((credential_id, index) => ({
      credential_id, label: credential_id, state: index === 0 ? 'unverified' : 'stale', group_id: index + 1,
      checked_at: timestamp, website_only: index === 1 ? ['lab/website-only'] : [], key_only: index === 1 ? ['lab/key-only'] : [],
    }))
    data.probe_run = { state: 'queued', started_at: null, finished_at: null, error_code: null }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(...channels.map((credential_id, index) =>
      ({ credential_id, group_id: index + 1, group_name: credential_id, rate: '1' }))))
    const wrapper = await view()
    const diagnostic = wrapper.get<HTMLDetailsElement>('.model-diagnostics')
    const channel = (name: string) => diagnostic.get('[aria-label="' + name + ' 渠道诊断"]')
    expect(diagnostic.attributes('open')).toBeUndefined()
    expect(diagnostic.get('summary').text()).toContain('2 个渠道需要处理 · 2 个渠道自动重试中')
    diagnostic.element.open = true
    const global = diagnostic.get('[aria-label="全局诊断"]')
    expect(global.findAll(':scope > li')).toHaveLength(1)
    expect(global.text()).toContain('影响渠道 CC1、G3、Gemini、GM1')
    expect(global.text()).toContain('官网目录抓取超时')
    expect(diagnostic.text().match(/官网目录抓取超时/g)).toHaveLength(1)
    expect(channel('CC1').get('.status-pill').text()).toBe('后台自动处理中')
    expect(channel('CC1').get('.diagnostic-channel-summary').text()).toContain('目录最近成功 12/07 10:30')
    expect(channel('CC1').find('button').exists()).toBe(false)
    expect(channel('G3').text()).toContain('仅官网 · lab/website-only')
    expect(channel('G3').text()).toContain('仅渠道 Key · lab/key-only')
    expect(channel('G3').text()).toContain('至少影响 2 个型号')
    expect(channel('GM1').text()).toContain('当前 Key 没有有效模型报价')
    const automatic = channel('Gemini').get<HTMLDetailsElement>('details.diagnostic-group')
    expect(automatic.get('summary').text()).toBe('后台自动处理中（2）')
    expect(automatic.attributes('open')).toBeUndefined()
    expect(automatic.text()).toContain('3/6 个模型有可计算报价，3 个待核')
    expect(automatic.text()).toContain('0/6 个模型至少有一个协议通过')
    expect(automatic.text()).toContain('上游 HTTP 429')
    expect(channel('Gemini').text()).toContain('至少影响 6 个型号')
    await button(channel('G3').get('header'), '查看官网目录').trigger('click')
    expect(wrapper.get('[aria-label="官网目录"]').element.closest('.diagnostic-detail')?.hasAttribute('open')).toBe(true)
    await button(channel('Gemini').get('header'), '查看同步选项').trigger('click')
    expect(wrapper.get('[data-diagnostic-target="sync"]').element.closest('details')?.hasAttribute('open')).toBe(true)
    expect(api.syncBeichen).not.toHaveBeenCalled()
    expect(api.requestBeichenProbes).not.toHaveBeenCalled()
  })

  it.each(['北辰官网目录会话续期失败', '官网会话已过期，请重新授权'])('网页登录与同源报错合并并保留独立错误（%s）', async loginError => {
    const ready = { state: 'available', message: '已核实' } as const
    const health = { available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready }
    const data = overview([])
    data.web_login_required = true
    data.credentials = ['CC1', 'G3', 'Gemini', 'GM1'].map(label => ({ credential_id: label, label, status: 'active', health }))
    data.website_directory = { state: 'stale', last_error: loginError, last_success: '2026-12-07T02:15:00Z' }
    data.catalog_differences = data.credentials.map(key => ({
      credential_id: key.credential_id, label: key.label, state: 'stale', group_id: 1,
      checked_at: null, website_only: [], key_only: [],
    }))
    data.datasets = [
      { credential_id: 'CC1', kind: 'billing', group_status: 'pending', last_error: loginError, effective_multiplier: null },
      { credential_id: 'G3', kind: 'prices', refresh_error: loginError, effective_multiplier: null },
      { credential_id: 'G3', kind: 'catalog', last_error: '渠道目录第 2 页格式错误', effective_multiplier: null },
    ]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue({ status: 'session_expired', last_seen: null, keys: [], last_error: '北辰网页会话失效，沿用上次清单' })
    const wrapper = await view()
    const diagnostic = wrapper.get('.model-diagnostics')
    const global = diagnostic.get('[aria-label="全局诊断"]')
    expect(global.findAll(':scope > li')).toHaveLength(1)
    expect(global.text()).toContain('影响渠道 CC1、G3、Gemini、GM1')
    expect(global.text()).toContain('官网目录最近成功 12/07 10:15')
    const reauthorize = global.getComponent(RouterLinkStub)
    expect(reauthorize.text()).toBe('前往供应商设置恢复网页登录')
    expect(reauthorize.props('to')).toEqual({ name: 'teacher-providers', query: { provider_id: 'north', settings: '1' } })
    expect(diagnostic.text().split(loginError)).toHaveLength(2)
    expect(diagnostic.get('[aria-label="CC1 渠道诊断"]').find('.diagnostic-group').exists()).toBe(false)
    const g3 = diagnostic.get('[aria-label="G3 渠道诊断"]')
    expect(g3.text()).toContain('渠道目录第 2 页格式错误')
    expect(g3.text()).not.toContain('报价续期失败')
    await button(g3.get('header'), '查看该渠道的同步选项').trigger('click')
    expect((wrapper.get('[data-diagnostic-target="channel"]').element as HTMLSelectElement).value).toBe('G3')
  })

  it('已发布绑定问题归给故障线路，备用线路正常，且可以定位型号和绑定维护', async () => {
    const model = 'lab/binding'
    const ready = { state: 'available', message: '已核实' } as const
    const health = { available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready }
    const data = overview([{ model, active: true, catalog: {
      published: true, binding_issue: { code: 'no_ready_binding', message: 'CC1 绑定缺少可用线路' },
      bound_routes: [boundRoute(model, 'CC1', 2, { binding_ready: false }), boundRoute(model, 'GM1', 9)],
    } }])
    data.credentials = ['CC1', 'GM1'].map(label => ({ credential_id: label, label, status: 'active', health }))
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'CC1', group_id: 2, group_name: 'CC1', rate: '1' },
      { credential_id: 'GM1', group_id: 9, group_name: 'GM1', rate: '1' },
    ))
    const wrapper = await view()
    const diagnostic = wrapper.get('.model-diagnostics')
    const cc1 = diagnostic.get('[aria-label="CC1 渠道诊断"]')
    expect(cc1.get('header').text()).toContain('影响 1 个型号')
    expect(cc1.text()).toContain('lab/binding · 绑定待核对')
    expect(cc1.text()).toContain('CC1 绑定缺少可用线路')
    const gm1 = diagnostic.get('[aria-label="GM1 渠道诊断"]')
    expect(gm1.get('.status-pill').text()).toBe('正常')
    expect(gm1.find('button').exists()).toBe(false)
    expect(diagnostic.find('[aria-label="全局诊断"]').exists()).toBe(false)
    await button(cc1, '查看型号详情').trigger('click')
    const selected = wrapper.findAll('select').find(select => (select.element as HTMLSelectElement).value === model)
    expect(selected?.element.closest('details')?.hasAttribute('open')).toBe(true)
    await button(cc1.get('header'), '查看绑定维护').trigger('click')
    expect(wrapper.get('[data-diagnostic-target="rebind"]').element.closest('details')?.hasAttribute('open')).toBe(true)
    expect(api.previewBeichenRebind).not.toHaveBeenCalled()
  })

  it.each(['price_conditions_invalid', 'missing_upstream_multiplier', null])('已发布型号的原缺价原因与详情入口保留，线路原因是 %s', async code => {
    const model = 'lab/needs-price'
    const message = '当前分组的第 2 档缺少可结算的倍率证据'
    const ready = { state: 'available', message: '已核实' } as const
    const data = overview([{ model, active: true, priced: false, catalog: {
      published: true, price_state: 'missing', price_covered: false,
      price_blocker: { code: 'missing_upstream_multiplier', message },
      bound_routes: [boundRoute(model, 'G3', 2, { price_covered: false, price_state: 'missing' })],
      student_offer_routes: code ? [studentRoute('G3', { stable: false, reason_codes: [code], quote: undefined })] : [],
    } }])
    data.credentials = [{ credential_id: 'G3', label: 'G3', status: 'active', model_count: 2, priced_model_count: 1, health: {
      available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready,
    } }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'G3', group_id: 2, group_name: 'G3', rate: '1' }))
    const wrapper = await view()
    const channel = wrapper.get('[aria-label="G3 渠道诊断"]')
    expect(channel.text()).toContain('1/2 个模型有可计算报价，1 个待核')
    const problem = channel.findAll('.diagnostic-items > li').find(item => item.text().includes(model + ' · 报价待核对'))
    expect(problem?.text()).toContain(message)
    if (code) expect(problem?.text()).toContain(code)
    await button(problem!, '查看型号详情').trigger('click')
    const detail = wrapper.get('[data-diagnostic-model]')
    expect(detail.attributes('data-diagnostic-model')).toBe(model)
    expect(detail.text()).toContain(message)
  })

  it('兼容空健康、官网状态和线路原因，空白采价时间回退，目录缺证据不会显示一致', async () => {
    const model = 'lab/missing-evidence'
    const ready = { state: 'available', message: '已核实' } as const
    const data = overview([{ model, active: true, catalog: {
      published: true, student_offer_routes: [studentRoute('G3', { reason_codes: null })],
    } }])
    data.credentials = [
      { credential_id: 'CC1', label: 'CC1', status: 'active', health: null },
      { credential_id: 'G3', label: 'G3', status: 'active', prices_last_success: '2026-12-07T03:22:00Z',
        catalog_last_success: '2026-12-07T02:00:00Z', health: {
          available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready,
        } },
    ]
    data.datasets = [{ credential_id: 'G3', kind: 'prices', last_success: ' ', effective_multiplier: null }]
    data.website_directory = { state: null, last_error: null, last_success: null }
    data.catalog_differences = [{
      credential_id: 'G3', label: 'G3', state: 'compared', group_id: 2, checked_at: null, website_only: null, key_only: null,
    }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'G3', group_id: 2, group_name: 'G3', rate: '1' },
      { credential_id: 'CC1', group_id: 1, group_name: 'CC1', rate: '1' },
    ))
    const wrapper = await view()
    const diagnostic = wrapper.get('.model-diagnostics')
    expect(diagnostic.get('summary').attributes('aria-label')).toContain('2 个渠道需要处理 · 1 项全局问题待处理')
    expect(diagnostic.get('[aria-label="全局诊断"]').text()).toContain('官网目录状态待确认')
    expect(diagnostic.get('[aria-label="CC1 渠道诊断"]').text()).toContain('渠道健康状态待核实')
    const g3 = diagnostic.get('[aria-label="G3 渠道诊断"]')
    expect(g3.get('header').text()).toContain('报价最近成功 12/07 11:22')
    expect(g3.text()).toContain('目录差异清单缺少证据')
    expect(g3.text()).toContain('线路诊断证据待核实')
    const directory = diagnostic.get('[aria-label="官网目录"]')
    expect(directory.text()).toContain('目录差异清单缺少证据，待核实')
    expect(directory.text()).not.toContain('网页和 Key 目录一致')
    expect(group(wrapper, 'available').text()).toMatch(/0$/)
    const row = wrapper.get('[data-model="' + model + '"]')
    expect(row.get('[data-testid="model-group-reason"]').text()).toBe('线路诊断证据待核实')
    const modelDiagnosis = await readModelDiagnosis(wrapper, row)
    expect(modelDiagnosis.get('[aria-label="稳定可用性证据"]').text()).toContain('待核实')
  })

  it.each(['unverified', 'fresh'] as const)('无异常的目录等待显示依据和数量，官网状态 %s 时没有查看按钮', async state => {
    const ready = { state: 'available', message: '已核实' } as const
    const data = overview([])
    data.credentials = [{ credential_id: 'G3', label: 'G3', status: 'active', health: {
      available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready,
    } }]
    data.website_directory = { state, last_error: null, last_success: null }
    data.catalog_differences = [{
      credential_id: 'G3', label: 'G3', state: 'unverified', group_id: 2,
      checked_at: '2026-12-07T02:00:00Z', website_only: [], key_only: [],
    }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'G3', group_id: 2, group_name: 'G3', rate: '1' }))
    const wrapper = await view()
    const diagnostic = wrapper.get('.model-diagnostics')
    expect(diagnostic.get('summary').attributes('aria-label')).toContain('1 个渠道自动重试中')
    const g3 = diagnostic.get('[aria-label="G3 渠道诊断"]')
    expect(g3.get('.status-pill').text()).toBe('后台自动处理中')
    expect(g3.find('button').exists()).toBe(false)
    if (state === 'unverified') {
      const shared = diagnostic.get('[aria-label="全局诊断"]')
      expect(shared.text()).toContain('影响渠道 G3')
      expect(shared.text()).toContain('等待后台同步官网目录')
      expect(shared.find('button').exists()).toBe(false)
    } else {
      const automatic = g3.get('details.diagnostic-group')
      expect(automatic.get('summary').text()).toBe('后台自动处理中（1）')
      expect(automatic.text()).toContain('等待目录资料齐全后自动核对')
    }
    const directory = diagnostic.get('[aria-label="官网目录"]').element.closest('details')!
    expect(directory.querySelector('summary')?.textContent).toBe('官网目录与差异')
    expect(api.syncBeichen).not.toHaveBeenCalled()
  })

  it('探活待核无调度证据时保留人工入口，未知状态按待核对处理', async () => {
    const ready = { state: 'available', message: '已核实' } as const
    const health = { available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready }
    const data = overview([])
    data.credentials = [
      { credential_id: 'Gemini', label: 'Gemini', status: 'active', health: {
        ...health, probe: { state: 'pending', message: '等待首次探活' },
      } },
      { credential_id: 'CC1', label: 'CC1', status: 'future' as never, health: {
        ...health, catalog: { state: 'future' as never, message: '目录返回了新状态' },
      } },
    ]
    data.probe_run = { state: 'idle', started_at: null, finished_at: null, error_code: null }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'Gemini', group_id: 1, group_name: 'Gemini', rate: '1' }))
    const wrapper = await view()
    const diagnostic = wrapper.get('.model-diagnostics')
    expect(diagnostic.get('summary').text()).toContain('2 个渠道需要处理')
    expect(diagnostic.get('summary').text()).not.toContain('自动重试中')
    expect(diagnostic.get('[aria-label="CC1 渠道诊断"]').text()).toContain('目录返回了新状态')
    const gemini = diagnostic.get('[aria-label="Gemini 渠道诊断"]')
    expect(gemini.text()).toContain('等待首次探活')
    await button(gemini.get('header'), '查看探活选项').trigger('click')
    expect(wrapper.get('[data-diagnostic-target="probe"]').element.closest('details')?.hasAttribute('open')).toBe(true)
    expect(api.requestBeichenProbes).not.toHaveBeenCalled()
  })

  it('即使下一轮探活已排队，也保留协议拒绝和最近探活尝试', async () => {
    const attempted = '2026-12-07T02:30:00Z'
    const passed = '2026-12-06T22:15:00Z'
    const model = 'lab/probe'
    const ready = { state: 'available', message: '已核实' } as const
    const health = {
      available_dimensions: 3, credential: ready, catalog: ready, pricing: ready,
      probe: { state: 'unavailable', message: '0/1 个模型至少有一个协议通过' },
    } as const
    const data = overview([{ model, active: true, catalog: { published: true, bound_routes: [
      boundRoute(model, 'Gemini', 2, { probe_state: 'failed', probe: {
        status_code: 404, error_code: 'unsupported_endpoint', checked_at: attempted, last_passed_at: passed,
      } }),
      boundRoute(model, 'G3', 2, { probe_state: 'failed', probe: { status_code: 429, checked_at: attempted } }),
    ] } }])
    data.credentials = ['Gemini', 'G3'].map(label => ({ credential_id: label, label, status: 'active', health }))
    data.probe_run = { state: 'queued', started_at: null, finished_at: null, error_code: null }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(...data.credentials.map(({ label }) =>
      ({ credential_id: label, group_id: 2, group_name: label, rate: '1' }))))
    const wrapper = await view()
    const diagnostic = wrapper.get('.model-diagnostics')
    const gemini = diagnostic.get('[aria-label="Gemini 渠道诊断"]')
    expect(gemini.get('.status-pill').text()).toBe('需要处理')
    expect(gemini.get('header').text()).toContain('探活最近通过 12/07 06:15')
    expect(gemini.text()).toContain('lab/probe · OpenAI Responses · 上游未提供该端点（HTTP 404） · unsupported_endpoint')
    expect(gemini.text()).toContain('最近探活尝试 12/07 10:30')
    const g3 = diagnostic.get('[aria-label="G3 渠道诊断"]')
    expect(g3.get('.status-pill').text()).toBe('后台自动处理中')
    expect(g3.get('details > summary').text()).toBe('后台自动处理中（1）')
    expect(g3.text()).toContain('HTTP 429')
  })

  it('读取探活进度后按真实结果归类，已排队时仍展示五个未发布型号的协议失败', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const timestamp = '2026-12-07T02:30:00Z'
    const model = 'lab/rate-limited'
    const ready = { state: 'available', message: '已核实' } as const
    const data = overview([{ model, active: true, catalog: {
      published: true, bound_routes: [boundRoute(model, 'Gemini', 2, { probe_state: 'failed',
        probe: { checked_at: timestamp, status_code: 429, error_code: 'rate_limited' } })],
    } }])
    data.credentials = [{ credential_id: 'Gemini', label: 'Gemini', status: 'active', model_count: 6, health: {
      available_dimensions: 3, credential: ready, catalog: ready, pricing: ready,
      probe: { state: 'unavailable', message: '0/6 个模型至少有一个协议通过' },
    } }]
    data.probe_run = { state: 'queued', started_at: null, finished_at: null, error_code: null }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'Gemini', group_id: 2, group_name: 'Gemini', rate: '1' }))
    const failures: BeichenProbeResult[] = Array.from({ length: 5 }, (_, index) => ({
      provider_id: 'north', credential_id: 'Gemini', model: 'lab/unpublished-' + index, protocol: 'openai_responses',
      status_code: 404, error_code: 'endpoint_unsupported', duration_ms: 22, checked_at: timestamp, detail: { max_output_tokens: 1 },
    }))
    const firstRead = deferred<BeichenProbes>()
    api.beichenProbes.mockReturnValueOnce(firstRead.promise).mockResolvedValue({ run: data.probe_run, results: failures })
    const wrapper = await view()
    const channel = wrapper.get('[aria-label="Gemini 渠道诊断"]')
    expect(channel.get('header').text()).toContain('至少影响 1 个型号')
    expect(channel.text()).toContain('0/6 个模型至少有一个协议通过')
    expect(api.beichenProbes).toHaveBeenCalledExactlyOnceWith('north')
    await vi.advanceTimersByTimeAsync(5_000)
    expect(api.beichenProbes).toHaveBeenCalledTimes(1)
    firstRead.resolve({ run: data.probe_run, results: [] })
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5_000)
    await flushPromises()
    expect(api.beichenProbes.mock.calls).toEqual([['north'], ['north']])
    expect(channel.get('header').text()).toContain('影响 6 个型号')
    expect(channel.get('header').text()).not.toContain('至少')
    expect(channel.get('.status-pill').text()).toBe('需要处理')
    const manual = channel.get('div.diagnostic-group')
    expect(manual.get('h4').text()).toBe('需要你处理')
    for (const result of failures) expect(manual.text()).toContain(result.model + ' · OpenAI Responses · 上游未提供该端点（HTTP 404） · endpoint_unsupported')
    expect(manual.text()).toContain('0/6 个模型至少有一个协议通过')
    expect(channel.get('details.diagnostic-group').text()).toContain('lab/rate-limited · OpenAI Responses · 上游暂时限流（HTTP 429）')
    expect(api.requestBeichenProbes).not.toHaveBeenCalled()
  })

  it('已结束任务也读取未发布型号的协议结果，暂时读取失败和提交失败各自可见', async () => {
    const ready = { state: 'available', message: '已核实' } as const
    const data = overview([{ model: 'lab/listed' }])
    data.credentials = [{ credential_id: 'Gemini', label: 'Gemini', status: 'active',
      health: { available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready } }]
    data.probe_run = { state: 'completed', started_at: null, finished_at: null, error_code: null }
    const result: BeichenProbeResult = {
      provider_id: 'north', credential_id: 'Gemini', model: 'lab/extra-protocol', protocol: 'openai_responses',
      status_code: 404, error_code: 'endpoint_unsupported', duration_ms: 22, checked_at: '2026-12-07T02:30:00Z',
      detail: { max_output_tokens: 1 },
    }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'Gemini', group_id: 2, group_name: 'Gemini', rate: '1' }))
    api.beichenProbes.mockResolvedValueOnce({ run: data.probe_run, results: [result] })
      .mockRejectedValueOnce(new APIError('读取探活记录失败：存储暂不可用', 503, 'DEPENDENCY_UNAVAILABLE'))
      .mockResolvedValueOnce({ run: data.probe_run, results: null })
      .mockResolvedValue({ run: data.probe_run, results: [{ ...result, status_code: 200, error_code: null }] })
    api.requestBeichenProbes.mockRejectedValue(new APIError('提交探活失败：调度暂不可用', 503, 'DEPENDENCY_UNAVAILABLE'))
    const wrapper = await view()
    const diagnostic = wrapper.get('.model-diagnostics')
    const channel = diagnostic.get('[aria-label="Gemini 渠道诊断"]')
    expect(api.beichenProbes).toHaveBeenCalledExactlyOnceWith('north')
    expect(channel.text()).toContain('lab/extra-protocol · OpenAI Responses · 上游未提供该端点（HTTP 404）')

    await button(diagnostic, '重新读取模型').trigger('click')
    await flushPromises()
    await button(diagnostic, '立即探活').trigger('click')
    await flushPromises()
    const global = diagnostic.get('[aria-label="全局诊断"]')
    expect(global.text()).toContain('读取探活记录失败：存储暂不可用')
    expect(global.text()).toContain('提交探活失败：调度暂不可用')
    expect(channel.text()).toContain('HTTP 404')

    await button(global, '重试读取').trigger('click')
    await flushPromises()
    expect(global.text()).not.toContain('读取探活记录失败：存储暂不可用')
    expect(global.text()).toContain('探活结果缺少证据')
    expect(global.text()).toContain('提交探活失败：调度暂不可用')
    expect(channel.text()).toContain('HTTP 404')

    await button(global, '重试读取').trigger('click')
    await flushPromises()
    expect(global.text()).not.toContain('探活结果缺少证据')
    expect(global.text()).toContain('提交探活失败：调度暂不可用')
    expect(channel.get('.status-pill').text()).toBe('正常')
    expect(channel.text()).not.toContain('HTTP 404')
    expect(api.requestBeichenProbes).toHaveBeenCalledExactlyOnceWith('north')
  })

  it('每 60 秒更新诊断，保留仍有后台任务的展开位置', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const ready = { state: 'available', message: '已核实' } as const
    const health = { available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready }
    const data = overview([])
    data.credentials = [{ credential_id: 'G3', label: 'G3', status: 'active', health: {
      ...health, catalog: { state: 'pending', message: '等待首次同步' },
    } }]
    const warning = { ...data, datasets: [{ credential_id: 'G3', kind: 'prices', effective_multiplier: null, official_price_missing: true }] }
    api.beichenOverview.mockResolvedValueOnce(warning).mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'G3', group_id: 1, group_name: 'G3', rate: '1' }))
    const wrapper = await view()
    const diagnostic = wrapper.get<HTMLDetailsElement>('.model-diagnostics')
    const automatic = diagnostic.get<HTMLDetailsElement>('details.diagnostic-group')
    diagnostic.element.open = true
    automatic.element.open = true
    expect(diagnostic.get('summary').text()).toContain('1 个渠道需要处理')
    await vi.advanceTimersByTimeAsync(60_000)
    await flushPromises()
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
    expect(diagnostic.get('summary').text()).toContain('1 个渠道自动重试中')
    expect(diagnostic.element.open).toBe(true)
    expect(diagnostic.get('details.diagnostic-group').element).toBe(automatic.element)
    expect(automatic.element.open).toBe(true)
    expect(api.syncBeichen).not.toHaveBeenCalled()
  })

  it('概况按已启用的校内 Key 计数，目录为空也能显示', async () => {
    const empty = overview([])
    const credentials = [
      { credential_id: 'cc1', label: 'CC1', status: 'active' },
      { credential_id: 'g3', label: 'G3', status: 'active' },
      { credential_id: 'gm1', label: 'GM1', status: 'active' },
      { credential_id: 'retired', label: 'Gemini', status: 'inactive' },
    ] as const
    api.beichenOverview.mockResolvedValueOnce({ ...empty, credentials: [...credentials] })
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: null, group_id: 31, group_name: 'Gemini', rate: '1', match_status: 'unmatched' },
    ))
    const wrapper = await view()
    await flushPromises()
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('Key 实际发现 0 个 · 启用 Key 3 把')

    api.beichenOverview.mockResolvedValueOnce({ ...empty, credentials: [credentials[3]] })
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('启用 Key 0 把')
  })

  it('已作废型号退出当前列表与批量，在历史页只读并可查看用量', async () => {
    const data = overview([{ model: 'lab/pending' }])
    data.model_catalog![0].school_status = 'pending_configuration'
    const issue = { code: 'catalog_missing', message: '请核查供货渠道' }
    const history = ['gemini-3.1-flash-lite', 'gemini-4-argon', ...Array.from({ length: 6 }, (_, index) => 'gemini-fixture-' + index)]
    data.model_catalog!.push(
      ...history.map(model => ({ model, retired: true, historical_channels: ['Gemini'], credential_ids: [] })),
      { model: 'lab/gap', school_status: 'active', catalog_state: 'published_unavailable', credential_ids: [], binding_issue: issue },
      { model: 'lab/website', catalog_state: 'website_only', credential_ids: [] },
    )
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()
    const names = () => wrapper.findAll('.model-table > tbody > tr').map(row => row.attributes('data-model'))
    expect(names()).toEqual(['lab/pending', 'lab/gap'])
    expect(wrapper.get('[aria-label="官网目录"]').text()).toContain('仅官网可见的参考型号（1）')
    await button(wrapper, '一键启用').trigger('click')
    const batch = wrapper.get('[aria-label="一键启用当前筛选模型"]')
    expect(batch.text()).toContain('lab/pending')
    expect(batch.text()).not.toContain('gemini')
    await button(batch, '取消').trigger('click')

    expect((await readModelDiagnosis(wrapper, wrapper.get('.binding-issue-row'))).text()).toContain(issue.message)
    await group(wrapper, 'available').trigger('click')
    expect(names()).toEqual([])
    await group(wrapper, 'unavailable').trigger('click')
    await wrapper.setProps({ commonIds: new Set(['lab/pending', ...history]) })
    expect(names()).toEqual(['lab/pending'])
    await wrapper.setProps({ commonIds: undefined })
    expect(names()).toEqual(['lab/pending', 'lab/gap'])
    await wrapper.setProps({ retiredOnly: true })
    expect(wrapper.findAll('[data-retired-model]').map(row => row.attributes('data-retired-model'))).toEqual(history)
    expect(wrapper.find('[aria-label="模型概况"]').exists()).toBe(false)
    expect(wrapper.get('[data-retired-model="gemini-4-argon"]').text()).toContain('本月无校内调用')
    expect(wrapper.findAll('button').map(item => item.text())).toEqual(history.map(() => '查看历史用量'))
    await wrapper.setProps({ query: '4-argon' })
    expect(wrapper.findAll('[data-retired-model]')).toHaveLength(1)
    await button(wrapper, '查看历史用量').trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
  })

  it('六个生产型号只使用各自绑定的 Key 计算覆盖与分组告警', async () => {
    const names = ['gpt-6-astra', 'gpt-6.1-sol', 'gpt-6.2-astra', 'gpt-6.2-sol', 'deepseek-v4-pro', 'deepseek-v4-flash']
    const data = overview([...names, 'fixture-cc1', 'fixture-gm1'].map((model, index) => {
      const [key, group, other, otherGroup] = index < 4 ? ['G3', 10, 'GM1', 6] as const : ['GM1', 6, 'G3', 10] as const
      const routes = [boundRoute(model, key, group, { protocol: 'openai_compatible' })]
      if (index < 4) routes.push(boundRoute(model, key, group))
      return { model, active: true, catalog: {
        catalog_state: 'key_listed', activation: 'active', price_state: index === 0 ? 'confirmed' : 'conditional', price_covered: true,
        ready_count: routes.length, bound_routes: routes, bound_key_count: 1, covered_bound_key_count: 1,
        route_availability: responsesAvailable,
        catalog_keys: [
          { credential_id: key, label: key, group_id: group, state: 'listed', upstream_model: model },
          { credential_id: other, label: other, group_id: otherGroup, state: 'missing', group_diagnosis: 'model_outside_key_group' },
        ],
      } }
    }))
    data.credentials = ['G3', 'GM1', 'CC1'].map(key => ({
      credential_id: key, label: key, status: 'active', model_count: 0, priced_model_count: 0,
    })) as NonNullable<TeacherOverview['credentials']>
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'G3', group_id: 10, group_name: null, rate: '1' },
      { credential_id: 'GM1', group_id: 6, group_name: null, rate: '1' },
      { credential_id: 'CC1', group_id: 24, group_name: null, rate: '1' },
      { credential_id: null, group_id: 5, group_name: null, rate: '1', match_status: 'unmatched' },
    ))
    const wrapper = await view()
    await flushPromises()
    expect(wrapper.get('.model-diagnostics').attributes('open')).toBeUndefined()
    for (const [index, model] of names.entries()) {
      const row = wrapper.get('[data-model="' + model + '"]')
      const rowDiagnosis1 = await readModelDiagnosis(wrapper, row)
      expect(rowDiagnosis1.get('.model-state-summary').text()).toContain('Key 覆盖 1/1 · 已发布线路 ' + (index < 4 ? 2 : 1))
      expect(rowDiagnosis1.find('[data-testid="group-mismatch"]').exists()).toBe(false)
      expect(rowDiagnosis1.text()).toContain((index < 4 ? 'G3' : 'GM1') + ' Key 目录有')
      expect(rowDiagnosis1.find('[data-testid="key-catalog-gap"]').exists()).toBe(false)
    }
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('报价覆盖 8 / 8')
    expect(wrapper.get('[aria-label="官网 Key 清单"]').text()).toContain('未匹配校内 Key（官网仍启用）')
    expect(wrapper.get('[aria-label="官网 Key 清单"]').text()).not.toContain('待刷新')
    await group(wrapper, 'available').trigger('click')
    expect(wrapper.findAll('[data-model]')).toHaveLength(0)
  })

  it('优先显示实际发布 Key 的价格，另一个有分组的候选 Key 不参与', async () => {
    const [model, alias] = ['claude-sonnet-5-5', 'claude-sonnet-5.5']
    const ready = boundRoute(model, 'ready', 24, { school_model: alias, priority: 20 })
    const other = boundRoute(model, 'candidate', 10, { school_model: alias, binding_ready: false, priority: 1, catalog_state: 'catalog_missing' })
    const data = overview([{ model, active: true, catalog: {
      school_model: alias, activation: 'active', binding_issue: { code: 'no_ready_binding', message: '部分线路待核对' },
      catalog_state: 'key_listed', ready_count: 1, bound_routes: [other, ready], bound_key_count: 2, covered_bound_key_count: 1,
      price_covered: true, route_availability: responsesAvailable,
      website_locations: [pricedLocation(24, 'CC1', '1', '0.00001', '0.00002'), pricedLocation(10, 'G3', '1', '0.001', '0.002')],
    } }])
    data.models = [
      { ...data.models![0], credential_id: 'ready', school_rates: { input: '10000000', output: '20000000', cache_read: null, cache_write: null } },
      { ...data.models![0], credential_id: 'candidate', school_rates: { input: '990000000', output: '990000000', cache_read: null, cache_write: null } },
    ]
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view({ query: alias })
    await flushPromises()
    const row = wrapper.get('[data-model="' + model + '"]')
    const rowDiagnosis2 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis2.get('.model-state-summary').text()).toContain('Key 覆盖 1/2 · 已发布线路 1')
    expect(rowDiagnosis2.get('.current-group-prices').text()).toContain('当前 Key 分组 24')
    expect(currentGroupAmounts(rowDiagnosis2, 'input')[1]).toBe('11')
    await group(wrapper, 'available').trigger('click')
    expect(wrapper.findAll('[data-model]')).toHaveLength(0)
    await group(wrapper, 'unavailable').trigger('click')
    expect((await readModelDiagnosis(wrapper, wrapper.get('[data-model="' + model + '"]'))).text()).toContain('部分线路待核对')
  })

  it('八个已发布型号共用核验后的条件价，主表五项与档位详情一致', async () => {
    const { data, inventory } = routedConditionalQuotes()
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()

    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('报价覆盖 8 / 8')
    for (const [model, channel, , expected] of conditionalQuoteCases) {
      const row = wrapper.get(`[data-model="${model}"]`)
      const rowDiagnosis3 = await readModelDiagnosis(wrapper, row)
      const prices = rowDiagnosis3.findAll('[data-price-row="student"] td').map(cell => cell.text())
      expect(prices).toEqual(expected)
      expect(rowDiagnosis3.get('[data-testid="selected-route-price"]').text()).toMatch(
        new RegExp(`^首选线路 ${channel} · (Anthropic Messages|OpenAI Chat Completions|Chat Completions|OpenAI Responses) · 条件价$`))
      expect(rowDiagnosis3.find('[data-testid="price-missing"]').exists()).toBe(false)
      await button(row, '查看档位').trigger('click')
      const dialog = wrapper.get(`[aria-label="${model} · 计价档位"]`)
      const [base, high] = dialog.findAll('[data-testid="conditional-tier"]')
      expect(base.findAll('[data-student-price]').map(cell => cell.text())).toEqual(prices)
      if (model === 'gpt-6-astra') {
        expect((await readModelDiagnosis(wrapper, row)).get('[data-testid="price-tier-note"]').text()).toBe('基础档 · 达 500,000 Token 按高档')
        expect(high.get('h4').text()).toBe('输入 Token ≥ 500,000')
        expect(high.findAll('[data-student-price]').map(cell => cell.text())).toEqual(['440', '2200', '550', '—', '44'])
      }
    }
    const tieredPrice = schoolCatalog(data, 'north', indexWebsiteKeyGroups(inventory))
      .find(row => row.model === 'gpt-6-astra')!.quotes[0].conditionalPrice!
    expect(schoolTokenPriceAt(tieredPrice, 499999n)?.rows[0].student).toBe('220')
    expect(schoolTokenPriceAt(tieredPrice, 500000n)?.rows[0].student).toBe('440')
    await group(wrapper, 'available').trigger('click')
    expect(wrapper.findAll('[data-model]')).toHaveLength(0)
  })

  it('条件价续期失败沿用旧报价时，诊断区显示 refresh_error', async () => {
    const { data, inventory } = routedConditionalQuotes([conditionalQuoteCases[3]])
    data.datasets = [...(data.datasets ?? []), {
      credential_id: 'G3', kind: 'prices', effective_multiplier: null,
      last_success: quoteObservedAt, last_error: null, refresh_error: '北辰网页会话续期失败',
    }]
    const ready = { state: 'available', message: '已核实' } as const
    data.credentials = [{ credential_id: 'G3', label: 'G3', status: 'active', health: {
      available_dimensions: 4, credential: ready, catalog: ready, probe: ready,
      pricing: { state: 'available', message: '3/6 个模型有可计算报价' },
    } }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="gpt-6.1-sol"]')
    expect(currentGroupAmounts(await readModelDiagnosis(wrapper, row), 'cache5m')).toEqual(['2.5', '55'])
    const diagnostics = wrapper.get('.model-diagnostics')
    expect(diagnostics.get('summary').text()).toContain('渠道需要处理')
    const issues = diagnostics.get('[aria-label="G3 渠道诊断"]')
    expect(issues.text()).toContain('报价续期失败')
    expect(issues.text()).toContain('北辰网页会话续期失败')
    expect(issues.text()).toContain('3/6 个模型有可计算报价')
    expect(issues.findAll('.diagnostic-items > li').filter(issue => issue.text().includes('报价续期失败'))).toHaveLength(1)
  })

  it('只有 500000 起高档的旧式条件价不伪造基础档，499999 无价、500000 起用高档', async () => {
    const model = 'lab/high-only'
    const key = 'key-' + model
    const terms: BeichenPriceConditions = {
      billing_mode: 'token', input_price: '0.000010', output_price: '0.000050',
      cache_write_price: '0.0000125', cache_read_price: '0.000001',
      intervals: [{
        min_tokens: '500000', max_tokens: null, input_price: '0.000020', output_price: '0.000100',
        cache_write_price: '0.000025', cache_read_price: '0.000002',
      }],
    }
    const data = overview([{ model, active: true, catalog: {
      catalog_state: 'key_listed', activation: 'active', price_state: 'conditional', price_covered: true,
      ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1,
      bound_routes: [boundRoute(model, key, 10, {
        price_state: 'conditional', group_checked_at: quoteObservedAt,
      })],
      catalog_keys: [{ credential_id: key, group_id: 10, label: key, state: 'listed', upstream_model: model }],
      website_locations: [pricedLocation(10, 'G3', '0.2', '0.00001', '0.00005')],
    } }])
    Object.assign(data.models![0], {
      price_status: 'conditional', price_source: 'panel', price_observed_at: quoteObservedAt,
      price_conditions: terms, price_conditions_exact: terms, school_rates: null, upstream_rates: null,
    })
    data.datasets = [{ kind: 'billing', credential_id: key, group_id: 10, group_rate: '0.2',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: '0.2',
      observed_at: keyObservedAt, last_success: quoteObservedAt }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: key, group_id: 10, group_name: 'G3', rate: '0.2', observed_at: keyObservedAt,
    }))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get(`[data-catalog-key="${model}"]`)
    const rowDiagnosis4 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis4.findAll('[data-price-row="student"] td').map(cell => cell.text())).toEqual(['—', '—', '—', '—', '—'])
    expect(rowDiagnosis4.get('[data-testid="price-tier-note"]').text()).toBe('仅高档 · 500,000 Token 起')
    await button(row, '查看档位').trigger('click')
    const dialog = wrapper.get(`[aria-label="${model} · 计价档位"]`)
    const bands = dialog.findAll('[data-testid="conditional-tier"]')
    expect(bands).toHaveLength(1)
    expect(bands[0].get('h4').text()).toBe('输入 Token ≥ 500,000')
    expect(bands[0].findAll('[data-student-price]').map(cell => cell.text()))
      .toEqual(['440', '2200', '550', '—', '44'])

    const price = schoolCatalog(data, 'north', indexWebsiteKeyGroups(await api.beichenWebsiteKeys.mock.results[0].value))
      .find(entry => entry.model === model)!.quotes[0].conditionalPrice!
    expect(schoolTokenPriceAt(price, 499999n)).toBeNull()
    expect(schoolTokenPriceAt(price, 500000n)?.rows[0].student).toBe('440')
  })

  it('同名上游模型按校内 UUID 分别显示本月费用，打开抽屉和按 Key 后仍只显示当前型号', async () => {
    const upstream = 'gemini-4-terra'
    const first = { id: '00000000-0000-4000-8000-000000000001', alias: 'terra-a', credits: '1.6844212' }
    const second = { id: '00000000-0000-4000-8000-000000000002', alias: 'terra-b', credits: '88.050178513' }
    const catalogEntry = (item: typeof first): TeacherCatalogModel => ({
      model: upstream, school_model: item.alias, school_model_id: item.id,
      school_status: 'active', activation: 'active', catalog_state: 'key_listed',
      price_state: 'missing', price_covered: false, ready_count: 1, bound_key_count: 1,
      covered_bound_key_count: 1,
      bound_routes: [boundRoute(upstream, 'shared-key', 20, {
        school_model: item.alias, price_state: 'missing', price_covered: false,
      })],
      catalog_keys: [{ credential_id: 'shared-key', group_id: 20, label: '共享 Key',
        state: 'listed', upstream_model: upstream }],
    })
    const data: TeacherOverview = {
      comparison: [], datasets: [], models: [],
      model_catalog: [catalogEntry(first), catalogEntry(second)],
    }
    const usageRow = (item: typeof first) => ({
      model: upstream, model_key: 'school:' + item.id, school_model_id: item.id,
      school_model: item.alias, ...total(item.credits, 100),
      calls: 1, pending_calls: 0, dispatched_calls: 1, settled_calls: 1, zero_cost_calls: 0,
    })
    api.beichenOverview.mockResolvedValue(data)
    api.modelUsage.mockResolvedValue({
      ...usage(),
      models: [usageRow(first), usageRow(second)],
      keys: [{
        api_key_id: 'key-a', api_key_name: '共享 Key', user_id: 'student-a', user_name: '学生甲',
        project_name: '项目甲', ...total('89.734599713', 200),
        models: [usageRow(first), usageRow(second)],
      }],
      students: [],
    })
    const wrapper = await view()
    await flushPromises()

    const rowA = wrapper.get(`[data-catalog-key="${first.id}"]`)
    const rowB = wrapper.get(`[data-catalog-key="${second.id}"]`)
    expect(rowA.get('.model-usage').text()).toContain('1.6844212 积分')
    expect(rowA.get('.model-usage').text()).not.toContain('88.050178513')
    expect(rowB.get('.model-usage').text()).toContain('88.050178513')
    await rowA.get('button[aria-label="查看 gemini-4-terra 用量"]').trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('本月已扣积分1.6844212')
    await button(dialog, '按 Key').trigger('click')
    expect(dialog.get('td[data-label="已扣积分"]').text()).toContain('1.6844212')
    expect(dialog.text()).not.toContain('88.050178513')
  })

  it('同名上游没有校内 UUID 时主表显示待确认，不选中任意一行的费用', async () => {
    const upstream = 'shared-without-id'
    const catalogEntry = (alias: string): TeacherCatalogModel => ({
      model: upstream, school_model: alias, school_status: 'active', activation: 'active',
      catalog_state: 'key_listed', price_state: 'missing', price_covered: false,
      ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1,
      bound_routes: [boundRoute(upstream, 'shared-key', 20, {
        school_model: alias, price_state: 'missing', price_covered: false,
      })],
    })
    api.beichenOverview.mockResolvedValue({
      comparison: [], datasets: [], models: [],
      model_catalog: [catalogEntry('alias-a'), catalogEntry('alias-b')],
    })
    api.modelUsage.mockResolvedValue({
      ...usage(),
      models: [
        { model: upstream, ...total('1.6844212', 100), calls: 1, pending_calls: 0 },
        { model: upstream, ...total('88.050178513', 100), calls: 1, pending_calls: 0 },
      ],
      keys: [],
      students: [],
    })
    const wrapper = await view()
    await flushPromises()
    for (const alias of ['alias-a', 'alias-b']) {
      const row = wrapper.get(`[data-catalog-key="${alias}"] .model-usage`)
      expect(row.text()).toBe('待确认')
    }
  })

  it('同 Key 两个校内型号共享上游时，一条无 UUID 合集在主表、抽屉和按 Key 都显示待确认', async () => {
    const upstream = 'gemini-4-terra'
    const key = 'shared-key'
    const catalogEntry = (alias: string): TeacherCatalogModel => ({
      model: upstream, school_model: alias, school_status: 'active', activation: 'active',
      catalog_state: 'key_listed', price_state: 'missing', price_covered: false,
      ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1,
      bound_routes: [boundRoute(upstream, key, 20, {
        school_model: alias, price_state: 'missing', price_covered: false,
      })],
      catalog_keys: [{ credential_id: key, group_id: 20, label: '共享 Key',
        state: 'listed', upstream_model: upstream }],
    })
    const aggregate = {
      model: upstream, ...total('89.734599713', 200), calls: 1, pending_calls: 0,
      dispatched_calls: 1, settled_calls: 1, zero_cost_calls: 0,
    }
    api.beichenOverview.mockResolvedValue({
      comparison: [], datasets: [], models: [],
      model_catalog: [catalogEntry('terra-a'), catalogEntry('terra-b')],
    })
    api.modelUsage.mockResolvedValue({
      ...usage(), models: [aggregate],
      keys: [{
        api_key_id: 'key-a', api_key_name: '共享 Key', user_id: 'student-a', user_name: '学生甲',
        project_name: '项目甲', ...aggregate, models: [aggregate],
      }],
      students: [],
    })
    const wrapper = await view()
    await flushPromises()

    for (const alias of ['terra-a', 'terra-b']) {
      const row = wrapper.get(`[data-catalog-key="${alias}"] .model-usage`)
      expect(row.text()).toBe('待确认')
    }
    await wrapper.get('[data-catalog-key="terra-a"] button[aria-label="查看 gemini-4-terra 用量"]').trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.get('[data-testid="usage-identity-ambiguous"]').text()).toContain('同名上游未归属')
    expect(dialog.text()).not.toContain('89.734599713')
    await button(dialog, '按 Key').trigger('click')
    expect(dialog.get('[data-testid="usage-identity-ambiguous"]').text()).toContain('同名上游未归属')
    expect(dialog.text()).not.toContain('89.734599713')
  })

  it('共享上游的合集带有校内 UUID 时只归属对应型号，另一个型号仍显示待确认', async () => {
    const upstream = 'gemini-4-terra'
    const first = { id: '00000000-0000-4000-8000-000000000011', alias: 'terra-a' }
    const second = { id: '00000000-0000-4000-8000-000000000012', alias: 'terra-b' }
    const catalogEntry = (item: typeof first): TeacherCatalogModel => ({
      model: upstream, school_model: item.alias, school_model_id: item.id,
      school_status: 'active', activation: 'active', catalog_state: 'key_listed',
      price_state: 'missing', price_covered: false, ready_count: 1, bound_key_count: 1,
      covered_bound_key_count: 1,
      bound_routes: [boundRoute(upstream, 'shared-key', 20, {
        school_model: item.alias, price_state: 'missing', price_covered: false,
      })],
    })
    const withUUID = {
      model: upstream, model_key: 'school:' + first.id, school_model_id: first.id,
      school_model: first.alias, ...total('1.6844212', 100),
      calls: 1, pending_calls: 0, dispatched_calls: 1, settled_calls: 1, zero_cost_calls: 0,
    }
    api.beichenOverview.mockResolvedValue({
      comparison: [], datasets: [], models: [],
      model_catalog: [catalogEntry(first), catalogEntry(second)],
    })
    api.modelUsage.mockResolvedValue({ ...usage(), models: [withUUID], keys: [], students: [] })
    const wrapper = await view()
    await flushPromises()

    expect(wrapper.get(`[data-catalog-key="${first.id}"] .model-usage`).text()).toContain('1.6844212 积分')
    expect(wrapper.get(`[data-catalog-key="${second.id}"] .model-usage`).text()).toBe('本月无校内调用')
    await wrapper.get(`[data-catalog-key="${first.id}"] button[aria-label="查看 gemini-4-terra 用量"]`).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="dialog"] [aria-label="用量汇总"]').text()).toContain('本月已扣积分1.6844212')
  })

  it('无 bound_routes 但有同 Key 同上游固定价时显示 264/1320，公共目录学生价仅留参考', async () => {
    const model = 'claude-opus-5-5'
    const key = 'key-' + model
    const terms: BeichenPriceConditions = {
      billing_mode: 'token', input_price: '0.000099', output_price: '0.000199',
    }
    const data = overview([{ model, active: true, catalog: {
      price_state: 'confirmed', price_covered: true,
      website_locations: [pricedLocation(16, 'CC1', '0.6', terms.input_price as string, terms.output_price as string)],
    } }])
    Object.assign(data.models![0], {
      mode: 'follow', price_status: 'confirmed', price_observed_at: quoteObservedAt,
      price_conditions_exact: terms,
      school_rates: { input: '240000000', output: '1200000000', cache_write: null, cache_read: null },
    })
    data.datasets = [{ kind: 'billing', credential_id: key, group_id: 16, group_rate: '0.6',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: '0.6',
      observed_at: keyObservedAt, last_success: quoteObservedAt }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: key, group_id: 16, group_name: 'CC1', rate: '0.6', observed_at: keyObservedAt,
    }))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get(`[data-catalog-key="${model}"]`)
    const rowDiagnosis5 = await readModelDiagnosis(wrapper, row)
    expect(currentGroupAmounts(rowDiagnosis5, 'input')).toEqual(['99', '264'])
    expect(currentGroupAmounts(rowDiagnosis5, 'output')).toEqual(['199', '1320'])
    expect(rowDiagnosis5.get('.current-group-prices [data-testid="derived-reference"]').text())
      .toContain('官网目录参考学生价（积分 / 1M）：输入 6534 · 输出 13134')

    wrapper.unmount()
    data.datasets = []
    api.beichenOverview.mockResolvedValue(data)
    const withoutRate = await view()
    await flushPromises()
    const fixed = withoutRate.get(`[data-catalog-key="${model}"]`)
    const fixedDiagnosis6 = await readModelDiagnosis(wrapper, fixed)
    expect(currentGroupAmounts(fixedDiagnosis6, 'input')).toEqual(['99', '264'])
    expect(currentGroupAmounts(fixedDiagnosis6, 'output')).toEqual(['199', '1320'])
  })

  it('旧价格响应无法证明同 Key 与同上游时不把公共目录学生价当线路价', async () => {
    const model = 'claude-opus-5-5-unproven'
    const data = overview([{ model, active: true, catalog: {
      price_state: 'confirmed', price_covered: true,
      website_locations: [pricedLocation(16, 'CC1', '0.6', '0.000099', '0.000199')],
    } }])
    data.models = []
    data.datasets = [{ kind: 'billing', credential_id: 'key-' + model, group_id: 16, group_rate: '0.6',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: '0.6',
      observed_at: keyObservedAt, last_success: quoteObservedAt }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: 'key-' + model, group_id: 16, group_name: 'CC1', rate: '0.6', observed_at: keyObservedAt,
    }))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get(`[data-catalog-key="${model}"]`)
    const rowDiagnosis7 = await readModelDiagnosis(wrapper, row)
    expect(currentGroupAmounts(rowDiagnosis7, 'input')).toEqual(['99', '—'])
    expect(rowDiagnosis7.get('.current-group-prices [data-testid="derived-reference"]').text())
      .toContain('官网目录参考学生价（积分 / 1M）：输入 6534 · 输出 13134')
  })

  it('没有官网目录基础价时，仍逐项展示同 Key 同上游的已核实学生价', async () => {
    const model = 'lab/legacy-quote'
    const key = 'key-' + model
    const data = overview([{ model, active: true }])
    Object.assign(data.models![0], {
      price_observed_at: quoteObservedAt, school_rates: null,
      price_conditions_exact: { billing_mode: 'token', input_price: '0.000001', output_price: '0', cache_read_price: null },
    })
    data.datasets = [{
      kind: 'billing', credential_id: key, group_id: 16, group_status: 'assigned', billing_state: 'current',
      group_rate: '0.5', effective_multiplier: '0.5', observed_at: quoteObservedAt,
    }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: key, group_id: 16, group_name: '测试分组', rate: '0.5', observed_at: keyObservedAt,
    }))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get(`[data-model="${model}"]`)
    const rowDiagnosis8 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis8.get('[data-testid="price-base-missing"]').text()).toBe('未匹配到官网基础价')
    expect(rowDiagnosis8.get('[data-testid="group-prices"]').attributes('data-price-source')).toBe('website')
    expect(rowDiagnosis8.findAll('[data-price-row="student"] td').map(cell => cell.text())).toEqual(['55', '0', '—', '—', '—'])
    expect(rowDiagnosis8.find('[data-testid="student-price-status"]').exists()).toBe(false)
  })

  it.each([
    '报价早于换组记录', '倍率已陈旧', '报价已过期', '上游型号不匹配', 'Key 不匹配', '仅有历史反推价', '仅有旧版近似报价',
  ])('绑定线路的学生价不会采用%s', async (scenario) => {
    const { data, inventory } = routedConditionalQuotes([conditionalQuoteCases[0]])
    const record = data.models![0]
    const entry = data.model_catalog![0]
    switch (scenario) {
      case '报价早于换组记录':
        record.price_observed_at = '2026-11-21T12:59:59Z'
        break
      case '倍率已陈旧':
        data.datasets![0].billing_state = 'stale'
        break
      case '报价已过期':
        Object.assign(entry, {
          price_covered: false, price_state: 'missing',
          price_blocker: { code: 'price_snapshot_expired', message: '该模型的官网报价快照已过期。' },
        })
        Object.assign(entry.bound_routes![0], { price_covered: false, price_state: 'missing' })
        break
      case '上游型号不匹配':
        record.model = 'claude-opus-5-5-other'
        break
      case 'Key 不匹配':
        record.credential_id = 'G3'
        break
      case '仅有历史反推价':
        record.price_source = 'derived_from_usage'
        record.price_status = 'derived'
        break
      case '仅有旧版近似报价':
        record.price_conditions_exact = undefined
        break
    }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get(`[data-model="${entry.model}"]`)
    expect((await readModelDiagnosis(wrapper, row)).findAll('[data-price-row="student"] td').map(cell => cell.text())).toEqual(['—', '—', '—', '—', '—'])
    const detail = row.findAll('button').find(button => button.text() === '查看档位')
    if (detail) {
      await detail.trigger('click')
      expect(wrapper.find('[data-testid="conditional-tier"]').exists()).toBe(false)
      expect(wrapper.get('[role="dialog"]').text()).not.toContain('264 积分')
    }
  })

  it('备用线路的条件价计入覆盖，首选线路缺价时保留两条线路各自的价格状态', async () => {
    const { data, inventory } = routedConditionalQuotes([conditionalQuoteCases[0]])
    const entry = data.model_catalog![0]
    entry.price_state = 'mixed'
    entry.ready_count = 2
    entry.bound_key_count = 2
    entry.covered_bound_key_count = 2
    entry.catalog_keys!.push({ credential_id: 'G3', group_id: 10, label: 'G3', state: 'listed', upstream_model: entry.model })
    entry.bound_routes!.unshift(boundRoute(entry.model, 'G3', conditionalChannels.G3.group, {
      priority: 1, price_state: 'missing', price_covered: false, protocol: 'anthropic',
    }))
    entry.website_locations!.unshift(pricedLocation(10, 'G3', '0.20', '0.00005', '0.00025'))
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get(`[data-model="${entry.model}"]`)
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('报价覆盖 1 / 1')
    const rowDiagnosis9 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis9.find('[data-testid="price-missing"]').exists()).toBe(false)
    expect(rowDiagnosis9.get('[data-testid="selected-route-price"]').text()).toBe('首选线路 G3 · Anthropic Messages · 缺报价')
    expect(rowDiagnosis9.get('[data-testid="backup-route-price"]').text()).toBe('备用报价 CC1 · Anthropic Messages · 条件价')
    expect(rowDiagnosis9.get('[aria-label="实际绑定线路"]').text()).toContain('条件价 · 报价已覆盖')
    expect(rowDiagnosis9.get('[data-price-row="student"] [data-price="input"]').text()).toBe('264')
    await button(row, '查看档位').trigger('click')
    const detail = wrapper.get('[role="dialog"] .condition-quote')
    expect(detail.get('h3').text()).toContain('CC1')
    expect(detail.get('[data-student-price="input"]').text()).toBe('264')
  })

  it('只把相同协议的报价用于主表，保留其他协议各自可用的报价', async () => {
    const { data, inventory } = routedConditionalQuotes([conditionalQuoteCases[0]])
    const entry = data.model_catalog![0]
    entry.price_state = 'mixed'
    entry.ready_count = 2
    entry.bound_routes!.unshift(boundRoute(entry.model, 'G3', conditionalChannels.G3.group, {
      priority: 1, price_state: 'missing', price_covered: false, protocol: 'openai_responses',
    }))
    entry.website_locations!.unshift(pricedLocation(10, 'G3', '0.20', '0.00005', '0.00025'))
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get(`[data-model="${entry.model}"]`)
    expect(group(wrapper, 'available').text()).toMatch(/0$/)
    const rowDiagnosis10 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis10.get('[data-testid="selected-route-price"]').text()).toBe('首选线路 G3 · OpenAI Responses · 缺报价')
    expect(rowDiagnosis10.find('[data-testid="backup-route-price"]').exists()).toBe(false)
    expect(rowDiagnosis10.get('[aria-label="实际绑定线路"]').text()).toContain('条件价 · 报价已覆盖')
    expect(rowDiagnosis10.get('[data-price-row="student"] [data-price="input"]').text()).toBe('—')
  })

  it('已发布线路已有固定费率时仍以后台费率为准', async () => {
    const { data, inventory } = routedConditionalQuotes([conditionalQuoteCases[0]])
    const record = data.models![0]
    record.mode = 'manual'
    record.school_rates = { input: '70000000', output: '80000000', cache_write: 0, cache_read: null }
    data.model_catalog![0].bound_routes![0].price_state = 'manual'
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()
    const diagnostic = await readModelDiagnosis(wrapper, wrapper.get('.model-table [data-model]'))
    expect(diagnostic.findAll('[data-price-row="student"] td').map(cell => cell.text())).toEqual(['77', '88', '0', '0', '—'])
  })

  it('刷新后的作废模型退出已打开的定价和批量预览', async () => {
    const model = 'gemini-3.7-flash'
    const listed = overview([{ model }])
    const historical = overview([])
    historical.model_catalog!.push({ model, retired: true, school_status: 'active', credential_ids: [] })
    api.beichenOverview.mockResolvedValue(listed)
    const wrapper = await view()
    await flushPromises()
    await wrapper.get(`[aria-label="定价 ${model}"]`).trigger('click')
    await flushPromises()
    expect(wrapper.find('form.price-drawer').exists()).toBe(true)
    await button(wrapper, '一键启用').trigger('click')
    expect(wrapper.get('[aria-label="一键启用当前筛选模型"]').text()).toContain(model)

    api.beichenOverview.mockResolvedValue(historical)
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    expect(wrapper.find('form.price-drawer').exists()).toBe(false)
    const batch = wrapper.get('[aria-label="一键启用当前筛选模型"]')
    expect(batch.text()).not.toContain(model)
    expect(button(batch, '确认启用 0 个').element.disabled).toBe(true)
    expect(api.enableBeichenModelsBatch).not.toHaveBeenCalled()
    expect(api.setBeichenModelPrice).not.toHaveBeenCalled()

    api.beichenOverview.mockResolvedValue(listed)
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    expect(wrapper.get(`[data-model="${model}"]`).text()).not.toContain('已作废')
    expect(wrapper.find(`[aria-label="定价 ${model}"]`).exists()).toBe(true)
  })

  it('每个模型只渲染一份同组官网价，优先官网并换算五项费用', async () => {
    const observedAt = '2026-11-21T13:07:28Z'
    const claude = 'claude-sonnet-4-6'
    const gpt = 'gpt-6.2-astra'
    const claudePrice = {
      billing_mode: 'token', input_price: '0.000003', output_price: '0.000015',
      cache_write_price: '0.00000375', cache_write_1h_price: null, cache_read_price: '0.0000003',
    }
    const gptPrice = {
      billing_mode: 'token', input_price: '0.000008', output_price: '0.00004',
      cache_write_price: '0.00001', cache_write_1h_price: '0.000012', cache_read_price: '0.0000004',
    }
    const data = overview([
      { model: claude, catalog: {
        price_state: 'derived', price_covered: true,
        website_locations: [
          { name: claude, observed_at: observedAt, groups: [{ id: 2, rate_multiplier: '0.15' }],
            has_price: true, price_complete: true, price_conditions_exact: { ...claudePrice, input_price: '0.000009' } },
          { name: claude, observed_at: observedAt, groups: [{ id: 16, rate_multiplier: '0.6' }],
            has_price: true, price_complete: false, price_conditions_exact: { input_price: '0.000008' } },
          { name: claude, observed_at: observedAt, groups: [{ id: 16, rate_multiplier: '0.6' }],
            has_price: true, price_complete: true, price_conditions_exact: claudePrice },
        ],
      } },
      { model: gpt, priced: false, canEnable: false, catalog: {
        source: 'both', catalog_state: 'key_listed', key_count: 1, price_state: 'missing', price_covered: false,
        catalog_keys: [{ credential_id: 'key-' + gpt, label: '教学 Key', group_id: 11, state: 'listed', upstream_model: gpt }],
        website_locations: [{ name: gpt, observed_at: observedAt,
          groups: [{ id: 11, rate_multiplier: '0.2', account_rate_multiplier: '0.16' }, { id: 8, rate_multiplier: '0.1' }],
          has_price: true, price_complete: true, price_conditions_exact: gptPrice }],
      } },
    ])
    data.datasets = [
      { kind: 'billing', credential_id: 'key-' + claude, group_id: 16, group_rate: '0.6', group_status: 'assigned',
        billing_state: 'current', effective_multiplier: 0.4, effective_multiplier_text: '0.6', observed_at: observedAt },
      { kind: 'billing', credential_id: 'key-' + gpt, group_id: 11, group_status: 'assigned', group_rate: '0.2',
        billing_state: 'current', effective_multiplier: '0.16', observed_at: observedAt },
    ]
    Object.assign(data.models![0], {
      price_status: 'derived', price_source: 'derived_from_usage', price_observed_at: '2026-11-21T09:00:00Z',
      price_conditions_exact: { ...claudePrice, input_price: '0.000005', cache_write_1h_price: '0.00009' },
    })
    data.model_catalog![1].preferred_routes![0].effective_multiplier_text = null
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'key-' + claude, group_id: 16, group_name: 'Claude 分组', rate: '0.6', observed_at: observedAt },
      { credential_id: 'key-' + gpt, group_id: 11, group_name: 'GPT 分组', rate: '0.2', observed_at: observedAt },
    ))
    const wrapper = await view()
    await flushPromises()

    const claudeRow = wrapper.get('[data-model="' + claude + '"]')
    const claudeRowDiagnosis11 = await readModelDiagnosis(wrapper, claudeRow)
    expect(claudeRowDiagnosis11.findAll('.current-group-prices table')).toHaveLength(1)
    expect(claudeRowDiagnosis11.findAll('[data-price-source="none"]')).toHaveLength(1)
    expect(claudeRowDiagnosis11.find('[data-price-source="derived"]').exists()).toBe(false)
    expect(claudeRowDiagnosis11.get('.current-group-prices time').attributes('datetime')).toBe(observedAt)
    expect(currentGroupAmounts(claudeRowDiagnosis11, 'input')).toEqual(['3', '—'])
    expect(currentGroupAmounts(claudeRowDiagnosis11, 'cache1h')).toEqual(['未列', '—'])

    const gptRow = wrapper.get('[data-model="' + gpt + '"]')
    const gptRowDiagnosis12 = await readModelDiagnosis(wrapper, gptRow)
    expect(gptRowDiagnosis12.findAll('.current-group-prices table')).toHaveLength(1)
    expect(currentGroupAmounts(gptRowDiagnosis12, 'cache5m')).toEqual(['10', '—'])
    expect(currentGroupAmounts(gptRowDiagnosis12, 'cache1h')).toEqual(['12', '—'])
    expect(currentGroupAmounts(gptRowDiagnosis12, 'cache_read')).toEqual(['0.4', '—'])
    expect(gptRowDiagnosis12.get('[data-testid="price-missing"]').text()).toBe('缺价')
    expect(wrapper.get('.model-toolbar').text()).not.toContain('学校系数')
    expect(wrapper.text()).not.toContain('当前 Key 报价待核对')

    expect((await readModelDiagnosis(wrapper, gptRow)).findAll('.current-group-prices table')).toHaveLength(1)
    expect(gptRow.find('.other-groups').exists()).toBe(false)
    expect(gptRow.findAll('.group-price-summary')).toHaveLength(0)
    expect(gptRow.text()).not.toContain('0.15×')
  })

  it('当前目录保留已发布的缺失型号，官网参考型号只在目录详情中出现', async () => {
    const families = [
      { model: 'gpt-6.2-astra', key: 'key-gpt', group: 11, groupName: 'GPT 分组', rate: '0.2',
        input: '0.000008', output: '0.00004' },
      { model: 'glm-5.3', key: 'key-cn', group: 20, groupName: '国模分组', rate: '1',
        input: '0.00000016', output: '0.00000064' },
      { model: 'deepseek-v4.1', key: 'key-cn', group: 20, groupName: '国模分组', rate: '1',
        input: '0.0000002', output: '0.0000008' },
      { model: 'kimi-k2.5', key: 'key-cn', group: 20, groupName: '国模分组', rate: '1',
        input: '0.0000003', output: '0.0000012' },
      { model: 'qwen3.5-max', key: 'key-cn', group: 20, groupName: '国模分组', rate: '1',
        input: '0.0000004', output: '0.0000016' },
      { model: 'gemini-3.7-pro', key: 'key-cn', group: 20, groupName: '国模分组', rate: '1',
        input: '0.0000005', output: '0.000002' },
      { model: 'grok-4.5', key: 'key-cn', group: 20, groupName: '国模分组', rate: '1',
        input: '0.0000006', output: '0.0000024' },
      { model: 'doubao-2.5-pro', key: 'key-cn', group: 20, groupName: '国模分组', rate: '1',
        input: '0.0000007', output: '0.0000028' },
    ]
    const claudeLocations = [
      pricedLocation(2, '[CC1]Claudecode-kiro-015', '0.15', '0.000004', '0.00002', 'CC1', true, 'platform'),
      pricedLocation(16, '[CC2]ClaudeCode高智', '0.6', '0.000009', '0.00002', undefined, false),
    ]
    const entries: Entry[] = [
      { model: 'claude-opus-5-5', catalog: {
        source: 'both', catalog_state: 'key_listed', credential_ids: ['key-cc2'], key_count: 1,
        route_count: 1, ready_count: 1, activation: 'ready', protocols: ['anthropic'],
        preferred_routes: [{ school_model: 'claude-opus-5-5', provider_id: 'north', credential_id: 'key-cc2',
          adapter: 'anthropic', priority: 1, state: 'ready', effective_multiplier_text: '0.6' }],
        catalog_keys: [{ credential_id: 'key-cc2', label: 'CC2', state: 'listed', group_id: 16, upstream_model: 'claude-opus-5-5' }],
        website_locations: claudeLocations,
      } },
      { model: 'claude-sonnet-5-5', catalog: {
        source: 'both', catalog_state: 'key_listed', credential_ids: ['key-cc2'], key_count: 1,
        route_count: 1, ready_count: 1, activation: 'ready', protocols: ['anthropic'],
        preferred_routes: [{ school_model: 'claude-sonnet-5-5', provider_id: 'north', credential_id: 'key-cc2',
          adapter: 'anthropic', priority: 1, state: 'ready', effective_multiplier_text: '0.6' }],
        catalog_keys: [{ credential_id: 'key-cc2', label: 'CC2', state: 'listed', group_id: 16, upstream_model: 'claude-sonnet-5-5' }],
        website_locations: [
          pricedLocation(2, '[CC1]Claudecode-kiro-015', '0.15', '0.000002', '0.00001', 'CC1', true, 'platform'),
          pricedLocation(16, '[CC2]ClaudeCode高智', '0.6', '0.000003', '0.000015', undefined, false),
        ],
      } },
      ...families.map((family): Entry => ({ model: family.model, catalog: {
        source: 'both', catalog_state: 'key_listed', credential_ids: [family.key], key_count: 1,
        route_count: 1, ready_count: 1, activation: 'ready', protocols: ['openai_compatible'],
        preferred_routes: [{ school_model: family.model, provider_id: 'north', credential_id: family.key,
          adapter: 'openai_compatible', priority: 1, state: 'ready', effective_multiplier_text: family.rate }],
        catalog_keys: [{ credential_id: family.key, label: 'Key', state: 'listed', group_id: family.group, upstream_model: family.model }],
        website_locations: [pricedLocation(family.group, family.groupName, family.rate, family.input, family.output)],
      } })),
    ]
    const data = overview(entries)
    data.credentials = [
      { credential_id: 'key-cc1', label: 'CC1', status: 'active' },
      { credential_id: 'key-cc2', label: 'CC2', status: 'active' },
      { credential_id: 'key-gpt', label: 'GPT', status: 'active' },
      { credential_id: 'key-cn', label: '国模', status: 'active' },
    ]
    const keyFor = new Map(entries.map(entry => [entry.model, entry.catalog?.preferred_routes?.[0]?.credential_id ?? '']))
    data.models = data.models!.map(row => ({ ...row, credential_id: keyFor.get(row.model) ?? row.credential_id }))
    data.model_catalog!.push({
      model: 'claude-fable-5', source: 'website', catalog_state: 'website_only', key_count: 0,
      route_count: 0, protocols: [], can_enable: false,
      website_locations: [pricedLocation(2, '[CC1]Claudecode-kiro-015', '0.15', '0.000004', '0.00002', 'CC1', true, 'platform')],
    })
    data.model_catalog!.push({
      model: 'claude-opus-5-legacy', school_status: 'active', source: 'key', catalog_state: 'catalog_missing',
      credential_ids: [], key_count: 0, route_count: 0, ready_count: 0, protocols: [], can_enable: false,
      binding_issue: { code: 'catalog_missing', message: '已发布，但四把 Key 当前目录都没有它。' },
    })
    data.datasets = [
      { kind: 'billing', credential_id: 'key-cc1', group_id: 2, group_rate: '0.15', group_status: 'assigned',
        billing_state: 'current', effective_multiplier: '0.15', observed_at: '2026-11-21T12:05:00Z' },
      { kind: 'billing', credential_id: 'key-cc2', group_id: 16, group_rate: '0.6', group_status: 'assigned',
        billing_state: 'current', effective_multiplier: '0.6', observed_at: '2026-11-21T12:05:00Z' },
      { kind: 'billing', credential_id: 'key-gpt', group_id: 11, group_rate: '0.2', group_status: 'assigned',
        billing_state: 'current', effective_multiplier: '0.2', observed_at: '2026-11-21T12:05:00Z' },
      { kind: 'billing', credential_id: 'key-cn', group_id: 20, group_rate: '1', group_status: 'assigned',
        billing_state: 'current', effective_multiplier: '1', observed_at: '2026-11-21T12:05:00Z' },
    ]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'key-cc1', group_id: 2, group_name: '[CC1]Claudecode-kiro-015', rate: '0.15', observed_at: '2026-11-21T12:00:00Z' },
      { credential_id: 'key-cc2', group_id: 16, group_name: '[CC2]ClaudeCode高智', rate: '0.6', observed_at: '2026-11-21T12:00:00Z' },
      { credential_id: 'key-gpt', group_id: 11, group_name: 'GPT 分组', rate: '0.2', observed_at: '2026-11-21T12:00:00Z' },
      { credential_id: 'key-cn', group_id: 20, group_name: '国模分组', rate: '1', observed_at: '2026-11-21T12:00:00Z' },
    ))
    const wrapper = await view()
    await flushPromises()

    const rows = wrapper.findAll('.model-table > tbody > tr')
    expect(rows).toHaveLength(11)
    expect(rows.map(row => row.attributes('data-model'))).not.toContain('claude-fable-5')
    expect(wrapper.get('[aria-label="官网目录"]').text()).toContain('claude-fable-5')
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('Key 实际发现 10 个')
    expect(wrapper.text()).not.toContain('[CC1]Claudecode-kiro-015 · 0.15×')
    expect(wrapper.find('.other-groups').exists()).toBe(false)
    expect(wrapper.findAll('.model-table [data-testid="model-price-table"]')).toHaveLength(0)
    for (const row of rows.filter(row => row.attributes('data-model') !== 'claude-opus-5-legacy')) {
      const quote = (await readModelDiagnosis(wrapper, row)).get('[data-testid="model-price-table"]')
      expect(quote.findAll('thead th')).toHaveLength(6)
      expect(quote.findAll('tbody [data-price-row]')).toHaveLength(2)
      expect(quote.text()).not.toContain('0.15×')
    }
    const opus = wrapper.get('[data-model="claude-opus-5-5"]')
    const opusDiagnosis13 = await readModelDiagnosis(wrapper, opus)
    expect(currentGroupAmounts(opusDiagnosis13, 'input')).toEqual(['4', '110'])
    expect(currentGroupAmounts(opusDiagnosis13, 'output')).toEqual(['20', '220'])
    expect(opusDiagnosis13.get('[data-testid="price-basis"]').text()).toBe('基础价来自 CC1 同名模型；当前 Key 分组 16 的倍率为 0.60×')
    const sonnet = wrapper.get('[data-model="claude-sonnet-5-5"]')
    const sonnetDiagnosis14 = await readModelDiagnosis(wrapper, sonnet)
    expect(currentGroupAmounts(sonnetDiagnosis14, 'input')).toEqual(['2', '110'])
    expect(currentGroupAmounts(sonnetDiagnosis14, 'output')).toEqual(['10', '220'])
    const gpt = wrapper.get('[data-model="gpt-6.2-astra"]')
    const gptDiagnosis15 = await readModelDiagnosis(wrapper, gpt)
    expect(currentGroupAmounts(gptDiagnosis15, 'input')).toEqual(['8', '110'])
    expect(currentGroupAmounts(gptDiagnosis15, 'output')).toEqual(['40', '220'])
    const domestic = wrapper.get('[data-model="glm-5.3"]')
    const domesticDiagnosis16 = await readModelDiagnosis(wrapper, domestic)
    expect(currentGroupAmounts(domesticDiagnosis16, 'input')).toEqual(['0.16', '110'])
    expect(currentGroupAmounts(domesticDiagnosis16, 'output')).toEqual(['0.64', '220'])

    expect(wrapper.get('[data-model="claude-opus-5-legacy"] [data-testid="model-group"]').text()).toBe('暂不可使用')
    await wrapper.setProps({ query: 'claude-opus-5-legacy' })
    expect(wrapper.findAll('.model-table > tbody > tr').map(row => row.attributes('data-model')))
      .toEqual(['claude-opus-5-legacy'])
    expect(button(wrapper, '一键启用').element.disabled).toBe(true)
    expect(wrapper.find('[data-model="claude-fable-5"]').exists()).toBe(false)
    await wrapper.setProps({ query: '' })
    expect(wrapper.findAll('.model-table > tbody > tr')).toHaveLength(11)
  })

  it('表头显示生效倍率：分组 0.24× 但账号 0.20× 时学生价按 0.20× 计算', async () => {
    const model = 'gpt-6.2-astra'
    const data = overview([{ model, catalog: {
      source: 'both', catalog_state: 'key_listed', credential_ids: ['key-gpt'], key_count: 1,
      website_locations: [pricedLocation(10, 'GPT 分组', '0.24', '0.000008', '0.00004')],
      preferred_routes: [{ school_model: model, provider_id: 'north', credential_id: 'key-gpt',
        adapter: 'openai_compatible', priority: 1, state: 'ready', effective_multiplier_text: '0.24' }],
      catalog_keys: [{ credential_id: 'key-gpt', label: 'GPT', state: 'listed', group_id: 10, upstream_model: model }],
    } }])
    data.datasets = [{ credential_id: 'key-gpt', kind: 'billing', group_id: 10, group_rate: '0.24',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: 0.2, effective_multiplier_text: '0.2',
      observed_at: '2026-11-21T13:00:00Z' }]
    data.models![0].school_rates = null
    data.models![0].price_conditions_exact = { billing_mode: 'token', input_price: '0.000008', output_price: '0.00004' }
    data.models![0].credential_id = 'key-gpt'
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: 'key-gpt', group_id: 10, group_name: 'GPT 分组', rate: '0.24', observed_at: '2026-11-21T12:00:00Z',
    }))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="' + model + '"]')
    const rowDiagnosis17 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis17.get('.group-prices-head strong').text()).toBe('当前 Key 分组 10 · 生效 0.20×')
    expect(rowDiagnosis17.get('[data-testid="rate-note"]').text()).toBe('分组 0.24× / 账号 0.20×')
    expect(currentGroupAmounts(rowDiagnosis17, 'input')).toEqual(['8', '176'])
    expect(currentGroupAmounts(rowDiagnosis17, 'output')).toEqual(['40', '880'])
  })

  it('在模型报价中区分分组权限、分组不存在、官方缺价和历史反推', async () => {
    const gemini = 'gemini-3.7-flash'
    const claude = 'claude-sonnet-5-5'
    const models = [gemini, 'lab/no-group', 'lab/no-price', claude]
    const data = overview(models.map(model => ({ model, priced: false })))
    data.credentials = models.map(model => ({ credential_id: 'key-' + model, label: model, status: 'active' }))
    for (const row of data.models!) row.price_status = 'pending_confirmation'
    data.models![3] = {
      ...data.models![3], price_status: 'derived', price_source: 'derived_from_usage',
      price_conditions_exact: { billing_mode: 'token', input_price: '0.000002', output_price: '0.00001' },
      price_observed_at: '2026-11-21T12:14:00Z', price_covered: true,
    }
    data.datasets = [
      { credential_id: 'key-' + gemini, kind: 'billing', effective_multiplier: '0.3', billing_state: 'stale',
        group_status: 'not_allowed', group_id: 5, group_name: '[Gemini]国外豆包', group_rate: '0.3', last_error: '账号无 group 5 权限' },
      { credential_id: 'key-' + gemini, kind: 'prices', effective_multiplier: null, last_error: '账号无 group 5 权限' },
      { credential_id: 'key-lab/no-group', kind: 'billing', effective_multiplier: null, group_status: 'not_found' },
      { credential_id: 'key-lab/no-price', kind: 'billing', effective_multiplier: '0.5', billing_state: 'current',
        group_status: 'assigned', group_id: 17, group_rate: '0.5', observed_at: '2026-11-21T12:14:00Z' },
      { credential_id: 'key-lab/no-price', kind: 'prices', effective_multiplier: null, official_price_missing: true,
        last_error: '北辰渠道页没有当前 Key 的有效模型报价' },
      { credential_id: 'key-' + claude, kind: 'billing', effective_multiplier: '0.6', billing_state: 'current',
        group_status: 'assigned', group_id: 16, group_rate: '0.6', observed_at: '2026-11-21T12:14:00Z' },
    ]
    data.model_catalog![0].protocols = []
    data.model_catalog![0].bound_routes = [boundRoute(gemini, 'key-' + gemini, 5, {
      published: false, binding_ready: false, group_status: 'not_allowed', probe_state: 'unprobed', price_covered: false,
    })]
    data.model_catalog![0].catalog_keys = [{ credential_id: 'key-' + gemini, label: gemini, group_id: 5, state: 'listed' }]
    data.model_catalog![1].bound_routes = [boundRoute('lab/no-group', 'key-lab/no-group', 0, {
      published: false, binding_ready: false, group_id: null, group_status: 'not_found', probe_state: 'unprobed', price_covered: false,
    })]
    data.model_catalog![1].catalog_keys = [{ credential_id: 'key-lab/no-group', label: '渠道', group_id: null, state: 'listed' }]
    data.model_catalog![0].website_locations = [{
      name: gemini, observed_at: '2026-11-21T12:14:00Z', has_price: true, price_complete: true,
      groups: [{ id: 5, rate_multiplier: '0.3' }],
      price_conditions_exact: { input_price: '0.000001', output_price: '0.000002' },
    }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'key-' + gemini, group_id: 5, group_name: '[Gemini]国外豆包', rate: '0.3' },
      { credential_id: 'key-lab/no-group', group_id: null, group_name: null, rate: null },
      { credential_id: 'key-lab/no-price', group_id: 17, group_name: '分组 17', rate: '0.5', observed_at: '2026-11-21T12:10:00Z' },
      { credential_id: 'key-' + claude, group_id: 16, group_name: '分组 16', rate: '0.6', observed_at: '2026-11-21T12:10:00Z' },
    ))
    const wrapper = await view()
    await flushPromises()
    const geminiRow = wrapper.get(`[data-model="${gemini}"]`)
    const geminiRowDiagnosis18 = await readModelDiagnosis(wrapper, geminiRow)
    expect(geminiRowDiagnosis18.get('[data-testid="group-denied"]').text()).toBe('分组无权限 · 分组 5')
    expect(geminiRowDiagnosis18.get('[data-testid="protocol-missing"]').text()).toBe('缺协议')
    expect(currentGroupAmounts(geminiRowDiagnosis18, 'input')).toEqual(['1', '—'])
    expect(wrapper.text()).not.toContain('价格同步失败')
    const noGroup = wrapper.get('[data-model="lab/no-group"]')
    const noGroupDiagnosis19 = await readModelDiagnosis(wrapper, noGroup)
    expect(noGroupDiagnosis19.get('[data-testid="group-mismatch"]').attributes('title')).toBe('Key 分组不存在')
    expect(noGroupDiagnosis19.get('[data-testid="current-group-missing"]').text()).toBe('当前 Key 分组未匹配')
    const noPrice = wrapper.get('[data-model="lab/no-price"]')
    const noPriceDiagnosis20 = await readModelDiagnosis(wrapper, noPrice)
    expect(noPriceDiagnosis20.get('[data-testid="price-missing"]').text()).toBe('缺价 · 官方价表缺失')
    expect(noPriceDiagnosis20.get('.current-group-prices .group-prices-head strong').text()).toBe('当前 Key 分组 17 · 生效 0.50×')
    expect(noPriceDiagnosis20.find('[data-testid="current-group-missing"]').exists()).toBe(false)
    expect(currentGroupAmounts(noPriceDiagnosis20, 'input')).toEqual(['未列', '—'])
    const claudeRow = wrapper.get(`[data-model="${claude}"]`)
    const claudeRowDiagnosis21 = await readModelDiagnosis(wrapper, claudeRow)
    expect(claudeRowDiagnosis21.get('[data-testid="price-base-missing"]').text()).toBe('未匹配到官网基础价')
    expect(claudeRowDiagnosis21.get('[data-testid="derived-reference"]').text()).toContain('历史流水参考')
    expect(claudeRowDiagnosis21.get('.current-group-prices .group-prices-head strong').text()).toBe('当前 Key 分组 16 · 生效 0.60×')
  })

  it('官网模型计入主表，换 Claude Key 缺目录时显示分组与原因，重扫后恢复', async () => {
    const model = 'claude-fable-5'
    const location = {
      name: 'Claude Fable 5', platform: 'anthropic', channel: 'Claude 渠道',
      groups: [{ id: 24, name: 'CC1 分组' }], observed_at: '2026-11-21T00:00:00Z', has_price: true, stale: true,
    }
    const candidate = { credential_id: 'second', label: 'Claude 接替', school_channel: 'CC1', replacement: true, group_id: 24 }
    const keyOnly = overview([{ model: 'lab/a', catalog: { source: 'key', catalog_state: 'key_listed', key_count: 1 } }])
    const data: TeacherOverview = {
      ...keyOnly,
      credentials: [
        { credential_id: 'first', label: '渠道一', status: 'active' },
        { credential_id: 'second', label: 'Claude 接替', status: 'active' },
      ],
      website_directory: {
        state: 'stale', last_success: location.observed_at, last_error: '官网请求失败',
        last_run: {
          started_at: '2026-11-21T01:30:00Z', duration_ms: 87, platform_count: 8, group_count: 4,
          model_count: 17, expected_model_count: 20,
          failures: [{ channel: 'Claude 渠道', platform: 'anthropic', path: 'data[0].platforms[0]', reason: 'models 不是模型数组' }],
        },
      },
      website_only_status: 'stale',
      model_catalog: [...keyOnly.model_catalog!, { model, source: 'website', catalog_state: 'website_only', key_count: 0,
        route_count: 0, protocols: [], can_enable: false, website_locations: [location],
        catalog_keys: [{ ...candidate, state: 'missing' }] }],
    }
    const restored = overview([{ model: 'lab/a' }, {
      model, catalog: { source: 'both', catalog_state: 'key_listed', key_count: 1, protocols: ['anthropic'],
        website_locations: [location], catalog_keys: [{ ...candidate, state: 'listed', upstream_model: model, match: 'normalized' }] },
    }])
    api.beichenOverview.mockResolvedValueOnce(data).mockResolvedValue({
      ...restored, website_only_status: 'stale', credentials: data.credentials,
    })
    api.syncBeichen.mockResolvedValue({ synced: true })
    const wrapper = await view()
    await flushPromises()
    const web = wrapper.get('[aria-label="官网目录"]')
    expect(web.text()).toContain('保留上次官网目录（待更新）')
    expect(web.text()).toContain('读到 17 个模型、8 个平台、4 个分组，耗时 87 毫秒')
    expect(web.text()).toContain('响应中能辨认出 20 个不同型号')
    expect(web.get('[aria-label="抓取失败项"]').text()).toContain('Claude 渠道 / anthropic · models 不是模型数组')
    expect(wrapper.find('[data-model="' + model + '"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('Key 实际发现 1 个')
    expect(web.text()).toContain('仅官网可见的参考型号（1）')
    expect(wrapper.find('[aria-label="启用 ' + model + '"]').exists()).toBe(false)
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain('lab/a')
    expect(dialog.text()).not.toContain(model)
    await button(dialog, '取消').trigger('click')
    await web.get('select').setValue('second')
    await web.get('form').trigger('submit')
    await flushPromises()
    expect(api.syncBeichen).toHaveBeenCalledExactlyOnceWith('north', 'second')
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
    const claude = wrapper.get('[data-model="' + model + '"]')
    const claudeDiagnosis22 = await readModelDiagnosis(wrapper, claude)
    expect(claudeDiagnosis22.get('[data-testid="catalog-source"]').text()).toBe('来源 官网和 Key')
    expect(claudeDiagnosis22.text()).toContain('Claude 渠道 · anthropic · CC1 分组 分组 24')
    expect(claudeDiagnosis22.get('.model-state-summary').text()).toContain('Key 覆盖 — · 已发布线路 0')
    expect(claudeDiagnosis22.find('[data-testid="key-catalog-gap"]').exists()).toBe(false)
    expect(wrapper.find('[aria-label="启用 ' + model + '"]').exists()).toBe(true)
  })

  it('重扫立即显示新分组的倍率，并显示报价差异及陈旧告警', async () => {
    const model = 'claude-sonnet-5'
    const opus = 'claude-opus-5'
    const key = 'key-' + model
    const checked = '2026-11-21T00:35:00Z'
    const current = overview([{ model, active: true }])
    current.credentials = [{ credential_id: key, label: 'CC1', status: 'active' }]
    current.website_only_status = 'compared'
    current.model_catalog![0].website_locations = [15, 60].map(id => ({
      name: model, observed_at: checked, groups: [{ id }], has_price: true, price_complete: true,
      price_conditions_exact: { input_price: id === 15 ? '0.000001' : '0.000002', output_price: '0.000004' },
    }))
    const c = { credential_id: key, label: 'CC1', school_channel: 'CC1', group_id: 60 } as const
    current.model_catalog!.push({
      model: opus, source: 'both', catalog_state: 'key_listed', credential_ids: [key], key_count: 1,
      catalog_keys: [{ ...c, state: 'missing', group_diagnosis: 'model_outside_key_group' }],
      website_locations: [{
        name: opus, platform: 'anthropic', groups: [{ id: 15, rate_multiplier: 0.15 }], has_price: true,
        price_complete: true, observed_at: checked,
        price_conditions_exact: { billing_mode: 'token', input_price: '0.000004', output_price: '0.000008' },
      }],
    })
    const before = { ...current, model_catalog: current.model_catalog!.slice(0, 1), datasets: [{
      credential_id: key, kind: 'billing', group_id: 15, group_rate: '0.15', effective_multiplier: '0.15',
      billing_state: 'current' as const, observed_at: checked,
    }] }
    const newBilling = { ...before.datasets[0], group_id: 60, group_rate: '0.6', effective_multiplier: '0.6', last_success: checked }
    const switched = { ...current, datasets: [newBilling] }
    const stale = { ...switched, datasets: [{ ...newBilling, billing_state: 'stale' as const,
      failure_count: 3, alert: true, last_error: '北辰接口返回 HTTP 503' }] }
    api.beichenOverview.mockResolvedValueOnce(before).mockResolvedValueOnce(switched).mockResolvedValue(stale)
    api.beichenWebsiteKeys
      .mockResolvedValueOnce(websiteKeys({ credential_id: key, group_id: 15, group_name: '原分组', rate: '0.15', observed_at: checked }))
      .mockResolvedValueOnce(websiteKeys({ credential_id: key, group_id: 60, group_name: '新分组', rate: '0.6', observed_at: checked }))
      .mockRejectedValue(new Error('Key 清单暂时读取失败'))
    api.syncBeichen.mockResolvedValueOnce({ synced: true }).mockRejectedValueOnce(new Error('同步未完成'))
    const wrapper = await view()
    await flushPromises()
    const tariff = wrapper.get('[aria-label="北辰 Key 计费倍率"]')
    expect(tariff.text()).toContain('分组 15 · 原分组 · 分组倍率 0.15×')
    const modelRow = wrapper.get('[data-model="' + model + '"]')
    const modelRowDiagnosis23 = await readModelDiagnosis(wrapper, modelRow)
    expect(currentGroupAmounts(modelRowDiagnosis23, 'input')).toEqual(['1', '110'])
    expect(modelRowDiagnosis23.get('.current-group-prices .group-prices-head strong').text()).toContain('分组 15')
    const directory = wrapper.get('[aria-label="官网目录"]')
    await directory.get('select').setValue(key)
    await directory.get('form').trigger('submit')
    await flushPromises()
    expect(tariff.text()).toContain('分组 60 · 新分组 · 分组倍率 0.60×')
    const modelRowDiagnosis24 = await readModelDiagnosis(wrapper, modelRow)
    expect(currentGroupAmounts(modelRowDiagnosis24, 'input')).toEqual(['2', '110'])
    expect(modelRowDiagnosis24.get('.current-group-prices .group-prices-head strong').text()).toContain('分组 60')
    expect(modelRow.find('.other-groups').exists()).toBe(false)
    const mismatch = wrapper.get('[data-model="' + opus + '"]')
    const mismatchDiagnosis25 = await readModelDiagnosis(wrapper, mismatch)
    expect(mismatchDiagnosis25.find('[data-testid="group-mismatch"]').exists()).toBe(false)
    expect(mismatchDiagnosis25.find('[data-testid="current-group-missing"]').exists()).toBe(false)
    expect(mismatch.find('.other-groups').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('重扫该 Key')
    await directory.get('form').trigger('submit')
    await flushPromises()
    expect(api.syncBeichen).toHaveBeenNthCalledWith(2, 'north', key)
    const alert = tariff.get('[role="alert"]').text()
    expect(alert).toContain('上次分组（未确认） 60 · 新分组 · 分组倍率 0.60×')
    expect(alert).toContain('倍率已陈旧')
    expect(alert).toContain('计费信息连续读取失败 3 次')
    expect(alert).toContain('上次成功 11/21 08:35')
    expect(wrapper.text()).toContain('官网 Key 清单待刷新')
    const modelRowDiagnosis26 = await readModelDiagnosis(wrapper, modelRow)
    expect(modelRowDiagnosis26.find('.current-group-prices').exists()).toBe(false)
    expect(modelRowDiagnosis26.get('[data-testid="current-group-missing"]').text()).toBe('当前 Key 分组未匹配')
    expect(modelRow.find('.other-groups').exists()).toBe(false)
    expect(api.beichenWebsiteKeys.mock.calls).toEqual([['north'], ['north'], ['north']])
  })

  it('陈旧的 0.15 只在其它分组，刷新官网 Key 后使用分组 16 基础价但倍率待核实', async () => {
    const model = 'claude-sonnet-5'
    const credential_id = 'key-' + model
    const observed_at = '2026-11-21T13:08:00Z'
    const data = overview([{ model, catalog: { website_locations: [2, 16].map(id => ({
      name: model, observed_at, groups: [{ id, rate_multiplier: id === 2 ? '0.15' : '0.6' }],
      has_price: true, price_complete: true,
      price_conditions_exact: { input_price: id === 2 ? '0.000003' : '0.000004', output_price: '0.00002' },
    })) } }])
    data.credentials = [{ credential_id, label: '教学 Key', status: 'active' }]
    data.datasets = [{
      credential_id, kind: 'billing', group_id: 2, group_rate: '0.15', group_status: 'assigned',
      billing_state: 'stale', effective_multiplier: '0.15',
    }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue({ ...websiteKeys({
      credential_id, group_id: 2, group_name: '旧组', rate: '0.15',
    }), status: 'stale' })
    const refresh = deferred<BeichenWebsiteKeyInventory>()
    api.refreshBeichenWebsiteKeys.mockReturnValueOnce(refresh.promise)

    const wrapper = await view()
    await flushPromises()
    const inventory = wrapper.get('[aria-label="官网 Key 清单"]')
    const modelRow = wrapper.get(`[data-model="${model}"]`)
    expect(inventory.text()).toContain('官网 Key 清单待刷新')
    expect(inventory.text()).toContain('重新核对学校 Key 的分组和倍率')
    const modelRowDiagnosis27 = await readModelDiagnosis(wrapper, modelRow)
    expect(modelRowDiagnosis27.get('[data-testid="current-group-missing"]').text()).toBe('当前 Key 分组未匹配')
    expect(modelRowDiagnosis27.find('.current-group-prices').exists()).toBe(false)
    expect(modelRow.find('.other-groups').exists()).toBe(false)

    await button(inventory, '刷新官网 Key').trigger('click')
    expect(api.refreshBeichenWebsiteKeys).toHaveBeenCalledExactlyOnceWith('north')
    expect(api.beichenOverview).toHaveBeenCalledTimes(1)
    expect(button(inventory, '刷新中…').attributes('disabled')).toBeDefined()

    refresh.resolve(websiteKeys({ credential_id, group_id: 16, group_name: '新组', rate: '0.6', observed_at }))
    await flushPromises()
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
    expect(api.beichenWebsiteKeys).toHaveBeenCalledTimes(1)
    expect(api.syncBeichen).not.toHaveBeenCalled()
    expect(api.requestBeichenProbes).not.toHaveBeenCalled()
    expect(inventory.text()).not.toContain('官网 Key 清单待刷新')
    const modelRowDiagnosis28 = await readModelDiagnosis(wrapper, modelRow)
    const current = modelRowDiagnosis28.get('.current-group-prices')
    expect(current.text()).toContain('当前 Key 分组 16 · 倍率待核实')
    expect(current.text()).not.toContain('0.15×')
    expect(currentGroupAmounts(modelRowDiagnosis28, 'input')).toEqual(['4', '110'])
    expect(modelRow.find('.other-groups').exists()).toBe(false)
  })

  it('官网 Key 刷新返回会话过期时，提示重新授权并把原分组保留为历史', async () => {
    const credential_id = 'key-lab/a'
    const before = websiteKeys({ credential_id, group_id: 2, group_name: '旧组', rate: '0.15' })
    const data = overview([{ model: 'lab/a', catalog: { website_locations: [{
      name: 'lab/a', observed_at: '2026-11-21T00:00:00Z', groups: [{ id: 2, name: '旧组', rate_multiplier: '0.15' }],
      has_price: true, price_complete: true,
      price_conditions_exact: { input_price: '0.000004', output_price: '0.00002' },
    }] } }])
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(before)
    api.refreshBeichenWebsiteKeys.mockResolvedValueOnce({ ...before, status: 'session_expired' })
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="lab/a"]')
    expect((await readModelDiagnosis(wrapper, row)).get('.current-group-prices').text()).toContain('当前 Key 分组 2 · 倍率待核实')
    const inventory = wrapper.get('[aria-label="官网 Key 清单"]')
    await button(inventory, '刷新官网 Key').trigger('click')
    await flushPromises()

    expect(inventory.text()).toContain('官网 Key 清单待刷新')
    expect(inventory.text()).toContain('请在北辰网页登录重新授权')
    expect(button(inventory, '刷新官网 Key').attributes('disabled')).toBeUndefined()
    const rowDiagnosis29 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis29.find('.current-group-prices').exists()).toBe(false)
    expect(rowDiagnosis29.get('[data-testid="current-group-missing"]').text()).toBe('当前 Key 分组未匹配')
  })

  it.each(['missing', 'unmatched', 'ambiguous'] as const)(
    '官网 Key 清单 %s 时，已分配且有效的计费记录也只作上次分组', async matchStatus => {
      const data = overview([{ model: 'lab/a' }])
      const credential_id = 'key-lab/a'
      data.credentials = [{ credential_id, label: '学校 Key', status: 'active' }]
      data.datasets = [{ credential_id, kind: 'billing', group_id: 2, group_status: 'assigned',
        group_rate: '0.15', billing_state: 'current', effective_multiplier: '0.15' }]
      const inventory = matchStatus === 'missing' ? websiteKeys()
        : websiteKeys({ credential_id, group_id: 16, group_name: '未匹配组', rate: '0.6', match_status: matchStatus })
      api.beichenWebsiteKeys.mockResolvedValue(inventory)
      api.beichenOverview.mockResolvedValue(data)
      const wrapper = await view()
      await flushPromises()

      expect(wrapper.get('[aria-label="官网 Key 清单"]').text()).toContain('官网 Key 清单待刷新')
      const row = wrapper.get('[data-model="lab/a"]')
      const rowDiagnosis30 = await readModelDiagnosis(wrapper, row)
      expect(rowDiagnosis30.get('[data-testid="current-group-missing"]').text()).toBe('当前 Key 分组未匹配')
      expect(rowDiagnosis30.find('.current-group-prices').exists()).toBe(false)
      expect(row.find('.other-groups').exists()).toBe(false)
      expect(row.text()).not.toContain('0.15×')
    },
  )

  it('按该模型的线路筛选匹配的 Key，再按 ready 和优先级取同一 Key 的分组和报价', async () => {
    const model = 'lab/a'
    const data = overview([{ model, active: true }])
    const entry = data.model_catalog![0]
    const [unmatched] = entry.preferred_routes!
    const route = { ...unmatched, credential_id: 'confirmed', upstream_model: 'lab/a-verified' }
    entry.preferred_routes = [
      unmatched,
      { ...route, credential_id: 'candidate', state: 'candidate', priority: 0 },
      { ...route, credential_id: 'lower-priority', priority: 20 },
      { ...route, priority: 10 },
      { ...route, credential_id: 'other-model', school_model: 'lab/b', priority: 0 },
    ]
    const observed_at = '2026-11-21T13:08:00Z'
    const [record] = data.models!
    data.models = [{ ...record, price_observed_at: observed_at }, {
      ...record, credential_id: 'confirmed', model: 'lab/a-verified', price_status: 'derived',
      price_source: 'derived_from_usage', price_observed_at: observed_at,
      price_conditions_exact: { input_price: '0.000004', output_price: '0.00002' },
    }]
    entry.website_locations = [{
      name: 'lab/a-verified', channel: 'CC1', platform: 'anthropic', observed_at,
      groups: [{ id: 2, name: '[CC1]Claudecode-kiro-015', rate_multiplier: '0.15' }],
      has_price: true, price_complete: true, price_scope: 'platform',
      price_conditions_exact: { input_price: '0.000004', output_price: '0.00002' },
    }]
    data.datasets = [{ kind: 'billing', credential_id: 'confirmed', group_id: 16, group_rate: '0.6',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: '0.6', observed_at }]
    data.website_directory = { state: 'fresh', last_success: observed_at, last_error: null,
      groups: [{ group_id: 16, platform: 'anthropic' }] }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'confirmed', group_id: 16, group_name: '已匹配分组', rate: '0.6', observed_at },
      { credential_id: 'candidate', group_id: 7, group_name: null, rate: '0.7', observed_at },
      { credential_id: 'lower-priority', group_id: 17, group_name: null, rate: '0.5', observed_at },
      { credential_id: 'other-model', group_id: 4, group_name: null, rate: '0.8', observed_at },
    ))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="lab/a"]')
    const rowDiagnosis31 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis31.get('.current-group-prices .group-prices-head strong').text()).toBe('当前 Key 分组 16 · 生效 0.60×')
    expect(rowDiagnosis31.get('[data-testid="price-basis"]').text()).toContain('基础价来自 CC1 同名模型')
    expect(currentGroupAmounts(rowDiagnosis31, 'input')).toEqual(['4', '—'])
    expect(rowDiagnosis31.find('[data-testid="current-group-missing"]').exists()).toBe(false)
  })

  it('展示重建的旧线路和新线路，预览变化后需要再次确认', async () => {
    const plan: BeichenRebindPlan = { preview: true, preview_token: 'first-preview', changes: [{
      model_id: 'model-id', school_model: 'school/a', adapter: 'openai_responses', action: 'update',
      before: { credential_id: 'first', credential_label: '渠道一', upstream_model: 'old', priority: 10, status: 'active' },
      after: { credential_id: 'second', credential_label: '渠道二', upstream_model: 'new', priority: 10, status: 'active' },
    }] }
    api.previewBeichenRebind.mockResolvedValueOnce(plan).mockResolvedValueOnce({ ...plan, preview_token: 'second-preview' })
    api.applyBeichenRebind.mockRejectedValueOnce(new Error('预览已过期')).mockResolvedValueOnce({ ...plan, preview: false })
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '重建绑定').trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"][aria-label="预览北辰绑定重建"]')
    expect(dialog.text()).toContain('将影响 1 个校内模型、1 条北辰线路')
    expect(dialog.text()).toContain('渠道一 · old · 优先级 10')
    expect(dialog.text()).toContain('渠道二 · new · 优先级 10')
    expect(api.applyBeichenRebind).not.toHaveBeenCalled()
    await button(dialog, '确认重建').trigger('click')
    await flushPromises()
    expect(dialog.text()).toContain('应用绑定失败，请重新预览')
    expect(dialog.findAll('button').some(node => node.text() === '确认重建')).toBe(false)
    await button(dialog, '重新预览').trigger('click')
    await flushPromises()
    await button(dialog, '确认重建').trigger('click')
    await flushPromises()
    expect(api.applyBeichenRebind.mock.calls).toEqual([['north', 'first-preview'], ['north', 'second-preview']])
    expect(wrapper.find('[aria-label="预览北辰绑定重建"]').exists()).toBe(false)
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
  })

  it('欠费冷却且目录为空时从顶部同步并探测，完成后自动刷新模型', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const failed = { state: 'failed', started_at: null, finished_at: null,
      error_code: 'retry_after', next_attempt: '2026-12-17T09:00:00Z' } as const
    const completed = { state: 'completed', started_at: null, finished_at: null, error_code: null } as const
    const route = studentRoute('key-lab/restored')
    const restored = overview([{ model: 'lab/restored', active: true, catalog: {
      school_model_id: 'restored', catalog_state: 'key_listed', probe_state: 'passed',
      bound_routes: [boundRoute('lab/restored', route.credential_id, 2)], student_offer_routes: [route],
    } }])
    api.models.mockResolvedValueOnce([]).mockResolvedValueOnce([]).mockResolvedValue([{
      provider_id: 'north', school_model_id: 'restored', model_id: 'lab/restored', addable: true,
      student_offers: { model_id: 'lab/restored', scope: 'school_reference', status: 'stable',
        recommended_protocol: route.protocol, quotes: [route.quote!] },
    }])
    api.beichenOverview.mockResolvedValueOnce({ ...overview([]), probe_run: failed })
      .mockResolvedValueOnce({ ...overview([]), probe_run: failed })
      .mockResolvedValue({ ...restored, probe_run: completed })
    api.beichenProbes.mockResolvedValueOnce({ run: failed, results: [{ provider_id: 'north', model: 'lab/restored',
      credential_id: 'first', protocol: 'openai_responses', status_code: 402, error_code: 'payment_required' }] })
      .mockResolvedValue({ run: completed, results: [] })
    api.syncBeichen.mockResolvedValue({ synced: true })
    api.requestBeichenProbes.mockResolvedValue({ ...completed, state: 'queued' })
    const wrapper = await view()
    expect(wrapper.get('.model-diagnostics').attributes('open')).toBeUndefined()
    const refresh = button(wrapper.get('.model-toolbar'), '刷新探测')
    expect(refresh.attributes('disabled')).toBeUndefined()
    await refresh.trigger('click')
    await flushPromises()
    expect(api.syncBeichen).toHaveBeenCalledExactlyOnceWith('north')
    expect(api.syncBeichen.mock.invocationCallOrder[0]).toBeLessThan(api.requestBeichenProbes.mock.invocationCallOrder[0])
    expect(api.requestBeichenProbes).toHaveBeenCalledExactlyOnceWith('north')
    expect(refresh.attributes('disabled')).toBeDefined()
    expect(wrapper.get('.beichen-models > [data-testid="probe-run-status"]').text()).toContain('探活已排队')
    await vi.advanceTimersByTimeAsync(5_000)
    await flushPromises()
    expect(refresh.attributes('disabled')).toBeUndefined()
    expect(wrapper.get('[data-testid="probe-run-status"]').text()).toContain('探活已完成')
    expect(group(wrapper, 'available').attributes('aria-pressed')).toBe('true')
    expect(wrapper.find('[data-model="lab/restored"]').exists()).toBe(true)
  })

  it('目录有效也先同步，等待期间重复点击只提交一轮', async () => {
    const sync = deferred<{ synced: boolean }>()
    api.syncBeichen.mockReturnValue(sync.promise)
    api.requestBeichenProbes.mockResolvedValue({ state: 'queued' })
    const wrapper = await view()
    const refresh = button(wrapper.get('.model-toolbar'), '刷新探测')
    await refresh.trigger('click')
    await refresh.trigger('click')
    expect(refresh.text()).toBe('同步中…')
    expect(api.syncBeichen).toHaveBeenCalledExactlyOnceWith('north')
    expect(api.requestBeichenProbes).not.toHaveBeenCalled()
    sync.resolve({ synced: true })
    await flushPromises()
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
    expect(api.requestBeichenProbes).toHaveBeenCalledExactlyOnceWith('north')
  })

  it('同步期间自动任务开始也会提交手动请求，切换供应商时丢弃旧回调', async () => {
    const inFlight = deferred<{ synced: boolean }>()
    const running = { state: 'running', started_at: null, finished_at: null, error_code: null } as const
    api.syncBeichen.mockReturnValueOnce(inFlight.promise).mockResolvedValue({ synced: true })
    api.requestBeichenProbes.mockResolvedValue(running)
    const wrapper = await view()
    await button(wrapper.get('.model-toolbar'), '刷新探测').trigger('click')
    await wrapper.setProps({ providerId: 'second' })
    await flushPromises()
    inFlight.resolve({ synced: true })
    await flushPromises()
    expect(api.requestBeichenProbes).not.toHaveBeenCalled()
    api.beichenOverview.mockResolvedValue({ ...overview([{ model: 'lab/a' }]), probe_run: running })
    await button(wrapper.get('.model-toolbar'), '刷新探测').trigger('click')
    await flushPromises()
    expect(api.requestBeichenProbes).toHaveBeenCalledExactlyOnceWith('second')
  })

  it('旧目录有型号但缺价且上次无协议时，部分同步失败仍探活已恢复的线路', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const failed = { state: 'failed', started_at: null, finished_at: null, error_code: 'no_token_protocols' } as const
    const completed = { ...failed, state: 'completed', error_code: null } as const
    const route = studentRoute('key-lab/recover')
    const listed = { school_model_id: 'recover', catalog_state: 'key_listed' } as const
    const stale = overview([{ model: 'lab/recover', active: true, priced: false, catalog: {
      ...listed, binding_issue: { code: 'auth_failed', message: 'Key 或线路被上游拒绝' },
    } }])
    const fresh = overview([{ model: 'lab/recover', active: true, catalog: {
      ...listed, probe_state: 'passed', bound_routes: [boundRoute('lab/recover', route.credential_id, 2)], student_offer_routes: [route],
    } }])
    api.beichenOverview.mockResolvedValueOnce({ ...stale, probe_run: failed })
      .mockResolvedValueOnce({ ...stale, probe_run: failed }).mockResolvedValue({ ...fresh, probe_run: completed })
    api.models.mockResolvedValueOnce([]).mockResolvedValueOnce([]).mockResolvedValue([{
      provider_id: 'north', model_id: 'lab/recover', school_model_id: 'recover', addable: true,
      student_offers: { model_id: 'lab/recover', scope: 'school_reference', status: 'stable',
        recommended_protocol: route.protocol, quotes: [route.quote!] },
    }])
    api.beichenProbes.mockResolvedValueOnce({ run: failed, results: [] }).mockResolvedValue({ run: completed, results: [] })
    api.syncBeichen.mockRejectedValue(new APIError('有 1 项北辰同步未完成', 503, 'DEPENDENCY_UNAVAILABLE'))
    api.requestBeichenProbes.mockResolvedValue({ ...completed, state: 'queued' })
    const wrapper = mountModelPage()
    await flushPromises()
    await button(wrapper.get('.model-toolbar'), '刷新探测').trigger('click')
    await flushPromises()
    expect(api.syncBeichen).toHaveBeenCalledExactlyOnceWith('north')
    expect(api.requestBeichenProbes).toHaveBeenCalledExactlyOnceWith('north')
    expect(api.beichenProbes).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('有 1 项北辰同步未完成')
    expect(wrapper.get('[data-testid="probe-run-status"]').text()).toContain('探活已排队')
    await vi.advanceTimersByTimeAsync(5_000)
    await flushPromises()
    expect(group(wrapper, 'available').text()).toContain('1')
    expect(wrapper.get('[data-testid="probe-run-status"]').text()).toContain('探活已完成')
  })

  it('展示探活日预算，达到上限后仍可提交但须等待预算恢复', async () => {
    const budget = { date: '2026-11-21', used: 500, limit: 500, remaining: 0, exhausted: true }
    api.beichenOverview.mockResolvedValue({
      ...overview([{ model: 'lab/a' }]),
      probe_run: { state: 'completed', started_at: '2026-11-21T00:00:00Z', finished_at: '2026-11-21T00:01:00Z', error_code: null, budget },
    } as never)
    const wrapper = await view()
    await flushPromises()

    const text = wrapper.get('[data-testid="probe-budget"]').text()
    expect(text).toContain('500/500')
    expect(text).toContain('剩余 0 次')
    expect(text).toContain('等待北京时间零点恢复')
    expect(button(wrapper, '立即探活').attributes('disabled')).toBeUndefined()
  })

  it('分别展示四维健康、报价覆盖、线路异常和手动探活结果', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const initial: TeacherOverview = {
      ...overview([
        { model: 'lab/tiered', priced: false, catalog: {
          price_state: 'conditional', price_covered: true, credential_ids: ['first'], activation: 'ready',
          protocols: ['openai_responses'], probe_state: 'unprobed', ready_count: 0,
        } },
        { model: 'lab/dropped', active: true, priced: false, catalog: {
          credential_ids: [], protocols: [], ready_count: 0, probe_state: 'unprobed',
          binding_issue: { code: 'catalog_missing', message: '当前 Key 目录里已找不到它。' },
        } },
      ]),
      credentials: [{ credential_id: 'first', label: '渠道一', health: {
        available_dimensions: 3, credential: { state: 'available', message: '已配置' },
        catalog: { state: 'available', message: '目录已读取' },
        pricing: { state: 'available', message: '可计算条件价' },
        probe: { state: 'pending', message: '等待首次探活' },
      } }],
      probe_run: { state: 'idle', started_at: null, finished_at: null, error_code: null },
    }
    const completed = { state: 'completed', started_at: '2026-11-20T00:00:00Z', finished_at: '2026-11-20T00:01:00Z', error_code: null } as const
    api.beichenOverview.mockResolvedValueOnce(initial).mockResolvedValue({
      ...initial, probe_run: completed, model_catalog: initial.model_catalog?.map(row => row.model === 'lab/tiered'
        ? { ...row, probe_state: 'failed', last_probe_at: '2026-11-20T00:01:00Z' } : row),
    })
    api.requestBeichenProbes.mockResolvedValue({ ...initial.probe_run, state: 'queued' })
    api.beichenProbes.mockResolvedValue({ run: completed, results: [] })
    const wrapper = await view()
    await flushPromises()
    const health = wrapper.get('.key-health')
    expect(health.get('strong').text()).toContain('3/4 项正常')
    expect(health.findAll('dt').map(node => node.text())).toEqual(['凭据 · 正常', '目录 · 正常', '报价 · 正常', '探活 · 待确认'])
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('报价覆盖 1 / 1')
    expect(wrapper.get('[data-model="lab/dropped"]').classes()).toContain('binding-issue-row')
    expect((await readModelDiagnosis(wrapper, wrapper.get('[data-model="lab/dropped"]'))).text()).toContain('当前 Key 目录里已找不到它')
    const tiered = await readModelDiagnosis(wrapper, wrapper.get('[data-model="lab/tiered"]'))
    expect(tiered.text()).toContain('OpenAI Responses')
    expect(tiered.get('.model-probe').text()).toContain('待探活')

    await button(wrapper, '立即探活').trigger('click')
    await flushPromises()
    expect(api.requestBeichenProbes).toHaveBeenCalledWith('north')
    expect(button(wrapper, '立即探活').attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('探活已排队')
    await vi.advanceTimersByTimeAsync(5_000)
    await flushPromises()
    expect(api.beichenProbes).toHaveBeenCalledWith('north')
    expect((await readModelDiagnosis(wrapper, wrapper.get('[data-model="lab/tiered"]'))).get('.model-probe').text()).toContain('探活待确认')
    expect((await readModelDiagnosis(wrapper, wrapper.get('[data-model="lab/tiered"]'))).get('.model-probe').text()).toContain('11/20 08:01')
    expect((await readModelDiagnosis(wrapper, wrapper.get('[data-model="lab/tiered"]'))).text()).toContain('可启用')
    expect(button(wrapper, '立即探活').attributes('disabled')).toBeUndefined()
  })

  it.each([
    ['retry_after', '部分线路正在等待上游允许重试'],
    ['budget_exhausted', '今日额度已用尽'],
  ])('在探活按钮旁显示失败原因 %s 和下次尝试时间', async (errorCode, message) => {
    api.beichenOverview.mockResolvedValue({
      ...overview([{ model: 'lab/a' }]),
      probe_run: { state: 'failed', started_at: '2026-12-06T01:10:00Z', finished_at: null,
        error_code: errorCode, next_attempt: '2026-12-06T02:20:00Z' },
    })
    const wrapper = await view()
    await flushPromises()
    const status = wrapper.get('[data-testid="probe-run-status"]').text()
    expect(status).toContain(message)
    expect(status).toContain(errorCode)
    expect(status).toContain('12/06 10:20')
    expect(button(wrapper, '立即探活').attributes('disabled')).toBeUndefined()
  })

  it('概览直接展示实际线路的推荐协议、可用性和下一步', async () => {
    api.beichenOverview.mockResolvedValue(overview([
      { model: 'lab/ready', active: true, catalog: {
        activation: 'active', probe_state: 'passed',
        route_availability: { ...responsesAvailable, protocols: ['openai_compatible', 'openai_responses'] },
        action_hint: '可使用推荐协议接入。',
      } },
      { model: 'lab/down', active: true, catalog: {
        activation: 'active', probe_state: 'failed',
        route_availability: { protocols: ['anthropic'], available_protocols: [], recommended_protocol: null,
          availability: 'maintenance', availability_reason: '维护中。当前线路的协议最近一次探活均失败。' },
        action_hint: '请检查渠道是否启用，使用当前 Key 重扫目录。',
      } },
    ]))
    const wrapper = await view()
    await flushPromises()

    const ready = wrapper.get('[data-model="lab/ready"]')
    const readyDiagnosis32 = await readModelDiagnosis(wrapper, ready)
    expect(readyDiagnosis32.get('[data-testid="model-availability"]').text()).toBe('曾有可尝试线路')
    expect(readyDiagnosis32.get('[data-testid="recommended-protocol"]').text()).toBe('推荐 OpenAI Responses')
    expect(readyDiagnosis32.get('[data-testid="action-hint"]').text()).toContain('可使用推荐协议接入')
    expect(readyDiagnosis32.text()).toContain('OpenAI Chat')

    const down = wrapper.get('[data-model="lab/down"]')
    const downDiagnosis33 = await readModelDiagnosis(wrapper, down)
    expect(downDiagnosis33.get('[data-testid="model-availability"]').text()).toBe('维护中')
    expect(downDiagnosis33.get('[data-testid="recommended-protocol"]').text()).toBe('推荐协议待核实')
    expect(downDiagnosis33.get('[data-testid="availability-reason"]').text()).toContain('探活均失败')
    expect(downDiagnosis33.get('[data-testid="action-hint"]').text()).toContain('重扫目录')
  })

  it('展示探活异常及实际发布线路最近一次探活时间', async () => {
    api.beichenOverview.mockResolvedValue(overview([{
      model: 'lab/degraded', active: true,
      catalog: {
        activation: 'active', probe_state: 'failed', last_probe_at: '2026-11-22T16:54:00Z',
        route_availability: { protocols: ['anthropic'], available_protocols: [], recommended_protocol: null,
          availability: 'degraded', availability_reason: '最近一次探活失败，仍可尝试调用，请求可能失败。' },
      },
    }]))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="lab/degraded"]')
    const rowDiagnosis34 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis34.get('[data-testid="model-availability"]').text()).toBe('短时降级')
    expect(rowDiagnosis34.get('[data-testid="model-availability"]').classes()).toContain('pending')
    expect(rowDiagnosis34.get('[data-testid="availability-reason"]').text()).toContain('请求可能失败')
    expect(rowDiagnosis34.get('.model-probe').text()).toContain('探活短时异常')
    expect(rowDiagnosis34.text()).toContain('11/23 00:54')
  })

  it.each([
    [0, 'timeout', '探活短时异常'],
    [503, 'upstream_error', '探活短时异常'],
    [402, 'payment_required', '渠道计费待核对'],
    [401, 'credential_invalid', '探活确认失败'],
    [403, 'credential_invalid', '探活确认失败'],
    [404, 'endpoint_unsupported', '探活确认失败'],
  ])('按上游状态 %s 为绑定线路展示探活诊断', async (status, code, label) => {
    const route = boundRoute('lab/diagnostic', 'G3', 10, {
      probe_state: 'failed', probe: { checked_at: '2026-12-06T00:10:00Z', status_code: status, error_code: code },
    })
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/diagnostic', active: true, catalog: {
      probe_state: 'failed', bound_routes: [route],
      route_availability: { ...responsesAvailable, availability: 'maintenance' },
    } }]))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/diagnostic"]')
    const rowDiagnosis35 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis35.get('.model-probe .status-pill').text()).toBe(label)
    expect(rowDiagnosis35.get('[aria-label="实际绑定线路"] li').text()).toContain(label)
  })

  it('宽限线路仍显示可用并同时展示最近一次真实失败', async () => {
    const model = 'lab/probe-grace'
    const route = boundRoute(model, 'G3', 10, {
      probe_state: 'passed',
      probe_grace: true,
      probe: {
        checked_at: '2026-12-06T00:10:00Z',
        last_passed_at: '2026-12-03T00:00:00Z',
        status_code: 401,
        error_code: 'credential_invalid',
      },
    })
    api.beichenOverview.mockResolvedValue(overview([{ model, active: true, catalog: {
      probe_state: 'passed', bound_routes: [route], route_availability: responsesAvailable,
    } }]))
    const wrapper = await view()
    const row = wrapper.get('[data-model="lab/probe-grace"]')
    const diagnosis = await readModelDiagnosis(wrapper, row)
    expect(diagnosis.get('.model-probe .status-pill').text()).toBe('可用 · 最近一次失败，宽限中')
    expect(diagnosis.get('[data-testid="probe-grace-note"]').text()).toContain('12/06 08:10')
    expect(diagnosis.get('[data-testid="probe-grace-note"]').text()).toContain('HTTP 401')
    expect(diagnosis.get('[aria-label="实际绑定线路"] li').text()).toContain('可用 · 最近一次失败，宽限中')
    expect(diagnosis.get('[data-testid="route-probe-grace"]').text()).toContain('HTTP 401')
  })

  it('通过的线路缺报价且另一条线路探活失败时，组内原因取失败线路', async () => {
    const model = 'lab/mixed-probes'
    const passing = studentRoute('passing', { stable: false, quote: undefined, reason_codes: ['price_missing'] })
    const failed = studentRoute('failed', {
      stable: false, dispatch_eligible: false, probe_state: 'failed', reason_codes: ['probe_failed'],
    })
    api.beichenOverview.mockResolvedValue(overview([{ model, active: true, catalog: {
      probe_state: 'passed', route_availability: responsesAvailable, student_offer_routes: [passing, failed],
      bound_routes: [
        boundRoute(model, passing.credential_id, 10, { price_covered: false, price_state: 'missing',
          probe: { checked_at: '2026-12-06T00:10:00Z', status_code: 200 } }),
        boundRoute(model, failed.credential_id, 10, { probe_state: 'failed',
          probe: { checked_at: '2026-12-06T01:25:00Z', status_code: 503, error_code: 'upstream_error' } }),
      ],
    } }]))
    const wrapper = await view()
    await flushPromises()
    expect(group(wrapper, 'unavailable').text()).toMatch(/^暂不可使用\s*1$/)
    const row = wrapper.get(`[data-model="${model}"]`)
    expect(row.get('[data-testid="model-group-reason"]').text()).toBe('探活短时异常')
    expect((await readModelDiagnosis(wrapper, row)).get('.model-probe').text()).toContain('探活通过')
  })

  it('合并线路后用缺报价线路的更新探活时间，存在学生线路证据时也显示时间', async () => {
    const school = 'fixture-school'
    const schoolId = '00000000-0000-4000-8000-000000000001'
    const pricedAt = '2026-12-06T00:10:00Z'
    const unpricedAt = '2026-12-06T01:25:00Z'
    api.beichenOverview.mockResolvedValue(overview([
      { model: 'fixture-priced', active: true, catalog: {
        school_model: school, school_model_id: schoolId, ready_count: 1, last_probe_at: pricedAt,
        student_offer_routes: [studentRoute('priced')], route_availability: responsesAvailable,
        bound_routes: [boundRoute('fixture-priced', 'G3', 10, { school_model: school,
          probe: { checked_at: pricedAt, status_code: 200 } })],
      } },
      { model: 'fixture-unpriced', active: true, priced: false, catalog: {
        school_model: school, school_model_id: schoolId, ready_count: 1,
        bound_routes: [boundRoute('fixture-unpriced', 'GM1', 12, { school_model: school,
          price_covered: false, price_state: 'missing', probe_state: 'failed',
          probe: { checked_at: unpricedAt, status_code: 503, error_code: 'upstream_error' } })],
      } },
    ]))
    const wrapper = await view()
    await flushPromises()
    const summary = (await readModelDiagnosis(wrapper, wrapper.get(`[data-catalog-key="${schoolId}"]`))).get(`.model-probe`)
    expect(summary.text()).toContain('12/06 09:25')
  })

  it('能力证据缺失或读取失败时，候选线路只显示待核实', async () => {
    api.beichenCapabilities.mockRejectedValue(new Error('503'))
    api.beichenOverview.mockResolvedValueOnce(overview([{ model: 'lab/a', catalog: {
      activation: 'active', protocols: ['anthropic'], probe_state: 'passed',
    } }])).mockRejectedValueOnce(new Error('overview unavailable'))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="lab/a"]')
    const rowDiagnosis36 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis36.get('[data-testid="model-availability"]').text()).toBe('待核实')
    expect(rowDiagnosis36.get('[data-testid="recommended-protocol"]').text()).toBe('推荐协议待核实')
    expect(api.beichenCapabilities).not.toHaveBeenCalled()
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-model="lab/a"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('读取北辰模型失败')
  })

  it('官网最新分组与模型证据不一致时同时降级目录、探活和报价', async () => {
    const model = 'deepseek-v4-pro'
    const data = overview([{ model, active: true, catalog: {
      catalog_state: 'key_listed', activation: 'active', price_covered: true, probe_state: 'passed',
      bound_routes: [boundRoute(model, 'GM1', 6)], bound_key_count: 1, covered_bound_key_count: 1, ready_count: 1,
      route_availability: responsesAvailable,
    } }])
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'GM1', group_id: 12, group_name: null, rate: '1' }))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="deepseek-v4-pro"]')
    const rowDiagnosis37 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis37.get('.model-state-summary').text()).toContain('Key 覆盖 0/1 · 已发布线路 0')
    expect(row.text()).toContain('目录待复核')
    expect(rowDiagnosis37.get('[data-testid="model-availability"]').text()).toBe('待核实')
    expect(row.text()).not.toContain('探活通过')
    expect(group(wrapper, 'available').text()).toMatch(/0$/)
    data.model_catalog![0].bound_routes![0].group_checked_at = '2026-11-21T13:09:00Z'
    api.beichenOverview.mockResolvedValue({ ...data })
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    const rowDiagnosis38 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis38.get('[data-testid="model-availability"]').text()).toBe('曾有可尝试线路')
    expect(rowDiagnosis38.get('.model-state-summary').text()).toContain('Key 覆盖 1/1 · 已发布线路 1')
  })

  it('备用 GM1 换组后保留 G3 报价、可用性和推荐协议', async () => {
    const model = 'gpt-fixture-with-backup'
    const data = overview([{ model, active: true, catalog: {
      catalog_state: 'key_listed', activation: 'active', price_covered: true, price_state: 'confirmed', probe_state: 'passed',
      bound_routes: [boundRoute(model, 'G3', 10), boundRoute(model, 'GM1', 6, { protocol: 'openai_compatible', priority: 20 })],
      bound_key_count: 2, covered_bound_key_count: 2, ready_count: 2,
      catalog_keys: [
        { credential_id: 'G3', label: 'G3', group_id: 10, state: 'listed', upstream_model: model },
        { credential_id: 'GM1', label: 'GM1', group_id: 6, state: 'listed', upstream_model: model },
      ],
      route_availability: { ...responsesAvailable, recommended_protocol: 'openai_compatible',
        protocols: ['openai_compatible', 'openai_responses'], available_protocols: ['openai_compatible', 'openai_responses'] },
      website_locations: [pricedLocation(10, 'G3', '1', '0.00001', '0.00002'), pricedLocation(6, 'GM1', '1', '0.00005', '0.0001')],
    } }])
    data.models = [
      { ...data.models![0], credential_id: 'G3' },
      { ...data.models![0], credential_id: 'GM1', school_rates: { input: 500000000, output: 1000000000 } },
    ]
    const g3 = { credential_id: 'G3', group_id: 10, group_name: 'G3', rate: '1' }
    const gm1 = { credential_id: 'GM1', group_id: 6, group_name: 'GM1', rate: '1' }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(g3, gm1))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="gpt-fixture-with-backup"]')
    const rowDiagnosis39 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis39.get('.model-state-summary').text()).toContain('Key 覆盖 2/2 · 已发布线路 2')
    expect(rowDiagnosis39.get('.current-group-prices').text()).toContain('当前 Key 分组 10')
    const originalPrice = currentGroupAmounts(rowDiagnosis39, 'input')
    expect(originalPrice.join(' ')).toContain('110')

    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(g3, { ...gm1, group_id: 12 }))
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    const rowDiagnosis40 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis40.get('.model-state-summary').text()).toContain('Key 覆盖 1/2 · 已发布线路 1')
    expect(rowDiagnosis40.get('[aria-label="实际绑定线路"]').text()).toMatch(/GM1 · OpenAI Chat · 优先级 20\s+· 分组 12 · 目录待复核\s+· 分组待核对/)
    expect(rowDiagnosis40.text()).toContain('GM1 Key 上次目录有')
    expect(rowDiagnosis40.get('[data-testid="model-availability"]').text()).toBe('部分线路待核')
    expect(rowDiagnosis40.get('[data-testid="recommended-protocol"]').text()).toBe('推荐 OpenAI Responses')
    expect(rowDiagnosis40.get('.current-group-prices').text()).toContain('当前 Key 分组 10')
    expect(currentGroupAmounts(rowDiagnosis40, 'input')).toEqual(originalPrice)
    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('报价覆盖 1 / 1')
  })

  it('同一校内 UUID 下保留两个上游及各自证据，备用分组无权不阻塞健康线路', async () => {
    const first = 'fixture-primary'
    const second = 'fixture-backup'
    const school = 'fixture-school'
    const schoolId = '00000000-0000-4000-8000-000000000001'
    const data = overview([
      { model: first, active: true, catalog: {
        school_model: school, school_model_id: schoolId, catalog_state: 'key_listed', ready_count: 1,
        bound_routes: [boundRoute(first, 'G3', 10, { school_model: school,
          student_price: { status: 'normal', reason: '当前线路报价有效' } })],
        route_availability: responsesAvailable,
      } },
      { model: second, active: true, catalog: {
        school_model: school, school_model_id: schoolId, catalog_state: 'published_unavailable', ready_count: 0,
        bound_routes: [boundRoute(second, 'GM1', 12, { school_model: school, binding_ready: false,
          group_status: 'not_allowed', catalog_state: 'group_blocked', price_covered: false, priority: 20,
          student_price: { status: 'no_route', reason: '绑定 Key 分组无权限' } })],
      } },
    ])
    data.models![0] = { ...data.models![0], credential_id: 'G3',
      school_rates: { input: '50000000', output: '0', cache_read: null },
      school_rates_include_effective_multiplier: true, quote_effective_multiplier: '0.5' }
    data.models![1].credential_id = 'GM1'
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()
    expect(wrapper.findAll(`[data-catalog-key="${schoolId}"]`)).toHaveLength(1)
    const row = wrapper.get(`[data-catalog-key="${schoolId}"]`)
    const routes = (await readModelDiagnosis(wrapper, row)).findAll('[aria-label="实际绑定线路"] li')
    expect(routes).toHaveLength(2)
    expect(routes[0].text()).toContain(first + ' · G3')
    expect(routes[1].text()).toContain(second + ' · GM1')
    expect(routes[1].text()).toContain('分组无权限')
    const rowDiagnosis41 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis41.get('[data-testid="model-availability"]').text()).toBe('部分线路待核')
    expect(rowDiagnosis41.find('[data-testid="group-denied"]').exists()).toBe(false)
    expect(currentGroupAmounts(rowDiagnosis41, 'input')[1]).toBe('55')
    expect(currentGroupAmounts(rowDiagnosis41, 'output')[1]).toBe('0')

    const [primary, backup] = data.model_catalog!
    primary.bound_routes![0].probe_state = 'failed'
    primary.route_availability = { ...responsesAvailable, availability: 'maintenance' }
    backup.bound_routes![0] = boundRoute(second, 'GM1', 12, { school_model: school, priority: 20 })
    backup.ready_count = 1
    backup.route_availability = responsesAvailable
    api.beichenOverview.mockResolvedValue({ ...data })
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    const rowDiagnosis42 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis42.get('[data-testid="model-availability"]').text()).toBe('曾有可尝试线路')
    expect(rowDiagnosis42.get('.model-state-summary').text()).toContain('Key 覆盖 2/2 · 已发布线路 2')
  })

  it('官网 Key 清单读取失败时保留已读模型，重新读取只发读请求', async () => {
    api.beichenWebsiteKeys.mockRejectedValueOnce(new Error('清单暂不可用')).mockResolvedValueOnce(websiteKeys({
      credential_id: 'key-lab/a', group_id: 2, group_name: '测试分组', rate: '0.6',
    }))
    const wrapper = await view()
    await flushPromises()
    const inventory = wrapper.get('[aria-label="官网 Key 清单"]')
    expect(inventory.get('[role="alert"]').text()).toContain('读取学校已保存的官网 Key 清单失败')
    expect(wrapper.find('[data-model="lab/a"]').exists()).toBe(true)
    await button(inventory, '重新读取').trigger('click')
    await flushPromises()
    expect(inventory.find('[role="alert"]').exists()).toBe(false)
    expect(inventory.get('table').text()).toContain('测试分组')
    expect(api.beichenWebsiteKeys).toHaveBeenCalledTimes(2)
    expect(api.refreshBeichenWebsiteKeys).not.toHaveBeenCalled()
    expect(api.syncBeichen).not.toHaveBeenCalled()
  })

  it('绑定 Key 的明确分组拒绝显示为维护，重扫成功后清除提示', async () => {
    const model = 'gpt-fixture-group-denial'
    const route = boundRoute(model, 'G3', 10)
    const data = overview([{ model, active: true, catalog: {
      catalog_state: 'key_listed', activation: 'active', bound_routes: [route],
      bound_key_count: 1, covered_bound_key_count: 1, ready_count: 1, route_availability: responsesAvailable,
    } }])
    const denied = { ...data, model_catalog: [{ ...data.model_catalog![0],
      catalog_state: 'published_unavailable' as const, ready_count: 0, covered_bound_key_count: 0,
      binding_issue: { code: 'group_not_allowed', message: '绑定 Key 分组无权限。' },
      action_hint: '请在北辰恢复该 Key 的分组权限，再重扫目录。',
      bound_routes: [{ ...route, group_status: 'not_allowed', catalog_state: 'group_blocked',
        binding_ready: false, probe_state: 'unprobed', price_covered: false }],
      route_availability: { ...responsesAvailable, protocols: [], available_protocols: [], recommended_protocol: null,
        availability: 'maintenance', availability_reason: '维护中。绑定 Key 分组无权限。' },
    }] }
    api.beichenOverview.mockResolvedValueOnce(denied).mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="gpt-fixture-group-denial"]')
    const rowDiagnosis43 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis43.get('[data-testid="group-denied"]').text()).toBe('分组无权限 · 分组 10')
    expect(rowDiagnosis43.get('[data-testid="model-publication"]').text()).toBe('已启用')
    expect(rowDiagnosis43.get('[data-testid="model-availability"]').text()).toBe('维护中')
    expect(rowDiagnosis43.get('[data-testid="action-hint"]').text()).toContain('恢复该 Key 的分组权限，再重扫目录')
    expect(rowDiagnosis43.find('[data-testid="binding-invalid"]').exists()).toBe(false)
    expect(rowDiagnosis43.find('[data-testid="protocol-missing"]').exists()).toBe(false)
    expect(rowDiagnosis43.find('[data-testid="availability-reason"]').exists()).toBe(false)
    expect(row.find('small.binding-issue').exists()).toBe(false)
    expect(row.text()).not.toContain('目录里已找不到')
    expect(rowDiagnosis43.get('.model-state-summary').text()).not.toContain('目录待复核')

    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    const restored = wrapper.get('[data-model="gpt-fixture-group-denial"]')
    const restoredDiagnosis44 = await readModelDiagnosis(wrapper, restored)
    expect(restoredDiagnosis44.find('[data-testid="group-denied"]').exists()).toBe(false)
    expect(restoredDiagnosis44.get('[data-testid="model-availability"]').text()).toBe('曾有可尝试线路')
  })

  it('查看档位展示服务端的 price_blocker.message 与缺价状态', async () => {
    const data = overview([{ model: 'lab/tiered', catalog: {
      activation: 'blocked', price_state: 'missing', price_covered: false,
      price_blocker: { code: 'price_snapshot_expired', message: '该模型的官网报价快照已过期。' },
    } }])
    const [model] = data.models!
    model.price_status = 'conditional'
    model.upstream_rates = null
    model.price_conditions_exact = { intervals: [
      { min_tokens: '0', max_tokens: null, input_price: '0.000001', output_price: '0.000002' },
    ] }
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="lab/tiered"]')
    expect((await readModelDiagnosis(wrapper, row)).get('[data-testid="price-missing"]').text()).toBe('缺价 · 该模型的官网报价快照已过期。')
    await button(row, '查看档位').trigger('click')
    const dialog = wrapper.get('[aria-label="lab/tiered · 计价档位"]')
    expect(dialog.get('[data-testid="price-blocker-message"]').text()).toBe('该模型的官网报价快照已过期。')
  })

  it('同一上游两行按 catalogKey 打开各自 Key、倍率和条件价，刷新与关闭不串行', async () => {
    const { data, inventory, upstream, items } = sharedUpstreamConditionalModels(true)
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()

    const [, second] = items
    const secondRow = wrapper.get(`[data-catalog-key="${second.id}"]`)
    const secondDiagnosis = await readModelDiagnosis(wrapper, secondRow)
    expect(secondDiagnosis.text()).toContain('Key G Key 目录有')
    expect(secondDiagnosis.text()).not.toContain('Key CC Key')
    await button(secondRow, '查看档位').trigger('click')
    let dialog = wrapper.get(`[aria-label="${upstream} · 计价档位"]`)
    expect(dialog.text()).toContain('Key G')
    expect(dialog.text()).toContain('0.55×')
    expect(dialog.text()).toContain('Key 分组 3')
    expect(dialog.text()).toContain('242')
    expect(dialog.text()).not.toContain('660')
    expect(dialog.text()).not.toContain('Key CC')

    api.beichenOverview.mockResolvedValue({
      ...data, model_catalog: [...data.model_catalog!].reverse(),
    })
    await button(wrapper, '重新读取模型').trigger('click')
    await flushPromises()
    dialog = wrapper.get(`[aria-label="${upstream} · 计价档位"]`)
    expect(dialog.text()).toContain('Key G')
    expect(dialog.text()).toContain('0.55×')
    expect(dialog.text()).toContain('Key 分组 3')
    expect(dialog.text()).toContain('242')
    expect(dialog.text()).not.toContain('660')

    const activeDialog = wrapper.findAllComponents(Dialog).at(-1)!
    await activeDialog.vm.$emit('update:open', false)
    await flushPromises()
    expect(wrapper.find(`[aria-label="${upstream} · 计价档位"]`).exists()).toBe(false)

    const firstRow = wrapper.get(`[data-catalog-key="${items[0].id}"]`)
    await button(firstRow, '查看档位').trigger('click')
    dialog = wrapper.get(`[aria-label="${upstream} · 计价档位"]`)
    expect(dialog.text()).toContain('Key CC')
    expect(dialog.text()).toContain('0.60×')
    expect(dialog.text()).toContain('Key 分组 2')
    expect(dialog.text()).toContain('660')
    expect(dialog.text()).not.toContain('242')
  })

  it('catalogKey 缺少 UUID 时按校内名称回退，第二行仍打开自己的条件价', async () => {
    const { data, inventory, upstream, items } = sharedUpstreamConditionalModels(false)
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(inventory)
    const wrapper = await view()
    await flushPromises()

    const secondRow = wrapper.get(`[data-catalog-key="${items[1].alias}"]`)
    await button(secondRow, '查看档位').trigger('click')
    const dialog = wrapper.get(`[aria-label="${upstream} · 计价档位"]`)
    expect(dialog.text()).toContain('Key G')
    expect(dialog.text()).toContain('0.55×')
    expect(dialog.text()).toContain('Key 分组 3')
    expect(dialog.text()).toContain('242')
    expect(dialog.text()).not.toContain('660')
  })

  it('一键启用只提交当前筛选中可启用的新旧模型', async () => {
    const entries: Entry[] = [
      { model: 'lab/active', active: true, catalog: { activation: 'ready' } },
      { model: 'lab/active-new', catalog: { activation: 'active' } },
      { model: 'lab/ready', canEnable: false, catalog: { activation: 'ready' } },
      { model: 'lab/legacy', catalog: { activation: null, can_enable: true } },
      { model: 'lab/blocked', catalog: { activation: 'blocked', blockers: [{ code: 'sync_failed', message: '请先同步该渠道报价' }] } },
      { model: 'lab/not-ready', canEnable: false },
      { model: 'lab/not-common' },
      { model: 'outside/model' },
    ]
    api.beichenOverview.mockResolvedValue(overview(entries))
    api.enableBeichenModelsBatch.mockResolvedValue({
      enabled: ['lab/ready', 'lab/legacy'].map(model => ({ model, model_id: model })), skipped: [],
    })
    const wrapper = await view({ query: 'lab/', commonIds: new Set(entries.filter(entry => entry.model !== 'lab/not-common').map(entry => entry.model)) })
    await flushPromises()
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[role="dialog"][aria-label="一键启用当前筛选模型"]')
    expect(dialog.text()).toContain('将启用 2 个 · 跳过 4 个')
    expect(dialog.text()).toContain('线路未就绪')
    expect(dialog.text()).toContain('请先同步该渠道报价')
    expect(dialog.text()).not.toMatch(/outside\/model|lab\/not-common/)
    expect(api.enableBeichenModelsBatch).not.toHaveBeenCalled()
    await button(dialog, '确认启用 2 个').trigger('click')
    await flushPromises()
    expect(api.enableBeichenModelsBatch).toHaveBeenCalledExactlyOnceWith('north', ['lab/ready', 'lab/legacy'])
    expect(dialog.text()).toContain('已启用 2 个 · 跳过 4 个 · 失败 0 个')
    expect(dialog.text()).toContain('预览跳过 4 个 · 服务端跳过 0 个')
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
  })

  it('同上游名称的两个校内模型按各自编号启用和显示结果', async () => {
    const model = 'lab/shared-upstream'
    const first = '00000000-0000-4000-8000-000000000111'
    const second = '00000000-0000-4000-8000-000000000112'
    api.beichenOverview.mockResolvedValue(overview([
      { model, catalog: { school_model: '课程甲', school_model_id: first, activation: 'ready' } },
      { model, catalog: { school_model: '课程乙', school_model_id: second, activation: 'ready' } },
    ]))
    api.enableBeichenModelsBatch.mockResolvedValue({
      enabled: [{ model: first, model_id: first }],
      skipped: [{ model: second, reason: 'no_price', code: 'price_missing', message: '报价已失效' }],
    })
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[aria-label="一键启用当前筛选模型"]')
    expect(dialog.text()).toContain('将启用 2 个')
    await button(dialog, '确认启用 2 个').trigger('click')
    await flushPromises()
    expect(api.enableBeichenModelsBatch).toHaveBeenCalledExactlyOnceWith('north', [first, second], { [first]: model, [second]: model })
    expect(dialog.get('[data-batch-status="enabled"]').text()).toContain('课程甲')
    expect(dialog.get('[data-batch-status="server-skipped"]').text()).toContain('课程乙')
    expect(dialog.get('[data-batch-status="server-skipped"]').text()).toContain('报价已失效')
  })

  it('搜索只将当前暂不可使用组的匹配型号纳入批量启用，保留手动价', async () => {
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/active', active: true }, { model: 'lab/manual', manual: true }, { model: 'lab/missing', priced: false }]))
    const wrapper = await view()
    await flushPromises()
    await wrapper.setProps({ query: 'lab/manual' })
    expect(wrapper.findAll('.model-table > tbody > tr').map(row => row.attributes('data-model'))).toEqual(['lab/manual'])
    await button(wrapper, '一键启用').trigger('click')
    expect(wrapper.get('[role="dialog"]').text()).toContain('将启用 1 个 · 跳过 0 个')
    expect((await readModelDiagnosis(wrapper, wrapper.get('[data-model="lab/manual"]'))).get('.status-pill.manual').text()).toBe('手动价生效 · 官网报价供参考')
    expect(wrapper.get('[aria-label="定价 lab/manual"]').text()).toBe('调整价格')
  })

  it('批量启用缺少服务端提示时按认证失败码提示显式重绑', async () => {
    const model = 'lab/auth-failed'
    api.beichenOverview.mockResolvedValue(overview([{ model, catalog: { activation: 'ready' } }]))
    api.enableBeichenModelsBatch.mockResolvedValue({
      enabled: [], skipped: [{ model, reason: 'route_not_ready', code: 'auth_failed', message: '' }],
    })
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await button(dialog, '确认启用 1 个').trigger('click')
    await flushPromises()
    expect(dialog.get('[data-batch-status="server-skipped"]').text()).toContain('原线路 Key 未通过认证，请显式重绑')
  })

  it('一键启用置灰时显示对应筛选范围里的原因', async () => {
    api.beichenOverview.mockResolvedValue(overview([
      { model: 'lab/published', active: true },
      { model: 'lab/unpriced', priced: false },
    ]))
    const wrapper = await view({ query: 'lab/unpriced' })
    await flushPromises()

    const bulk = button(wrapper, '一键启用')
    const reason = wrapper.get('.batch-disabled-note')
    expect(bulk.element.disabled).toBe(true)
    expect(bulk.attributes('aria-describedby')).toBe(reason.attributes('id'))
    expect(reason.text()).toContain('官网未报价，请先手动定价')
    await wrapper.setProps({ query: 'lab/published' })
    expect(reason.text()).toBe('当前筛选中的模型均已启用。')
    await wrapper.setProps({ query: 'no-matching-model' })
    expect(wrapper.find('.batch-disabled-note').exists()).toBe(false)
    expect(wrapper.get('.beichen-empty').text()).toBe('当前分组没有匹配型号')
    expect(api.enableBeichenModelsBatch).not.toHaveBeenCalled()
  })

  it('单项启用保留 no_candidate 的阻断码和诊断计数', async () => {
    const model = 'lab/lost-route'
    api.beichenOverview.mockResolvedValue(overview([{ model }]))
    api.enableBeichenModel.mockRejectedValue(new APIError('没有匹配的北辰候选线路', 400, 'VALIDATION_ERROR',
      { code: 'no_candidate', ...noCandidateDiagnostics }))
    const wrapper = await view()
    await flushPromises()

    await wrapper.get(`[aria-label="启用 ${model}"]`).trigger('click')
    await flushPromises()
    const error = wrapper.get('.beichen-models > [role="alert"]').text()
    expect(error).toContain('没有匹配的北辰候选线路 · no_candidate')
    expect(error).toContain('目录行 5、通过基础检查 3、目录有效 2')
    expect(error).toContain('别名目标缺失 1、校内目标缺失 0')
    expect(error).toContain('候选行 0、直接匹配 0、回退匹配 0、可选校内目标 1、计划写入 0、计划线路 0')
    expect(error).not.toContain('请求参数不正确')
  })

  it('批量启用区分预览跳过、服务端跳过和失败，保留 no_candidate 的计数', async () => {
    api.beichenOverview.mockResolvedValue(overview([
      { model: 'lab/published', active: true }, { model: 'lab/lost-route' }, { model: 'lab/retry' },
    ]))
    api.enableBeichenModelsBatch.mockResolvedValueOnce({
      enabled: [], skipped: [
        { model: 'lab/lost-route', reason: 'route_not_ready', code: 'no_candidate', message: '', details: noCandidateDiagnostics },
        { model: 'lab/retry', reason: 'enable_failed', message: '暂时无法保存线路' },
      ],
    }).mockResolvedValueOnce({ enabled: [{ model: 'lab/retry', model_id: 'school-id' }], skipped: [] })
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await button(dialog, '确认启用 2 个').trigger('click')
    await flushPromises()

    expect(dialog.text()).toContain('预览跳过 1 个 · 服务端跳过 1 个')
    expect(dialog.get('[data-batch-status="preview-skipped"]').text()).toContain('lab/published预览跳过 · 已启用')
    const skipped = dialog.get('[data-batch-status="server-skipped"]').text()
    expect(skipped).toContain('没有可用的北辰候选线路，请检查渠道目录 · no_candidate · 目录行 5')
    expect(skipped).toContain('分组有权限 0、候选行 0')
    expect(skipped).not.toContain('请求参数不正确')
    expect(dialog.get('[data-batch-status="failed"]').text()).toContain('暂时无法保存线路')
    await button(dialog, '重试失败项').trigger('click')
    await flushPromises()
    expect(api.enableBeichenModelsBatch).toHaveBeenLastCalledWith('north', ['lab/retry'])
    expect(dialog.text()).toContain('已启用 1 个 · 跳过 2 个 · 失败 0 个')
  })

  it('批量启用保留探活失败的具体协议、HTTP 状态和上游错误码', async () => {
    const probeFailed = 'lab/probe-404', healthy = 'lab/healthy'
    api.beichenOverview.mockResolvedValue(overview([{ model: healthy }, { model: probeFailed }]))
    api.enableBeichenModelsBatch.mockResolvedValue({
      enabled: [{ model: healthy, model_id: 'healthy-id' }],
      skipped: [{
        model: probeFailed, reason: 'route_not_ready', code: 'probe_failed',
        message: '协议最近一次探活失败：OpenAI Responses（上游未提供该协议端点（HTTP 404））。请检查对应 Key 和协议线路后重新探活。',
        details: probeDiagnostics,
      }],
    })
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await button(dialog, '确认启用 2 个').trigger('click')
    await flushPromises()

    const skipped = dialog.get('[data-batch-status="server-skipped"]').text()
    expect(skipped).toContain('探活失败')
    expect(skipped).toContain('probe_failed')
    expect(skipped).toContain('model_probe_404')
    expect(skipped).toContain('HTTP 404')
    expect(skipped).toContain('endpoint_unsupported')
    expect(dialog.get('[data-batch-status="enabled"]').text()).toContain('已启用')
    expect(dialog.text()).toContain('已启用 1 个 · 跳过 1 个 · 失败 0 个')
  })

  it('缺价徽章逐项写出缺失字段，不再只写缺价', async () => {
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/missing', active: true, priced: false,
      catalog: { price_state: 'missing', price_covered: false } }]))
    const wrapper = await view()
    await flushPromises()
    expect((await readModelDiagnosis(wrapper, wrapper.get('.model-table [data-model]'))).get('[data-testid="price-missing"]').text())
      .toBe('缺价 · 输入、输出、缓存写入(5m)、缓存写入(1h)、缓存读取')
    expect((await readModelDiagnosis(wrapper, wrapper.get('.model-table [data-model]'))).get('[data-testid="model-availability"]').text()).toBe('不可用')
  })

  it('未发布且缺价时调用状态显示未发布，不显示不可用', async () => {
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/unpublished-missing', priced: false, catalog: {
      school_status: 'pending_configuration', activation: 'blocked', catalog_state: 'key_listed',
      price_state: 'missing', price_covered: false, bound_routes: [], route_count: 0, ready_count: 0,
      route_availability: { availability: 'not_published', protocols: [], available_protocols: [], recommended_protocol: null },
    } }]))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="lab/unpublished-missing"]')
    const rowDiagnosis45 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis45.get('[data-testid="model-publication"]').text()).toBe('待配置')
    expect(rowDiagnosis45.get('[data-testid="model-availability"]').text()).toBe('未发布')
    expect(rowDiagnosis45.get('[data-testid="model-availability"]').text()).not.toBe('不可用')
    expect(rowDiagnosis45.get('[data-testid="price-missing"]').text()).toContain('缺价')
  })

  it('未发布但有价模型按 price_covered 和 price_state 计入报价覆盖', async () => {
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/unpublished-priced', catalog: {
      school_status: 'pending_configuration', activation: 'blocked', catalog_state: 'key_listed',
      price_state: 'confirmed', price_covered: true, bound_routes: [], route_count: 0, ready_count: 0,
      route_availability: { availability: 'not_published', protocols: [], available_protocols: [], recommended_protocol: null },
    } }]))
    const wrapper = await view()
    await flushPromises()

    expect(wrapper.get('[data-testid="catalog-summary"]').text()).toContain('报价覆盖 1 / 1')
    const row = wrapper.get('[data-model="lab/unpublished-priced"]')
    const rowDiagnosis46 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis46.get('[data-testid="model-publication"]').text()).toBe('待配置')
    expect(rowDiagnosis46.get('[data-testid="model-availability"]').text()).toBe('未发布')
    expect(rowDiagnosis46.find('[data-testid="price-missing"]').exists()).toBe(false)
  })

  it.each([
    { availability: 'unavailable' },
    { availability: 'price_unavailable' },
    { availability: 'available', availability_state: 'price_unavailable' },
  ])('保留发布状态并兼容服务端不可用标记 %j', async availability => {
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/published', active: true, catalog: {
      route_availability: { ...responsesAvailable, ...availability },
    } }]))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/published"]')
    const rowDiagnosis47 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis47.get('[data-testid="model-publication"]').text()).toBe('已启用')
    expect(rowDiagnosis47.get('[data-testid="model-availability"]').text()).toBe('不可用')
  })

  it('旧版缺价可以同时标为已启用、维护中和不可用', async () => {
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/maintenance', active: true, priced: false, catalog: {
      price_state: 'missing', route_availability: { ...responsesAvailable, availability: 'maintenance' },
    } }]))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/maintenance"]')
    const rowDiagnosis48 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis48.findAll('.model-statuses dt').map(cell => cell.text())).toEqual(['发布', '线路', '调用', '报价'])
    expect(rowDiagnosis48.get('[data-testid="model-publication"]').text()).toBe('已启用')
    expect(rowDiagnosis48.get('[data-testid="model-maintenance"]').text()).toBe('维护中')
    expect(rowDiagnosis48.get('[data-testid="model-availability"]').text()).toBe('不可用')
    expect(rowDiagnosis48.get('[data-testid="price-missing"]').text()).toContain('缺价')
  })

  it('旧版缺价只在手动价能够结算时保留为可用', async () => {
    const entries = ['lab/manual', 'lab/incomplete'].map(model => ({
      model, active: true, manual: true, catalog: {
        price_state: 'missing' as const, price_covered: false, route_availability: responsesAvailable,
      },
    }))
    const data = overview(entries)
    data.models![1].school_rates!.output = null
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()

    const manual = wrapper.get('[data-model="lab/manual"]')
    const manualDiagnosis49 = await readModelDiagnosis(wrapper, manual)
    expect(manualDiagnosis49.get('[data-testid="model-availability"]').text()).toBe('曾有可尝试线路')
    expect(manualDiagnosis49.find('[data-testid="price-missing"]').exists()).toBe(false)
    const incomplete = wrapper.get('[data-model="lab/incomplete"]')
    const incompleteDiagnosis50 = await readModelDiagnosis(wrapper, incomplete)
    expect(incompleteDiagnosis50.get('[data-testid="model-availability"]').text()).toBe('不可用')
    expect(incompleteDiagnosis50.get('[data-testid="price-missing"]').text()).toContain('缺价')
  })

  it('历史反推价只作参考，缺价且无可结算覆盖时调用不可用', async () => {
    const model = 'lab/derived-only'
    const key = 'key-' + model
    const data = overview([{ model, active: true, catalog: {
      catalog_state: 'key_listed', activation: 'active', price_state: 'derived', price_covered: false,
      ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1,
      bound_routes: [boundRoute(model, key, 10, { price_state: 'derived', price_covered: false })],
      catalog_keys: [{ credential_id: key, label: 'G3', group_id: 10, state: 'listed', upstream_model: model }],
      route_availability: responsesAvailable,
    } }])
    Object.assign(data.models![0], {
      price_status: 'derived', price_source: 'derived_from_usage', price_observed_at: '2026-11-21T12:14:00Z',
      price_conditions_exact: { billing_mode: 'token', input_price: '0.000004', output_price: '0.00002' },
    })
    data.datasets = [{ kind: 'billing', credential_id: key, group_id: 10, group_rate: '0.5',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: '0.5', observed_at: quoteObservedAt }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: key, group_id: 10, group_name: 'G3', rate: '0.5', observed_at: keyObservedAt,
    }))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get(`[data-model="${model}"]`)
    const rowDiagnosis51 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis51.get('[data-testid="model-publication"]').text()).toBe('已启用')
    expect(rowDiagnosis51.get('[data-testid="model-availability"]').text()).toBe('不可用')
    expect(rowDiagnosis51.get('[data-testid="price-missing"]').text()).toContain('历史反推价待核对')
    expect(rowDiagnosis51.get('[data-testid="recommended-protocol"]').text()).toBe('推荐协议待核实')
    expect(rowDiagnosis51.findAll('.model-statuses dt').map(cell => cell.text())).toEqual(['发布', '调用', '报价'])
  })

  it('合并不同上游都缺结算价时按报价显示不可用，不按探活推荐协议', async () => {
    const school = 'lab/merged-school'
    const schoolId = '00000000-0000-4000-8000-000000000201'
    const models = ['lab/merged-missing-a', 'lab/merged-missing-b']
    const data = overview(models.map((model, index) => ({
      model, active: true, catalog: {
        school_model: school, school_model_id: schoolId, catalog_state: 'key_listed', activation: 'active',
        ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1, price_state: 'missing', price_covered: false,
        bound_routes: [boundRoute(model, 'key-' + model, 10 + index, {
          school_model: school, price_state: 'missing', price_covered: false,
          protocol: index ? 'openai_compatible' : 'openai_responses',
        })],
        route_availability: {
          ...responsesAvailable, availability: 'unavailable', available_protocols: [],
          protocols: ['openai_responses', 'openai_compatible'],
          recommended_protocol: index ? 'openai_compatible' : 'openai_responses',
        },
      },
    })))
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get(`[data-catalog-key="${schoolId}"]`)
    const rowDiagnosis52 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis52.get('[data-testid="model-publication"]').text()).toBe('已启用')
    expect(rowDiagnosis52.get('[data-testid="model-availability"]').text()).toBe('不可用')
    expect(rowDiagnosis52.get('[data-testid="price-missing"]').text()).toContain('缺价')
    expect(rowDiagnosis52.get('[data-testid="recommended-protocol"]').text()).toBe('推荐协议待核实')
    expect(rowDiagnosis52.findAll('.model-statuses dt').map(cell => cell.text())).toEqual(['发布', '调用', '报价'])
  })

  it.each([
    ['固定价', { price_state: 'confirmed', price_covered: true }],
    ['手动价', { price_state: 'manual', price_covered: false, student_price: { status: 'manual', reason: '手动价可结算' } }],
    ['条件价', { price_state: 'conditional', price_covered: true }],
  ] as const)('合并不同上游时，%s备用线路仍可结算', async (_label, pricedRoute) => {
    const school = 'lab/merged-priced-school'
    const schoolId = '00000000-0000-4000-8000-000000000202'
    const missing = 'lab/merged-priced-missing'
    const priced = 'lab/merged-priced-route'
    const data = overview([
      { model: missing, active: true, catalog: {
        school_model: school, school_model_id: schoolId, catalog_state: 'key_listed', activation: 'active',
        ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1, price_state: 'missing', price_covered: false,
        bound_routes: [boundRoute(missing, 'key-missing', 12, {
          school_model: school, price_state: 'missing', price_covered: false, protocol: 'openai_responses',
        })],
        route_availability: { ...responsesAvailable, availability: 'unavailable', available_protocols: [] },
      } },
      { model: priced, active: true, catalog: {
        school_model: school, school_model_id: schoolId, catalog_state: 'key_listed', activation: 'active',
        ready_count: 1, bound_key_count: 1, covered_bound_key_count: 1, price_state: pricedRoute.price_state, price_covered: pricedRoute.price_covered,
        bound_routes: [boundRoute(priced, 'key-priced', 1, {
          school_model: school, protocol: 'openai_compatible', ...pricedRoute,
        })],
        route_availability: responsesAvailable,
      } },
    ])
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get(`[data-catalog-key="${schoolId}"]`)
    const rowDiagnosis53 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis53.get('[data-testid="model-availability"]').text()).toBe('曾有可尝试线路')
    expect(rowDiagnosis53.find('[data-testid="price-missing"]').exists()).toBe(false)
    expect(rowDiagnosis53.get('[data-testid="recommended-protocol"]').text()).toBe('推荐 OpenAI Chat')
  })

  it('价格表使用当前 Key 分组的完整官网价和采集时间', async () => {
    const data = overview([{ model: 'lab/a', catalog: { website_locations: [{
      name: 'lab/a', observed_at: '2026-11-21T11:30:00Z', groups: [{ id: 2, name: '分组 2', rate_multiplier: '0.1' }],
      has_price: true, price_complete: true,
      price_conditions_exact: { input_price: '0.000004', output_price: '0.00002' },
    }] } }])
    data.datasets = [
      { credential_id: 'key-lab/a', kind: 'prices', last_success: '2026-11-21T11:30:00Z', effective_multiplier: null },
      { credential_id: 'key-lab/a', kind: 'billing', group_id: 2, group_rate: '0.1', group_status: 'assigned',
        billing_state: 'current', effective_multiplier: '0.1', observed_at: '2026-11-21T11:35:00Z' },
    ]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'key-lab/a', group_id: 2, group_name: '分组 2', rate: '0.1',
      observed_at: '2026-11-21T11:30:00Z' }))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/a"]')
    const rowDiagnosis54 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis54.get('[data-price-source="website"]')).toBeTruthy()
    expect(rowDiagnosis54.get('.current-group-prices .group-prices-head strong').text()).toBe('当前 Key 分组 2 · 生效 0.10×')
    expect(rowDiagnosis54.get('.current-group-prices time').attributes('datetime')).toBe('2026-11-21T11:30:00Z')
    expect(rowDiagnosis54.get('.current-group-prices time').text()).toContain('2026/11/21 19:30')
  })

  it('展示当前 Key 已核实的跨组固定基础价', async () => {
    const model = 'deepseek-v4-pro'
    const credential = 'key-' + model
    const observed = '2026-11-21T13:09:00Z'
    const data = overview([{ model, active: true, catalog: {
      bound_routes: [boundRoute(model, credential, 6, { price_state: 'confirmed', group_checked_at: observed })],
      website_locations: [
        { name: model, platform: 'openai', observed_at: observed, groups: [{ id: 6 }], has_price: false },
        { ...pricedLocation(34, 'GM3', '0.35', '0.000009', '0.000027', 'GM3', true, 'group'), name: model, platform: 'openai' },
      ],
    } }])
    data.models![0] = { ...data.models![0], price_covered: true, quote_effective_multiplier: '0.08',
      price_observed_at: observed, price_conditions_exact: { input_price: '0.000009', output_price: '0.000027' },
      school_rates: { input: 72000000, output: 216000000 }, school_rates_include_effective_multiplier: true }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: credential, group_id: 6, group_name: 'GM1', rate: '0.1' }))
    const wrapper = await view()
    await flushPromises()
    const diagnosis = await readModelDiagnosis(wrapper, wrapper.get('[data-model="deepseek-v4-pro"]'))
    expect(diagnosis.find('[data-testid="price-base-missing"]').exists()).toBe(false)
    expect(diagnosis.get('.current-group-prices .group-prices-head strong').text()).toBe('当前 Key 分组 6 · 生效 0.08×')
    expect(currentGroupAmounts(diagnosis, 'input')).toEqual(['9', '79.2'])
    expect(currentGroupAmounts(diagnosis, 'output')).toEqual(['27', '237.6'])
  })

  it('按 200 个分批显示进度，展示逐项原因，重试只发送失败项', async () => {
    const entries = Array.from({ length: 201 }, (_, index) => ({ model: 'batch/' + index }))
    const first = deferred<BeichenBatchEnableResult>()
    const second = deferred<BeichenBatchEnableResult>()
    api.beichenOverview.mockResolvedValue(overview(entries))
    api.enableBeichenModelsBatch.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
      .mockImplementationOnce(async (_provider: string, models: string[]) => ({
        enabled: models.map(model => ({ model, model_id: model })), skipped: [],
      }))
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await button(dialog, '确认启用 201 个').trigger('click')
    expect(dialog.get('progress').attributes()).toMatchObject({ value: '0', max: '201' })
    first.resolve({
      enabled: entries.slice(2, 200).map(({ model }) => ({ model, model_id: model })),
      skipped: [
        { model: 'batch/0', reason: 'already_active', message: '后台已启用' },
        { model: 'batch/1', reason: 'enable_failed', message: '后台线路已变化' },
      ],
    })
    await flushPromises()
    expect(dialog.get('progress').attributes('value')).toBe('200')
    second.reject(new Error('服务暂不可用'))
    await flushPromises()
    expect(api.enableBeichenModelsBatch.mock.calls.map(call => call[1].length)).toEqual([200, 1])
    expect(api.enableBeichenModelsBatch.mock.calls[1]).toEqual(['north', ['batch/200']])
    expect(dialog.text()).toContain('已启用 198 个 · 跳过 1 个 · 失败 2 个')
    expect(dialog.text()).toContain('预览跳过 0 个 · 服务端跳过 1 个')
    expect(dialog.findAll('[data-batch-status="failed"]').map(row => row.text())).toEqual([
      'batch/1失败 · 后台线路已变化', 'batch/200失败 · 启用失败，请稍后重试',
    ])
    expect(toast.error).toHaveBeenCalled()
    await button(dialog, '重试失败项').trigger('click')
    await flushPromises()
    expect(api.enableBeichenModelsBatch.mock.calls[2]).toEqual(['north', ['batch/1', 'batch/200']])
    expect(dialog.text()).toContain('已启用 200 个 · 跳过 1 个 · 失败 0 个')
    expect(dialog.findAll('[data-batch-status="failed"]')).toHaveLength(0)
    expect(api.beichenOverview).toHaveBeenCalledTimes(3)
  })

  it('批次响应缺项时列出原因，重试前跳过刷新后已启用的行', async () => {
    const entries = [{ model: 'lab/committed' }, { model: 'lab/retry' }]
    api.beichenOverview.mockResolvedValueOnce(overview(entries))
      .mockResolvedValue(overview([{ model: 'lab/committed', active: true }, entries[1]]))
    api.enableBeichenModelsBatch.mockResolvedValueOnce({ enabled: [], skipped: [] })
      .mockResolvedValueOnce({ enabled: [{ model: 'lab/retry', model_id: 'school-id' }], skipped: [] })
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '一键启用').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await button(dialog, '确认启用 2 个').trigger('click')
    await flushPromises()
    expect(dialog.findAll('[data-batch-status="failed"]')).toHaveLength(2)
    expect(dialog.text()).toContain('服务器未返回结果')
    await button(dialog, '重试失败项').trigger('click')
    await flushPromises()
    expect(api.enableBeichenModelsBatch.mock.calls[1]).toEqual(['north', ['lab/retry']])
    expect(dialog.text()).toContain('已启用 1 个 · 跳过 1 个 · 失败 0 个')
    expect(dialog.text()).toContain('预览跳过 1 个 · 服务端跳过 0 个')
  })

  it('本月汇总和行用量固定为本月，抽屉切换时段不覆盖本月用量', async () => {
    const firstOverview = deferred<TeacherOverview>()
    const day = deferred<BeichenModelUsage>()
    api.beichenOverview.mockReturnValueOnce(firstOverview.promise)
    api.modelUsage.mockImplementation(async (period: BeichenUsageRange) => {
      if (period === 'day') return day.promise
      if (period === 'all') return { ...usage(period), totals: total('999') }
      return usage()
    })
    const wrapper = await view()
    expect(api.beichenOverview).toHaveBeenCalledTimes(1)
    expect(api.modelUsage).toHaveBeenCalledExactlyOnceWith('month', 'north')
    firstOverview.resolve(overview([{ model: 'lab/a' }]))
    await flushPromises()
    await group(wrapper, 'unavailable').trigger('click')
    const summary = wrapper.get('[aria-label="本月用量汇总"]')
    expect(summary.findAll('dd > span').map(cell => cell.text())).toEqual(['33.00000000000000000001', '2,000'])
    expect(summary.text()).toContain('部分调用明细未回报')
    expect(wrapper.get('.model-usage').text()).toBe('11 积分Token 1,000')
    await button(wrapper, '查看全部明细').trigger('click')
    const dialog = wrapper.get('[role="dialog"][aria-label="北辰 · 用量明细"]')
    expect(dialog.get('[aria-pressed="true"]').text()).toBe('本月')
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('缓存命中率12.5%')
    await flushPromises()
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('缓存命中率12.5%')
    await button(dialog.get('[aria-label="用量时间范围"]'), '当天').trigger('click')
    await button(dialog.get('[aria-label="用量时间范围"]'), '总计').trigger('click')
    await flushPromises()
    day.resolve({ ...usage('day'), totals: total('500') })
    await flushPromises()
    expect(api.modelUsage.mock.calls).toEqual([['month', 'north'], ['month', 'north'], ['day', 'north'], ['all', 'north']])
    expect(api.beichenOverview).toHaveBeenCalledTimes(1)
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('总计已扣积分999')
    expect(summary.findAll('dd > span').map(cell => cell.text())).toEqual(['33.00000000000000000001', '2,000'])
  })

  it('概览轮询后打开模型抽屉会重查本月，失败可重试并显示新结果', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const request = deferred<BeichenModelUsage>()
    const fresh = usage()
    fresh.models[0].credits = '77.5'
    api.modelUsage.mockResolvedValueOnce(usage()).mockReturnValueOnce(request.promise).mockResolvedValueOnce(fresh)
    const wrapper = await view()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(60_000)
    expect(api.beichenOverview).toHaveBeenCalledTimes(2)
    expect(api.beichenWebsiteKeys).toHaveBeenCalledTimes(2)
    expect(api.modelUsage).toHaveBeenCalledExactlyOnceWith('month', 'north')
    expect(wrapper.get('.model-usage').text()).toContain('11 积分')
    await wrapper.get('button[aria-label="查看 lab/a 用量"]').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    expect(api.modelUsage.mock.calls).toEqual([['month', 'north'], ['month', 'north']])
    expect(dialog.get('.model-usage-panel').attributes('aria-busy')).toBe('true')
    expect(dialog.get('[role="status"]').text()).toBe('正在读取本月用量…')
    expect(dialog.find('[aria-label="用量汇总"]').exists()).toBe(false)

    request.reject(new Error('读取失败'))
    await flushPromises()
    expect(dialog.get('[role="alert"]').text()).toContain('读取用量失败')
    expect(dialog.get('.model-usage-panel').attributes('aria-busy')).toBe('false')
    expect(dialog.find('[aria-label="用量汇总"]').exists()).toBe(false)
    await button(dialog, '重试读取用量').trigger('click')
    await flushPromises()
    expect(api.modelUsage).toHaveBeenCalledTimes(3)
    expect(api.modelUsage).toHaveBeenLastCalledWith('month', 'north')
    expect(dialog.find('[role="alert"]').exists()).toBe(false)
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('本月已扣积分77.5')
    expect(dialog.get('button[aria-expanded="true"]').text()).toContain('lab/a')
    expect(dialog.get('tbody').text()).toContain('学生甲')
    expect(dialog.get('tbody').text()).not.toMatch(/学生乙|lab\/b/)
  })

  it('从当天明细关闭后再打开会重查本月，迟到的旧结果不会覆盖新结果', async () => {
    const oldRequest = deferred<BeichenModelUsage>()
    api.modelUsage.mockResolvedValueOnce(usage())
      .mockReturnValueOnce(oldRequest.promise)
      .mockResolvedValueOnce(usage('day'))
      .mockResolvedValueOnce({ ...usage(), totals: total('60') })
    const wrapper = await view()
    await flushPromises()
    await button(wrapper, '查看全部明细').trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    await button(dialog.get('[aria-label="用量时间范围"]'), '当天').trigger('click')
    await flushPromises()
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('当天已扣积分')
    wrapper.getComponent(BeichenModelUsageDrawer).vm.$emit('update:open', false)
    await flushPromises()
    await button(wrapper, '查看全部明细').trigger('click')
    await flushPromises()
    expect(api.modelUsage.mock.calls).toEqual([['month', 'north'], ['month', 'north'], ['day', 'north'], ['month', 'north']])
    oldRequest.resolve({ ...usage(), totals: total('99') })
    await flushPromises()

    const reopened = wrapper.get('[role="dialog"]')
    expect(reopened.get('[aria-pressed="true"]').text()).toBe('本月')
    expect(reopened.get('[aria-label="用量汇总"]').text()).toContain('本月已扣积分60')
  })

  it('本月逐行区分读取中、无校内调用、零额、未回报 Token 和待核', async () => {
    const names = ['lab/no-calls', 'lab/zero', 'lab/no-token', 'lab/review', 'lab/legacy-calls']
    api.beichenOverview.mockResolvedValue(overview(names.map(model => ({ model }))))
    const request = deferred<BeichenModelUsage>()
    api.modelUsage.mockReturnValueOnce(request.promise)
    const wrapper = await view()
    await flushPromises()
    const row = (model: string) => wrapper.get(`[data-model="${model}"] .model-usage`)
    expect(row(names[0]).text()).toBe('读取中…')
    request.resolve({
      ...usage(),
      totals: { ...total('11'), cache_hit_rate: 0.12, completeness: 'partial', tokens_missing: 40 },
      models: [
        { model: names[1], ...total('0', 500), calls: 2, dispatched_calls: 2, settled_calls: 2,
          zero_cost_calls: 2, pending_calls: 0, completeness: 'complete' },
        { model: names[2], ...total('11', 0), input_tokens: 0, calls: 1, pending_calls: 0, completeness: 'missing' },
        { model: names[3], ...total('0', 500), calls: 1, pending_calls: 1, completeness: 'partial' },
        { model: names[4], ...total('0', 0), calls: 3, pending_calls: 0, completeness: 'missing' },
      ],
    })
    await flushPromises()

    expect(row(names[0]).text()).toBe('本月无校内调用')
    expect(row(names[1]).text()).toContain('0 积分 · 2 次（零额）')
    expect(row(names[2]).text()).toBe('11 积分Token 未回报')
    expect(row(names[3]).text()).toContain('暂无已扣积分')
    expect(row(names[3]).text()).not.toContain('待核 1 笔')
    expect(row(names[4]).text()).toContain('0 积分 · 派发 3 笔（已结算笔数未提供）')
    expect(row(names[4]).text()).not.toContain('零额')
    expect(wrapper.get('[aria-label="本月用量汇总"]').text()).toContain('已知 Token')
    await row(names[0]).get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('本月无校内调用')
  })

  it('消费派发、结算、零额、待核预留和 Token 缺失字段', async () => {
    const name = 'lab/settlement'
    api.beichenOverview.mockResolvedValue(overview([{ model: name }]))
    const metrics = {
      ...total('0', 0), calls: 5, dispatched_calls: 5, settled_calls: 3, zero_cost_calls: 3,
      pending_calls: 2, pending_review_calls: 2, pending_review_credits: '17',
      token_missing_calls: 2, tokens_missing: 7, completeness: 'partial' as const,
    }
    api.modelUsage.mockResolvedValue({
      ...usage(), totals: { ...metrics, cache_hit_rate: null }, models: [{ model: name, ...metrics }],
    })
    const wrapper = await view()
    await flushPromises()

    const summary = wrapper.get('[aria-label="本月用量汇总"]')
    expect(summary.findAll('dt').map(node => node.text())).toEqual(['已扣积分', '已知 Token'])
    expect(summary.text()).toContain('部分调用明细未回报')
    expect(wrapper.get('[data-model="' + name + '"] .model-usage').text()).toContain('0 积分 · 3 次（零额）')

    await wrapper.get('button[aria-label="查看 ' + name + ' 用量"]').trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.get('td[data-label="已扣积分"]').text()).toContain('派发 5 笔 · 已结算 3 笔 · 零额 3 笔')
    expect(dialog.get('td[data-label="Token"]').text()).toContain('2 笔未回报 Token · 未归类 Token 7')
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('待核预留 17 积分')
    expect(dialog.get('td[data-label="待核预留"]').text()).toBe('17 积分')
  })

  it('从 Terra 打开抽屉切按 Key 后保留 1.6844212 积分，主动看全部才汇总其他模型', async () => {
    const terra = 'gemini-4-terra'
    const all = total('89.734599713')
    const byModel = { model: terra, ...total('1.6844212') }
    api.beichenOverview.mockResolvedValue(overview([{ model: terra }]))
    api.modelUsage.mockResolvedValue({
      ...usage(), totals: all, models: [byModel],
      keys: [{ ...usage().keys[0], ...all, models: [byModel, { model: 'lab/other', ...total('88.050178513') }] }],
    })
    const wrapper = await view()
    await flushPromises()
    await wrapper.get(`button[aria-label="查看 ${terra} 用量"]`).trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    await button(dialog, '按 Key').trigger('click')
    expect(dialog.get('[aria-label="用量汇总"]').text()).toContain('本月已扣积分1.6844212')
    expect(dialog.get('td[data-label="已扣积分"]').text()).toContain('1.6844212')
    expect(dialog.text()).not.toContain('89.734599713')
    await button(dialog, '查看全部模型').trigger('click')
    expect(dialog.get('td[data-label="已扣积分"]').text()).toContain('89.734599713')
  })

  it('禁用已启用模型需确认，启用按钮旁显示下一步并可打开现有定价入口', async () => {
    api.beichenOverview.mockResolvedValue(overview([
      { model: 'lab/a', active: true },
      { model: 'lab/missing', priced: false },
      { model: 'lab/blocked', catalog: {
        activation: 'blocked',
        blockers: [{ code: 'no_ready_route', message: '请先配置发布线路' }, { code: 'sync_failed', message: '再同步渠道目录' }],
      } },
    ]))
    const wrapper = await view()
    await flushPromises()
    const [active, missing, blocked] = wrapper.findAll('.model-table > tbody > tr')
    vi.mocked(window.confirm).mockReturnValueOnce(false)
    await button(active, '禁用').trigger('click')
    expect(api.updateModel).not.toHaveBeenCalled()
    await button(active, '禁用').trigger('click')
    await flushPromises()
    expect(api.updateModel).toHaveBeenCalledWith({ model_id: 'lab/a', status: 'inactive' })
    expect(button(blocked, '启用').element.disabled).toBe(true)
    expect(blocked.get('.enable-reason').text()).toBe('请先配置发布线路；再同步渠道目录')
    expect(button(blocked, '启用').attributes('aria-describedby')).toBe(blocked.get('.enable-reason').attributes('id'))
    expect(button(missing, '启用').element.disabled).toBe(true)
    expect(missing.get('.enable-reason').text()).toBe('官网未报价，请先手动定价')
    await button(missing, '手动定价').trigger('click')
    const drawer = wrapper.getComponent(BeichenPriceDrawer)
    expect(drawer.props('open')).toBe(true)
    expect(drawer.props('row')?.model).toBe('lab/missing')
  })

  it.each([false, true])('条件价行和档位弹窗共用原因，线路不可用为 %s', async noRoute => {
    const priceBlocker = { code: 'tier_missing_output', message: '第 2 档缺少输出 Token 单价' }
    const routeMessage = '没有可启用的北辰线路，请检查渠道状态和线路配置'
    const data = overview([{ model: 'lab/tiered', catalog: {
      activation: 'blocked', price_state: 'conditional', price_covered: false, price_blocker: priceBlocker,
      route_count: noRoute ? 0 : 1,
      blockers: [
        { code: 'conditional_price', message: '线路按条件计价，请先设置手动价' },
        ...(noRoute ? [{ code: 'no_ready_route', message: routeMessage }] : []),
      ],
    } }])
    const [model] = data.models!
    model.price_status = 'conditional'
    model.upstream_rates = null
    model.price_conditions_exact = { intervals: [
      { min_tokens: '0', max_tokens: '100', input_price: '0.000001', output_price: '0.000002' },
      { min_tokens: '100', max_tokens: null, input_price: '0.000002' },
    ] }
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/tiered"]')
    const reason = noRoute ? routeMessage : priceBlocker.message
    expect(button(row, '启用').element.disabled).toBe(true)
    expect(row.get('.enable-reason').text()).toBe(reason)
    await button(row, '查看档位').trigger('click')
    const dialog = wrapper.get('[aria-label="lab/tiered · 计价档位"]')
    expect(dialog.get('.beichen-note').text()).toBe(reason)
    expect(dialog.get('.price-detail').text()).toContain('每百万 Token 的积分')
    expect(dialog.get('[data-testid="price-blocker-message"]').text()).toBe(priceBlocker.message)
    if (noRoute) expect(dialog.get('[data-testid="tier-route-reason"]').text()).toBe(routeMessage)
    else expect(dialog.find('[data-testid="tier-route-reason"]').exists()).toBe(false)
    expect(dialog.text()).not.toContain('请先设置手动价')
  })

  it.each([
    ['no_candidate', '没有匹配的北辰候选线路'],
    ['multi_school', '请指定校内模型 ID'],
    ['multi_candidate', '同一协议有多个候选线路'],
    ['auth_failed', '原线路 Key 未通过认证，请显式重绑'],
  ])('启用按钮显示 %s 给出的线路原因', async (code, message) => {
    api.beichenOverview.mockResolvedValue(overview([{ model: 'lab/blocked', catalog: {
      activation: 'blocked', can_enable: false, route_count: 2, catalog_state: 'key_listed',
      price_blocker: { code: 'missing_price', message: '缺少可用报价' },
      blockers: [{ code, message }, { code: 'price_missing', message: '缺少可用报价' }],
    } }]))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/blocked"]')
    expect(button(row, '启用').element.disabled).toBe(true)
    expect(row.get('.enable-reason').text()).toBe(message)
  })

  it('官网价和学生实价以统一精度展示，保留字符串零价与缺项', async () => {
    const data = overview([{ model: 'lab/a' }])
    const [model] = data.models!
    const exact: BeichenPriceConditions = {
      billing_mode: 'token', input_price: '0.000001234567890123', output_price: '0.000002', cache_read_price: '0', cache_write_price: null,
    }
    model.price_conditions_exact = exact
    model.school_rates = null
    data.model_catalog![0].website_locations = [{
      name: 'lab/a', observed_at: '2026-11-21T11:30:00Z', groups: [{ id: 2, name: '分组 2', rate_multiplier: '0.125' }],
      has_price: true, price_complete: true, price_conditions_exact: exact,
    }]
    const route = data.model_catalog![0].preferred_routes![0]
    route.effective_multiplier_text = '0.125'
    route.effective_multiplier = '2'
    data.datasets = [{ credential_id: 'key-lab/a', kind: 'billing', group_id: 2, group_rate: '0.125',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: '0.125',
      observed_at: '2026-11-21T11:35:00Z' }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'key-lab/a', group_id: 2, group_name: '分组 2', rate: '0.125',
      observed_at: '2026-11-21T11:30:00Z' }))
    const wrapper = await view()
    await flushPromises()
    expect(wrapper.findAll('.model-table > thead th').map(cell => cell.text())).toEqual(['模型', '状态', '价格', '本月用量'])
    const row = wrapper.get('[data-model="lab/a"]')
    const rowDiagnosis55 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis55.findAll('[data-testid="model-price-table"] thead th').map(cell => cell.text()))
      .toEqual(['价格', '输入', '输出', '缓存写入(5m)', '缓存写入(1h)', '缓存读取'])
    expect(currentGroupAmounts(rowDiagnosis55, 'input')).toEqual(['1.23456789', '16.97530848'])
    expect(currentGroupAmounts(rowDiagnosis55, 'output')).toEqual(['2', '27.5'])
    expect(currentGroupAmounts(rowDiagnosis55, 'cache5m')).toEqual(['未列', '—'])
    expect(currentGroupAmounts(rowDiagnosis55, 'cache1h')).toEqual(['未列', '—'])
    expect(currentGroupAmounts(rowDiagnosis55, 'cache_read')).toEqual(['0', '0'])
    expect(rowDiagnosis55.find('[data-testid="current-group-missing"]').exists()).toBe(false)
    expect(componentSource).toContain('@container (max-width: 48rem)')
    expect(componentSource).not.toContain('overflow-x: auto')
    expect(componentSource).toContain('.model-statuses dd { min-width: 0;')
    expect(componentSource).toContain('.model-price, .model-price-content { min-width: 0; overflow: hidden; }')
    expect(componentSource).toContain('class="beichen-stack tier-dialog"')
    expect(beichenStyleSource).toContain('.dialog-content:has(> .tier-dialog)')
    expect(beichenStyleSource).toContain('.tier-dialog .condition-tier-table-wrap { width: 100%; overflow-x: auto; }')
  })

  it.each([
    ['per_request', { per_request_price: '0.3' }, '积分/次 · 每次请求 30 积分（0.3 元）',
      '积分/次 · 每次请求 3 积分（0.03 元）', '积分/次 · 每次请求 3.3 积分（0.033 元）'],
    ['video', { per_request_price: '3e-1' }, '积分/秒 · 每秒 30 积分（0.3 元）',
      '积分/秒 · 每秒 3 积分（0.03 元）', '积分/秒 · 每秒 3.3 积分（0.033 元）'],
    ['image', { image_output_price: '0.8', image_input_price: '0.4' },
      '积分/次 · 图像输出 80 积分（0.8 元）\n官网原值（单位未知） · 图像输入 0.4',
      '积分/次 · 图像输出 8 积分（0.08 元）', '积分/次 · 图像输出 8.8 积分（0.088 元）'],
  ] as const)('通过档位入口保留 %s 的价格明细', async (billing_mode, fields, official, settlement, student) => {
    const data = overview([{ model: 'lab/a' }])
    const terms: BeichenPriceConditions = { billing_mode, ...fields }
    data.models![0].price_conditions_exact = terms
    data.models![0].price_observed_at = '2026-11-21T00:05:00Z'
    data.model_catalog![0].website_locations = [{
      name: 'lab/a', observed_at: '2026-11-21T00:00:00Z', groups: [{ id: 2, name: '分组 2', rate_multiplier: '0.1' }],
      has_price: true, price_complete: true, price_conditions_exact: terms,
    }]
    data.datasets = [{ credential_id: 'key-lab/a', kind: 'billing', group_id: 2, group_rate: '0.1',
      group_status: 'assigned', billing_state: 'current', effective_multiplier: '0.1',
      observed_at: '2026-11-21T00:05:00Z' }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: 'key-lab/a', group_id: 2, group_name: '分组 2', rate: '0.1',
      observed_at: '2026-11-21T00:00:00Z' }))
    const wrapper = await view()
    await flushPromises()
    const row = wrapper.get('[data-model="lab/a"]')
    const rowDiagnosis56 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis56.findAll('[data-price-row="official"] td').map(cell => cell.text()))
      .toEqual(['未列', '未列', '未列', '未列', '未列'])
    expect(rowDiagnosis56.findAll('[data-price-row="student"] td').map(cell => cell.text()))
      .toEqual(['—', '—', '—', '—', '—'])
    await button(row, '查看档位').trigger('click')
    const dialog = wrapper.get('[aria-label="lab/a · 计价档位"]')
    expect(dialog.findAll('.condition-prices dt').map(cell => cell.text())).toEqual(['官网价', '结算价', '学生价'])
    expect(dialog.findAll('.condition-prices dd').map(cell => cell.element.textContent)).toEqual([official, settlement, student])
  })

  it('把历史流水报价标为待核对并保留手动修正入口', async () => {
    const data = overview([{ model: 'claude-opus-5-5', catalog: { price_state: 'derived', price_covered: true } }])
    data.models![0].price_status = 'derived'
    data.models![0].price_source = 'derived_from_usage'
    data.models![0].price_observed_at = '2026-11-21T12:14:00Z'
    data.models![0].price_conditions_exact = { billing_mode: 'token', input_price: '0.000004', output_price: '0.00002' }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: 'key-claude-opus-5-5', group_id: 16, group_name: '分组 16', rate: '0.6',
    }))
    const wrapper = await view()
    await flushPromises()
    const model = wrapper.get('[data-model="claude-opus-5-5"]')
    const modelDiagnosis57 = await readModelDiagnosis(wrapper, model)
    expect(modelDiagnosis57.findAll('[data-testid="model-price-table"]')).toHaveLength(1)
    expect(modelDiagnosis57.get('[data-testid="price-base-missing"]').text()).toBe('未匹配到官网基础价')
    expect(modelDiagnosis57.get('[data-testid="derived-reference"]').text()).toContain('输入 4 元、输出 20 元')
    expect(modelDiagnosis57.get('.current-group-prices time').text()).toContain('2026/11/21 20:14')
    expect(currentGroupAmounts(modelDiagnosis57, 'input')).toEqual(['未列', '—'])
    expect(model.get('[aria-label="定价 claude-opus-5-5"]').text()).toBe('手动定价')
  })

  it.each([
    [2, '倍率待核实', ['—', '—', '—', '—', '—']],
    [16, '生效 0.60×', ['—', '—', '—', '—', '—']],
  ] as const)('当前 Key 为分组 16 时使用 CC1 基础价，不采用概览分组 %s 的旧倍率',
    async (billingGroupId, rateLabel, student) => {
    const model = 'claude-opus-5-5'
    const credentialId = 'key-' + model
    const cc1 = '[CC1]Claudecode-kiro-015'
    const cc2 = '[CC2]ClaudeCode高智'
    const data = overview([{ model, catalog: {
      catalog_keys: [{ credential_id: credentialId, label: 'cc不满血', group_id: 2,
        state: 'listed', upstream_model: model, group_diagnosis: 'price_outside_key_group' }],
      website_locations: [
        { name: model, platform: 'anthropic', observed_at: '2026-11-21T00:00:00Z', groups: [{ id: 2, name: cc1, rate_multiplier: '0.15' }],
          has_price: true, price_complete: true, channel: 'CC1', price_scope: 'platform',
          price_conditions_exact: { input_price: '0.000004', output_price: '0.00002' } },
        { name: model, observed_at: '2026-11-21T00:00:00Z', groups: [{ id: 17, rate_multiplier: '0.5' }], has_price: false },
      ],
    } }])
    data.credentials = [{ credential_id: credentialId, label: 'cc不满血', status: 'active' }]
    data.website_directory = { state: 'fresh', last_success: '2026-11-21T00:00:00Z', last_error: null,
      groups: [{ group_id: 16, platform: 'anthropic' }] }
    data.datasets = [
      { kind: 'billing', credential_id: credentialId, group_id: billingGroupId, group_name: billingGroupId === 2 ? cc1 : cc2,
        group_rate: billingGroupId === 2 ? '0.15' : '0.60', effective_multiplier: billingGroupId === 2 ? '0.15' : '0.6',
        billing_state: 'current', observed_at: '2026-11-21T13:00:00Z', group_status: 'assigned' },
      { kind: 'prices', credential_id: credentialId, effective_multiplier: null, official_price_missing: true,
        last_error: '北辰渠道页没有当前 Key 的有效模型报价' },
    ]
    Object.assign(data.models![0], {
      price_status: 'derived', price_source: 'derived_from_usage', price_observed_at: '2026-11-21T12:14:00Z',
      price_conditions_exact: { billing_mode: 'token', input_price: '0.000004', output_price: '0.00002' },
    })
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: credentialId, group_id: 16, group_name: cc2, rate: '0.6', observed_at: '2026-11-21T12:00:00Z',
    }))
    const wrapper = await view()
    await flushPromises()

    expect(api.beichenWebsiteKeys).toHaveBeenCalledExactlyOnceWith('north')
    const row = wrapper.get(`[data-model="${model}"]`)
    const current = (await readModelDiagnosis(wrapper, row)).get('.current-group-prices')
    expect(current.get('.group-prices-head strong').text()).toBe('当前 Key 分组 16 · ' + rateLabel)
    expect(current.get('[data-testid="price-basis"]').text())
      .toBe(rateLabel === '倍率待核实'
        ? '基础价来自 CC1 同名模型；当前 Key 分组 16 的倍率待核实'
        : '基础价来自 CC1 同名模型；当前 Key 分组 16 的倍率为 0.60×')
    expect(current.text()).not.toContain('0.15×')
    expect(current.text()).not.toContain(cc1)
    expect(wrapper.get('[aria-label="北辰 Key 计费倍率"]').text()).not.toContain('0.15×')
    const rowDiagnosis58 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis58.find('[data-testid="current-group-missing"]').exists()).toBe(false)
    expect(rowDiagnosis58.find('[data-testid="group-mismatch"]').exists()).toBe(false)
    expect(current.get('time').attributes('datetime')).toBe('2026-11-21T00:00:00Z')
    const table = current.get('[data-testid="model-price-table"]')
    expect(table.findAll('thead th').map(cell => cell.text()))
      .toEqual(['价格', '输入', '输出', '缓存写入(5m)', '缓存写入(1h)', '缓存读取'])
    expect(table.findAll('[data-price-row] > th').map(cell => cell.text()))
      .toEqual(['上游基础价（元 / 1M）', '学生实价（积分 / 1M）'])
    expect(table.findAll('[data-price-row="official"] td').map(cell => cell.text()))
      .toEqual(['4', '20', '未列', '未列', '未列'])
    expect(table.findAll('[data-price-row="student"] td').map(cell => cell.text()))
      .toEqual(student)
    expect(row.find('.other-groups').exists()).toBe(false)
  })

  it.each([
    [undefined, ['—', '—', '—', '—', '—']],
    ['2026-11-21T13:07:00Z', ['13.2', '26.4', '16.5', '26.4', '0']],
  ])('分组 2 展示完整的官网及学生报价，计费倍率观测时间为 %s', async (billingObservedAt, student) => {
    const model = 'claude-sonnet-5-5'
    const credentialId = 'key-' + model
    const groupName = '[CC1]Claudecode-kiro-015'
    const data = overview([{ model, catalog: {
      website_locations: [{
        name: model, observed_at: '2026-11-21T13:07:28Z', groups: [{ id: 2, name: groupName, rate_multiplier: '0.2' }],
        has_price: true, price_complete: true,
        price_conditions_exact: { billing_mode: 'token', input_price: '0.000001', output_price: '0.000002',
          cache_write_price: '0.00000125', cache_write_1h_price: '0.000002', cache_read_price: '0' },
      }],
    } }])
    data.datasets = [{ credential_id: credentialId, kind: 'billing', group_id: 2, group_rate: '0.15',
      billing_state: 'current', effective_multiplier: '0.12', observed_at: billingObservedAt }]
    data.models![0].school_rates = null
    data.models![0].price_conditions_exact = {
      billing_mode: 'token', input_price: '0.000001', output_price: '0.000002',
      cache_write_price: '0.00000125', cache_write_1h_price: '0.000002', cache_read_price: '0',
    }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({
      credential_id: credentialId, group_id: 2, group_name: groupName, rate: '0.15', observed_at: '2026-11-21T13:00:00Z',
    }))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get(`[data-model="${model}"]`)
    const current = (await readModelDiagnosis(wrapper, row)).get('.current-group-prices')
    expect(current.get('.group-prices-head strong').text())
      .toBe('当前 Key 分组 2 · ' + (billingObservedAt ? '生效 0.12×' : '倍率待核实'))
    if (billingObservedAt) {
      expect(current.get('[data-testid="rate-note"]').text()).toBe('分组 0.15× / 账号 0.12×')
    } else {
      expect(current.find('[data-testid="rate-note"]').exists()).toBe(false)
    }
    expect(row.find('.other-groups').exists()).toBe(false)
    expect(current.attributes('data-price-source')).toBe(billingObservedAt ? 'website' : 'none')
    const quote = current.get('[data-testid="model-price-table"]')
    expect(quote.findAll('[data-price-row="official"] td').map(cell => cell.text())).toEqual(['1', '2', '1.25', '2', '0'])
    expect(quote.findAll('[data-price-row="student"] td').map(cell => cell.text())).toEqual(student)
  })

  it('分组 16 不使用分组 2 的专属 Sonnet 价，只有平台级价可作跨组基础价', async () => {
    const groupOnly = 'claude-sonnet-5-5'
    const platform = 'claude-sonnet-5-5-platform'
    const cc1 = '[CC1]Claudecode-kiro-015'
    const data = overview([
      { model: groupOnly, catalog: {
        website_locations: [pricedLocation(2, cc1, '0.15', '0.000002', '0.00001', 'CC1', true, 'group')],
      } },
      { model: platform, catalog: {
        website_locations: [pricedLocation(2, cc1, '0.15', '0.000002', '0.00001', 'CC1', true, 'platform')],
      } },
    ])
    data.datasets = [groupOnly, platform].map(model => ({
      kind: 'billing' as const, credential_id: 'key-' + model, group_id: 16, group_rate: '0.6',
      group_status: 'assigned' as const, billing_state: 'current' as const, effective_multiplier: '0.6',
      observed_at: '2026-11-21T12:05:00Z',
    }))
    data.website_directory = { state: 'fresh', last_success: '2026-11-21T12:05:00Z', last_error: null,
      groups: [{ group_id: 16, platform: 'test' }] }
    for (const model of [groupOnly, platform]) {
      const record = data.models!.find(row => row.model === model)!
      record.school_rates = null
      record.price_conditions_exact = { billing_mode: 'token', input_price: '0.000002', output_price: '0.00001' }
    }
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys(
      { credential_id: 'key-' + groupOnly, group_id: 16, group_name: '分组 16', rate: '0.6', observed_at: '2026-11-21T12:00:00Z' },
      { credential_id: 'key-' + platform, group_id: 16, group_name: '分组 16', rate: '0.6', observed_at: '2026-11-21T12:00:00Z' },
    ))
    const wrapper = await view()
    await flushPromises()

    const exclusive = wrapper.get('[data-model="' + groupOnly + '"]')
    const exclusiveDiagnosis61 = await readModelDiagnosis(wrapper, exclusive)
    expect(exclusiveDiagnosis61.get('[data-testid="price-base-missing"]').text()).toBe('未匹配到官网基础价')
    expect(exclusiveDiagnosis61.findAll('[data-price-row="official"] td').map(cell => cell.text()))
      .toEqual(['未列', '未列', '未列', '未列', '未列'])
    expect(exclusiveDiagnosis61.findAll('[data-price-row="student"] td').map(cell => cell.text()))
      .toEqual(['—', '—', '—', '—', '—'])

    const shared = wrapper.get('[data-model="' + platform + '"]')
    const sharedDiagnosis62 = await readModelDiagnosis(wrapper, shared)
    expect(sharedDiagnosis62.find('[data-testid="price-base-missing"]').exists()).toBe(false)
    expect(currentGroupAmounts(sharedDiagnosis62, 'input')).toEqual(['2', '132'])
    expect(currentGroupAmounts(sharedDiagnosis62, 'output')).toEqual(['10', '660'])
  })

  it('Key 清单明确未分组时提示未匹配，保留上次分组供比较', async () => {
    const model = 'lab/a'
    const credentialId = 'key-' + model
    const data = overview([{ model, catalog: {
      website_locations: [{
        name: model, observed_at: '2026-11-21T13:07:28Z', groups: [{ id: 2, rate_multiplier: '0.15' }],
        has_price: true, price_conditions_exact: { input_price: '0.000004' },
      }],
    } }])
    data.datasets = [{ credential_id: credentialId, kind: 'billing', group_id: 2, group_rate: '0.15',
      billing_state: 'current', effective_multiplier: '0.15' }]
    api.beichenOverview.mockResolvedValue(data)
    api.beichenWebsiteKeys.mockResolvedValue(websiteKeys({ credential_id: credentialId, group_id: null, group_name: null, rate: null }))
    const wrapper = await view()
    await flushPromises()

    const row = wrapper.get('[data-model="lab/a"]')
    const rowDiagnosis63 = await readModelDiagnosis(wrapper, row)
    expect(rowDiagnosis63.get('[data-testid="current-group-missing"]').text()).toBe('当前 Key 分组未匹配')
    expect(rowDiagnosis63.find('.current-group-prices').exists()).toBe(false)
    expect(row.find('.other-groups').exists()).toBe(false)
  })

  it('显示四路核对的型号差异与官网报价单位', async () => {
    const data = overview([{ model: 'claude-fable-5' }])
    data.website_only_status = 'compared'
    data.website_directory = {
      state: 'fresh', last_success: '2026-11-21T12:00:00Z', last_error: null, price_unit: '元（北辰余额单位）',
      last_run: {
        started_at: '2026-11-21T12:00:00Z', duration_ms: 40, platform_count: 2, group_count: 2,
        model_count: 2, expected_model_count: 2, failures: [],
        key_model_comparisons: [
          { channel: 'CC1', group_id: 2, state: 'checked', only_key: ['local-key-model'], only_channel: ['site-model'],
            matched: [{ key_model: 'CLAUDE-FABLE-5', channel_model: 'claude-fable-5', match: 'normalized', price_complete: true }] },
          { channel: 'Gemini', group_id: 5, state: 'unavailable', error: '北辰接口返回 HTTP 403', matched: [], only_key: [], only_channel: [] },
        ],
      },
    }
    data.catalog_differences = [
      { credential_id: 'first', label: '渠道一', state: 'compared', group_id: 7,
        checked_at: '2026-11-20T00:00:00Z', website_only: ['only-on-website'], key_only: ['only-on-key'] },
      { credential_id: 'second', label: '渠道二', state: 'unverified', group_id: null,
        checked_at: null, website_only: [], key_only: [] },
    ]
    api.beichenOverview.mockResolvedValue(data)
    const wrapper = await view()
    await flushPromises()
    const [current, compare] = wrapper.findAll('[aria-label="官网目录"] details')
    expect(current.get('summary').text()).toBe('目录差异')
    expect(current.text()).toContain('核对时间')
    expect(current.text()).toContain('08:00')
    expect(current.text()).toContain('待核对')
    expect(current.findAll('li').map(item => item.text())).toEqual(['only-on-website', 'only-on-key'])
    expect(compare.get('summary').text()).toBe('Key 实际型号核对')
    expect(wrapper.get('[aria-label="官网目录"]').text()).toContain('上次抓取')
    expect(compare.text()).toContain('CLAUDE-FABLE-5 → claude-fable-5')
    expect(compare.text()).toContain('仅 Key · local-key-model')
    expect(compare.text()).toContain('仅官网 · site-model')
    expect(compare.text()).toContain('北辰接口返回 HTTP 403')
    expect(wrapper.text()).toContain('官网报价单位为元（北辰余额单位）')
  })

  it('覆盖状态独立显示，协议去重且兼容旧数据', async () => {
    const data = overview([
      { model: 'lab/new', catalog: { key_count: 2, route_count: 4, ready_count: 2, activation: 'ready', price_state: 'confirmed' } },
      { model: 'lab/old', active: true, catalog: { key_count: null, route_count: null, ready_count: null, activation: null, price_state: null, blockers: null } },
      { model: 'lab/empty', priced: false, catalog: { preferred_routes: null, can_enable: null, school_status: null, blockers: null } },
    ])
    const routes = data.model_catalog![0].preferred_routes!
    routes.push({ ...routes[0], credential_id: 'key-lab/old' }, { ...routes[0], adapter: 'anthropic' })
    api.beichenOverview.mockResolvedValue({
      ...data,
      credentials: ['key-lab/new', 'key-lab/old', 'key-lab/empty'].map(credential_id => ({ credential_id, label: '渠道' })),
    })
    api.modelUsage.mockResolvedValue({ ...usage(), totals: { ...total(), cache_hit_rate: null, completeness: null }, models: [], students: [] })
    const wrapper = await view()
    await flushPromises()
    const states: string[] = []
    for (const row of wrapper.findAll('.model-table [data-model]')) {
      states.push((await readModelDiagnosis(wrapper, row)).get('.model-state-summary').text())
    }
    expect(states).toEqual([
      'Key 覆盖 — · 已发布线路 2',
      'Key 覆盖 1/1 · 已发布线路 1',
      'Key 覆盖 — · 已发布线路 0',
    ])
    const empty = wrapper.get('[data-model="lab/empty"]')
    const emptyDiagnosis64 = await readModelDiagnosis(wrapper, empty)
    expect(emptyDiagnosis64.find('[data-testid="model-price-table"]').exists()).toBe(false)
    expect(emptyDiagnosis64.get('[data-testid="protocol-missing"]').text()).toBe('缺协议')
    expect(emptyDiagnosis64.get('[data-testid="price-missing"]').text()).toBe('缺价 · 输入、输出、缓存写入(5m)、缓存写入(1h)、缓存读取')
    const summary = wrapper.get('[aria-label="本月用量汇总"]')
    expect(summary.findAll('dt').map(node => node.text())).toEqual(['已扣积分', '已知 Token'])
    expect(wrapper.text()).not.toMatch(/undefined|NaN/)
  })

  it('用量失败不影响模型目录，可单独重试', async () => {
    api.modelUsage.mockRejectedValueOnce(new Error('读取失败'))
    const wrapper = await view()
    await flushPromises()
    expect(wrapper.findAll('.model-table > tbody > tr')).toHaveLength(1)
    expect(wrapper.get('.usage-feedback').text()).toContain('读取用量失败')
    expect(wrapper.get('.model-usage').text()).toBe('用量读取失败')
    await button(wrapper, '重试用量').trigger('click')
    await flushPromises()
    expect(api.beichenOverview).toHaveBeenCalledTimes(1)
    expect(api.modelUsage.mock.calls).toEqual([['month', 'north'], ['month', 'north']])
  })
})
