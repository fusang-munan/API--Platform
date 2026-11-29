import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { APIError, request } from '../../api/client'
import { studentAPI } from '../../api/student'
import type { StudentModelCatalogPage, StudentUsageSnapshot } from '../../api/student'
import StudentModels from './StudentModels.vue'
import studentModelsSource from './StudentModels.vue?raw'

const fixture = vi.hoisted(() => {
  const model = (modelID: string, common = true, overrides: Record<string, unknown> = {}) => ({
    model_id: modelID,
    display_name: modelID,
    description: null,
    category: 'text',
    capabilities: [],
    input_modalities: ['text'],
    output_modalities: ['text'],
    context_window: 128000,
    max_input_tokens: 128000,
    max_output_tokens: 4096,
    is_common: common,
    status: 'active',
    route_ready: true,
    credit_multiplier: '1.00',
    provider_name: 'gpt',
    ...overrides,
  })
  const key = (overrides: Record<string, unknown>) => ({
    id: 'key-1',
    name: '我的 Key',
    status: 'pending_mentor',
    route_ready: false,
    progress: { current: 'mentor_review', completed_steps: ['submitted'] },
    organization: { id: 'org', name: 'Org', status: 'active' },
    project: { id: 'project', organization_id: 'org', name: 'Project', status: 'active', has_mentor: true, monthly_credit_quota: '500.000' },
    models: [model('gpt-5.3-codex', false)],
    requested_monthly_credits: '200.000',
    mentor_monthly_credits: '250.000',
    created_at: '2026-11-20T00:00:00Z',
    updated_at: '2026-11-20T00:00:00Z',
    ...overrides,
  })
  return { model, key }
})

vi.mock('../../api/client', async importOriginal => ({
  ...await importOriginal<typeof import('../../api/client')>(),
  request: vi.fn(),
}))

vi.mock('../../api/student', () => ({
  studentAPI: {
    models: vi.fn(),
    keys: vi.fn(),
    modelCatalog: vi.fn(),
    addModel: vi.fn(),
    addKeyModels: vi.fn(),
    removeKeyModels: vi.fn(),
    removeModel: vi.fn(),
    withdraw: vi.fn(),
    submit: vi.fn(),
    usage: vi.fn(),
  },
}))

function activeKey(models: unknown[] = []) {
  return fixture.key({ status: 'active', models })
}

function emptyUsage(): StudentUsageSnapshot {
  return {
    month: '2026-11',
    projects: [],
    models: [],
    totals: {
      credits: '0.000', calls: 0, completeness: 'unknown',
      tokens: { input: null, output: null, cache_read: null, cache_write: null, total: null },
      token_coverage: { calls: 0, known_calls: 0, complete_calls: 0, unclassified_tokens: null },
      cache_hit_rate: null,
      cache_hit_coverage: { sample_calls: 0, cache_read_tokens: null, input_with_cache_read_tokens: null },
      pending_review_calls: 0, pending_review_credits: '0.000',
    },
  }
}

function maintainedModel(modelID: string, overrides: Record<string, unknown> = {}) {
  return fixture.model(modelID, false, {
    availability: 'maintenance',
    availability_reason: '维护中。当前没有可接入的线路，请联系老师核对渠道 Key 和模型绑定。',
    protocols: [],
    ...overrides,
  })
}

async function showGroup(wrapper: ReturnType<typeof mountPage>, group: string) {
  await wrapper.get(`[data-testid="model-group-${group}"]`).trigger('click')
}

