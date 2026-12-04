import { enableAutoUnmount, flushPromises, mount, RouterLinkStub } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { routeLocationKey } from 'vue-router'
import type { Provider, ProviderCredential } from '../../api/types'
import BeichenReconcile from './BeichenReconcile.vue'
import TeacherProviders from './TeacherProviders.vue'

const api = vi.hoisted(() => ({
  providers: vi.fn(), beichenOverview: vi.fn(), beichenAliases: vi.fn(), putBeichenAlias: vi.fn(),
  createProviderCredential: vi.fn(), updateProviderCredential: vi.fn(), requestBeichenProbes: vi.fn(),
}))
const channelAPI = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('../../api/teacher', () => ({ teacherAPI: api }))
vi.mock('../../api/client', async importOriginal => ({
  ...await importOriginal<typeof import('../../api/client')>(),
  ...channelAPI,
}))
const Dialog = defineComponent({
  props: ['open', 'title'], inheritAttrs: false, emits: ['update:open', 'close-auto-focus'],
  template: '<slot name="trigger" /><section v-if="open" role="dialog" :aria-label="title"><slot /></section>',
})
enableAutoUnmount(afterEach)

function provider(id: string, baseUrl = 'https://api.beichenapi.com'): Provider {
  return {
    id, name: id, base_url: baseUrl, status: 'active', credential_configured: true,
    created_at: '', updated_at: '',
  }
}

function view() {
  return mount(TeacherProviders, {
    attachTo: document.body,
    global: {
      provide: { [routeLocationKey as symbol]: { name: 'teacher-providers', query: {} } },
      stubs: { AppDialog: Dialog, RouterLink: RouterLinkStub, BeichenReconcile: true },
    },
  })
}

beforeEach(() => {
  for (const mock of Object.values({ ...api, ...channelAPI })) mock.mockReset()
})

function button(wrapper: ReturnType<typeof view>, label: string) {
  return wrapper.findAll('button').find(item => item.text() === label)!
}

async function openSettings(wrapper: ReturnType<typeof view>) {
  await button(wrapper, '供应商设置').trigger('click')
  await flushPromises()
}

