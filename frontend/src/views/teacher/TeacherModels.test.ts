import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import TeacherModels from './TeacherModels.vue'
import { teacherAPI } from '../../api/teacher'

vi.mock('vue-router', () => ({ useRoute: () => ({ query: {} }), useRouter: () => ({ replace: vi.fn() }) }))
vi.mock('../../api/teacher', () => ({
  teacherAPI: {
    models: vi.fn(),
    providers: vi.fn(),
    model: vi.fn(),
    providerCatalogCandidates: vi.fn(),
    createModel: vi.fn(),
    updateModel: vi.fn(),
    createBinding: vi.fn(),
    updateBinding: vi.fn(),
    probeBindingRoute: vi.fn(),
    beichenOverview: vi.fn(),
    modelUsage: vi.fn(),
  },
}))

const AppDialogStub = { props: ['open', 'title'], emits: ['update:open'], template: '<div v-if="open" role="dialog" :aria-label="title"><h2>{{title}}</h2><slot/></div>' }
const mountView = () => mount(TeacherModels, { global: { stubs: { LoadingRegion: { template: '<div><slot/></div>' }, AppDialog: AppDialogStub, StatusBadge: true, RouterLink: true } } })

describe('TeacherModels', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    const model = {
      model_id: 'm1', display_name: 'M1', description: 'Upstream description', category: 'text' as const,
      capabilities: [], input_modalities: [], output_modalities: [], context_window: null,
      max_input_tokens: null, max_output_tokens: null, is_common: true, status: 'active' as const,
      route_ready: true, credit_multiplier: '0.00',
    }
    vi.mocked(teacherAPI.models).mockResolvedValue([model])
    vi.mocked(teacherAPI.model).mockResolvedValue({ model, bindings: [] })
    vi.mocked(teacherAPI.providers).mockResolvedValue([{ id: 'provider-1', name: 'Relay', base_url: 'https://example.com', status: 'active', credential_configured: true, created_at: '2026-08-31T00:00:00Z', updated_at: '2026-08-31T00:00:00Z' }])
    vi.mocked(teacherAPI.providerCatalogCandidates).mockResolvedValue({ items: [], page: 1, page_size: 20, total: 0 })
  })

  it('opens governance step directly without quick-fill dialog', async () => {
    const wrapper = mountView()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '配置')!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('治理配置')
    expect(wrapper.text()).toContain('Upstream description')
    expect(wrapper.text()).not.toContain('基础配置已有默认值')
    expect(wrapper.text()).not.toContain('输入模态')
    expect(wrapper.text()).not.toContain('一键配置')
  })

  it('把搜索命中的作废型号链接到顶层历史页', async () => {
    vi.mocked(teacherAPI.providers).mockResolvedValue([{
      id: 'north', name: '北辰', base_url: 'https://api.beichenapi.com', status: 'active',
      credential_configured: true, created_at: '', updated_at: '',
    }])
    vi.mocked(teacherAPI.beichenOverview).mockResolvedValue({
      models: [], datasets: [], comparison: [], model_catalog: [
        { model: 'gemini-old-a', retired: true }, { model: 'gemini-old-b', retired: true },
      ],
    })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.findAll('.segmented button').map(button => button.text())).toEqual(['常用模型', '全部模型', '已作废（2）'])
    expect(wrapper.find('[data-retired-model]').exists()).toBe(false)
    await wrapper.get('input[placeholder="名称或 model_id"]').setValue('old-b')
    await wrapper.findAll('button').find(button => button.text() === '查看匹配的已作废型号（1）')!.trigger('click')
    expect(wrapper.findAll('[data-retired-model]').map(row => row.attributes('data-retired-model'))).toEqual(['gemini-old-b'])
    expect(wrapper.text()).not.toContain('新增模型')
    wrapper.unmount()
  })

  it('opens route editor from governance step', async () => {
    vi.mocked(teacherAPI.model).mockResolvedValue({
      model: {
        model_id: 'm1', display_name: 'M1', description: 'Upstream description', category: 'text' as const,
        capabilities: [], input_modalities: [], output_modalities: [], context_window: null,
        max_input_tokens: null, max_output_tokens: null, is_common: true, status: 'active' as const,
        route_ready: true, credit_multiplier: '0.00', binding_revisions: { openai_compatible: 'a'.repeat(64) },
      },
      bindings: [{
        id: 'binding-1', model_id: 'm1', provider_id: 'provider-1', upstream_model_name: 'm1',
        adapter: 'openai_compatible', priority: 100, status: 'active', created_at: '2026-08-31T00:00:00Z', updated_at: '2026-08-31T00:00:00Z',
      }],
    })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '配置')!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('路由')
    await wrapper.findAll('button').find(button => button.text().includes('编辑路由'))!.trigger('click')
    const editor = wrapper.get('[role="dialog"][aria-label="编辑路由"]')
    await editor.get('input[type="number"]').setValue(0)
    await editor.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateBinding).toHaveBeenCalledExactlyOnceWith('binding-1', {
      upstream_model_name: 'm1', adapter: 'openai_compatible', priority: 0, status: 'active',
      expected_binding_revisions: { openai_compatible: 'a'.repeat(64) },
    })
    expect(teacherAPI.probeBindingRoute).not.toHaveBeenCalled()
    expect(teacherAPI.createBinding).not.toHaveBeenCalled()
  })

  it('creates the first route from the new model wizard and waits for explicit publication', async () => {
    const pending = {
      model_id: 'first-model', display_name: 'First model', route_ready: false, credit_multiplier: '1.00',
      category: 'text' as const, capabilities: [], input_modalities: ['text'], output_modalities: ['text'],
      is_common: false, status: 'pending_configuration' as const,
    }
    const binding = {
      id: 'first-binding', model_id: 'first-model', provider_id: 'provider-1', upstream_model_name: 'first-model',
      adapter: 'openai_responses' as const, priority: 100, status: 'active' as const, created_at: '', updated_at: '',
    }
    vi.mocked(teacherAPI.createModel).mockResolvedValueOnce(pending)
    vi.mocked(teacherAPI.model).mockResolvedValueOnce({ model: pending, bindings: [] })
      .mockResolvedValueOnce({ model: { ...pending, route_ready: true }, bindings: [binding] })
    vi.mocked(teacherAPI.createBinding).mockResolvedValueOnce(binding)
    vi.mocked(teacherAPI.probeBindingRoute).mockRejectedValueOnce(new Error('fixture rejected Chat'))
      .mockResolvedValueOnce({ endpoint: 'responses', path: '/v1/responses', adapter: 'openai_responses', http_status: 200, ok: true, duration_ms: 1 })
      .mockResolvedValueOnce({ endpoint: 'messages', path: '/v1/messages', adapter: 'anthropic', http_status: 404, ok: false, duration_ms: 1 })
    const wrapper = mountView()
    await flushPromises()
    const click = (name: string) => wrapper.findAll('button').find(button => button.text() === name)!.trigger('click')
    await click('新增模型')
    const inputs = wrapper.get('[aria-label="新增模型"]').findAll('input')
    await inputs[0].setValue('first-model')
    await inputs[1].setValue('First model')
    await click('下一步')
    await wrapper.get('[inputmode="decimal"]').setValue('1.00')
    await click('保存并继续')
    await flushPromises()
    expect(teacherAPI.createModel).toHaveBeenCalledWith(expect.objectContaining({ status: 'pending_configuration' }))
    expect(wrapper.findAll('button').find(button => button.text() === '启用模型')!.attributes('disabled')).toBeDefined()
    await click('新增路由')
    await wrapper.get('[aria-label="新增路由"] form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.createBinding).toHaveBeenCalledExactlyOnceWith('first-model',
      expect.objectContaining({ provider_id: 'provider-1', probed_adapters: ['openai_responses'], expected_binding_revisions: {} }))
    expect(wrapper.findAll('button').find(button => button.text() === '启用模型')!.attributes('disabled')).toBeUndefined()
    expect(teacherAPI.updateModel).not.toHaveBeenCalled()
    await click('启用模型')
    await flushPromises()
    expect(teacherAPI.updateModel).toHaveBeenCalledExactlyOnceWith({
      model_id: 'first-model', status: 'active', credit_multiplier: '1.00',
    })
  })

  it('advances to enable step after save and continue', async () => {
    vi.mocked(teacherAPI.updateModel).mockResolvedValue({
      model_id: 'm1', display_name: 'M1', description: 'Upstream description', category: 'text' as const,
      capabilities: [], input_modalities: [], output_modalities: [], context_window: null,
      max_input_tokens: null, max_output_tokens: null, is_common: true, status: 'pending_configuration' as const,
      route_ready: true, credit_multiplier: '0.00',
    })
    vi.mocked(teacherAPI.model).mockResolvedValue({
      model: {
        model_id: 'm1', display_name: 'M1', description: 'Upstream description', category: 'text' as const,
        capabilities: [], input_modalities: [], output_modalities: [], context_window: null,
        max_input_tokens: null, max_output_tokens: null, is_common: true, status: 'pending_configuration' as const,
        route_ready: true, credit_multiplier: '0.00',
      },
      bindings: [],
    })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '配置')!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '保存并继续')!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('启用模型')
    expect(wrapper.text()).not.toContain('保存并继续')
    expect(wrapper.text()).toContain('尚未设置计费倍率，请填写至少 0.01')
    expect(teacherAPI.updateModel).toHaveBeenCalledWith(expect.not.objectContaining({ credit_multiplier: expect.anything() }))
  })

  it('提示历史零倍率并拒绝输入零、负数和过小的小数', async () => {
    const wrapper = mountView()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '配置')!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('历史 0 倍率已保留')
    const field = wrapper.get<HTMLInputElement>('[inputmode="decimal"]')
    const save = wrapper.findAll('button').find(button => button.text() === '保存并继续')!
    for (const value of ['0', '0.00', '-0.01', '0.004']) {
      await field.setValue(value)
      await field.trigger('blur')
      expect(field.element.value).toBe(value)
      expect(field.attributes('aria-invalid')).toBe('true')
      expect(save.attributes('disabled')).toBeDefined()
      await save.trigger('click')
    }
    expect(teacherAPI.updateModel).not.toHaveBeenCalled()
    await field.setValue('0.01')
    expect(save.attributes('disabled')).toBeUndefined()
    await save.trigger('click')
    expect(teacherAPI.updateModel).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ credit_multiplier: '0.01' }))
  })

  it.each([
    ['0.001', '倍率 0.001 低于 0.01，请先修正'],
    ['1.251', '倍率 1.251 超过两位小数，请先修正'],
  ])('在启用步骤直接修正旧倍率 %s 后启用', async (stored, problem) => {
    const model = {
      model_id: 'm1', display_name: 'M1', description: 'Upstream description', category: 'text' as const,
      capabilities: [], input_modalities: [], output_modalities: [], context_window: null,
      max_input_tokens: null, max_output_tokens: null, is_common: false, status: 'inactive' as const,
      route_ready: true, credit_multiplier: stored,
    }
    vi.mocked(teacherAPI.models).mockResolvedValue([model])
    vi.mocked(teacherAPI.model).mockResolvedValue({ model, bindings: [] })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.findAll('button').find(button => button.text() === '配置')!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find(button => button.classes().includes('wizard-step') && button.text().includes('启用'))!.trigger('click')
    expect(wrapper.text()).toContain(problem)
    const field = wrapper.get<HTMLInputElement>('[data-enable-multiplier]')
    expect(field.element.value).toBe(stored)
    expect(field.attributes('aria-invalid')).toBe('true')
    const enable = wrapper.findAll('button').find(button => button.text() === '启用模型')!
    expect(enable.attributes('disabled')).toBeDefined()
    await field.setValue('0.01')
    expect(field.attributes('aria-invalid')).toBe('false')
    expect(enable.attributes('disabled')).toBeUndefined()
    await enable.trigger('click')
    await flushPromises()
    expect(teacherAPI.updateModel).toHaveBeenCalledExactlyOnceWith({
      model_id: 'm1', status: 'active', credit_multiplier: '0.01',
    })
  })
})