function mountPage() {
  return mount(StudentModels, {
    global: {
      stubs: {
        LoadingRegion: { template: '<div><slot/></div>' },
        AppDialog: { props: ['open', 'title'], template: '<section v-if="open" :data-title="title"><slot/></section>' },
        StatusBadge: true,
        EmptyState: true,
        RouterLink: { props: ['to'], template: '<a :href="to.name"><slot/></a>' },
      },
    },
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  window.history.replaceState({}, '', '/')
  vi.spyOn(window, 'confirm').mockReturnValue(true)
  vi.mocked(request).mockReset().mockResolvedValue({})
  vi.mocked(studentAPI.models).mockReset().mockResolvedValue({
    common_models: [fixture.model('gpt-5.3-codex'), fixture.model('claude-sonnet-4-5')],
    library_models: [],
  } as never)
  vi.mocked(studentAPI.keys).mockReset().mockResolvedValue([fixture.key({})] as never)
  vi.mocked(studentAPI.modelCatalog).mockReset().mockResolvedValue({ items: [], page: 1, page_size: 20, total: 0 } as never)
  vi.mocked(studentAPI.addModel).mockReset()
  vi.mocked(studentAPI.addKeyModels).mockReset()
  vi.mocked(studentAPI.removeKeyModels).mockReset()
  vi.mocked(studentAPI.removeModel).mockReset()
  vi.mocked(studentAPI.withdraw).mockReset().mockResolvedValue({ withdrawn: true } as never)
  vi.mocked(studentAPI.submit).mockReset().mockResolvedValue({} as never)
  vi.mocked(studentAPI.usage).mockReset().mockResolvedValue(emptyUsage())
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  window.history.replaceState({}, '', '/')
})

describe('StudentModels single model list', () => {
  it('selects the active key from ?key= and remembers key switches', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([
      activeKey([fixture.model('gpt-5.3-codex', false)]),
      fixture.key({ id: 'second-project', name: '第二个 Key', status: 'active', models: [] }),
    ] as never)
    window.history.replaceState({}, '', '/?key=second-project')
    const wrapper = mountPage()
    await flushPromises()

    const selector = wrapper.get('[data-testid="current-key"]')
    expect((selector.element as HTMLSelectElement).value).toBe('second-project')
    expect(wrapper.findAll('.plaza-column')).toHaveLength(1)
    expect(wrapper.get('h2').text()).toBe('我的模型')
    expect(wrapper.find('[data-model="gpt-5.3-codex"] [data-testid="model-key-status"]').exists()).toBe(false)

    await selector.setValue('key-1')
    expect(window.location.search).toBe('?key=key-1')
    expect(wrapper.get('[data-model="gpt-5.3-codex"] [data-testid="model-key-status"]').text()).toBe('可调用')

    await selector.setValue('second-project')
    expect(window.location.search).toBe('?key=second-project')
    expect(wrapper.find('[data-model="gpt-5.3-codex"] [data-testid="model-key-status"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('adds a model directly to the current key without writing the personal library', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('gpt-5.3-codex', false)])] as never)
    vi.mocked(studentAPI.addKeyModels).mockResolvedValueOnce({
      model_ids: ['gpt-5.3-codex', 'claude-sonnet-4-5'], added_model_ids: ['claude-sonnet-4-5'],
    })
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'addable')

    const card = wrapper.get('[data-model="claude-sonnet-4-5"]')
    await card.get('[data-testid="sync-key-model"]').trigger('click')
    await flushPromises()

    expect(studentAPI.addKeyModels).toHaveBeenLastCalledWith('key-1', ['claude-sonnet-4-5'], 'openai_compatible')
    expect(studentAPI.addModel).not.toHaveBeenCalled()
    expect(studentAPI.withdraw).not.toHaveBeenCalled()
    expect(studentAPI.submit).not.toHaveBeenCalled()
    await showGroup(wrapper, 'callable')
    const joined = wrapper.get('[data-model="claude-sonnet-4-5"]')
    expect(joined.get('[data-testid="model-key-status"]').text()).toBe('可调用')
    expect(joined.get('[data-testid="model-key-status"]').classes()).toContain('ok')
    expect(joined.find('[data-testid="sync-key-model"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('shows only the application entry when there is no active key', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([] as never)
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.get('[data-testid="apply-key"]').attributes('href')).toBe('student-api-keys')
    expect(wrapper.get('[data-testid="apply-key"]').text()).toBe('申请密钥')
    expect(wrapper.find('[data-testid="current-key"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="sync-key-model"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="remove-key-model"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('leaves pending applications intact and links to their status', async () => {
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.get('[data-testid="apply-key"]').text()).toBe('查看我的申请')
    expect(wrapper.text()).toContain('待导师审核')
    expect(wrapper.find('[data-testid="sync-key-model"]').exists()).toBe(false)
    wrapper.unmount()
  })
})

describe('StudentModels key model states', () => {
  it.each([
    ['model has no usable route for this API key', '没有可用线路'],
    ['model route is unverified', '没有通过探活'],
    ['model is missing a student price', '暂未开放'],
  ])('distinguishes adding failure: %s', async (serverMessage, expected) => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.addKeyModels).mockRejectedValueOnce(new APIError(serverMessage, 409, 'MODEL_NOT_READY'))
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'addable')

    await wrapper.get('[data-model="claude-sonnet-4-5"] [data-testid="sync-key-model"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toContain(expected)
    expect(wrapper.find('[data-model="claude-sonnet-4-5"] [data-testid="model-key-status"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('allows an unverified model but shows a warning instead of a green callable badge', async () => {
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [fixture.model('claude-sonnet-4-5', true, {
        availability: 'unverified', availability_reason: '线路还未完成探活。',
      })],
      library_models: [],
    } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.addKeyModels).mockResolvedValueOnce({ model_ids: ['claude-sonnet-4-5'], added_model_ids: ['claude-sonnet-4-5'] })
    const wrapper = mountPage()
    await flushPromises()
    // 未授权且可添加的待核验型号先计入“可添加”，加入后才进入“待核验”。
    await showGroup(wrapper, 'addable')

    const card = wrapper.get('[data-model="claude-sonnet-4-5"]')
    expect(card.get('[data-testid="model-availability"]').text()).toBe('待核验')
    expect(card.get('[data-testid="model-availability"]').classes()).toContain('warn')
    await card.get('[data-testid="sync-key-model"]').trigger('click')
    await flushPromises()

    expect(studentAPI.addKeyModels).toHaveBeenLastCalledWith('key-1', ['claude-sonnet-4-5'], 'openai_compatible')
    expect(wrapper.get('[role="status"]').text()).toContain('还未完成探活')
    await showGroup(wrapper, 'unverified')
    const joined = wrapper.get('[data-model="claude-sonnet-4-5"]')
    expect(joined.get('[data-testid="model-key-status"]').text()).toBe('已加入 · 待核验')
    expect(joined.get('[data-testid="model-key-status"]').classes()).toContain('warn')
    wrapper.unmount()
  })

  it('treats a degraded model as callable with a warning instead of maintenance', async () => {
    const degraded = fixture.model('gpt-6.2-astra', true, {
      availability: 'degraded',
      availability_reason: '最近一次探活失败，但该模型此前长期可用；仍可尝试调用，请求可能失败。',
      protocols: ['anthropic'], recommended_protocol: 'anthropic',
    })
    vi.mocked(studentAPI.models).mockResolvedValueOnce({ common_models: [degraded], library_models: [] } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([degraded])] as never)
    const wrapper = mountPage()
    await flushPromises()

    const card = wrapper.get('[data-model="gpt-6.2-astra"]')
    expect(card.get('[data-testid="model-availability"]').text()).toBe('可用 · 探活异常')
    expect(card.get('[data-testid="model-availability"]').classes()).toContain('warn')
    expect(card.get('[data-testid="model-availability"]').classes()).not.toContain('unavailable')
    expect(card.get('[data-testid="model-key-status"]').text()).toBe('已加入 · 探活异常')
    expect(card.get('[data-testid="model-key-status"]').classes()).toContain('warn')
    expect(card.get('[data-testid="model-unavailable-reason"]').text()).toContain('请求可能失败')
    expect(card.get('[data-testid="protocol-alternatives"]').text()).toContain('Anthropic Messages')
    expect(wrapper.get('[data-testid="model-summary"]').text())
      .toBe('当前 Key 已授权 1 个模型')

    await showGroup(wrapper, 'maintenance')
    expect(wrapper.findAll('[data-model]')).toHaveLength(0)
    wrapper.unmount()
  })

  it('allows adding a degraded model and keeps the degraded warning after it joins the key', async () => {
    const degraded = fixture.model('gpt-6.2-astra', true, {
      availability: 'degraded',
      availability_reason: '最近一次探活失败，但该模型此前长期可用；仍可尝试调用，请求可能失败。',
    })
    vi.mocked(studentAPI.models).mockResolvedValueOnce({ common_models: [degraded], library_models: [] } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.addKeyModels).mockResolvedValueOnce({ model_ids: ['gpt-6.2-astra'], added_model_ids: ['gpt-6.2-astra'] })
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'addable')

    const card = wrapper.get('[data-model="gpt-6.2-astra"]')
    expect(card.get('[data-testid="model-availability"]').text()).toBe('可用 · 探活异常')
    const add = card.get('[data-testid="sync-key-model"]')
    expect(add.attributes('disabled')).toBeUndefined()
    expect(add.text()).toBe('添加到我的 Key')
    await add.trigger('click')
    await flushPromises()

    expect(studentAPI.addKeyModels).toHaveBeenLastCalledWith('key-1', ['gpt-6.2-astra'], 'openai_compatible')
    expect(wrapper.get('[role="status"]').text()).toContain('探活异常')
    await showGroup(wrapper, 'callable')
    const joined = wrapper.get('[data-model="gpt-6.2-astra"]')
    expect(joined.get('[data-testid="model-key-status"]').text()).toBe('已加入 · 探活异常')
    expect(joined.get('[data-testid="model-key-status"]').classes()).toContain('warn')
    wrapper.unmount()
  })

  it('marks a maintenance model as joined but not callable and never uses green', async () => {
    const maintenance = fixture.model('gpt-5.3-codex', false, {
      availability: 'maintenance',
      availability_reason: '维护中。当前没有可接入的线路，请联系老师核对渠道 Key 和模型绑定。',
      protocols: ['anthropic'], recommended_protocol: 'anthropic',
    })
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [maintenance, fixture.model('gemini-2.5-pro', true, { availability: 'maintenance', availability_reason: '维护中。' })],
      library_models: [],
    } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([maintenance])] as never)
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'historical')

    const joined = wrapper.get('[data-model="gpt-5.3-codex"]')
    expect(joined.get('[data-testid="model-key-status"]').text()).toBe('已加入')
    expect(joined.get('[data-testid="model-key-status"]').classes()).not.toContain('ok')
    expect(joined.get('[data-testid="model-availability"]').classes()).not.toContain('ok')
    expect(joined.get('[data-testid="remove-key-model"]').text()).toBe('从当前 Key 移除')
    expect(joined.find('[data-testid="sync-key-model"]').exists()).toBe(false)
    expect(joined.get('[data-testid="model-unavailable-reason"]').text()).toContain('当前没有可接入的线路')
    expect(joined.find('[data-testid="protocol-mismatch"]').exists()).toBe(false)
    expect(joined.text()).not.toContain('请切换协议')

    await showGroup(wrapper, 'maintenance')
    const notJoined = wrapper.get('[data-model="gemini-2.5-pro"]')
    expect(notJoined.get('[data-testid="sync-key-model"]').text()).toBe('暂不可加入')
    expect(notJoined.get('[data-testid="sync-key-model"]').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('removes only from the current key and does not delete the personal library entry', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('gpt-5.3-codex', false)])] as never)
    vi.mocked(studentAPI.removeKeyModels).mockResolvedValueOnce({ model_ids: [], removed_model_ids: ['gpt-5.3-codex'] })
    const wrapper = mountPage()
    await flushPromises()

    const card = wrapper.get('[data-model="gpt-5.3-codex"]')
    await card.get('[data-testid="remove-key-model"]').trigger('click')
    await flushPromises()

    expect(window.confirm).toHaveBeenCalledWith('从当前 Key「我的 Key」移除 gpt-5.3-codex？')
    expect(studentAPI.removeKeyModels).toHaveBeenLastCalledWith('key-1', ['gpt-5.3-codex'])
    expect(studentAPI.removeModel).not.toHaveBeenCalled()
    await showGroup(wrapper, 'addable')
    const removed = wrapper.get('[data-model="gpt-5.3-codex"]')
    expect(removed.find('[data-testid="remove-key-model"]').exists()).toBe(false)
    expect(removed.get('[data-testid="sync-key-model"]').text()).toBe('添加到我的 Key')
    expect(wrapper.text()).toContain('当前 Key 已授权 0 个模型')
    wrapper.unmount()
  })
})

