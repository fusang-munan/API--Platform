import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import type { CallTurn } from '../../api/types'
import MentorCallReview from './MentorCallReview.vue'

const api = vi.hoisted(() => ({
  organizations: vi.fn(), projects: vi.fn(), usage: vi.fn(), callTurns: vi.fn(), callTurn: vi.fn(),
}))
vi.mock('../../api/mentor', () => ({ mentorAPI: api }))

const row: CallTurn = {
  id: 'turn-1', project_id: 'project-a', project_name: '项目甲', user_id: 'user-a', user_name: '学生甲',
  api_key_id: 'key-a', api_key_name: 'Key 甲', model_id: 'model-a', model_name: '模型甲',
  root_prompt: '完整提示词\n第二行', root_prompt_preview: '完整提示词', root_prompt_bytes: 24,
  call_count: 2, linked_call_count: 1, credits: '1.000', prompt_tokens: 4, completion_tokens: 5, total_tokens: 9,
  outcome: 'succeeded', history_read_only: true, started_at: '2026-12-06T00:00:00Z',
}
const projectA = { id: 'project-a', name: '项目甲', is_responsible: true }
const projectB = { id: 'project-b', name: '项目乙', is_responsible: true }
const usageA = { members: [{ user_id: 'user-a', user_name: '学生甲', keys: [{ id: 'key-a', name: 'Key 甲', models: [{ id: 'model-a', name: '模型甲' }] }] }] }
const usageB = { members: [{ user_id: 'user-b', user_name: '学生乙', keys: [{ id: 'key-b', name: 'Key 乙', models: [] }] }] }
let wrapper: VueWrapper | undefined

function params(index = -1) {
  const calls = api.callTurns.mock.calls
  return new URLSearchParams(calls[index < 0 ? calls.length + index : index]?.[0] ?? '')
}
function button(text: string) {
  return wrapper!.findAll('button').find(item => item.text() === text)!
}
function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}
async function openView(query: Record<string, string> = {}) {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/mentor/call-review', component: MentorCallReview }] })
  await router.push({ path: '/mentor/call-review', query })
  await router.isReady()
  wrapper = mount(MentorCallReview, { global: { plugins: [router], stubs: { AppDialog: { props: ['open'], template: '<div v-if="open"><slot /></div>' } } } })
  await flushPromises()
  return router
}

beforeEach(() => {
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  api.organizations.mockResolvedValue([{ id: 'org-a' }])
  api.projects.mockResolvedValue([projectA, projectB])
  api.usage.mockImplementation(async (id: string) => id === 'project-b' ? usageB : usageA)
  api.callTurns.mockResolvedValue({ items: [row], next_cursor: 'next-page' })
  api.callTurn.mockResolvedValue({ ...row, calls: [] })
})
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  vi.clearAllMocks()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

it('带项目参数首次查询并加载对应级联选项，部分项目和旧数据异常不影响其他结果', async () => {
  api.organizations.mockResolvedValue([{ id: 'bad-org' }, { id: 'org-a' }])
  api.projects.mockImplementation(async (id: string) => { if (id === 'bad-org') throw new Error('不可用'); return [projectA] })
  api.usage.mockResolvedValue({ members: [null, { user_id: 'user-a', user_name: '学生甲', keys: [null, { id: 'legacy-key', name: '旧 Key', models: null }, { ...usageA.members[0].keys[0], models: [null, { id: 'invalid', name: 42 }, ...usageA.members[0].keys[0].models] }] }] })
  api.callTurns.mockResolvedValue({ items: [null, row, { ...row, id: 'turn-2', outcome: 'legacy_status', root_prompt_preview: '' }], next_cursor: null })
  await openView({ project_id: 'project-a', user_id: 'user-a', api_key_id: 'key-a' })
  expect(Object.fromEntries(params(0))).toEqual({ project_id: 'project-a', user_id: 'user-a', api_key_id: 'key-a' })
  expect(api.usage).toHaveBeenCalledWith('project-a')
  expect(wrapper!.findAll('select')[1].text()).toContain('学生甲')
  expect(wrapper!.findAll('select')[2].text()).toContain('旧 Key')
  expect(wrapper!.findAll('tbody tr')).toHaveLength(2)
  expect(wrapper!.text()).toContain('项目筛选项数据格式异常')
  expect(wrapper!.text()).toContain('项目成员、Key 或模型筛选项数据格式异常')
  expect(wrapper!.text()).toContain('已跳过 1 条格式异常的调用记录')
  expect(wrapper!.text()).toContain('历史只读/归属待核')
  expect(wrapper!.text()).toContain('legacy_status')
  expect(wrapper!.find('h1').exists()).toBe(false)
  expect(wrapper!.get('.review-result--success').text()).toBe('成功')
  expect(wrapper!.get('.review-result--success svg').classes()).toContain('lucide-circle-check')
})

