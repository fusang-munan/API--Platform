import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import type { StudentApplicationProject, StudentModelCandidate, StudentModelCatalogPage } from '../../api/student'
import type { BeichenStudentOffers } from '../../api/types'
import StudentModels from './StudentModels.vue'

const endpoint = '/api/v1/student'
const directoryURL = `${endpoint}/model-catalog?q=&page=1&page_size=1`
const orgs = [
  { id: 'org-a', name: '甲研究院', status: 'active' },
  { id: 'org-b', name: '乙研究院', status: 'active' },
]
const granted = [
  { id: 'project-a', name: '联合研究', organization_id: 'org-a' },
  { id: 'project-b', name: '联合研究', organization_id: 'org-b' },
]
const routes = (org: string) => `GET ${endpoint}/organizations/${org}/projects?purpose=model`
const mentorA = { id: 'mentor-a', name: '陈老师' }
const mentorB = { id: 'mentor-b', name: '王老师' }
const projectA: StudentApplicationProject = {
  ...granted[0], status: 'active', has_mentor: true, can_apply: true, mentors: [mentorA],
}
const projectB: StudentApplicationProject = {
  ...granted[1], status: 'active', has_mentor: true, can_apply: true, mentors: [mentorB],
}
const blocked: StudentApplicationProject = {
  ...projectB, id: 'no-mentor', name: '无导师项目', has_mentor: false, can_apply: false, mentors: [],
  apply_blocked_reason: 'PROJECT_HAS_NO_MENTOR',
}
const rates = {
  input: '0.000000000000000031', output: '0', cache_read: null, cache_write: '1.001',
  cache_write_5m: null, cache_write_1h: null, cache_write_12h: null,
}
const offer: BeichenStudentOffers = {
  model_id: 'public-id', scope: 'school_reference', status: 'stable', recommended_protocol: 'openai_compatible',
  quotes: [{
    protocol: 'openai_compatible', route_ref: 'internal-route-19', quote_version: 'revision-42',
    quoted_at: '2026-12-04T07:00:00Z', effective_at: '2026-12-03T00:00:00Z', valid_until: null,
    unit: 'credits_per_million_tokens', source: 'manual', price_status: 'quoted',
    bands: [
      { min_input_tokens: 0, max_input_tokens: null, rates: { ...rates, input: '99' }, reasoning_effort: 'high' },
      { min_input_tokens: 0, max_input_tokens: null, rates, not_applicable: ['cache_write_5m', 'cache_write_1h', 'cache_write_12h'] },
    ],
    follow_fallback: {
      when_usage_includes: ['cache_read'],
      bands: [{ min_input_tokens: 0, max_input_tokens: null, rates: { ...rates, cache_read: '1.22' } }],
    },
  }, {
    protocol: 'anthropic', route_ref: 'another-route', quote_version: 'revision-55',
    quoted_at: '2026-12-04T07:00:00Z', effective_at: '2026-12-03T00:00:00Z', valid_until: null,
    unit: 'credits_per_million_tokens', source: 'manual', price_status: 'limited',
    bands: [{ min_input_tokens: 100, max_input_tokens: 200, reasoning_effort: 'high', rates: { ...rates, input: '9.125' } }],
  }],
}

function model(fields: Partial<StudentModelCandidate> = {}): StudentModelCandidate {
  return {
    school_model_id: 'school-uuid', model_id: 'public-id', display_name: '研究模型', allowed_projects: granted,
    credit_multiplier: '321.00', raw_entry: { student_offers: offer, route_ready: true, addable: true, probe_state: 'passed' },
    ...fields,
  }
}

function catalog(models: StudentModelCandidate[]): StudentModelCatalogPage {
  return { items: models.slice(0, 1), page: 1, page_size: 1, total: models.length, directory: { models } }
}

function server(overrides: Record<string, unknown> = {}) {
  const responses = new Map(Object.entries({
    [`GET ${directoryURL}`]: catalog([model()]),
    [`GET ${endpoint}/organizations`]: orgs,
    [routes('org-a')]: [projectA],
    [routes('org-b')]: [projectB, blocked],
    ...overrides,
  }))
  const requests: { route: string; body: unknown; signal?: AbortSignal | null }[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, 'https://school.example')
    const route = `${init?.method ?? 'GET'} ${url.pathname}${url.search}`
    requests.push({ route, body: init?.body ? JSON.parse(String(init.body)) : undefined, signal: init?.signal })
    if (!responses.has(route)) throw new Error(`Unexpected request ${route}`)
    const value = responses.get(route)
    const resolved = typeof value === 'function' ? await value() : value
    return resolved instanceof Response ? resolved : Response.json({ data: resolved })
  }))
  return { responses, requests }
}

