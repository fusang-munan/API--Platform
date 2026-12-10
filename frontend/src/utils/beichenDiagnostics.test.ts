import { describe, expect, it } from 'vitest'
import type { BeichenProbeResult, BeichenStudentRouteDiagnostic } from '../api/types'
import { buildBeichenDiagnostics } from './beichenDiagnostics'
import type { TeacherBoundRoute, TeacherOverview } from './beichenModels'

const ready = { state: 'available', message: '已核实' } as const
const health = { available_dimensions: 4, credential: ready, catalog: ready, pricing: ready, probe: ready }
const checkedAt = '2026-12-07T02:30:00Z'
const queued = { state: 'queued', started_at: null, finished_at: null, error_code: null } as const
const options = {
  loginRequired: false, loginAffectsAll: false, billing: new Map(), groupDenials: new Map(),
  describeProbe: ({ model, protocol, status_code, error_code }: Pick<BeichenProbeResult, 'model' | 'status_code' | 'error_code'> & { protocol: string }) =>
    [model, protocol, status_code, error_code].join(' · '),
  describeProtocol: (protocol: string) => protocol,
}

function overview(...channels: string[]): TeacherOverview {
  return {
    datasets: [], models: [], comparison: [],
    credentials: channels.map(label => ({ credential_id: label, label, status: 'active', health })),
  }
}

function binding(model: string, id: string, evidence: Partial<TeacherBoundRoute>): TeacherBoundRoute {
  return {
    school_model: model, upstream_model: model, credential_id: id, credential_label: id, priority: 1,
    published: true, key_enabled: true, group_id: 2, group_status: 'assigned', catalog_state: 'key_listed',
    price_state: 'confirmed', price_covered: true, protocol: 'openai_responses', probe_state: 'passed',
    binding_ready: true, ...evidence,
  }
}

function probe(model: string, result: Partial<BeichenProbeResult> = {}): BeichenProbeResult {
  return {
    provider_id: 'north', credential_id: 'Gemini', model, protocol: 'openai_responses',
    status_code: 404, error_code: 'endpoint_unsupported', duration_ms: 100, checked_at: checkedAt,
    detail: { max_output_tokens: 1 }, ...result,
  }
}