it('列表结构异常显示错误并保留已有记录，筛选项结构异常不能伪装成空列表', async () => {
  await openView()
  expect(wrapper!.findAll('tbody tr')).toHaveLength(1)
  api.callTurns.mockResolvedValueOnce({} as never)
  await button('刷新').trigger('click')
  await flushPromises()
  expect(wrapper!.text()).toContain('调用审查数据格式异常，已保留当前结果')
  expect(wrapper!.findAll('tbody tr')).toHaveLength(1)

  wrapper!.unmount()
  api.projects.mockResolvedValue({ unexpected: true } as never)
  api.usage.mockResolvedValue({ members: { unexpected: true } } as never)
  await openView({ project_id: 'project-a' })
  expect(wrapper!.text()).toContain('项目筛选项数据格式异常')
  expect(wrapper!.text()).toContain('项目筛选范围数据格式异常')
  expect(wrapper!.findAll('select')[0].findAll('option')).toHaveLength(1)
})

it('查询和刷新异常不清空已有记录，首次缺 items 不显示空状态', async () => {
  await openView()
  api.callTurns.mockResolvedValueOnce({} as never)
  await wrapper!.findAll('select')[4].setValue('upstream_failed')
  await wrapper!.get('form').trigger('submit')
  await flushPromises()
  expect(wrapper!.findAll('tbody tr')).toHaveLength(1)
  expect(wrapper!.text()).toContain('已保留当前结果')
  api.callTurns.mockResolvedValueOnce({ items: [{ ...row, id: 'turn-2' }], next_cursor: null })
  await button('加载更多').trigger('click')
  await flushPromises()
  expect(Object.fromEntries(params())).toEqual({ cursor: 'next-page' })
  expect(wrapper!.findAll('tbody tr')).toHaveLength(2)

  wrapper!.unmount()
  api.callTurns.mockResolvedValue({} as never)
  await openView()
  expect(wrapper!.text()).toContain('调用审查数据格式异常，请重试')
  expect(wrapper!.text()).not.toContain('暂无调用任务')
})

it('刷新返回的整页记录都无法识别时，只提示错误并保留旧列表', async () => {
  await openView()
  api.callTurns.mockResolvedValueOnce({ items: [null, null], next_cursor: null } as never)
  await button('刷新').trigger('click')
  await flushPromises()
  expect(wrapper!.findAll('tbody tr')).toHaveLength(1)
  expect(wrapper!.text()).toContain('未能识别本页记录，已保留当前结果')
})

it('重置会重新拉取项目选项，成功后清除旧的选项结构错误', async () => {
  api.projects.mockResolvedValue({ unexpected: true } as never)
  await openView()
  expect(wrapper!.text()).toContain('项目筛选项数据格式异常')
  const before = api.projects.mock.calls.length
  api.projects.mockResolvedValue([projectA])
  await button('重置').trigger('click')
  await flushPromises()
  expect(api.projects.mock.calls.length).toBeGreaterThan(before)
  expect(wrapper!.text()).not.toContain('项目筛选项数据格式异常')
  expect(wrapper!.findAll('select')[0].text()).toContain('项目甲')
})