describe('StudentModels availability groups', () => {
  const callableIDs = ['claude-opus-5-5', 'deepseek-v4.1-flash', 'gpt-6.2-astra', 'gpt-6.2-sol']
  const maintainedIDs = ['glm-5.3-flash', 'glm-5.3', 'gemini-3.8-flash', 'kimi-k3.1-pro', 'gemini-3.1-flash-lite']

  function callableModels() {
    return callableIDs.map(modelID => fixture.model(modelID, true))
  }

  function maintainedModels() {
    return maintainedIDs.map(modelID => maintainedModel(modelID,
      modelID === 'kimi-k3.1-pro' ? { protocols: ['anthropic'], recommended_protocol: 'anthropic' } : {}))
  }

  function mountPlaza() {
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [...callableModels(), fixture.model('gpt-6.1-terra', true)],
      library_models: [],
    } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([...callableModels(), ...maintainedModels()])] as never)
    return mountPage()
  }

  it('preserves Key cards when full directory counts are unavailable', async () => {
    const wrapper = mountPlaza()
    await flushPromises()

    const cards = wrapper.findAll('[data-model]')
    expect(cards).toHaveLength(4)
    expect(cards.map(card => card.attributes('data-model')).sort()).toEqual([...callableIDs].sort())
    expect(wrapper.get('[data-testid="model-summary"]').text())
      .toBe('当前 Key 已授权 9 个模型')
    expect(wrapper.get('[data-testid="model-group-callable"]').text()).toBe('可调用')
    expect(wrapper.text()).toContain('完整目录计数暂不可用')

    await showGroup(wrapper, 'historical')
    const maintained = wrapper.findAll('[data-model]')
    expect(maintained).toHaveLength(5)
    expect(maintained.map(card => card.attributes('data-model')).sort()).toEqual([...maintainedIDs].sort())
    expect(wrapper.findAll('[data-testid="protocol-mismatch"]')).toHaveLength(0)
    expect(wrapper.get('.plaza-cards').text()).not.toContain('协议不匹配')
    expect(wrapper.get('.plaza-cards').text()).not.toContain('请切换协议')

    await showGroup(wrapper, 'addable')
    expect(wrapper.findAll('[data-model]').map(card => card.attributes('data-model'))).toEqual(['gpt-6.1-terra'])
    wrapper.unmount()
  })

  it('counts the complete directory for the selected Key and includes a model outside the plaza and grants', async () => {
    const original = callableModels()[0]
    const historical = maintainedModel('teacher-disabled', {
      availability_state: 'disabled', status: 'inactive', availability_reason: '老师已停用该模型。',
    })
    vi.mocked(studentAPI.models).mockResolvedValueOnce({ common_models: [], library_models: [] })
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([
      activeKey([original, historical]),
      fixture.key({ id: 'key-2', name: '另一把 Key', status: 'active', models: [] }),
    ] as never)
    vi.mocked(request).mockResolvedValueOnce({ directory: { models: [
      { model_id: original.model_id, credit_multiplier: '1.00', raw_entry: { availability_state: 'available' },
        with_grant: 'callable', without_grant: 'addable' },
      { model_id: 'unseen-model', credit_multiplier: '1.00', raw_entry: { availability_state: 'available' },
        with_grant: 'callable', without_grant: 'addable' },
      { model_id: 'pending-verification', credit_multiplier: '1.00',
        raw_entry: { availability_state: 'unverified', availability_reason: '等待新一轮渠道核验。' },
        with_grant: 'unverified', without_grant: 'addable', addable: true },
    ] } })
    vi.mocked(studentAPI.addKeyModels).mockResolvedValueOnce({ model_ids: [original.model_id, historical.model_id, 'unseen-model'], added_model_ids: ['unseen-model'] })
    const wrapper = mountPage()
    await flushPromises()
    const group = (name: string) => wrapper.get(`[data-testid="model-group-${name}"]`).text()
    expect(request).toHaveBeenCalledWith('/api/v1/student/model-catalog?page_size=1', { signal: expect.any(AbortSignal) })
    expect([group('callable'), group('addable'), group('unverified'), group('historical')])
      .toEqual(['可调用1', '可添加2', '待核验0', '历史授权1'])
    await showGroup(wrapper, 'historical')
    expect(wrapper.get('[data-model="teacher-disabled"]').text()).toContain('老师已停用该模型')
    await showGroup(wrapper, 'addable')
    const unverifiedAddable = wrapper.get('[data-model="pending-verification"]')
    expect(unverifiedAddable.text()).toContain('等待新一轮渠道核验')
    expect(unverifiedAddable.get('[data-testid="model-availability"]').text()).toBe('待核验')
    expect(unverifiedAddable.get('[data-testid="sync-key-model"]').attributes('disabled')).toBeUndefined()
    await wrapper.get('[data-model="unseen-model"] [data-testid="sync-key-model"]').trigger('click')
    await flushPromises()
    expect(studentAPI.addKeyModels).toHaveBeenCalledWith('key-1', ['unseen-model'], 'openai_compatible')
    expect([group('callable'), group('addable')]).toEqual(['可调用2', '可添加1'])
    await wrapper.get('[data-testid="current-key"]').setValue('key-2')
    expect([group('callable'), group('addable'), group('historical')]).toEqual(['可调用0', '可添加3', '历史授权0'])
    wrapper.unmount()
  })

  it('cleans every unavailable authorization at once and refreshes the key', async () => {
    vi.mocked(studentAPI.models).mockResolvedValue({
      common_models: [...callableModels(), fixture.model('gpt-6.1-terra', true)],
      library_models: [],
    } as never)
    vi.mocked(studentAPI.keys)
      .mockResolvedValueOnce([activeKey([...callableModels(), ...maintainedModels()])] as never)
      .mockResolvedValueOnce([activeKey(callableModels())] as never)
    const remaining = new Set([...callableIDs, ...maintainedIDs])
    vi.mocked(studentAPI.removeKeyModels).mockImplementation(async (_, [id]) => {
      remaining.delete(id)
      return { model_ids: [...remaining], removed_model_ids: [id] }
    })
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'historical')

    await wrapper.get('[data-testid="cleanup-maintenance"]').trigger('click')
    await flushPromises()

    expect(window.confirm).toHaveBeenCalledWith('从当前 Key「我的 Key」清理 5 个不可用授权？')
    expect(studentAPI.removeKeyModels).toHaveBeenCalledTimes(5)
    for (const id of maintainedIDs) expect(studentAPI.removeKeyModels).toHaveBeenCalledWith('key-1', [id], true)
    expect(studentAPI.keys).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-testid="model-summary"]').text())
      .toBe('当前 Key 已授权 4 个模型')
    expect(wrapper.findAll('[data-model]')).toHaveLength(0)
    wrapper.unmount()
  })

  it('keeps the authorization list when bulk cleanup fails', async () => {
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [...callableModels(), fixture.model('gpt-6.1-terra', true)],
      library_models: [],
    } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([...callableModels(), ...maintainedModels()])] as never)
    vi.mocked(studentAPI.removeKeyModels).mockRejectedValue(new APIError('服务暂不可用', 503, 'DEPENDENCY_UNAVAILABLE'))
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'historical')

    await wrapper.get('[data-testid="cleanup-maintenance"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toContain('服务暂不可用')
    expect(studentAPI.removeKeyModels).toHaveBeenCalledTimes(5)
    expect(studentAPI.keys).toHaveBeenCalledTimes(1)
    expect(wrapper.findAll('[data-model]')).toHaveLength(5)
    wrapper.unmount()
  })

  it('explains historical Terra, probe failure, directory uncertainty and teacher disablement separately', async () => {
    const terra = maintainedModel('gpt-6.1-terra', {
      availability_state: 'channel_unavailable', availability_reason: '最近一次成功扫描的渠道目录未列出该模型。',
    })
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([
      terra,
      maintainedModel('probe-failed', { availability_state: 'probe_failed' }),
      maintainedModel('teacher-disabled', { availability_state: 'disabled', status: 'inactive' }),
      maintainedModel('directory-failed', { availability_state: 'unverified', route_ready: false }),
    ])] as never)
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'historical')
    const card = wrapper.get('[data-model="gpt-6.1-terra"]')
    expect(card.get('[data-testid="model-availability"]').text()).toBe('当前渠道未开放 · 历史授权')
    expect(card.get('[data-testid="model-unavailable-reason"]').text()).toContain('成功扫描')
    expect(card.text()).not.toContain('维护中')
    await card.findAll('button').find(button => button.text() === '查看详情')!.trigger('click')
    expect(card.get('dl').text()).toContain('gpt-6.1-terra')
    expect(wrapper.get('[data-model="probe-failed"] [data-testid="model-availability"]').text()).toBe('暂时维护 · 线路故障')
    expect(wrapper.get('[data-model="teacher-disabled"] [data-testid="model-availability"]').text()).toBe('老师停用')
    await showGroup(wrapper, 'unverified')
    expect(wrapper.get('[data-model="directory-failed"] [data-testid="model-availability"]').text()).toBe('待核验')
    wrapper.unmount()
  })

  it('uses per-protocol evidence from the complete directory and retains temporarily unverified grants', async () => {
    const recovering = maintainedModel('catalog-recovering', { availability_state: 'unverified', addable: false })
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('partial'), recovering])] as never)
    vi.mocked(request).mockResolvedValueOnce({ directory: { models: [{
      model_id: 'partial', credit_multiplier: '1.00', raw_entry: {
        availability: 'available', protocols: ['openai_compatible', 'openai_responses'],
        available_protocols: ['openai_responses'], callable_protocols: ['openai_responses'], probe_state: 'passed',
        last_probe_at: '2026-11-29T00:00:00Z',
      },
    }] } })
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.get('[data-testid="model-key-status"]').text()).toContain('当前协议暂不可用')
    await wrapper.get('[data-testid="protocol-select"]').setValue('openai_responses')
    expect(wrapper.get('[data-testid="model-key-status"]').text()).toBe('可调用')
    await showGroup(wrapper, 'historical')
    expect(wrapper.find('[data-testid="cleanup-maintenance"]').exists()).toBe(false)
    await showGroup(wrapper, 'unverified')
    expect(wrapper.get('[data-model="catalog-recovering"]').text()).toContain('待核验')
    wrapper.unmount()
  })

  it('blocks adding from the selected failed protocol and keeps that protocol diagnostic only', async () => {
    const partial = fixture.model('gemini-browser-partial-protocol', true, {
      availability: 'available', availability_state: 'available', route_ready: true, addable: true,
      protocols: ['openai_compatible', 'google_gemini_v1beta'],
      available_protocols: ['openai_compatible'], callable_protocols: ['openai_compatible'],
      addable_protocols: ['openai_compatible'],
    })
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.models).mockResolvedValueOnce({ common_models: [partial], library_models: [] } as never)
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.get('[data-testid="protocol-select"]').setValue('google_gemini_v1beta')
    await showGroup(wrapper, 'maintenance')
    const card = wrapper.get('[data-model="gemini-browser-partial-protocol"]')
    expect(card.get('[data-testid="model-availability"]').text()).toBe('当前协议暂不可用')
    expect(card.get('[data-testid="model-unavailable-reason"]').text())
      .toContain('所选 Google Gemini v1beta 当前不可派发')
    const gemini = card.findAll('[data-testid="protocol-chip"]')
      .find(chip => chip.text().includes('Gemini'))!
    expect(gemini.text()).toContain('不可用')
    expect(card.get('[data-testid="sync-key-model"]').attributes('disabled')).toBeDefined()
    expect(card.get('[data-testid="sync-key-model"]').text()).toBe('暂不可加入')
    expect(studentAPI.addKeyModels).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="protocol-select"]').setValue('openai_compatible')
    await showGroup(wrapper, 'addable')
    const recovered = wrapper.get('[data-model="gemini-browser-partial-protocol"]')
    expect(recovered.get('[data-testid="sync-key-model"]').text()).toBe('添加到我的 Key')
    expect(recovered.get('[data-testid="sync-key-model"]').attributes('disabled')).toBeUndefined()
    vi.mocked(studentAPI.addKeyModels).mockResolvedValueOnce({
      model_ids: [partial.model_id], added_model_ids: [partial.model_id],
    })
    await recovered.get('[data-testid="sync-key-model"]').trigger('click')
    await flushPromises()
    expect(studentAPI.addKeyModels).toHaveBeenCalledExactlyOnceWith('key-1', [partial.model_id], 'openai_compatible')
    wrapper.unmount()
  })

  it('uses the full model IDs after add and remove, including parallel tab changes', async () => {
    const [first, stale, added, other, newer] = ['first', 'stale', 'added', 'other-tab', 'newer-tab']
      .map(id => fixture.model(id))
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [first, stale, added, other, newer], library_models: [],
    } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([first, stale])] as never)
    vi.mocked(studentAPI.addKeyModels).mockResolvedValueOnce({
      model_ids: ['first', 'added', 'other-tab'], added_model_ids: ['added'],
    })
    vi.mocked(studentAPI.removeKeyModels).mockResolvedValueOnce({
      model_ids: ['first', 'newer-tab'], removed_model_ids: ['added'],
    })
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'addable')
    const card = wrapper.get('[data-model="added"]')
    expect(card.get('[data-testid="model-credit-multiplier"]').text()).toBe('模型倍率 1.00×')
    await card.get('[data-testid="sync-key-model"]').trigger('click')
    await flushPromises()
    await showGroup(wrapper, 'callable')
    const visible = () => wrapper.findAll('[data-model]').map(row => row.attributes('data-model')).sort()
    expect(visible()).toEqual(['added', 'first', 'other-tab'])
    await wrapper.get('[data-model="added"] [data-testid="remove-key-model"]').trigger('click')
    await flushPromises()
    expect(visible()).toEqual(['first', 'newer-tab'])
    wrapper.unmount()
  })

  it('shows one page-level error with retry and suppresses initial empty and loading messages', async () => {
    vi.mocked(studentAPI.models).mockRejectedValueOnce(new APIError('目录暂不可用', 503, 'DEPENDENCY_UNAVAILABLE'))
      .mockResolvedValueOnce({ common_models: [], library_models: [] })
    vi.mocked(studentAPI.keys).mockResolvedValue([activeKey([])] as never)
    const wrapper = mountPage()
    await flushPromises()
    const alert = wrapper.get('[role="alert"]')
    expect(alert.text()).toContain('目录暂不可用')
    expect(wrapper.text()).not.toMatch(/正在加载 Key|正在加载模型|还没有模型/)
    await alert.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="model-summary"]').text()).toContain('已授权 0 个模型')
    wrapper.unmount()
  })
})

