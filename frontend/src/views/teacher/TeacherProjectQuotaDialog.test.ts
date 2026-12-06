import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { APIError } from '../../api/client'
import { teacherAPI } from '../../api/teacher'
import type { Organization, Project, ProjectUsage } from '../../api/types'
import AppDialog from '../../components/AppDialog.vue'
import { calculateCredits } from '../../utils/format'
import TeacherProjects from './TeacherProjects.vue'
import TeacherOrganizations from './TeacherOrganizations.vue'
import TeacherProjectQuotaDialog from './TeacherProjectQuotaDialog.vue'

vi.mock('../../api/teacher', () => ({ teacherAPI: {
  projectUsage: vi.fn(), updateMemberQuota: vi.fn(), organizations: vi.fn(), projects: vi.fn(),
  mentorApplications: vi.fn(), projectBudgets: vi.fn(), updateProject: vi.fn(), updateProjectBudget: vi.fn(),
  updateOrganization: vi.fn(), projectMentorCandidates: vi.fn(),
} }))
vi.mock('../../composables/useToast', () => ({ useToast: () => ({ success: vi.fn() }) }))

const currentMonth = '2026-11'
const noPending = { pending: '0', in_flight_credits: '0', pending_review_credits: '0', pending_review_calls: 0, pending_review_tokens: null }
const reserved = { ...noPending, pending: '10', in_flight_credits: '4', pending_review_credits: '6', pending_review_calls: 1, pending_review: true }
const quotaWrite = (monthly_credits: string, expected_monthly_credits: string, expected_teacher_quota_ceiling: string | null = null) =>
  ({ monthly_credits, expected_monthly_credits, expected_teacher_quota_ceiling, month: currentMonth })
const project: Project = {
  id: 'project-1', name: '教学实验', organization_id: 'org-1', status: 'active',
  has_mentor: false, monthly_credit_quota: '1000', updated_at: '2026-11-20T08:00:00.000001Z',
}
const mentoredProject: Project = { ...project, has_mentor: true, mentors: [{ id: 'mentor-1', name: '导师乙', email: 'mentor@example.test' }] }
const organization: Organization = { id: 'org-1', name: '教学组织', status: 'active', updated_at: project.updated_at }
const stubs = {
  AppDialog: {
    props: ['open', 'title', 'size'], emits: ['update:open'],
    template: '<section v-if="open" role="dialog" :data-size="size"><h2>{{ title }}</h2><button aria-label="关闭" @click="$emit(\'update:open\', false)">关闭</button><slot /></section>',
  },
  LoadingRegion: { template: '<div><slot /></div>' },
  CreditDonut: { props: ['segments', 'total'], template: '<div data-donut="true" />' },
}
let snapshot: ProjectUsage
const wrappers: VueWrapper[] = []

function fixture(): ProjectUsage {
  return {
    project_id: project.id, project_name: project.name, month: currentMonth,
    quota: '1000', allocated: '100', available: '900', charged: '25', spendable: '965', ...reserved,
    members: [
      { user_id: 'student-1', user_name: '学生甲', is_student: true, student_status: 'active', quota: '100', credits: '25',
        available: '65', ...reserved, keys: [], free_models: [] },
      { user_id: 'mentor-1', user_name: '导师乙', is_student: false, student_status: 'historical', quota: '0', credits: '0', ...noPending,
        available: '0', keys: [], free_models: [] },
    ], models: [], free_models: [],
  }
}

function addStudent(quota = '0') {
  snapshot.members.push({
    user_id: 'student-2', user_name: '学生乙', is_student: true, student_status: 'active', quota, available: quota, credits: '0',
    ...noPending, keys: [], free_models: [],
  })
  snapshot.allocated = calculateCredits(snapshot.allocated, quota, 'add')
  snapshot.available = calculateCredits(snapshot.quota, snapshot.allocated, 'subtract')
}

