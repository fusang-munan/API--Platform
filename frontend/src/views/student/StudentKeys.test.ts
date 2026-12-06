import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import { token } from '../../api/client'
import type { StudentApplicationProject, StudentKey, StudentKeyConnection, StudentModelApplication } from '../../api/student'
import type { Model, Organization } from '../../api/types'
import StudentKeys from './StudentKeys.vue'

const root = '/api/v1/student'
const keysPath = `${root}/api-keys`
const applicationsPath = `${root}/model-applications`
const timestamp = '2026-12-04T01:00:00Z'
const organization: Organization = { id: 'org', name: '甲研究院', status: 'active' }
const mentor = { id: 'mentor', name: '王老师' }
const project: StudentApplicationProject = {
  id: 'project-1', organization_id: organization.id, name: '研究项目', status: 'active',
  has_mentor: true, can_apply: true, mentors: [mentor],
}
const unusableProject: StudentApplicationProject = {
  ...project, id: 'no-mentor', name: '暂无导师的项目', has_mentor: false, can_apply: false, mentors: [],
  apply_blocked_reason: 'PROJECT_HAS_NO_MENTOR',
}
const otherProject = { ...project, id: 'project-2', name: '另一个项目' }
const keyMaterial = 'TEST_STUDENT_KEY_PLACEHOLDER'
const rotatedMaterial = 'TEST_ROTATED_KEY_PLACEHOLDER'

const availableModel: Model = {
  model_id: 'chat-public-id', display_name: '聊天模型', category: 'text', capabilities: [],
  input_modalities: ['text'], output_modalities: ['text'], is_common: false, status: 'active', route_ready: true,
  credit_multiplier: '1.00', available_protocols: ['openai_compatible'], callable_protocols: ['openai_compatible'],
}
const messagesModel: Model = {
  ...availableModel, model_id: 'messages-public-id', available_protocols: ['anthropic'], callable_protocols: ['anthropic'],
}
const responsesModel: Model = {
  ...availableModel, model_id: 'responses-public-id', available_protocols: ['openai_responses'],
}
const unavailableModel: Model = {
  ...availableModel, model_id: 'unhealthy-model', available_protocols: [], callable_protocols: ['openai_compatible'],
}
const noPriceModel: Model = {
  ...availableModel, model_id: 'quote-unavailable',
  student_offers: { model_id: 'quote-unavailable', scope: 'school_reference', status: 'temporarily_unavailable', quotes: [] },
}

function key(changes: Partial<StudentKey> = {}): StudentKey {
  return {
    id: 'key-1', name: '研究用密钥', status: 'active', type: 'key', route_ready: true, access_active: true,
    organization, project: { id: project.id, name: project.name, organization_id: project.organization_id,
      status: project.status, has_mentor: project.has_mentor }, review_mentor: mentor, allowed_actions: ['regenerate'],
    progress: { current: 'active', completed_steps: ['submitted', 'mentor_review', 'claimed'] },
    models: [availableModel, messagesModel, responsesModel, unavailableModel, noPriceModel],
    member_used_credits: '0', available_effective: '89', key_prefix: 'test-prefix', claimed_at: timestamp,
    created_at: timestamp, updated_at: timestamp, ...changes,
  }
}

function pendingKey() {
  return key({
    status: 'pending_mentor', progress: { current: 'mentor_review', completed_steps: ['submitted'] },
    access_active: false, allowed_actions: ['withdraw'], models: [], key_prefix: null, claimed_at: null,
  })
}

function connection(source = key(), changes: Partial<StudentKeyConnection> = {}): StudentKeyConnection {
  return { ...source, api_key: keyMaterial, connection: { can_view_key: true, can_regenerate: true }, ...changes }
}

function application(changes: Partial<StudentModelApplication> = {}): StudentModelApplication {
  return {
    id: 'application-1', type: 'model', project, mentor, school_model_id: 'school-uuid',
    model_id: 'model-public-id', display_name: '待审模型', status: 'pending_mentor', request_note: '研究用途',
    decision_note: null, reviewed_at: null, created_at: timestamp, updated_at: timestamp,
    needs_reassignment: false, allowed_actions: ['withdraw'], ...changes,
  }
}