it('筛选校验错误不会被成功的 30 秒刷新清掉，列表错误恢复后单独消失', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  await openView()
  api.callTurns.mockResolvedValueOnce({} as never)
  await button('刷新').trigger('click')
  await flushPromises()
  expect(wrapper!.text()).toContain('调用审查数据格式异常')
  const inputs = wrapper!.findAll('input[type="datetime-local"]')
  await inputs[0].setValue('2027-01-02T00:00')
  await inputs[1].setValue('2027-01-01T00:00')
  await wrapper!.get('form').trigger('submit')
  expect(wrapper!.text()).toContain('结束时间必须晚于开始时间')
  await vi.advanceTimersByTimeAsync(30_000)
  await flushPromises()
  expect(wrapper!.text()).not.toContain('调用审查数据格式异常')
  expect(wrapper!.text()).toContain('结束时间必须晚于开始时间')
  expect(wrapper!.findAll('tbody tr')).toHaveLength(1)
})

it('草稿不影响加载更多和 30 秒刷新，查询后分页使用已应用条件', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  api.callTurns.mockImplementation(async (query: string) => {
    const search = new URLSearchParams(query)
    return search.has('cursor') ? { items: [{ ...row, id: 'turn-2' }], next_cursor: null } : { items: [row], next_cursor: 'next-page' }
  })
  await openView()
  await wrapper!.findAll('select')[4].setValue('upstream_failed')
  await button('加载更多').trigger('click')
  await flushPromises()
  expect(Object.fromEntries(params())).toEqual({ cursor: 'next-page' })
  expect(wrapper!.findAll('tbody tr')).toHaveLength(2)
  await vi.advanceTimersByTimeAsync(30_000)
  await flushPromises()
  expect(Object.fromEntries(params())).toEqual({})
  await wrapper!.get('form').trigger('submit')
  await flushPromises()
  expect(Object.fromEntries(params())).toEqual({ status: 'upstream_failed' })
  await wrapper!.findAll('select')[4].setValue('succeeded')
  await button('加载更多').trigger('click')
  await flushPromises()
  expect(Object.fromEntries(params())).toEqual({ status: 'upstream_failed', cursor: 'next-page' })
})

it('较早的查询与项目选项请求晚到时，不覆盖新结果或新项目的成员', async () => {
  const oldPage = deferred<{ items: CallTurn[]; next_cursor: null }>()
  const newPage = deferred<{ items: CallTurn[]; next_cursor: null }>()
  const oldUsage = deferred<typeof usageA>()
  api.usage.mockImplementation((id: string) => id === 'project-a' ? oldUsage.promise : Promise.resolve(usageB))
  api.callTurns.mockImplementation((query: string) => {
    const status = new URLSearchParams(query).get('status')
    if (status === 'upstream_failed') return oldPage.promise
    if (status === 'succeeded') return newPage.promise
    return Promise.resolve({ items: [row], next_cursor: null })
  })
  await openView()
  await wrapper!.findAll('select')[0].setValue('project-a')
  await wrapper!.findAll('select')[0].setValue('project-b')
  await flushPromises()
  oldUsage.resolve(usageA)
  await flushPromises()
  expect(wrapper!.findAll('select')[1].text()).toContain('学生乙')
  expect(wrapper!.findAll('select')[1].text()).not.toContain('学生甲')
  await wrapper!.findAll('select')[4].setValue('upstream_failed')
  await wrapper!.get('form').trigger('submit')
  await wrapper!.findAll('select')[4].setValue('succeeded')
  await wrapper!.get('form').trigger('submit')
  newPage.resolve({ items: [{ ...row, id: 'new', user_name: '新结果' }], next_cursor: null })
  await flushPromises()
  oldPage.resolve({ items: [{ ...row, id: 'old', user_name: '旧结果' }], next_cursor: null })
  await flushPromises()
  expect(wrapper!.text()).toContain('新结果')
  expect(wrapper!.text()).not.toContain('旧结果')
})