function saveFixtureQuota(id: string, ceiling: string, quota = ceiling) {
  const member = snapshot.members.find(item => item.user_id === id)!
  const otherQuota = calculateCredits(snapshot.allocated, member.quota, 'subtract')
  snapshot.allocated = calculateCredits(otherQuota, quota, 'add')
  snapshot.available = calculateCredits(snapshot.quota, snapshot.allocated, 'subtract')
  member.quota = quota
  member.teacher_quota_ceiling = ceiling
  const minimum = calculateCredits(member.credits, member.pending ?? '0', 'add')
  member.available = calculateCredits(quota, minimum, 'subtract')
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-11-20T08:00:00Z'))
  snapshot = fixture()
  vi.mocked(teacherAPI.projectUsage).mockImplementation(async (_id, month) => ({ ...structuredClone(snapshot), month: month ?? currentMonth }))
  vi.mocked(teacherAPI.updateMemberQuota).mockImplementation(async (_projectID, id, body) => saveFixtureQuota(id, body.monthly_credits))
  vi.mocked(teacherAPI.organizations).mockResolvedValue([])
  vi.mocked(teacherAPI.projects).mockResolvedValue([project])
  vi.mocked(teacherAPI.mentorApplications).mockResolvedValue([])
  vi.mocked(teacherAPI.projectBudgets).mockResolvedValue({ data: [], meta: { partial: false, errors: [] } })
})

afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  vi.useRealTimers()
})