function server(overrides: Record<string, unknown> = {}) {
  const responses = new Map<string, unknown>(Object.entries({
    [`GET ${root}/organizations`]: [organization],
    [`GET ${root}/organizations/org/projects`]: [project, unusableProject, otherProject],
    [`GET ${keysPath}`]: [],
    [`GET ${applicationsPath}?limit=21`]: [],
    ...overrides,
  }))
  const requests: { method: string; path: string; body: unknown; signal?: AbortSignal | null }[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, 'https://school.example')
    const method = init?.method ?? 'GET'
    const path = url.pathname + url.search
    requests.push({ method, path, body: init?.body ? JSON.parse(String(init.body)) : undefined, signal: init?.signal })
    const target = `${method} ${path}`
    if (!responses.has(target)) throw new Error(`Unexpected request ${target}`)
    const reply = responses.get(target)
    const result = typeof reply === 'function' ? await reply() : reply
    return result instanceof Response ? result : Response.json({ data: result })
  }))
  return { requests, responses }
}

function keyChanged(status: string, action?: string) {
  window.dispatchEvent(new CustomEvent('nebula:refresh', { detail: {
    event: 'api_key.status_changed', data: { api_key_id: 'key-1', status, action },
  } }))
}

async function render(path = '/student/api-keys') {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/student/api-keys', name: 'student-api-keys', component: StudentKeys },
      { path: '/student/models', name: 'student-models', component: { template: '<div />' } },
    ],
  })
  await router.push(path)
  const page = mount(StudentKeys, { global: {
    plugins: [router],
    stubs: { AppDialog: { props: ['open', 'title'], emits: ['update:open'], template:
      '<section v-if="open" role="dialog" :aria-label="title"><button aria-label="关闭" @click="$emit(\'update:open\', false)">关闭</button><slot /></section>' } },
  } })
  await flushPromises()
  return { page, router, button: (text: string) => page.findAll('button').find(item => item.text() === text)! }
}