describe('渠道切换向导', () => {
  const credential = (id: string, label: string, status: ProviderCredential['status']) => ({
    id, provider_id: 'north', label, status, credential_configured: true, created_at: '', updated_at: '',
  })
  const oldKey = credential('old', 'Claude 原渠道', 'inactive')
  const newKey = credential('next', 'Claude 新渠道', 'active')
  const sync = (state: string) => ({ catalog: state, prices: state, billing: state, usage: state })
  const model = {
    model: 'claude-fable-5', ready_count: 0, losing_route_count: 0, loses_last_route: false,
    routes: [{ adapter: 'anthropic', upstream_model: 'claude-fable-5', credential_id: 'old', credential_label: oldKey.label, ready: false, stale: true }],
  }

  it('保存新 Key 后自动读取预览，显示缺价和协议原因，等确认后才换线', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    api.providers.mockResolvedValue([{ ...provider('north'), credentials: [oldKey] }])
    api.beichenOverview.mockResolvedValue({ model_catalog: [], comparison: [], credentials: [
      { credential_id: 'next', label: newKey.label, status: 'active', health: {
        available_dimensions: 2,
        credential: { state: 'available', message: '凭据正常' },
        catalog: { state: 'available', message: '目录正常' },
        pricing: { state: 'unavailable', message: '缺价', action: 'sync' },
        probe: { state: 'pending', message: '等待首次探活', action: 'probe' },
      } },
      { credential_id: 'old', label: oldKey.label, status: 'inactive', health: { available_dimensions: 0 } },
    ] })
    let added = false
    let synced = false
    let confirmed = false
    const route = { upstream_model: model.model, priority: 7, status: 'active' }
    const changes = [{
      action: 'update', adapter: 'anthropic', binding_id: 'binding', school_model: model.model,
      before: { ...route, credential_id: 'old', credential_label: oldKey.label },
      after: { ...route, credential_id: 'next', credential_label: newKey.label },
    }]
    channelAPI.get.mockImplementation((url: string) => ({
      credentials: [
        { credential_id: 'old', label: oldKey.label, status: oldKey.status, sync: sync('inactive') },
        ...(added ? [{ credential_id: 'next', label: newKey.label, status: newKey.status, sync: sync(synced ? 'ready' : 'pending') }] : []),
      ],
      counts: { enabled_keys: added ? 1 : 0, enabled_models: 1, maintenance_models: confirmed ? 0 : 1, stale_routes: confirmed ? 0 : 1 },
      models: confirmed ? [] : [model],
      preview: synced && url.includes('to_credential_id=next') ? {
        preview: true, preview_token: 'preview-token', changes: confirmed ? [] : changes,
        blockers: [
          { school_model: 'other', adapter: 'anthropic', code: 'missing_price', message: '接替渠道缺少可计算报价。' },
          { school_model: 'other', adapter: 'openai_responses', code: 'missing_protocol', message: '接替渠道未登记这条线路使用的协议。' },
        ],
      } : null,
    }))
    api.createProviderCredential.mockImplementation(async () => {
      added = true
      return newKey
    })
    channelAPI.post.mockImplementation(async (url: string) => {
      if (url.endsWith('/sync')) return { synced: true }
      confirmed = true
      return { preview: false, changes }
    })
    const wrapper = view()
    await flushPromises()
    await openSettings(wrapper)
    await wrapper.findAll('button').find(button => button.text() === '渠道切换向导')!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[aria-label="渠道切换向导"]')
    const button = (label: string) => dialog.findAll('button').find(element => element.text() === label)!
    expect(dialog.get('[aria-label="受影响模型"]').text().replace(/\s+/gu, ' ')).toContain('claude-fable-5 · 0 条可用线路 · 维护中')
    await button('添加接替 Key').trigger('click')
    const form = dialog.get('form')
    const [name, key] = form.findAll('input')
    await name.setValue(newKey.label)
    await key.setValue('sk-local-fixture')
    await form.trigger('submit')
    await flushPromises()
    expect(api.createProviderCredential).toHaveBeenCalledWith('north', {
      label: newKey.label, credential: 'sk-local-fixture', status: 'active', replaces_credential_id: 'old',
    })
    expect(dialog.text()).toContain('等待同步')
    expect(dialog.find('[aria-label="重绑预览"]').exists()).toBe(false)
    expect(channelAPI.post).not.toHaveBeenCalled()
    synced = true
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    const preview = dialog.get('[aria-label="重绑预览"]')
    expect(preview.text()).toContain('Claude 原渠道 → Claude 新渠道')
    expect(preview.text()).toContain('接替渠道缺少可计算报价')
    expect(preview.text()).toContain('接替渠道未登记这条线路使用的协议')
    expect(dialog.get('summary').text()).toBe('Key 健康 0/1 把')
    await button('一键同步').trigger('click')
    await flushPromises()
    expect(channelAPI.post).toHaveBeenCalledExactlyOnceWith('/api/v1/teacher/providers/north/beichen/sync', { credential_id: 'next' })
    await button('确认重绑').trigger('click')
    await flushPromises()
    expect(channelAPI.post).toHaveBeenLastCalledWith('/api/v1/teacher/providers/north/beichen/channel-switch', {
      from_credential_id: 'old', to_credential_id: 'next', preview_token: 'preview-token',
    })
    expect(dialog.text()).toContain('已更新 1 条线路')
    expect(dialog.text()).toContain('维护中 0 个')
  })

  it('请求停用前读取并列出会失去最后一条线路的模型', async () => {
    const activeOld = { ...oldKey, status: 'active' as const }
    api.providers.mockResolvedValue([{ ...provider('north'), credentials: [activeOld] }])
    api.beichenOverview.mockResolvedValue({ model_catalog: [], comparison: [] })
    channelAPI.get.mockImplementation((url: string) => ({
      credentials: [{ credential_id: 'old', label: oldKey.label, status: 'active', sync: sync('ready') }],
      counts: { enabled_keys: 1, enabled_models: 2, maintenance_models: 0, stale_routes: 0 },
      models: url.includes('from_credential_id=old') ? [
        { ...model, ready_count: 1, losing_route_count: 1, loses_last_route: true },
        { ...model, model: 'has-backup', ready_count: 2, losing_route_count: 1 },
      ] : [],
      preview: null,
    }))
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    api.updateProviderCredential.mockResolvedValue(oldKey)
    const wrapper = view()
    await flushPromises()
    await openSettings(wrapper)
    await wrapper.findAll('button').find(button => button.text() === '渠道切换向导')!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[aria-label="渠道切换向导"]')
    const retire = dialog.findAll('button').find(button => button.text() === '停用原 Key')!
    await retire.trigger('click')
    await flushPromises()
    expect(confirm.mock.calls[0][0]).toContain('进入维护的模型\nclaude-fable-5')
    expect(confirm.mock.calls[0][0]).toContain('少一条或多条北辰线路的模型\nhas-backup')
    expect(api.updateProviderCredential).not.toHaveBeenCalled()
    await retire.trigger('click')
    await flushPromises()
    expect(api.updateProviderCredential).toHaveBeenCalledWith('north', 'old', { status: 'inactive' })
  })
})
afterEach(() => { vi.restoreAllMocks(); vi.useRealTimers() })