describe('北辰诊断归类', () => {
  it('结合当前轮次结果和绑定观测，持续失败与可重试错误分别计数，证据缺少时只报已知下限', () => {
    const data = overview('Gemini')
    data.credentials![0].health = { ...health, probe: { state: 'unavailable', message: '0/6 个模型至少有一个协议通过' } }
    const row = {
      model: 'lab/retry', school: 'lab/retry', published: true, modelGroup: 'unavailable' as const,
      priceMissing: false, legacyBoundIds: [], credentialIds: ['Gemini'], boundRoutes: [
        binding('lab/retry', 'Gemini', { probe_state: 'failed', probe: { checked_at: checkedAt, status_code: 429, error_code: 'rate_limited' } }),
      ],
    }
    const requests = { ...options, probeRun: queued }
    const partial = buildBeichenDiagnostics(data, [row], requests).channels[0]
    expect(partial.status).toBe('automatic')
    expect(partial.impact).toBe('至少影响 1 个型号')
    expect(partial.automatic[0].notes).toContain('0/6 个模型至少有一个协议通过')
    const results = Array.from({ length: 5 }, (_, index) => probe('lab/unpublished-' + index, {
      checked_at: '2026-12-07T02:3' + index + ':00Z',
    }))
    const complete = buildBeichenDiagnostics(data, [row], { ...requests, probeResults: results }).channels[0]
    expect(complete.status).toBe('manual')
    expect(complete.impact).toBe('影响 6 个型号')
    expect(complete.manual[0].models).toEqual(results.map(result => result.model))
    expect(complete.manual[0].observations).toEqual(results.map(result => ({
      id: result.model + ':openai_responses', note: result.model + ' · openai_responses · 404 · endpoint_unsupported',
      time: { label: '最近探活尝试', at: result.checked_at },
    })))
    expect(complete.automatic[0]).toMatchObject({
      models: ['lab/retry'], observations: [{ note: 'lab/retry · openai_responses · 429 · rate_limited' }],
    })

    const route: BeichenStudentRouteDiagnostic = {
      binding_id: 'retry', priority: 1, protocol: 'openai_responses', credential_id: 'Gemini', group_id: 2,
      credential_revision: checkedAt, evidence_since: checkedAt, route_ref: 'route-retry', dispatch_eligible: false,
      probe_state: 'failed', probe_checked_at: checkedAt, stable: false, reason_codes: ['probe_failed'],
    }
    const retry = buildBeichenDiagnostics(data, [{ ...row, offerRoutes: [route] }], requests).channels[0]
    expect(retry.automatic[0].models).toEqual(['lab/retry'])
    const denied = buildBeichenDiagnostics(data, [{
      ...row, offerRoutes: [{ ...route, reason_codes: ['probe_failed', 'group_blocked'] }],
    }], requests).channels[0]
    expect(denied.automatic).toEqual([])
    expect(denied.manual.find(issue => issue.id === 'probe-Gemini')?.models).toEqual(['lab/retry'])
  })

  it('新观测按同一型号和协议替换旧探活结果，跳过没有真实派发的等待记录', () => {
    const data = overview('G3')
    const row = {
      model: 'lab/pass', school: 'lab/pass', published: true, modelGroup: 'available' as const,
      priceMissing: false, legacyBoundIds: [], credentialIds: ['G3'], boundRoutes: [
        binding('lab/pass', 'G3', { probe_state: 'failed', probe: { checked_at: checkedAt, status_code: 404, error_code: 'endpoint_unsupported' } }),
      ],
    }
    const passed: BeichenProbeResult = {
      provider_id: 'north', credential_id: 'G3', model: 'lab/pass', protocol: 'openai_responses',
      status_code: 200, error_code: null, duration_ms: 100, checked_at: '2026-12-07T03:00:00Z', detail: { max_output_tokens: 1 },
    }
    const deferred = { ...passed, checked_at: '2026-12-07T03:01:00Z', status_code: 429, error_code: 'rate_limited',
      detail: { max_output_tokens: 1, deferred: true } }
    const channel = buildBeichenDiagnostics(data, [row], { ...options, probeRun: queued, probeResults: [passed, deferred] }).channels[0]
    expect(channel.status).toBe('healthy')
    expect(channel.impact).toBe('影响 0 个型号')
    expect(channel.lastSuccess).toEqual({ label: '探活最近通过', at: passed.checked_at })
  })

  it('一个型号的多个协议只算一个，已有通过的型号出现失败时保留缺失型号的口径', () => {
    const data = overview('Gemini')
    data.credentials![0].health = { ...health, probe: { state: 'unavailable', message: '1/2 个模型至少有一个协议通过' } }
    const results = [
      probe('lab/multi'),
      probe('LAB/multi', { protocol: 'google_gemini_v1beta' }),
      probe('lab/multi', { protocol: 'openai_compatible', status_code: 200, error_code: null }),
    ]
    const read = (probeResults: BeichenProbeResult[]) => buildBeichenDiagnostics(data, [], { ...options, probeResults }).channels[0]
    const partial = read(results)
    expect(partial.impact).toBe('至少影响 1 个型号')
    expect(partial.manual[0].notes).toEqual(['1/2 个模型至少有一个协议通过'])
    expect(partial.manual[0].observations?.map(observation => observation.note)).toEqual([
      'lab/multi · openai_responses · 404 · endpoint_unsupported',
      'LAB/multi · google_gemini_v1beta · 404 · endpoint_unsupported',
    ])
    expect(read([...results, probe('lab/other')]).impact).toBe('影响 2 个型号')
  })

  it('HTTP 402 有单线路上游等待时间才归后台，本地失败仍保留上次真实通过', () => {
    const retryAt = new Date(Date.now() + 60_000).toISOString()
    const result = { status_code: 402, error_code: 'payment_required' }
    const results = [
      probe('lab/cooling', { ...result, detail: { max_output_tokens: 1, retry_at: retryAt } }),
      probe('lab/no-credit', result),
      probe('lab/local', { status_code: 200, error_code: null }),
    ]
    const liveRun = { ...queued, local_failures: [
      { credential_id: 'Gemini', model: 'lab/local', protocol: 'openai_responses', error_code: 'credential_unreadable',
        detected_at: '2026-12-07T03:00:00Z' },
    ] }
    const channel = buildBeichenDiagnostics(overview('Gemini'), [], { ...options, probeRun: liveRun, probeResults: results }).channels[0]
    expect(channel.status).toBe('manual')
    expect(channel.manual[0].models).toEqual(['lab/no-credit', 'lab/local'])
    expect(channel.automatic[0].models).toEqual(['lab/cooling'])
    expect(channel.lastSuccess).toEqual({ label: '探活最近通过', at: checkedAt })
  })

  it('一个型号的权限拒绝、目录缺失和目录待同步分别归给相关绑定，备用线路不受影响', () => {
    const model = 'lab/mixed-binding'
    const row = {
      model, school: model, published: true, modelGroup: 'available' as const, priceMissing: false,
      bindingIssue: { code: 'group_not_allowed', message: '绑定 Key 分组无权限。' },
      legacyBoundIds: [], credentialIds: ['CC1', 'G3', 'Gemini', 'GM1'], boundRoutes: [
        binding(model, 'CC1', { binding_ready: false, group_status: 'not_allowed', catalog_state: 'group_blocked' }),
        binding(model, 'G3', { binding_ready: false, catalog_state: 'catalog_missing' }),
        binding(model, 'Gemini', { binding_ready: false, catalog_state: 'catalog_stale' }),
        binding(model, 'GM1', {}),
      ],
    }
    const { channels } = buildBeichenDiagnostics(overview('CC1', 'G3', 'Gemini', 'GM1'), [row], options)
    expect(channels.map(channel => [channel.label, channel.status, channel.impact])).toEqual([
      ['CC1', 'manual', '影响 1 个型号'], ['G3', 'manual', '影响 1 个型号'],
      ['Gemini', 'automatic', '影响 1 个型号'], ['GM1', 'healthy', '影响 0 个型号'],
    ])
    expect(channels[0].manual.at(-1)).toMatchObject({ modelKey: model, action: 'rebind',
      notes: ['openai_responses · lab/mixed-binding · 绑定 Key 分组无权限'] })
    expect(channels[1].manual.at(-1)).toMatchObject({ modelKey: model, action: 'rebind',
      notes: ['openai_responses · lab/mixed-binding · 绑定 Key 的目录缺少该型号'] })
    expect(channels[2].automatic[0]).toMatchObject({ modelKey: undefined, action: undefined,
      notes: ['openai_responses · lab/mixed-binding · 等待后台核实绑定 Key 的分组或目录'] })
  })

  it('线路原因空缺时，用唯一已知渠道归属型号级缺价并保留原文', () => {
    const model = 'lab/legacy-price'
    const row = {
      model, school: model, published: true, modelGroup: 'unavailable' as const, priceMissing: true,
      priceBlocker: '当前模型缺少可结算的官网价', legacyBoundIds: [], credentialIds: [], boundRoutes: [],
      offerRoutes: [{ credential_id: 'G3', credential_revision: checkedAt, group_id: 2, evidence_since: checkedAt, priority: 1,
        binding_id: 'test-legacy-price', protocol: 'openai_responses' as const, dispatch_eligible: false,
        probe_state: 'passed' as const, probe_checked_at: checkedAt, stable: false, reason_codes: null }],
    }
    const { channels, global } = buildBeichenDiagnostics(overview('G3'), [row], options)
    expect(global).toEqual([])
    expect(channels[0].impact).toBe('影响 1 个型号')
    expect(channels[0].manual).toContainEqual(expect.objectContaining({
      title: model + ' · 报价待核对', action: 'models', modelKey: model, notes: ['当前模型缺少可结算的官网价'],
    }))
  })

  it('会话续期失败与独立目录错误分别保留，官网最近成功时间随会话问题展示', () => {
    const data = overview('CC1', 'G3', 'Gemini', 'GM1')
    const error = '北辰官网目录会话续期失败'
    data.website_directory = { state: 'stale', last_error: error, last_success: checkedAt, last_run: {
      started_at: checkedAt, duration_ms: 250, platform_count: 0, group_count: 0, model_count: 0, expected_model_count: 2,
      failures: [{ path: 'data[0]', reason: '官网平台目录格式错误' }],
    } }
    const { global } = buildBeichenDiagnostics(data, [], { ...options, loginRequired: true, loginAffectsAll: true })
    expect(global).toHaveLength(2)
    expect(global[0]).toMatchObject({ id: 'login', action: 'settings', notes: [error],
      time: { label: '官网目录最近成功', at: checkedAt }, channels: new Set(['CC1', 'G3', 'Gemini', 'GM1']) })
    expect(global[1]).toMatchObject({ id: 'directory', action: 'catalog', notes: ['官网平台目录格式错误'] })
  })
})