enableAutoUnmount(afterEach)
afterEach(() => {
  token.set(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('密钥申请与手工连接', () => {
  it('新 Key 申请只提交组织、项目和名称，未配导师的项目禁选', async () => {
    const { requests, responses } = server({
      [`POST ${keysPath}`]: () => {
        responses.set(`GET ${keysPath}`, [pendingKey()])
        return pendingKey()
      },
    })
    const { page } = await render()
    await page.get('select').setValue('org')
    await flushPromises()
    expect(page.get('option[value="no-mentor"]').attributes('disabled')).toBeDefined()
    await page.findAll('select')[1].setValue('project-1')
    await page.get('input').setValue(' 研究用密钥 ')
    await page.get('form').trigger('submit')
    await flushPromises()
    expect(requests.filter(row => row.method === 'POST').map(row => [row.path, row.body])).toEqual([
      [keysPath, { organization_id: 'org', project_id: 'project-1', name: '研究用密钥' }],
    ])
    expect(page.text()).toContain('密钥申请已提交')
    expect(page.text()).not.toMatch(/申请月额度|人民币|100 积分\s*=|添加模型/)
    expect(page.findAll('a').some(link => link.attributes('href') === '/student/models')).toBe(true)
    expect(page.findAll('a').some(link => link.attributes('href')?.includes('?key='))).toBe(false)
  })

  it('只读白名单默认折叠，保留三步并排除当前用不了的模型', async () => {
    const current = { ...messagesModel, available_protocols: [], addable: true, addable_protocols: ['anthropic'] }
    const hidden = { ...availableModel, model_id: 'no-key-coverage', addable: false }
    server({ [`GET ${keysPath}`]: [key({ models: [availableModel, current, responsesModel, unavailableModel, noPriceModel, hidden] }),
      key({ id: 'paused', status: 'inactive', access_active: false })] })
    const { page } = await render()
    const card = page.findAll('.key-card')[0]
    expect(card.text()).toContain('已提交')
    expect(card.text()).toContain('项目导师审核')
    expect(card.text()).toContain('领取生效')
    const list = card.get('details')
    expect(list.attributes('open')).toBeUndefined()
    expect(list.get('summary').text()).toBe('模型白名单（3）')
    expect(list.findAll('li').map(row => row.text())).toEqual(['chat-public-id', 'messages-public-id', 'responses-public-id'])
    expect(list.find('button').exists()).toBe(false)
    expect(page.findAll('.key-card')[1].get('summary').text()).toBe('模型白名单（0）')
    expect(card.text()).not.toMatch(/探活|历史授权|quote-unavailable|人民币|用量读取/)
    expect(card.text()).not.toContain('no-key-coverage')
  })

  it('审核只走 review，主动查看才读取连接详情和两个协议的公开模型 ID', async () => {
    const { requests } = server({
      [`GET ${keysPath}`]: [key()],
      [`GET ${keysPath}/key-1/review`]: { ...key(), api_key: 'STRAY_REVIEW_VALUE' },
      [`GET ${keysPath}/key-1`]: connection(),
    })
    const { page, button } = await render()
    await page.get('button[aria-label="审核状态 研究用密钥"]').trigger('click')
    await flushPromises()
    expect(page.get('[role="dialog"]').text()).toContain('审核项目导师 王老师')
    expect(page.get('[role="dialog"]').text()).toContain('项目本月已扣 0 积分')
    expect(page.get('[role="dialog"]').text()).not.toMatch(/STRAY_REVIEW_VALUE|手工连接/)
    expect(requests.some(request => request.path === `${keysPath}/key-1`)).toBe(false)
    await page.get('[aria-label="关闭"]').trigger('click')
    await button('查看密钥').trigger('click')
    await flushPromises()
    const dialog = page.get('[role="dialog"]')
    expect(dialog.get('[data-testid="api-key-detail"]').text()).toBe(keyMaterial)
    const chat = dialog.get('[aria-label="OpenAI Chat"]')
    const messages = dialog.get('[aria-label="Anthropic"]')
    expect(chat.text()).toContain('/v1/chat/completions')
    expect(chat.text()).toContain('Authorization: Bearer')
    expect(chat.text()).toContain('chat-public-id')
    expect(chat.text()).not.toMatch(/messages-public-id|responses-public-id/)
    expect(messages.text()).toContain('/v1/messages')
    expect(messages.text()).toContain('x-api-key')
    expect(messages.text()).toContain('anthropic-version: 2023-06-01')
    expect(messages.text()).toContain('messages-public-id')
    expect(dialog.text()).not.toMatch(/安装|一键|导入|审核项目导师/)
    expect(dialog.findAll('a').length).toBe(0)
    expect(requests.some(row => row.path.includes(keyMaterial))).toBe(false)
    await page.get('[aria-label="关闭"]').trigger('click')
    expect(page.text()).not.toContain(keyMaterial)
  })

  it('连接读失败可重试，服务端拒绝查看时不展示夹带的明文或重置动作', async () => {
    const { responses } = server({
      [`GET ${keysPath}`]: [key({ access_active: false })],
      [`GET ${keysPath}/key-1`]: Response.json({}, { status: 503 }),
    })
    const { page, button } = await render()
    await button('查看密钥').trigger('click')
    await flushPromises()
    expect(page.get('[role="alert"]').text()).toBeTruthy()
    responses.set(`GET ${keysPath}/key-1`, connection(key({ access_active: false }), {
      connection: { can_view_key: false, can_regenerate: false, credential_unavailable_reason: 'project_access_inactive' },
    }))
    await button('重新读取').trigger('click')
    await flushPromises()
    expect(page.get('[role="dialog"]').text()).toContain('项目资格已失效，暂时无法查看密钥')
    expect(page.get('[role="dialog"]').text()).not.toMatch(/TEST_STUDENT_KEY_PLACEHOLDER|重新生成密钥|chat-public-id/)
  })

  it('关窗、会话失效或收到密钥重置事件后，迟到的明文不再出现', async () => {
    let resolveConnection!: (value: StudentKeyConnection) => void
    const pending = new Promise<StudentKeyConnection>(resolve => { resolveConnection = resolve })
    const { responses, requests } = server({
      [`GET ${keysPath}`]: [key()],
      [`GET ${keysPath}/key-1`]: () => pending,
      [`GET ${keysPath}/key-1/review`]: key(),
    })
    const { page, button } = await render()
    await button('查看密钥').trigger('click')
    await flushPromises()
    await page.get('[aria-label="关闭"]').trigger('click')
    expect(requests.find(row => row.path === `${keysPath}/key-1`)?.signal?.aborted).toBe(true)
    await page.get('button[aria-label="审核状态 研究用密钥"]').trigger('click')
    resolveConnection(connection())
    await flushPromises()
    expect(page.text()).not.toContain(keyMaterial)
    await page.get('[aria-label="关闭"]').trigger('click')
    responses.set(`GET ${keysPath}/key-1`, connection())
    await button('查看密钥').trigger('click')
    await flushPromises()
    expect(page.text()).toContain(keyMaterial)
    keyChanged('active', 'student_regenerated')
    await flushPromises()
    expect(page.text()).not.toContain(keyMaterial)
    expect(requests.filter(row => row.path === `${keysPath}/key-1`)).toHaveLength(2)
    await button('重新读取').trigger('click')
    await flushPromises()
    expect(page.text()).toContain(keyMaterial)
    token.set('MOCK_SESSION_TOKEN')
    await flushPromises()
    token.set(null)
    await flushPromises()
    expect(page.find('[role="dialog"]').exists()).toBe(false)
    expect(page.text()).not.toContain(keyMaterial)
  })

  it('领取后列表读取失败仍可手动复制本次取得的值', async () => {
    const approved = key({ status: 'approved', access_active: false, allowed_actions: ['claim'],
      progress: { current: 'claim', completed_steps: ['submitted', 'mentor_review'] }, models: [], key_prefix: null })
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    const { responses } = server({
      [`GET ${keysPath}`]: [approved],
      [`POST ${keysPath}/key-1/claim`]: () => {
        responses.set(`GET ${keysPath}`, Response.json({}, { status: 503 }))
        return { api_key: keyMaterial, key_prefix: 'test-prefix', claimed_at: timestamp }
      },
    })
    try {
      const { page, button } = await render()
      await button('领取并启用').trigger('click')
      await button('确认领取').trigger('click')
      await flushPromises()
      expect(page.get('[role="dialog"]').attributes('aria-label')).toBe('查看密钥')
      expect(page.get('[data-testid="api-key-detail"]').text()).toBe(keyMaterial)
      await button('复制密钥').trigger('click')
      expect(writeText).toHaveBeenCalledExactlyOnceWith(keyMaterial)
      await page.get('[aria-label="关闭"]').trigger('click')
      expect(page.text()).not.toContain(keyMaterial)
    } finally {
      Reflect.deleteProperty(navigator, 'clipboard')
    }
  })

  it('按连接能力重置密钥，重置期间清空旧值，确认后只展示新值', async () => {
    let resolveRotation!: (value: { api_key: string; key_prefix: string; claimed_at: string }) => void
    const rotation = new Promise(resolve => { resolveRotation = resolve })
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const { responses, requests } = server({
      [`GET ${keysPath}`]: [key()],
      [`GET ${keysPath}/key-1`]: connection(),
      [`POST ${keysPath}/key-1/regenerate`]: () => rotation,
    })
    const { page, button } = await render()
    await button('查看密钥').trigger('click')
    await flushPromises()
    await button('重新生成密钥').trigger('click')
    expect(page.text()).not.toContain(keyMaterial)
    responses.set(`GET ${keysPath}`, [key({ key_prefix: 'rotated-prefix' })])
    resolveRotation({ api_key: rotatedMaterial, key_prefix: 'rotated-prefix', claimed_at: timestamp })
    await flushPromises()
    expect(page.get('[data-testid="api-key-detail"]').text()).toBe(rotatedMaterial)
    expect(requests.filter(row => row.method === 'POST').map(row => row.path)).toEqual([`${keysPath}/key-1/regenerate`])
    expect(page.findAll('a').every(link => !link.attributes('href')?.includes(rotatedMaterial))).toBe(true)
  })

  it('从审核状态撤回密钥申请，提交原因且从未读取连接凭据', async () => {
    const { requests, responses } = server({
      [`GET ${keysPath}`]: [pendingKey()],
      [`GET ${keysPath}/key-1/review`]: pendingKey(),
      [`POST ${keysPath}/key-1/withdraw`]: () => {
        responses.set(`GET ${keysPath}`, [key({
          status: 'rejected', progress: { current: 'withdrawn', completed_steps: ['submitted'] }, allowed_actions: [],
        })])
        return Response.json({ data: { withdrawn: true } })
      },
    })
    const { page, button } = await render()
    await page.get('button[aria-label="审核状态 研究用密钥"]').trigger('click')
    await flushPromises()
    await button('撤回申请').trigger('click')
    await page.get('[role="dialog"] textarea').setValue(' 项目计划有变 ')
    await page.get('[role="dialog"] form').trigger('submit')
    await flushPromises()
    expect(page.get('.key-review-status').text()).toContain('已撤回')
    expect(requests.filter(row => row.method === 'POST').map(({ path, body }) => [path, body])).toEqual([
      [`${keysPath}/key-1/withdraw`, { reason: '项目计划有变' }],
    ])
    expect(requests.some(row => row.path === `${keysPath}/key-1`)).toBe(false)
  })
})

describe('独立模型申请记录', () => {
  it('成功读取空列表后单独显示模型申请空态', async () => {
    server()
    const { page } = await render('/student/api-keys?tab=models')
    expect(page.text()).toContain('暂无模型申请')
    expect(page.find('[role="alert"]').exists()).toBe(false)
    expect(page.find('.key-card').exists()).toBe(false)
  })

  it('显示服务端状态和审核意见，按允许动作撤回，模型页不查询密钥', async () => {
    const submitted = application({ needs_reassignment: true, approval_blocked_reason: 'STUDENT_PROJECT_ACCESS_INACTIVE' })
    const approved = application({
      id: 'application-2', status: 'approved', display_name: '已批模型', decision_note: '同意使用', allowed_actions: [],
      student_id: 'dual-user', reviewed_by: 'dual-user', reviewed_role: 'mentor',
    })
    const { requests, responses } = server({
      [`GET ${applicationsPath}?limit=21`]: [submitted, approved],
      [`POST ${applicationsPath}/application-1/withdraw`]: () => {
        responses.set(`GET ${applicationsPath}?limit=21`, [
          { ...submitted, status: 'withdrawn', allowed_actions: [], needs_reassignment: false, approval_blocked_reason: undefined }, approved,
        ])
        return new Response(null, { status: 204 })
      },
    })
    const { page, button } = await render('/student/api-keys?tab=models')
    expect(page.text()).toContain('我的模型申请')
    expect(page.text()).toContain('待项目导师审核')
    expect(page.text()).toContain('已批准')
    expect(page.text()).toContain('本人以项目导师身份审批')
    expect(page.text()).toContain('需要重新指派审核项目导师')
    expect(page.text()).toContain('批准前需要有效的项目成员资格')
    expect(page.text()).toContain('同意使用')
    expect(page.findAll('details').every(details => details.attributes('open') === undefined)).toBe(true)
    await button('撤回模型申请').trigger('click')
    await page.get('[role="dialog"] textarea').setValue('无需继续申请')
    await page.get('[role="dialog"] form').trigger('submit')
    await flushPromises()
    expect(page.text()).toContain('已撤回')
    expect(requests.filter(row => row.method === 'POST').map(({ path, body }) => [path, body])).toEqual([
      [`${applicationsPath}/application-1/withdraw`, { comment: '无需继续申请' }],
    ])
    expect(requests.some(row => row.path.startsWith(keysPath))).toBe(false)
  })

  it('读取错误可重试，分页用服务端的最后一条申请 ID', async () => {
    const { requests, responses } = server({
      [`GET ${applicationsPath}?limit=21`]: Response.json({}, { status: 503 }),
      [`GET ${applicationsPath}?limit=21&before=item-19`]: [application({ id: 'item-20', status: 'rejected' })],
    })
    const { page, button } = await render('/student/api-keys?tab=models')
    expect(page.get('[role="alert"]').text()).toContain('读取失败')
    expect(page.text()).not.toContain('暂无模型申请')
    responses.set(`GET ${applicationsPath}?limit=21`, Array.from({ length: 21 }, (_, i) => application({ id: `item-${i}` })))
    await button('刷新申请').trigger('click')
    await flushPromises()
    expect(page.findAll('.application-row')).toHaveLength(20)
    await button('加载更多').trigger('click')
    await flushPromises()
    expect(requests.at(-1)?.path).toBe(`${applicationsPath}?limit=21&before=item-19`)
    expect(page.findAll('.application-row')).toHaveLength(21)
    expect(page.text()).toContain('未通过')
  })
})