describe('供应商对账与设置', () => {
  it('按渠道创建、更新和移除模型别名', async () => {
    api.providers.mockResolvedValue([{ ...provider('north'), credentials: [
      { id: 'first', provider_id: 'north', label: '渠道一', status: 'active', credential_configured: true, created_at: '', updated_at: '' },
    ] }])
    api.beichenOverview.mockResolvedValue({ model_catalog: [], comparison: [] })
    const original = { credential_id: 'first', upstream_model: 'upstream/a', school_model: 'school/a' }
    api.beichenAliases.mockResolvedValueOnce([]).mockResolvedValueOnce([original])
      .mockResolvedValueOnce([{ ...original, school_model: 'school/b' }]).mockResolvedValueOnce([])
    api.putBeichenAlias.mockResolvedValue({ saved: true })
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = view()
    await flushPromises()
    await openSettings(wrapper)
    await wrapper.findAll('button').find(node => node.text() === '模型别名')!.trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[aria-label="北辰模型别名"]')
    const form = dialog.get('form')
    expect(form.get('select').element.value).toBe('first')
    const [upstream, school] = form.findAll('input')
    await upstream.setValue('upstream/a')
    await school.setValue('school/a')
    await form.trigger('submit')
    await flushPromises()
    expect(dialog.get('.alias-list').text()).toContain('upstream/a → school/a')
    await dialog.findAll('button').find(node => node.text() === '编辑')!.trigger('click')
    expect(upstream.element.disabled).toBe(true)
    await school.setValue('school/b')
    await form.trigger('submit')
    await flushPromises()
    expect(dialog.get('.alias-list').text()).toContain('upstream/a → school/b')
    await dialog.findAll('button').find(node => node.text() === '移除')!.trigger('click')
    await flushPromises()
    expect(dialog.text()).toContain('还没有模型别名')
    expect(api.putBeichenAlias.mock.calls).toEqual([
      ['north', original], ['north', { ...original, school_model: 'school/b' }], ['north', { ...original, school_model: null }],
    ])
  })

  it('默认只显示选中的北辰对账，可切换含历史账单的停用供应商', async () => {
    api.providers.mockResolvedValue([
      provider('other', 'https://example.test'), provider('north-a'),
      { ...provider('north-b', 'https://api.beichenapi.com/v1/'), status: 'inactive' },
    ])
    const wrapper = view()
    await flushPromises()
    const select = wrapper.get('.provider-toolbar').get('select')
    expect(select.element.value).toBe('north-a')
    expect(select.findAll('option').map(option => option.text())).toEqual(['other', 'north-a', 'north-b（已停用）'])
    expect(wrapper.findAllComponents(BeichenReconcile)).toHaveLength(1)
    expect(wrapper.getComponent(BeichenReconcile).props('providerId')).toBe('north-a')
    expect(button(wrapper, '供应商设置').attributes('aria-expanded')).toBe('false')
    expect(wrapper.find('a').exists()).toBe(false)
    expect(wrapper.text()).not.toMatch(/对账对比|网页登录|目录差异|官网 Key 清单/)
    expect(api.beichenOverview).not.toHaveBeenCalled()
    expect(channelAPI.post).not.toHaveBeenCalled()
    select.element.focus()
    await select.setValue('north-b')
    expect(document.activeElement).toBe(select.element)
    expect(wrapper.findAllComponents(BeichenReconcile)).toHaveLength(1)
    expect(wrapper.getComponent(BeichenReconcile).props('providerId')).toBe('north-b')
    await select.setValue('other')
    expect(wrapper.findComponent(BeichenReconcile).exists()).toBe(false)
    expect(wrapper.text()).toContain('当前供应商没有北辰对账')
  })

  it('设置只读取所选北辰，保留模型管理深链接、未知状态和维护入口', async () => {
    const north = { ...provider('north-b'), last_catalog_sync: {
      provider_id: 'north-b', provider_name: 'north-b', synced: 12, synced_at: '2026-11-20T09:00:00Z',
    } }
    api.providers.mockResolvedValue([provider('north-a'), north, provider('other', 'https://example.test')])
    api.beichenOverview.mockRejectedValueOnce(new Error('概览暂不可用')).mockResolvedValueOnce({
      catalog_differences: [{ label: '只在模型管理展示' }],
    })
    const wrapper = view()
    await flushPromises()
    await wrapper.get('.provider-toolbar select').setValue('north-b')
    await openSettings(wrapper)
    const settings = wrapper.get('[aria-label="北辰供应商设置"]')
    expect(api.beichenOverview).toHaveBeenCalledExactlyOnceWith('north-b', expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/))
    expect(settings.text()).toContain('Key 数 —')
    expect(settings.text()).toContain('最近目录同步')
    expect(settings.text()).toContain('17:00')
    expect(settings.get('[role="alert"]').text()).toContain('读取供应商设置状态失败')
    expect(wrapper.getComponent(BeichenReconcile).props('providerId')).toBe('north-b')
    expect(button(wrapper, '网页登录').exists()).toBe(true)
    const links = settings.findAllComponents(RouterLinkStub)
    expect(links).toHaveLength(1)
    expect(links[0].text()).toBe('查看模型')
    expect(links[0].props('to')).toEqual({ name: 'teacher-models', query: { provider_id: 'north-b' } })
    await button(wrapper, '重试设置状态').trigger('click')
    await flushPromises()
    expect(settings.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.text()).not.toMatch(/目录差异|只在模型管理展示|官网 Key 清单/)
    expect(channelAPI.post).not.toHaveBeenCalled()

    await wrapper.get('.provider-toolbar select').setValue('other')
    expect(wrapper.text()).not.toMatch(/网页登录|渠道切换向导|模型别名/)
    const ordinary = wrapper.get('[aria-label="普通供应商设置"]')
    expect(ordinary.text()).toContain('https://example.test')
    await ordinary.get('input').setValue('无匹配')
    expect(ordinary.text()).toContain('没有符合筛选条件的供应商')
    await ordinary.get('input').setValue('')
    await button(wrapper, '编辑').trigger('click')
    expect(wrapper.get('[aria-label="编辑供应商"]').text()).toContain('Base URL')
  })

  it('供应商读取失败可重试，空列表仍可通过设置添加供应商', async () => {
    api.providers.mockRejectedValueOnce(new Error('服务暂不可用')).mockResolvedValueOnce([])
    const wrapper = view()
    await flushPromises()
    expect(wrapper.text()).toContain('读取供应商失败')
    expect(wrapper.text()).not.toContain('还没有供应商')
    await button(wrapper, '重试供应商').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('还没有供应商')
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    await openSettings(wrapper)
    await button(wrapper, '添加供应商').trigger('click')
    expect(wrapper.find('[aria-label="创建供应商"]').exists()).toBe(true)
  })
})