async function render() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/student/models', name: 'student-models', component: StudentModels },
      { path: '/student/api-keys', name: 'student-api-keys', component: { template: '<div />' } },
    ],
  })
  await router.push('/student/models?key=legacy-key-id')
  const wrapper = mount(StudentModels, { global: {
    plugins: [router],
    stubs: { AppDialog: { props: ['open', 'title'], emits: ['update:open'], template:
      '<section v-if="open" role="dialog"><button aria-label="关闭" @click="$emit(\'update:open\', false)">关闭</button><slot /></section>' } },
  } })
  await flushPromises()
  return wrapper
}

enableAutoUnmount(afterEach)
afterEach(() => vi.unstubAllGlobals())

describe('学生项目模型目录', () => {
  it('目录成功为空时给出空态，不出现申请按钮或读取失败', async () => {
    server({ [`GET ${directoryURL}`]: catalog([]) })
    const page = await render()
    expect(page.text()).toContain('学校目录暂无模型')
    expect(page.find('[role="alert"]').exists()).toBe(false)
    expect(page.find('button[aria-label^="申请模型"]').exists()).toBe(false)
    await page.get('[aria-pressed="false"]').trigger('click')
    expect(page.text()).toContain('你还没有已允许的模型')
  })

  it('不读 Key，用后端允许项目展示同名项目和独立的已允许筛选', async () => {
    const { requests } = server({ [`GET ${directoryURL}`]: catalog([
      model(), model({ school_model_id: 'other-uuid', model_id: 'other', display_name: '另一个模型', allowed_projects: [],
        raw_entry: { addable: true, credits_per_call: '2.00' } }),
    ]) })
    const page = await render()
    expect(page.get('[aria-label="模型分组"]').findAll('button').map(button => button.text())).toEqual(['所有', '已允许'])
    expect(page.findAll('.catalog-row')).toHaveLength(2)
    const allowed = page.get('[data-model="public-id"]')
    expect(allowed.findAll('.project-names li').map(row => row.text())).toEqual(['联合研究 · 甲研究院', '联合研究 · 乙研究院'])
    await page.get('[aria-pressed="false"]').trigger('click')
    expect(page.findAll('.catalog-row')).toHaveLength(1)
    expect(page.get('a[href="/student/api-keys?tab=models"]').text()).toBe('我的模型申请')
    expect(page.text()).not.toMatch(/当前 Key|人民币|倍率|探活|历史授权|暂不可用|321\.00/)
    expect(requests.map(call => call.route)).toEqual([`GET ${endpoint}/organizations`, `GET ${directoryURL}`])
  })

  it('首行显示普通档输入、输出和缓存命中价，并移除报价展开项', async () => {
    server()
    const page = await render()
    const price = page.get('[aria-label="积分报价"]')
    expect(price.get('.quote-caption').text()).toBe('学校参考价 · OpenAI Chat / Completions · 积分 / 百万 Token')
    expect(price.get('.featured-rates').findAll('dt').map(row => row.text())).toEqual(['输入', '输出', '缓存命中'])
    expect(price.get('.featured-rates').findAll('dd').map(row => row.text())).toEqual(['0.000000000000000031', '0', '1.22'])
    expect(price.find('details').exists()).toBe(false)
    expect(price.text()).toContain('整笔按跟随价计费')
    expect(price.text()).not.toMatch(/revision-42|internal-route-19/)
  })

  it('旧目录有模型编号也不展示缺报价和失去可用资格的型号', async () => {
    const missing = model({ model_id: 'missing', school_model_id: 'missing-id', raw_entry: {
      addable: true, student_offers: { ...offer, model_id: 'missing', status: 'temporarily_unavailable', quotes: [] },
    } })
    const blocked = model({ model_id: 'blocked', school_model_id: 'blocked-id', raw_entry: {
      addable: false, student_offers: { ...offer, model_id: 'blocked' },
    } })
    server({ [`GET ${directoryURL}`]: catalog([missing, blocked, model()]) })
    const page = await render()
    expect(page.findAll('.catalog-row').map(row => row.attributes('data-model'))).toEqual(['public-id'])
    expect(page.findAll('button[aria-label^="申请模型"]')).toHaveLength(1)
  })

  it('完整目录一次读取，搜索和分页在两组内处理', async () => {
    const { requests } = server({ [`GET ${directoryURL}`]: catalog(Array.from({ length: 14 }, (_, i) => model({
      school_model_id: `school-${i}`, model_id: `public-${i}`, display_name: `测试模型 ${i}`,
      allowed_projects: i === 13 ? granted : [], raw_entry: { addable: true, credits_per_call: '1.00' },
    }))) })
    const page = await render()
    expect(page.findAll('.catalog-row')).toHaveLength(12)
    await page.findAll('button').find(button => button.text() === '下一页')!.trigger('click')
    expect(page.findAll('.catalog-row')).toHaveLength(2)
    await page.get('input[type="search"]').setValue(' public-0 ')
    expect(page.findAll('.catalog-row').map(row => row.attributes('data-model'))).toEqual(['public-0'])
    await page.get('[aria-pressed="false"]').trigger('click')
    expect(page.text()).toContain('没有匹配的模型')
    expect(requests.filter(call => call.route.includes('model-catalog'))).toHaveLength(1)
  })

  it('目录失败可重试，缺字段不会被显示成无权限或零价格', async () => {
    const { responses } = server({ [`GET ${directoryURL}`]: Response.json({}, { status: 503 }) })
    const page = await render()
    expect(page.get('[role="alert"]').text()).toContain('目录读取失败')
    expect(page.text()).not.toContain('学校目录暂无模型')
    const refresh = page.findAll('button').find(button => button.text() === '刷新')!
    responses.set(`GET ${directoryURL}`, { items: [], total: 3, page: 1, page_size: 1 })
    await refresh.trigger('click')
    await flushPromises()
    expect(page.get('[role="alert"]').text()).toContain('缺少完整')
    responses.set(`GET ${directoryURL}`, catalog([model({ allowed_projects: undefined, school_model_id: undefined })]))
    await refresh.trigger('click')
    await flushPromises()
    expect(page.text()).toContain('授权信息未返回')
    expect(page.text()).toContain('缓存命中')
    expect(page.text()).toContain('校内模型编号未返回')
    await page.get('[aria-pressed="false"]').trigger('click')
    expect(page.get('[role="alert"]').text()).toContain('允许项目')
    expect(page.text()).not.toContain('你还没有已允许的模型')
  })

  it('项目切换清除导师，按校内模型编号提交模型单', async () => {
    const pending = { id: 'application-id', mentor: mentorB, status: 'pending_mentor' }
    const { requests } = server({
      [`GET ${directoryURL}`]: catalog([model({ allowed_projects: [] })]),
      [`POST ${endpoint}/model-applications`]: pending,
    })
    const page = await render()
    await page.get('button[aria-label="申请模型 研究模型"]').trigger('click')
    await flushPromises()
    const dialog = page.get('[role="dialog"]')
    const [project, mentor] = dialog.findAll('select')
    expect(project.get('option[value="no-mentor"]').attributes('disabled')).toBeDefined()
    expect(project.get('option[value="project-a"]').text()).toContain('甲研究院')
    expect(project.get('option[value="project-b"]').text()).toContain('乙研究院')
    await project.setValue('project-a')
    await mentor.setValue('mentor-a')
    await project.setValue('project-b')
    expect(mentor.element.value).toBe('')
    expect(mentor.find('option[value="mentor-a"]').exists()).toBe(false)
    expect(dialog.get('button[type="submit"]').element.hasAttribute('disabled')).toBe(true)
    await mentor.setValue('mentor-b')
    await dialog.get('textarea').setValue(' 研究用途 ')
    await dialog.get('form').trigger('submit')
    await flushPromises()
    expect(requests.filter(call => call.route.startsWith('POST')).map(({ route, body }) => ({ route, body }))).toEqual([{
      route: `POST ${endpoint}/model-applications`,
      body: { school_model_id: 'school-uuid', project_id: 'project-b', mentor_id: 'mentor-b', note: '研究用途' },
    }])
    expect(dialog.text()).toContain('已提交给 王老师 审核')
    expect(dialog.get('a').attributes('href')).toBe('/student/api-keys?tab=models')
    expect(page.get('[data-model="public-id"]').text()).toContain('尚无')
  })

  it('项目读取部分失败时保留可见选项，可重读，也挡住授权和重复提交', async () => {
    let resolveWrite!: (value: Response) => void
    const pending = new Promise<Response>(resolve => { resolveWrite = resolve })
    const { responses, requests } = server({
      [`GET ${directoryURL}`]: catalog([model({ allowed_projects: [granted[0]] })]),
      [routes('org-b')]: Response.json({}, { status: 503 }),
      [`POST ${endpoint}/model-applications`]: () => pending,
    })
    const page = await render()
    await page.get('button[aria-label="申请模型 研究模型"]').trigger('click')
    await flushPromises()
    const dialog = page.get('[role="dialog"]')
    expect(dialog.get('option[value="project-a"]').attributes('disabled')).toBeDefined()
    expect(dialog.get('[role="alert"]').text()).toContain('1 个组织的项目读取失败')
    responses.set(routes('org-b'), [projectB, blocked])
    await dialog.findAll('button').find(button => button.text() === '重读项目')!.trigger('click')
    await flushPromises()
    const [project, mentor] = dialog.findAll('select')
    await project.setValue('project-b')
    await mentor.setValue('mentor-b')
    await dialog.get('form').trigger('submit')
    await dialog.get('form').trigger('submit')
    expect(requests.filter(call => call.route.startsWith('POST'))).toHaveLength(1)
    resolveWrite(Response.json({ error: { code: 'INVALID_STATE_TRANSITION' } }, { status: 409 }))
    await flushPromises()
    expect(dialog.get('[role="alert"]').text()).toContain('已有模型授权或待审核')
    expect(dialog.get('button[type="submit"]').element.hasAttribute('disabled')).toBe(false)
    responses.set(`POST ${endpoint}/model-applications`, () => Response.json({
      error: { code: 'INVALID_STATE_TRANSITION', details: { reason: 'STUDENT_PROJECT_ACCESS_INACTIVE' } },
    }, { status: 409 }))
    await dialog.get('form').trigger('submit')
    await flushPromises()
    expect(dialog.get('[role="alert"]').text()).toContain('请先完成该项目的 Key 申请审批')
  })

  it('可选择本项目内的本人项目导师身份，未加入的项目显示 Key 入项提示', async () => {
    const ownMentor = { id: 'self', name: '双身份用户', is_self: true }
    const { requests } = server({
      [`GET ${directoryURL}`]: catalog([model({ allowed_projects: [] })]),
      [routes('org-a')]: [{ ...projectA, mentors: [ownMentor] }],
      [routes('org-b')]: [{ ...projectB, can_apply: false, apply_blocked_reason: 'STUDENT_PROJECT_ACCESS_INACTIVE' }],
      [`POST ${endpoint}/model-applications`]: { id: 'application-id', mentor: ownMentor, status: 'pending_mentor' },
    })
    const page = await render()
    await page.get('button[aria-label="申请模型 研究模型"]').trigger('click')
    await flushPromises()
    const dialog = page.get('[role="dialog"]')
    const [project, mentor] = dialog.findAll('select')
    expect(project.get('option[value="project-b"]').attributes('disabled')).toBeDefined()
    expect(project.get('option[value="project-b"]').text()).toContain('先完成该项目的 Key 审批')
    await project.setValue('project-a')
    expect(mentor.get('option[value="self"]').text()).toContain('本人，项目导师身份')
    expect(mentor.find('option[value="mentor-b"]').exists()).toBe(false)
    await mentor.setValue('self')
    await dialog.get('form').trigger('submit')
    await flushPromises()
    expect(requests.find(call => call.route === `POST ${endpoint}/model-applications`)?.body).toEqual({
      school_model_id: 'school-uuid', project_id: 'project-a', mentor_id: 'self',
    })
    expect(dialog.get('[role="status"]').text()).toContain('本人，项目导师身份')
  })

  it('关掉弹窗时取消候选请求，迟到的项目不会覆盖新弹窗', async () => {
    let resolveProjects!: (value: StudentApplicationProject[]) => void
    const pending = new Promise<StudentApplicationProject[]>(resolve => { resolveProjects = resolve })
    const { responses, requests } = server({
      [`GET ${directoryURL}`]: catalog([model({ allowed_projects: [] })]),
      [routes('org-a')]: () => pending,
    })
    const page = await render()
    const apply = page.get('button[aria-label="申请模型 研究模型"]')
    await apply.trigger('click')
    await flushPromises()
    await page.get('[aria-label="关闭"]').trigger('click')
    expect(requests.find(call => call.route === routes('org-a'))?.signal?.aborted).toBe(true)
    responses.set(routes('org-a'), [])
    await apply.trigger('click')
    await flushPromises()
    resolveProjects([projectA])
    await flushPromises()
    const dialog = page.get('[role="dialog"]')
    expect(dialog.find('option[value="project-a"]').exists()).toBe(false)
    expect(dialog.find('option[value="project-b"]').exists()).toBe(true)
  })
})