async function render(props: { project?: Project; initialMonth?: string } = {}) {
  const wrapper = mount(TeacherProjectQuotaDialog, {
    props: { project, initialMonth: currentMonth, ...props }, global: { stubs },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

function button(wrapper: VueWrapper, text: string) {
  const found = wrapper.findAll('button').find(item => item.text() === text)
  if (!found) throw new Error(`找不到按钮 ${text}`)
  return found
}

function memberRow(wrapper: Pick<VueWrapper, 'get'>, id = 'student-1') {
  return wrapper.get(`.quota-member[data-member-id="${id}"]`)
}

async function batchFill(wrapper: VueWrapper, value: string) {
  const batch = wrapper.get('.quota-batch')
  await batch.get('input').setValue(value)
  await batch.trigger('submit')
}

describe('学生额度弹窗', () => {
  it('两栏内容位于独立滚动区，语义化成员表与底部操作区没有内嵌横向滚动容器', async () => {
    const wrapper = await render()
    expect(wrapper.get('[role="dialog"]').attributes('data-size')).toBe('xwide')
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1)
    const scroll = wrapper.get('.quota-dialog > .quota-scroll[tabindex="0"]')
    const overview = scroll.get('.quota-layout > .quota-overview')
    expect(overview.get('.quota-summary').findAll('dt').map(term => term.text()))
      .toEqual(['项目月额度', '已分配', '可再分配', '本月已消耗', '在途与待核'])
    const table = scroll.get('.quota-layout > .quota-members > table.quota-table')
    expect(table.findAll('thead th[scope="col"]').map(cell => cell.text()))
      .toEqual(['成员', '已分配', '已用', '在途与待核', '剩余', '导师上限'])
    const row = memberRow(wrapper)
    expect(row.get('th[scope="row"]').text()).toContain('学生甲')
    expect(row.findAll('.quota-cell-label').map(label => label.text()))
      .toEqual(['已分配', '已用', '在途与待核', '剩余', '导师上限'])
    expect(row.get('.quota-entry > .quota-row-form').find('input[inputmode="decimal"]').exists()).toBe(true)
    expect(wrapper.get('.quota-dialog > .quota-footer').find('.quota-save-batch').exists()).toBe(false)
    expect(scroll.find('.quota-footer').exists()).toBe(false)
  })

  it('项目汇总和占比环图显示积分，行内保存后重读额度并通知父页面', async () => {
    const wrapper = await render()
    expect(wrapper.get('.quota-summary').text()).toContain('1,000')
    expect(wrapper.get('.quota-summary').text()).not.toContain('.000')
    expect(wrapper.findComponent(stubs.CreditDonut).props('segments')).toEqual([
      { name: '学生甲', value: 100000, displayValue: '100' },
      { name: '可再分配', value: 900000, color: '#dfe3ec', displayValue: '900' },
    ])
    const row = memberRow(wrapper)
    expect(row.get('input').element.value).toBe('100')
    await row.get('input').setValue('150.125')
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(project.id, 'student-1', quotaWrite('150.125', '100'))
    expect(wrapper.emitted('saved')).toHaveLength(1)
    expect(teacherAPI.projectUsage).toHaveBeenCalledTimes(2)
    expect(row.text()).toContain('115.125')
    expect(row.get('[role="status"]').text()).toBe('已保存')
  })

  it('允许手动下调至覆盖已用和待核的额度，拦住少于下限的请求', async () => {
    const wrapper = await render()
    const row = memberRow(wrapper)
    await row.get('input').setValue('34.999')
    expect(row.get('[role="alert"]').text()).toContain('至少需 35 积分')
    expect(row.get('.quota-save-row').attributes('disabled')).toBeDefined()
    await row.get('form').trigger('submit')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
    await row.get('input').setValue('35')
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(project.id, 'student-1', quotaWrite('35', '100'))
  })

  it.each(['-1', '10.1234', '1e3', '', 'NaN'])('行内提示非法额度 %s', async value => {
    const row = memberRow(await render())
    await row.get('input').setValue(value)
    expect(row.get('input').attributes('aria-invalid')).toBe('true')
    expect(row.get('[role="alert"]').text()).toContain('非负积分')
    expect(row.get('.quota-save-row').attributes('disabled')).toBeDefined()
    await row.get('form').trigger('submit')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
  })

  it('增加量超过项目可再分配额度时在本行拦截，输入可以继续修改', async () => {
    const row = memberRow(await render())
    await row.get('input').setValue('1000.001')
    expect(row.get('[role="alert"]').text()).toContain('上限不能超过项目月预算')
    expect(row.get('.quota-save-row').attributes('disabled')).toBeDefined()
    await row.get('form').trigger('submit')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
    expect(row.get('input').element.value).toBe('1000.001')
    await row.get('input').setValue('1000')
    expect(row.get('.quota-save-row').attributes('disabled')).toBeUndefined()
  })

  it('额度已覆盖承诺时隐藏补足入口', async () => {
    const row = memberRow(await render())
    expect(row.get('input').element.value).toBe('100')
    expect(row.find('.quota-top-up').exists()).toBe(false)
    expect(row.get('.quota-save-row').attributes('disabled')).toBeDefined()
    await row.get('form').trigger('submit')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
  })

  it('补足已用覆盖待核并向上取足三位小数，预览后才提交只升不降的写入', async () => {
    snapshot.members[0].credits = '95.000000000001'
    vi.mocked(teacherAPI.updateMemberQuota).mockImplementationOnce(async () => saveFixtureQuota('student-1', '105.001'))
    const row = memberRow(await render())
    await row.get('.quota-top-up').trigger('click')
    expect(row.get('input').element.value).toBe('105.001')
    expect(row.get('.quota-preview').text()).toContain('100 → 105.001 积分')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(
      project.id, 'student-1', { ...quotaWrite('105.001', '100'), increase_only: true },
    )
    expect(row.get('[role="status"]').text()).toBe('已保存')
  })

  it('补足与服务端更新冲突后保留原输入，重读已提高的额度并要求重新预览', async () => {
    snapshot.members[0].credits = '95'
    vi.mocked(teacherAPI.updateMemberQuota).mockImplementationOnce(async () => {
      saveFixtureQuota('student-1', '120')
      throw new APIError('member quota is already higher', 409, 'INVALID_STATE_TRANSITION')
    })
    const wrapper = await render()
    const row = memberRow(wrapper)
    await row.get('.quota-top-up').trigger('click')
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(row.get('input').element.value).toBe('105.000')
    expect(row.get('[role="alert"]').text()).toContain('当前额度已提高')
    expect(row.find('.quota-preview').exists()).toBe(false)
    expect(row.get('.quota-save-row').attributes('disabled')).toBeDefined()
    expect(wrapper.emitted('saved')).toBeUndefined()
    expect(row.find('.quota-top-up').exists()).toBe(false)
  })

  it('有有效导师时提升导师上限而保留实际分配，即使项目当前没有可再分配额度', async () => {
    snapshot.available = '0'
    snapshot.members[0].teacher_quota_ceiling = '100.000'
    vi.mocked(teacherAPI.updateMemberQuota).mockImplementationOnce(async (_projectID, id, body) => {
      snapshot.members.find(member => member.user_id === id)!.teacher_quota_ceiling = body.monthly_credits
    })
    const row = memberRow(await render({ project: mentoredProject }))
    expect(row.text()).toContain('导师负责分配')
    await row.get('input').setValue('200')
    expect(row.get('.quota-save-row').attributes('disabled')).toBeUndefined()
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(project.id, 'student-1', quotaWrite('200', '100', '100.000'))
    expect(row.get('input').element.value).toBe('200')
    expect(row.get('td').text()).toContain('100')
    expect(row.text()).toContain('当前 200')
  })

  it('降低上限会显式预览收紧，同时把旧导师上限写入并发校验', async () => {
    snapshot.members[0].teacher_quota_ceiling = '160'
    const row = memberRow(await render({ project: mentoredProject }))
    await row.get('input').setValue('90')
    expect(row.get('.quota-preview').text()).toContain('从 100 收紧至 90')
    expect(row.get('.quota-save-row').text()).toBe('确认收紧')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(project.id, 'student-1', quotaWrite('90', '100', '160'))
  })

  it('零上限与无上限分别处理，遇到上限并发变更保留草稿供重新确认', async () => {
    const student = snapshot.members[0]
    student.teacher_quota_ceiling = '0.000'
    student.quota = '0.000'
    vi.mocked(teacherAPI.updateMemberQuota).mockRejectedValueOnce(new APIError('教师额度上限已变化，请核对最新值后重试', 409, 'INVALID_STATE_TRANSITION'))
    const row = memberRow(await render({ project: mentoredProject }))
    expect(row.text()).toContain('当前 0')
    await row.get('input').setValue('90')
    student.teacher_quota_ceiling = '10'
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(project.id, 'student-1', quotaWrite('90', '0.000', '0.000'))
    expect(row.get('input').element.value).toBe('90')
    expect(row.text()).toContain('当前 10')
    expect(row.get('[role="alert"]').text()).toContain('教师额度上限已变化')
  })

  it('10 积分待核、0.200 在途及 1.2504 已扣时，拒绝 11.450 并允许 11.451', async () => {
    Object.assign(snapshot.members[0], {
      quota: '15.000', credits: '1.2504', pending: '10.200', in_flight_credits: '0.200',
      pending_review_credits: '10.000', available: '3.5496',
    })
    const row = memberRow(await render())
    await row.get('input').setValue('11.450')
    expect(row.get('[role="alert"]').text()).toContain('至少需 11.451 积分')
    expect(row.get('.quota-save-row').attributes('disabled')).toBeDefined()
    await row.get('form').trigger('submit')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
    await row.get('input').setValue('11.451')
    expect(row.get('.quota-save-row').attributes('disabled')).toBeUndefined()
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(
      project.id, 'student-1', quotaWrite('11.451', '15.000'),
    )
  })

  it('待核列分别显示积分和 Token，并区分确认的零值、未知和有调用待核', async () => {
    addStudent()
    Object.assign(snapshot, { pending_review_calls: 2, pending_review_tokens: '1250' })
    Object.assign(snapshot.members[0], { pending_review_credits: '0', pending_review_tokens: '1210' })
    Object.assign(snapshot.members[1], { pending_review_calls: 1, pending_review_tokens: '0', pending_review: true })
    Object.assign(snapshot.members[2], { pending_review_calls: 1, pending_review_tokens: null, pending_review: true })
    const wrapper = await render()
    expect(wrapper.get('.quota-summary .quota-pending').text()).toContain('在途 4 积分')
    expect(wrapper.get('.quota-summary .quota-pending').text()).toContain('待核预留 6 积分')
    expect(wrapper.get('.quota-summary .quota-pending').text()).toContain('Token 1,250')
    const unpriced = memberRow(wrapper).get('.quota-pending')
    expect(unpriced.text()).toContain('待核预留 0 积分')
    expect(unpriced.text()).toContain('Token 1,210')
    expect(unpriced.text()).toContain('待核 1 笔')
    expect(memberRow(wrapper, 'mentor-1').get('.quota-pending').text()).toContain('待核预留 0 积分')
    expect(memberRow(wrapper, 'mentor-1').get('.quota-pending').text()).toContain('Token 0')
    const missing = memberRow(wrapper, 'student-2').get('.quota-pending')
    expect(missing.text()).toContain('待核预留 0 积分')
    expect(missing.text()).toContain('Token 未知')
  })

  it('批量填入只写学生输入，逐行报告保存状态，失败行可用原输入重试', async () => {
    addStudent()
    let finishFirst!: () => void
    vi.mocked(teacherAPI.updateMemberQuota)
      .mockImplementationOnce(async (_projectID, id, body) => {
        await new Promise<void>(resolve => { finishFirst = resolve })
        saveFixtureQuota(id, body.monthly_credits)
      })
      .mockRejectedValueOnce(new Error('模拟保存失败'))
    const wrapper = await render()
    const first = memberRow(wrapper)
    const second = memberRow(wrapper, 'student-2')
    await batchFill(wrapper, '180.125')
    expect(first.get('input').element.value).toBe('180.125')
    expect(second.get('input').element.value).toBe('180.125')
    expect(memberRow(wrapper, 'mentor-1').find('input').exists()).toBe(false)
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()

    await wrapper.get('.quota-save-batch').trigger('click')
    expect(first.get('[role="status"]').text()).toBe('正在保存…')
    expect(second.get('[role="status"]').text()).toBe('待保存')
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledTimes(1)
    finishFirst()
    await flushPromises()
    expect(first.get('[role="status"]').text()).toBe('已保存')
    expect(second.get('[role="alert"]').text()).toContain('保存失败')
    expect(second.get('input').element.value).toBe('180.125')
    expect(second.get('.quota-save-row').text()).toBe('重试')
    expect(wrapper.emitted('saved')).toHaveLength(1)

    await second.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenNthCalledWith(2, project.id, 'student-2', quotaWrite('180.125', '0'))
    expect(teacherAPI.updateMemberQuota).toHaveBeenNthCalledWith(3, project.id, 'student-2', quotaWrite('180.125', '0'))
    expect(second.get('[role="status"]').text()).toBe('已保存')
    expect(wrapper.emitted('saved')).toHaveLength(2)
  })

  it('批量保存每成功一行就扣减可再分配额度，后续超额行留在表内提示', async () => {
    snapshot.quota = '250'
    addStudent()
    const wrapper = await render()
    await batchFill(wrapper, '140')
    expect(memberRow(wrapper, 'student-2').find('[role="alert"]').exists()).toBe(false)
    await wrapper.get('.quota-save-batch').trigger('click')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenCalledExactlyOnceWith(project.id, 'student-1', quotaWrite('140', '100'))
    const second = memberRow(wrapper, 'student-2')
    expect(second.get('[role="alert"]').text()).toContain('超过项目可再分配的 110 积分')
    expect(second.get('input').element.value).toBe('140')
  })

  it('批量保存先释放确认下调的额度，再使用可再分配额度', async () => {
    snapshot.quota = '400'
    addStudent('250')
    const wrapper = await render()
    await batchFill(wrapper, '200')
    expect(memberRow(wrapper).get('[role="alert"]').text()).toContain('50 积分')
    await wrapper.get('.quota-save-batch').trigger('click')
    await flushPromises()
    expect(teacherAPI.updateMemberQuota).toHaveBeenNthCalledWith(1, project.id, 'student-2', quotaWrite('200', '250'))
    expect(teacherAPI.updateMemberQuota).toHaveBeenNthCalledWith(2, project.id, 'student-1', quotaWrite('200', '100'))
    expect(memberRow(wrapper).get('[role="status"]').text()).toBe('已保存')
  })

  it('历史月份与停用项目只读，导师和未知身份在本月也不可编辑', async () => {
    const historical = await render({ initialMonth: '2026-10' })
    expect(historical.text()).toContain('历史月份只读')
    expect(memberRow(historical).find('input').exists()).toBe(false)
    const inactive = await render({ project: { ...project, status: 'inactive' } })
    expect(inactive.text()).toContain('项目已停用')
    expect(memberRow(inactive).find('input').exists()).toBe(false)
    snapshot.members[0].is_student = false
    snapshot.members[0].student_status = 'historical'
    const current = await render()
    expect(memberRow(current, 'mentor-1').text()).toContain('历史成员')
    expect(memberRow(current, 'mentor-1').text()).toContain('只读')
    expect(memberRow(current, 'mentor-1').find('input').exists()).toBe(false)
    expect(memberRow(current).find('input').exists()).toBe(false)
    expect(current.find('.quota-batch').exists()).toBe(false)
  })

  it('挂到项目页后切月只刷新弹窗，保存刷新项目页，关闭后可以重开', async () => {
    const page = mount(TeacherProjects, { global: { stubs } })
    wrappers.push(page)
    await flushPromises()
    await button(page, '管理项目').trigger('click')
    await button(page, '学生额度').trigger('click')
    await flushPromises()
    const dialog = page.getComponent(TeacherProjectQuotaDialog)
    await dialog.get('input[type="month"]').setValue('2026-10')
    await flushPromises()
    expect(teacherAPI.projectUsage).toHaveBeenLastCalledWith(project.id, '2026-10')
    expect(page.get<HTMLInputElement>('.page-heading input[type="month"]').element.value).toBe(currentMonth)
    expect(teacherAPI.projects).toHaveBeenCalledTimes(1)
    expect(teacherAPI.projectBudgets).toHaveBeenCalledTimes(1)
    await dialog.get('input[type="month"]').setValue(currentMonth)
    await flushPromises()
    const row = memberRow(dialog)
    await row.get('input').setValue('200')
    await row.get('form').trigger('submit')
    await flushPromises()
    expect(teacherAPI.projects).toHaveBeenCalledTimes(2)
    expect(teacherAPI.projectBudgets).toHaveBeenCalledTimes(2)
    await dialog.get('.quota-footer button').trigger('click')
    expect(page.findComponent(TeacherProjectQuotaDialog).exists()).toBe(false)
    await button(page, '学生额度').trigger('click')
    await flushPromises()
    expect(page.getComponent(TeacherProjectQuotaDialog).get<HTMLInputElement>('input[type="month"]').element.value).toBe(currentMonth)
  })

  it('较早月份的慢响应不能覆盖后来选中的月份', async () => {
    let finish!: (value: ProjectUsage) => void
    vi.mocked(teacherAPI.projectUsage).mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const wrapper = await render()
    await wrapper.get('input[type="month"]').setValue('2026-10')
    await flushPromises()
    finish({ ...snapshot, quota: '9999' })
    await flushPromises()
    expect(wrapper.get('.quota-summary').text()).toContain('1,000')
    expect(wrapper.get('.quota-summary').text()).not.toContain('9,999')
    expect(wrapper.find('.quota-row-form').exists()).toBe(false)
  })

  it('读取失败后可重试，零分配显示尚未分配', async () => {
    snapshot.members[0].quota = '0'
    snapshot.allocated = '0'
    vi.mocked(teacherAPI.projectUsage).mockRejectedValueOnce(new Error('模拟读取失败'))
    const wrapper = await render()
    expect(wrapper.get('[role="alert"]').text()).toContain('读取学生额度失败')
    expect(wrapper.text()).not.toContain('暂无成员用量')
    expect(wrapper.text()).not.toContain('尚未分配')
    await button(wrapper, '重新加载').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('尚未分配')
    expect(wrapper.find('[data-donut]').exists()).toBe(false)
  })

  it('分配图计入停用学生，禁止在新账月沿用旧弹窗的调额草稿', async () => {
    addStudent('40')
    Object.assign(snapshot.members[2], { is_student: false, student_status: 'disabled', user_name: '停用学生' })
    const wrapper = await render()
    expect(wrapper.get('.quota-summary').text()).toContain('已分配140')
    expect(wrapper.findComponent(stubs.CreditDonut).props('segments')).toContainEqual({
      name: '停用学生（停用）', value: 40000, displayValue: '40',
    })
    expect(memberRow(wrapper, 'student-2').text()).toContain('学生已停用')
    expect(memberRow(wrapper, 'student-2').find('input').exists()).toBe(false)
    const row = memberRow(wrapper)
    await row.get('input').setValue('110')
    vi.setSystemTime(new Date('2026-11-30T16:00:00Z'))
    await row.get('form').trigger('submit')
    expect(teacherAPI.updateMemberQuota).not.toHaveBeenCalled()
    expect(wrapper.get('[role="alert"]').text()).toContain('账月已变化')
    expect(row.get('input').element.value).toBe('110')
  })
})

it('项目原入口用一次 PATCH 保存名称和月额度，失败后保留内容可重试', async () => {
  vi.mocked(teacherAPI.organizations).mockResolvedValue([organization])
  vi.mocked(teacherAPI.updateProject)
    .mockRejectedValueOnce(new APIError('budget conflict', 409, 'PROJECT_QUOTA_ALLOCATION_EXCEEDED'))
    .mockResolvedValueOnce({ ...project, name: '修改后的项目', monthly_credit_quota: '75' })
  const page = mount(TeacherProjects, { global: { stubs } })
  wrappers.push(page)
  await flushPromises()
  await button(page, '管理项目').trigger('click')
  await button(page, '编辑项目预算与资料').trigger('click')
  const dialog = page.get('[role="dialog"]')
  const name = dialog.get<HTMLInputElement>('input:not([inputmode])')
  const quota = dialog.get<HTMLInputElement>('input[inputmode="decimal"]')
  await name.setValue('修改后的项目')
  await quota.setValue('70')
  await dialog.get('form').trigger('submit')
  await flushPromises()
  expect(dialog.get('[role="alert"]').text()).toContain('项目月额度')
  expect(name.element.value).toBe('修改后的项目')
  expect(quota.element.value).toBe('70')
  expect(teacherAPI.projects).toHaveBeenCalledTimes(1)
  expect(teacherAPI.updateProject).toHaveBeenCalledExactlyOnceWith(project.id, {
    name: '修改后的项目', monthly_credit_quota: '70', month: currentMonth, expected_updated_at: project.updated_at,
  })
  await quota.setValue('75')
  await dialog.get('form').trigger('submit')
  await flushPromises()
  expect(teacherAPI.updateProject).toHaveBeenLastCalledWith(project.id, {
    name: '修改后的项目', monthly_credit_quota: '75', month: currentMonth, expected_updated_at: project.updated_at,
  })
  expect(teacherAPI.updateProjectBudget).not.toHaveBeenCalled()
  expect(teacherAPI.projects).toHaveBeenCalledTimes(2)
  expect(page.find('[role="dialog"]').exists()).toBe(false)
})

it('项目页慢账月和旧项目的导师候选都无法覆盖已选范围', async () => {
  const secondProject = { ...mentoredProject, id: 'project-2', name: '另一项目' }
  vi.mocked(teacherAPI.projects).mockResolvedValue([mentoredProject, secondProject])
  const budget = {
    ...fixture(), id: project.id, organization_id: project.organization_id, name: project.name,
    status: project.status, updated_at: project.updated_at!,
  }
  let oldBudgets!: (value: Awaited<ReturnType<typeof teacherAPI.projectBudgets>>) => void
  vi.mocked(teacherAPI.projectBudgets)
    .mockImplementationOnce(() => new Promise(resolve => { oldBudgets = resolve }))
    .mockResolvedValueOnce({ data: [{ ...budget, quota: '233', month: '2026-10' }], meta: {} })
  let oldCandidates!: (value: Awaited<ReturnType<typeof teacherAPI.projectMentorCandidates>>) => void
  vi.mocked(teacherAPI.projectMentorCandidates)
    .mockImplementationOnce(() => new Promise(resolve => { oldCandidates = resolve }))
    .mockResolvedValueOnce({ data: [{ id: 'm2', name: '当前候选', email: 'm2@example.test', is_member: false }], meta: {} })
  const page = mount(TeacherProjects, { global: { stubs } })
  wrappers.push(page)
  await flushPromises()
  await page.get('input[type="month"]').setValue('2026-10')
  await flushPromises()
  expect(page.text()).toContain('月预算 233')
  oldBudgets({ data: [{ ...budget, quota: '999' }], meta: {} })
  await flushPromises()
  expect(page.text()).toContain('月预算 233')
  expect(page.text()).not.toContain('月预算 999')
  const entries = page.findAll('.project-entry')
  await entries[0].get('button[aria-expanded]').trigger('click')
  const buttons = page.findAll('button').filter(item => item.text() === '导师管理')
  await buttons[0].trigger('click')
  await button(page, '添加导师').trigger('click')
  await page.get('[role="dialog"] button[aria-label="关闭"]').trigger('click')
  await entries[1].get('button[aria-expanded]').trigger('click')
  await buttons[1].trigger('click')
  await button(page, '添加导师').trigger('click')
  await flushPromises()
  oldCandidates({ data: [{ id: 'm1', name: '旧项目候选', email: 'm1@example.test', is_member: false }], meta: {} })
  await flushPromises()
  const dialog = page.get('[role="dialog"]')
  expect(dialog.text()).toContain('另一项目')
  expect(dialog.text()).toContain('当前候选')
  expect(dialog.text()).not.toContain('旧项目候选')
})

it('组织改名重试沿用停用后的版本，只发明确修改的字段', async () => {
  const stopped = { ...organization, status: 'inactive' as const, updated_at: '2026-11-20T08:00:00.000002Z' }
  vi.mocked(teacherAPI.organizations).mockResolvedValueOnce([organization]).mockResolvedValue([stopped])
  vi.mocked(teacherAPI.updateOrganization)
    .mockRejectedValueOnce(new APIError('资料已被其他操作修改', 409, 'INVALID_STATE_TRANSITION'))
    .mockResolvedValueOnce({ ...stopped, name: '新的组织名' })
  const page = mount(TeacherOrganizations, { global: { stubs } })
  wrappers.push(page)
  await flushPromises()
  await button(page, '编辑').trigger('click')
  const dialog = page.get('[role="dialog"]')
  const name = dialog.get<HTMLInputElement>('input')
  await name.setValue('新的组织名')
  await dialog.get('form').trigger('submit')
  await flushPromises()
  expect(name.element.value).toBe('新的组织名')
  expect(teacherAPI.updateOrganization).toHaveBeenCalledExactlyOnceWith(organization.id, {
    name: '新的组织名', expected_updated_at: organization.updated_at,
  })
  await button(page, '读取最新资料').trigger('click')
  await flushPromises()
  expect(dialog.get('[role="alert"]').text()).toContain('组织当前为停用')
  expect(name.element.value).toBe('新的组织名')
  await dialog.get('form').trigger('submit')
  await flushPromises()
  expect(teacherAPI.updateOrganization).toHaveBeenLastCalledWith(organization.id, {
    name: '新的组织名', expected_updated_at: stopped.updated_at,
  })
})

it('AppDialog 新尺寸优先，原 wide 属性仍兼容', async () => {
  const wrapper = mount(AppDialog, {
    props: { open: true, title: '尺寸测试', wide: true },
    global: { stubs: {
      DialogRoot: { template: '<div><slot /></div>' },
      DialogPortal: { template: '<div><slot /></div>' },
      DialogContent: { template: '<div><slot /></div>' },
      DialogTitle: { template: '<h2><slot /></h2>' },
      DialogOverlay: true, DialogClose: true,
    } },
  })
  wrappers.push(wrapper)
  expect(wrapper.get('.dialog-content').classes()).toContain('wide')
  await wrapper.setProps({ size: 'xwide' })
  expect(wrapper.get('.dialog-content').classes()).toContain('xwide')
  expect(wrapper.get('.dialog-content').classes()).not.toContain('wide')
  await wrapper.setProps({ size: 'default' })
  expect(wrapper.get('.dialog-content').classes()).not.toContain('wide')
  expect(wrapper.get('.dialog-content').classes()).not.toContain('xwide')
})