describe('StudentModels usage without prices', () => {
  it('reads usage and actual balance from the selected Key while keeping project totals separate', async () => {
    const models = [fixture.model('gpt-5.3-codex', false)]
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([
      activeKey(models),
      fixture.key({ id: 'key-2', name: '第二把 Key', status: 'active', models }),
      fixture.key({ id: 'other-project-key', name: '另一项目', status: 'active', models,
        project: { ...fixture.key({}).project, id: 'other-project' } }),
    ] as never)
    window.history.replaceState({}, '', '/?key=key-1')
    vi.mocked(studentAPI.usage).mockResolvedValueOnce({
      ...emptyUsage(),
      models: [{ id: 'gpt-5.3-codex', name: 'GPT-5.3 Codex', credits: '22.50040000000000001', calls: 7 }],
      projects: [{
        project_id: 'project', project_name: 'Project', quota: '200.000', used: '17.50040000000000001', pending: '0.000', available: '182.49959999999999999',
        keys: [
          {
            id: 'key-1', name: '我的 Key', status: 'active', used: '15.00040000000000001', pending: '0.000', available: '0.000',
            available_effective: '0.0005', project_member_available: '182.49959999999999999',
            models: [
              { id: 'gpt-5.3-codex', name: 'gpt-5.3-codex', credits: '10.00040000000000001', calls: 2 },
              { id: 'claude-sonnet-4-5', name: 'claude-sonnet-4-5', credits: '5.000', calls: 1 },
            ],
          },
          {
            id: 'key-2', name: '第二把 Key', status: 'active', used: '2.500', pending: '0.000', available: '80.750',
            models: [{ id: 'gpt-5.3-codex', name: 'gpt-5.3-codex', credits: '2.500', calls: 1 }],
          },
        ],
      }, {
        project_id: 'other-project', project_name: '另一项目', quota: '50.000', used: '10.000', pending: '0.000', available: '40.000',
        keys: [{
          id: 'other-project-key', name: '另一项目', status: 'active', used: '10.000', pending: '0.000',
          models: [{ id: 'gpt-5.3-codex', name: 'gpt-5.3-codex', credits: '10.000', calls: 4 }],
        }],
      }],
    })
    const wrapper = mountPage()
    await flushPromises()

    const card = wrapper.get('[data-model="gpt-5.3-codex"]')
    expect(card.get('[data-testid="model-used"]').text()).toBe('本月已用 10.00040000000000001 积分 · 2 次')
    expect(wrapper.get('[data-testid="key-balance"]').text()).toBe('本项目个人可用积分 0.0005')
    expect(wrapper.get('[data-testid="key-project-member-balance"]').text()).toBe('项目内个人余额 182.49959999999999999')
    expect(wrapper.get('[data-testid="project-balance"]').text()).toBe('各项目个人余额合计 222.49959999999999999')
    expect(card.text()).not.toContain('余额')
    const selector = wrapper.get('[data-testid="current-key"]')
    await selector.setValue('key-2')
    expect(card.get('[data-testid="model-used"]').text()).toBe('本月已用 2.5 积分 · 1 次')
    expect(wrapper.get('[data-testid="key-balance"]').text()).toBe('本项目个人可用积分 80.75')
    expect(wrapper.find('[data-testid="key-project-member-balance"]').exists()).toBe(false)
    await selector.setValue('other-project-key')
    expect(card.get('[data-testid="model-used"]').text()).toBe('本月已用 10 积分 · 4 次')
    expect(wrapper.find('[data-testid="key-balance"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="project-balance"]').text()).toBe('各项目个人余额合计 222.49959999999999999')
    expect(wrapper.get('[data-testid="credit-rate-note"]').text()).toBe('100 积分 = 1 元；金额统一用积分显示。')
    expect(wrapper.text()).not.toContain('点/次')
    expect(wrapper.text()).not.toContain('基础积分')
    expect(wrapper.text()).not.toContain('消耗点数')
    wrapper.unmount()
  })

  it('shows zero credits and zero calls when the usage response has no row for the model', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('gpt-5.3-codex', false)])] as never)
    vi.mocked(studentAPI.usage).mockResolvedValueOnce({
      ...emptyUsage(),
      projects: [{
        project_id: 'project', project_name: 'Project', quota: '200.000', used: '0.000', pending: '0.000', available: '200.000',
        keys: [{ id: 'key-1', name: '我的 Key', status: 'active', used: '0.000', pending: '0.000', models: [] }],
      }],
    })
    const wrapper = mountPage()
    await flushPromises()

    const card = wrapper.get('[data-model="gpt-5.3-codex"]')
    expect(card.get('[data-testid="model-used"]').text()).toBe('本月 0.000 积分 · 0 次')
    expect(wrapper.find('[data-testid="key-balance"]').exists()).toBe(false)
    expect(card.text()).not.toContain('本月 0 积分 ·')
    wrapper.unmount()
  })

  it('shows missing Key usage as unavailable instead of zero', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('gpt-5.3-codex')])] as never)
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.get('[data-testid="model-used"]').text()).toBe('用量暂不可用')
    expect(wrapper.find('[data-testid="key-balance"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps a legacy Key balance available when totals and its model usage are missing', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('gpt-5.3-codex')])] as never)
    vi.mocked(studentAPI.usage).mockResolvedValueOnce({
      month: '2026-11',
      projects: [{
        project_id: 'project', project_name: 'Project', quota: '100.000',
        used: '5.000', pending: '0.500', available: '94.500',
        keys: [{ id: 'key-1', name: '我的 Key', status: 'active', used: '5.000', pending: '0.500', available: '25.000' }],
      }],
    } as unknown as StudentUsageSnapshot)
    const wrapper = mountPage()
    await flushPromises()
    expect(wrapper.get('[data-testid="key-balance"]').text()).toBe('本项目个人可用积分 25')
    expect(wrapper.get('[data-testid="usage-pending-note"]').text()).toContain('全部项目在途占用 0.5 积分')
    expect(wrapper.get('[data-testid="model-used"]').text()).toBe('用量暂不可用')
    wrapper.unmount()
  })

  it('shows zero charged credits with calls instead of calling the model unused', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('gpt-5.3-codex', false)])] as never)
    vi.mocked(studentAPI.usage).mockResolvedValueOnce({
      ...emptyUsage(),
      projects: [{
        project_id: 'project', project_name: 'Project', quota: '200.000', used: '0.000', pending: '0.000', available: '200.000',
        keys: [{
          id: 'key-1', name: '我的 Key', status: 'active', used: '0.000', pending: '0.000', available: '200.000',
          models: [{ id: 'gpt-5.3-codex', name: 'gpt-5.3-codex', credits: '0.000', calls: 3, pending_review_calls: 2 }],
        }],
      }],
    } as never)
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.get('[data-model="gpt-5.3-codex"] [data-testid="model-used"]').text())
      .toBe('本月 0 积分 · 3 次 · 待核 2 笔')
    wrapper.unmount()
  })

  it('shows in-flight credits separately from pending review, including zero reservation', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([fixture.model('gpt-5.3-codex', false)])] as never)
    const usage = emptyUsage()
    vi.mocked(studentAPI.usage).mockResolvedValueOnce({
      ...usage,
      totals: { ...usage.totals, pending_review_calls: 2 },
      projects: [
        { project_id: 'p1', project_name: 'P1', quota: '10.000', used: '0.000', pending: '1.250', in_flight_credits: '1.250', available: '8.750', keys: [] },
        { project_id: 'p2', project_name: 'P2', quota: '10.000', used: '0.000', pending: '0.500', in_flight_credits: '0.500', available: '9.500', keys: [] },
      ],
    } as never)
    const wrapper = mountPage()
    await flushPromises()

    const note = wrapper.get('[data-testid="usage-pending-note"]')
    expect(note.text()).toContain('全部项目在途占用 1.75 积分')
    expect(note.text()).toContain('全部项目待核 2 笔（预留 0 积分）')
    expect(wrapper.text()).not.toContain('本月未使用')
    wrapper.unmount()
  })
})