it('快捷日期按本地自然日跨年计算，转换为 UTC，并拒绝无效时间范围', async () => {
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
  vi.setSystemTime(new Date(2026, 11, 31, 12, 30))
  await openView()
  await button('今天').trigger('click')
  const inputs = wrapper!.findAll('input[type="datetime-local"]')
  expect((inputs[0].element as HTMLInputElement).value).toBe('2026-12-31T00:00')
  expect((inputs[1].element as HTMLInputElement).value).toBe('2027-01-01T00:00')
  await button('近 7 天').trigger('click')
  expect((inputs[0].element as HTMLInputElement).value).toBe('2026-12-25T00:00')
  await wrapper!.get('form').trigger('submit')
  await flushPromises()
  expect(params().get('start')).toBe(new Date(2026, 11, 25).toISOString())
  expect(params().get('end')).toBe(new Date(2027, 0, 1).toISOString())
  const count = api.callTurns.mock.calls.length
  await inputs[0].setValue('2027-01-02T00:00')
  await wrapper!.get('form').trigger('submit')
  expect(wrapper!.text()).toContain('结束时间必须晚于开始时间')
  expect(api.callTurns).toHaveBeenCalledTimes(count)
})

it('展开、复制全文，旧记录缺全文时读取详情；重置清除筛选和入口参数', async () => {
  const copy = vi.fn().mockResolvedValue(undefined)
  vi.stubGlobal('navigator', { clipboard: { writeText: copy } })
  api.callTurns.mockResolvedValue({ items: [{ ...row, root_prompt: '' }], next_cursor: null })
  const router = await openView({ project_id: 'project-a', user_id: 'user-a', api_key_id: 'key-a', other: 'kept' })
  await button('展开').trigger('click')
  await flushPromises()
  expect(api.callTurn).toHaveBeenCalledWith('turn-1')
  expect(wrapper!.get('.review-prompt-full').text()).toContain('第二行')
  expect(button('收起').attributes('aria-expanded')).toBe('true')
  await button('复制').trigger('click')
  await flushPromises()
  expect(copy).toHaveBeenCalledWith(row.root_prompt)
  await button('重置').trigger('click')
  await flushPromises()
  expect(Object.fromEntries(params())).toEqual({})
  expect(router.currentRoute.value.query).toEqual({ other: 'kept' })
  expect((wrapper!.findAll('select')[0].element as HTMLSelectElement).value).toBe('')
  expect(wrapper!.findAll('select')[1].attributes('disabled')).toBeDefined()
})

it('异常时间和空明细不会遮住其他调用，状态标签使用对应中文', async () => {
  api.callTurns.mockResolvedValue({ items: [
    { ...row, started_at: 'invalid', outcome: 'quota_rejected' },
    { ...row, id: 'turn-2', outcome: 'pending_review' },
    { ...row, id: 'turn-3', outcome: 'pending' },
    { ...row, id: 'turn-4', outcome: 'outcome_unknown' },
  ], next_cursor: null })
  api.callTurn.mockResolvedValue({ ...row, calls: [null, { id: 'call-1', created_at: 'invalid', outcome: 'succeeded' }] })
  await openView()
  expect(wrapper!.findAll('tbody tr')[0].find('td').text()).toBe('—')
  expect(wrapper!.text()).toContain('额度不足')
  expect(wrapper!.text()).toContain('待核账')
  expect(wrapper!.text()).toContain('进行中')
  expect(wrapper!.text()).toContain('结果未知')
  await wrapper!.findAll('button').find(item => item.text() === '详情')!.trigger('click')
  await flushPromises()
  expect(wrapper!.findAll('table')[1].findAll('tbody tr')).toHaveLength(1)
  expect(wrapper!.findAll('table')[1].text()).toContain('成功')
})

it('重新查询后，先前迟到的详情不会重新打开', async () => {
  const delayed = deferred<CallTurn>()
  api.callTurn.mockReturnValue(delayed.promise)
  await openView()
  await button('详情').trigger('click')
  await wrapper!.get('form').trigger('submit')
  await flushPromises()
  delayed.resolve({ ...row, calls: [] })
  await flushPromises()
  expect(wrapper!.findAll('table')).toHaveLength(1)
})