describe('StudentModels protocol guidance', () => {
  it('shows supported protocols and suggests alternatives for a mismatch', async () => {
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [
        { ...fixture.model('gpt-5.3-codex'), supported_protocols: ['openai_compatible', 'openai_responses'] },
        { ...fixture.model('claude-sonnet-4-5'), supported_protocols: ['anthropic'] },
      ],
      library_models: [],
    } as never)
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'addable')

    const chips = wrapper.findAll('[data-testid="protocol-chip"]').map(chip => chip.text())
    expect(chips).toContain('Chat')
    expect(chips).toContain('Responses')
    expect(chips).toContain('Anthropic')
    let warnings = wrapper.findAll('[data-testid="protocol-alternatives"]')
    expect(warnings).toHaveLength(1)
    expect(warnings[0].text()).toContain('Anthropic Messages')
    expect(wrapper.get('[data-testid="protocol-note"]').text()).toContain('网关不做协议转换')

    await wrapper.get('[data-testid="protocol-select"]').setValue('anthropic')
    warnings = wrapper.findAll('[data-testid="protocol-alternatives"]')
    expect(warnings).toHaveLength(1)
    expect(warnings[0].text()).toContain('OpenAI Chat / Completions')
    wrapper.unmount()
  })

  it('reads protocols and the recommended protocol from the model response instead of guessing by name', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey()] as never)
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [
        { ...fixture.model('claude-sonnet-4-5'), protocols: ['openai_compatible'], recommended_protocol: 'openai_compatible' },
        { ...fixture.model('gpt-5.3-codex'), protocols: ['openai_compatible', 'openai_responses'], recommended_protocol: 'openai_responses' },
        { ...fixture.model('deepseek-chat'), protocols: ['anthropic'], recommended_protocol: 'anthropic' },
        { ...fixture.model('gemini-2.5-pro'), protocols: ['openai_compatible'], recommended_protocol: null },
      ],
      library_models: [],
    } as never)
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'addable')

    const recommendations = wrapper.findAll('[data-testid="recommended-protocol"]').map(chip => chip.text())
    expect(recommendations.sort()).toEqual(['推荐 Anthropic Messages', '推荐 OpenAI Chat', '推荐 OpenAI Responses'])
    const claude = wrapper.get('[data-model="claude-sonnet-4-5"]')
    expect(claude.findAll('[data-testid="protocol-chip"]').map(chip => chip.text())).toEqual(['Chat'])
    expect(wrapper.text().match(/网关不做协议转换/g)).toHaveLength(1)
    wrapper.unmount()
  })

  it('marks models without a usable route and explains why they cannot be used yet', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [{ ...fixture.model('claude-sonnet-4-5'), route_ready: false }],
      library_models: [],
    } as never)
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'maintenance')

    expect(wrapper.get('[data-testid="model-availability"]').text()).toBe('暂时维护')
    const reason = wrapper.get('[data-testid="model-unavailable-reason"]').text()
    expect(reason).toContain('等待老师恢复线路')
    const sync = wrapper.get('[data-testid="sync-key-model"]')
    expect(sync.attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('shows the backend availability reason and refuses to add a maintenance model', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.models).mockResolvedValueOnce({
      common_models: [{
        ...fixture.model('claude-sonnet-4-5'),
        protocols: ['anthropic'], recommended_protocol: null,
        availability: 'maintenance', availability_reason: '维护中。所有已配置线路最近一次探活均失败。',
      }],
      library_models: [],
    } as never)
    const wrapper = mountPage()
    await flushPromises()
    await showGroup(wrapper, 'maintenance')

    const card = wrapper.get('[data-model="claude-sonnet-4-5"]')
    expect(card.get('[data-testid="model-availability"]').text()).toBe('暂时维护')
    expect(card.get('[data-testid="model-unavailable-reason"]').text()).toBe('维护中。所有已配置线路最近一次探活均失败。')
    expect(card.find('[data-testid="recommended-protocol"]').exists()).toBe(false)
    expect(card.get('[data-testid="sync-key-model"]').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })
})

describe('StudentModels catalog dialog', () => {
  const base = {
    display_name: null,
    description: null,
    owned_by: null,
    upstream_object: null,
    upstream_created_at: null,
    provider_name: 'gpt',
    credit_multiplier: '1.00',
    raw_entry: {},
  }

  async function openCatalog(wrapper: ReturnType<typeof mountPage>) {
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '检索添加')!.trigger('click')
    await flushPromises()
    return wrapper.get('.student-model-catalog')
  }

  function result(modelIDs: string[], page = 1, total = modelIDs.length): StudentModelCatalogPage {
    return { items: modelIDs.map(model_id => ({ ...base, model_id })), page, page_size: 20, total }
  }

  it('shows callable, unverified and maintenance coverage plus catalogue warnings', async () => {
    const unverified = fixture.model('claude-opus-4', false, { availability: 'unverified', availability_reason: '还没有通过探活。' })
    const maintenance = fixture.model('gemini-2.5-pro', false, { availability: 'maintenance', availability_reason: '维护中。' })
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([
      fixture.model('gpt-5.3-codex', false),
      unverified,
      maintenance,
    ])] as never)
    vi.mocked(studentAPI.modelCatalog).mockResolvedValueOnce({
      items: [
        { ...base, model_id: 'gpt-5.3-codex', supported_protocols: ['openai_compatible', 'openai_responses'],
          raw_entry: { availability_state: 'available', recommended_protocol: 'openai_responses' } },
        { ...base, model_id: 'deepseek-chat', supported_protocols: ['openai_compatible', 'openai_responses'] },
        { ...base, model_id: 'claude-opus-4', supported_protocols: ['anthropic'], availability: 'unverified', availability_reason: '还没有通过探活。' },
        { ...base, model_id: 'gemini-2.5-pro', availability: 'maintenance', availability_reason: '维护中。' },
        { ...base, model_id: 'maintenance-new', availability: 'maintenance', availability_reason: '维护中。' },
        { ...base, model_id: 'unverified-new', availability: 'unverified', availability_reason: '还没有通过探活。' },
      ],
      page: 1,
      page_size: 20,
      total: 6,
    } as never)
    const wrapper = mountPage()
    const dialog = await openCatalog(wrapper)
    expect(dialog.get('[data-testid="catalog-key-note"]').text()).toBe('当前 Key 我的 Key')
    for (const row of dialog.findAll('.catalog-row')) {
      expect(row.get('.catalog-row-heading strong').text()).toBeTruthy()
      expect(row.findAll('.catalog-row-meta dt').map(label => label.text()))
        .toEqual(['厂商', '本月用量', '协议', '状态'])
      const action = row.find('[data-testid="catalog-add"]')
      if (action.exists()) expect(action.element.parentElement).toBe(row.get('.catalog-row-heading').element)
    }
    expect(dialog.get('.catalog-protocol .recommend').text()).toBe('Responses · 推荐')
    const coverage = dialog.findAll('[data-testid="catalog-key-coverage"]')
    expect(coverage.map(chip => chip.text())).toEqual([
      '可调用', '未加入', '待核验', '暂时维护', '暂时维护', '待核验',
    ])
    expect(dialog.findAll('[data-testid="catalog-joined"]')).toHaveLength(3)
    expect(coverage[2].classes()).toContain('warn')
    expect(coverage[3].classes()).toContain('unavailable')
    expect(coverage[2].attributes('title')).toContain('还没有通过探活')
    const addButtons = dialog.findAll('[data-testid="catalog-add"]')
    expect(addButtons.map(button => button.attributes('aria-label'))).toEqual([
      '加入 deepseek-chat 到当前 Key', '加入 unverified-new 到当前 Key',
    ])
    expect(addButtons.every(button => !button.attributes('disabled'))).toBe(true)
    wrapper.unmount()
  })

  it('debounces input and discards a late response even when its request ignores cancellation', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey()] as never)
    let resolveOld!: (value: StudentModelCatalogPage) => void
    const old = new Promise<StudentModelCatalogPage>(resolve => { resolveOld = resolve })
    vi.mocked(studentAPI.modelCatalog).mockReturnValueOnce(old).mockResolvedValueOnce(result(['gpt-6.1-terra']))
    const wrapper = mountPage()
    const dialog = await openCatalog(wrapper)
    const input = dialog.get('input[type="search"]')
    await input.setValue('ter')
    await vi.advanceTimersByTimeAsync(150)
    await input.setValue('  terra ')
    await vi.advanceTimersByTimeAsync(274)
    expect(studentAPI.modelCatalog).toHaveBeenCalledTimes(1)
    expect(vi.mocked(studentAPI.modelCatalog).mock.calls[0][3]?.aborted).toBe(true)
    expect(dialog.get('[aria-busy]').attributes('aria-busy')).toBe('true')
    await vi.advanceTimersByTimeAsync(1)
    await flushPromises()
    expect(studentAPI.modelCatalog).toHaveBeenLastCalledWith('terra', 1, 20, expect.any(AbortSignal))
    expect(dialog.find('[data-catalog-model="gpt-6.1-terra"]').exists()).toBe(true)
    resolveOld(result(['obsolete']))
    await flushPromises()
    expect(dialog.find('[data-catalog-model="obsolete"]').exists()).toBe(false)
    expect(dialog.get('nav').text()).toContain('第 1–1 条 / 共 1 条')
    wrapper.unmount()
  })

  it('keeps pagination and search outside the scrolling results and resets scroll on page changes', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey()] as never)
    vi.mocked(studentAPI.modelCatalog)
      .mockResolvedValueOnce(result(Array.from({ length: 20 }, (_, i) => `model-${i + 1}`), 1, 21))
      .mockResolvedValueOnce(result(['model-21'], 2, 21))
    const wrapper = mountPage()
    const dialog = await openCatalog(wrapper)
    const results = dialog.get('.catalog-results')
    const nav = dialog.get('nav')
    expect(results.element.previousElementSibling).toBe(dialog.get('.catalog-search').element)
    expect(results.element.nextElementSibling).toBe(nav.element)
    expect(nav.text()).toContain('第 1–20 条 / 共 21 条')
    const [previousPage, nextPage] = nav.findAll('button')
    expect(previousPage.text()).toBe('上一页')
    expect(previousPage.attributes('disabled')).toBeDefined()
    results.element.scrollTop = 150
    await nextPage.trigger('click')
    expect(results.element.scrollTop).toBe(0)
    await flushPromises()
    expect(nav.text()).toContain('第 21–21 条 / 共 21 条')
    expect(nextPage.text()).toBe('下一页')
    expect(nextPage.attributes('disabled')).toBeDefined()
    expect(previousPage.attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })

  it('lays out the same result as a card with touch-sized actions at the narrow breakpoint', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey()] as never)
    vi.mocked(studentAPI.modelCatalog).mockResolvedValueOnce(result(['long-model-name']))
    const wrapper = mountPage()
    const dialog = await openCatalog(wrapper)
    const row = dialog.get('.catalog-row').element
    const metadata = dialog.get('.catalog-row-meta').element
    const button = dialog.get('[data-testid="catalog-add"]').element
    const documentSource = new DOMParser().parseFromString(studentModelsSource, 'text/html')
    const style = document.createElement('style')
    style.textContent = documentSource.querySelector('style[scoped]')!.textContent
    document.head.append(style)
    try {
      // jsdom parses media rules but does not apply them at a viewport width.
      const narrow = Array.from(style.sheet!.cssRules).find((rule): rule is CSSMediaRule =>
        rule instanceof CSSMediaRule && rule.conditionText === '(max-width: 800px)')
      expect(narrow).toBeDefined()
      const rules = Array.from(narrow!.cssRules).filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule)
      const card = rules.find(rule => row.matches(rule.selectorText))
      expect(card?.style.getPropertyValue('border-radius')).toBe('12px')
      expect(rules.find(rule => metadata.matches(rule.selectorText))?.style.getPropertyValue('grid-template-columns'))
        .toBe('repeat(2, minmax(0, 1fr))')
      expect(getComputedStyle(button).minHeight).toBe('44px')
      expect(getComputedStyle(button.parentElement!).gridTemplateColumns).toBe('minmax(0, 1fr) auto')
    } finally {
      style.remove()
      wrapper.unmount()
    }
  })

  it('shows separate loading, failure and empty states', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey()] as never)
    vi.mocked(studentAPI.modelCatalog).mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(result([]))
    const wrapper = mountPage()
    const dialog = await openCatalog(wrapper)
    expect(dialog.get('[role="alert"]').text()).toContain('目录读取失败')
    expect(dialog.text()).not.toContain('暂无匹配模型')
    await dialog.get('.catalog-message button').trigger('click')
    await flushPromises()
    expect(dialog.get('.catalog-results [role="status"]').text()).toBe('暂无匹配模型')
    expect(dialog.find('[role="alert"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('adds directly to the key and explains the authorization failure before a retry', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.modelCatalog).mockResolvedValueOnce({
      items: [{ ...base, model_id: 'deepseek-chat', supported_protocols: ['openai_compatible'] }],
      page: 1, page_size: 20, total: 1,
    } as never)
    vi.mocked(studentAPI.addKeyModels)
      .mockRejectedValueOnce(new APIError('model has no usable route for this API key', 409, 'MODEL_NOT_READY'))
      .mockResolvedValueOnce({ model_ids: ['deepseek-chat'], added_model_ids: ['deepseek-chat'] })
    const wrapper = mountPage()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '检索添加')!.trigger('click')
    await flushPromises()

    await wrapper.get('[data-testid="catalog-add"]').trigger('click')
    await flushPromises()
    expect(studentAPI.addKeyModels).toHaveBeenLastCalledWith('key-1', ['deepseek-chat'], 'openai_compatible')
    expect(studentAPI.addModel).not.toHaveBeenCalled()
    expect(wrapper.get('[role="alert"]').text()).toContain('没有可用线路')
    expect(wrapper.get('[data-testid="catalog-key-coverage"]').text()).toBe('未加入')

    await wrapper.get('[data-testid="catalog-add"]').trigger('click')
    await flushPromises()
    expect(studentAPI.addModel).not.toHaveBeenCalled()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="catalog-key-coverage"]').text()).toBe('可调用')
    wrapper.unmount()
  })

  it('labels a degraded catalogue row and keeps the warning after adding it', async () => {
    vi.mocked(studentAPI.keys).mockResolvedValueOnce([activeKey([])] as never)
    vi.mocked(studentAPI.modelCatalog).mockResolvedValueOnce({
      items: [{
        ...base, model_id: 'gpt-6.2-astra', supported_protocols: ['openai_compatible'],
        availability: 'degraded', availability_reason: '最近一次探活失败，但该模型此前长期可用；仍可尝试调用，请求可能失败。',
      }],
      page: 1, page_size: 20, total: 1,
    } as never)
    vi.mocked(studentAPI.addKeyModels).mockResolvedValueOnce({ model_ids: ['gpt-6.2-astra'], added_model_ids: ['gpt-6.2-astra'] })
    const wrapper = mountPage()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '检索添加')!.trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="catalog-key-coverage"]').text()).toBe('可用 · 探活异常')
    expect(wrapper.find('[data-testid="catalog-joined"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="catalog-key-coverage"]').attributes('title')).toContain('请求可能失败')
    const add = wrapper.get('[data-testid="catalog-add"]')
    expect(add.attributes('disabled')).toBeUndefined()
    expect(add.text()).toBe('加入当前 Key')
    await add.trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="catalog-key-coverage"]').text()).toBe('可调用 · 探活异常')
    expect(wrapper.get('[data-testid="catalog-joined"]').text()).toBe('已加入')
    expect(wrapper.find('[data-testid="catalog-add"]').exists()).toBe(false)
    wrapper.unmount()
  })
})
