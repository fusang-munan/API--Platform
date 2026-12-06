<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { teacherAPI } from '../../api/teacher'
import type { Application, MentorCandidate, MentorSummary, Organization, Project, ProjectBudget, ProjectReadError, ProjectUpdate } from '../../api/types'
import { APIError } from '../../api/client'
import StatusBadge from '../../components/StatusBadge.vue'
import AppDialog from '../../components/AppDialog.vue'
import TeacherProjectQuotaDialog from './TeacherProjectQuotaDialog.vue'
import TeacherProjectAccessDialog from './TeacherProjectAccessDialog.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import EmptyState from '../../components/EmptyState.vue'
import { useLoadState } from '../../composables/useLoadState'
import { useToast } from '../../composables/useToast'
import { schoolMonth } from '../../utils/format'
import { formatCredits } from '../../utils/credits'
import { accessError } from '../../utils/projectAccess'

const orgs = ref<Organization[]>([])
const projects = ref<Project[]>([])
const budgets = ref<ProjectBudget[]>([])
const budgetErrors = ref<ProjectReadError[]>([])
const apps = ref<Application[]>([])
const month = ref(schoolMonth())
const organization = ref('')
const query = ref('')
const drawer = ref(false)
const editing = ref<Project | null>(null)
const editMonth = ref('')
const saving = ref(false)
const editError = ref('')
const editConflict = ref(false)
const manageProject = ref<Project | null>(null)
const mentorSaving = ref(false)
const mentorWriteError = ref('')
const mentorPicker = ref<'add' | 'replace' | null>(null)
const replacingMentor = ref<MentorSummary | null>(null)
const candidates = ref<MentorCandidate[]>([])
const candidateQuery = ref('')
const candidateCursor = ref<string | null>(null)
const candidateLoading = ref(false)
const candidateError = ref('')
const reviewing = ref<Application | null>(null)
const comment = ref('')
const mentorReviewError = ref('')
const mentorReviewSaving = ref(false)
const mentorTabButton = ref<HTMLButtonElement | null>(null)
const error = ref('')
const toast = useToast()
const loadState = useLoadState()
const detailProject = ref<Project | null>(null)
const accessProject = ref<Project | null>(null)
const expandedProject = ref('')
const form = reactive({ organization_id: '', name: '', description: '', status: 'active' as 'active' | 'inactive', monthly_credit_quota: '' })
let listRequest = 0
let candidateRequest = 0
let budgetScope = ''
let dialogOpener: HTMLElement | null = null

type Tab = 'projects' | 'pending'
const tab = ref<Tab>('projects')

const quotaChanged = computed(() => editing.value != null && form.monthly_credit_quota.trim() !== editing.value.monthly_credit_quota)
const budgetsById = computed(() => new Map(budgets.value.map(row => [row.id, row])))
const filtered = computed(() => projects.value.filter(project => {
  if (organization.value && project.organization_id !== organization.value) return false
  return !query.value || project.name.toLowerCase().includes(query.value.toLowerCase())
}))
const pendingApps = computed(() => apps.value.filter(app => app.status === 'pending' && app.mentor.status === 'active'))
const pickerCandidates = computed(() => candidates.value.filter(candidate => !candidate.is_member))

async function load() {
  const request = ++listRequest
  const params = new URLSearchParams({ month: month.value, ...(organization.value ? { organization_id: organization.value } : {}) }).toString()
  if (params !== budgetScope) {
    budgets.value = []
    budgetErrors.value = []
  }
  await loadState.run(async () => {
    try {
      const [organizations, nextProjects, applications, nextBudgets] = await Promise.all([
        teacherAPI.organizations(),
        teacherAPI.projects(),
        teacherAPI.mentorApplications(),
        teacherAPI.projectBudgets(params),
      ])
      if (request !== listRequest) return
      budgetScope = params
      orgs.value = organizations
      projects.value = nextProjects
      apps.value = applications
      budgets.value = nextBudgets.data
      budgetErrors.value = nextBudgets.meta.errors ?? []
      error.value = ''
    } catch (e) {
      if (request === listRequest) error.value = msg(e)
    }
  })
}

function open(project?: Project, event?: MouseEvent) {
  if (saving.value) return
  dialogOpener = event ? event.currentTarget as HTMLElement : null
  editing.value = project ?? null
  editMonth.value = schoolMonth()
  editError.value = ''
  editConflict.value = false
  Object.assign(form, {
    organization_id: project?.organization_id ?? '',
    name: project?.name ?? '',
    description: project?.description ?? '',
    status: project?.status ?? 'active',
    monthly_credit_quota: project?.monthly_credit_quota ?? '',
  })
  drawer.value = true
}

async function save() {
  if (saving.value || editConflict.value) return
  const project = editing.value
  const newQuota = form.monthly_credit_quota.trim()
  const changesQuota = quotaChanged.value
  if (!newQuota) {
    editError.value = '请填写月额度'
    return
  }
  saving.value = true
  editError.value = ''
  try {
    if (project) {
      const body: ProjectUpdate = {
        expected_updated_at: project.updated_at ?? '',
        ...(form.name !== project.name ? { name: form.name } : {}),
        ...(form.description !== (project.description ?? '') ? { description: form.description } : {}),
        ...(form.status !== project.status ? { status: form.status } : {}),
        ...(changesQuota ? { monthly_credit_quota: newQuota, month: editMonth.value } : {}),
      }
      if (Object.keys(body).length > 1) await teacherAPI.updateProject(project.id, body)
    } else {
      await teacherAPI.createProject({
        organization_id: form.organization_id,
        name: form.name,
        description: form.description,
        status: form.status,
        monthly_credit_quota: newQuota,
      })
    }
    toast.success(project ? (changesQuota ? '项目与额度已更新' : '项目已更新') : '项目已创建')
    closeProjectDialog()
    await load()
  } catch (e) {
    editError.value = msg(e)
    editConflict.value = e instanceof APIError && e.code === 'INVALID_STATE_TRANSITION'
  } finally {
    saving.value = false
  }
}

async function refreshEditVersion() {
  const original = editing.value
  if (!original || saving.value) return
  saving.value = true
  try {
    const latest = (await teacherAPI.projects()).find(project => project.id === original.id)
    if (!latest) {
      editError.value = '未能读取该项目的最新资料，请重试。'
      return
    }
    if (form.name === original.name) form.name = latest.name
    if (form.description === (original.description ?? '')) form.description = latest.description ?? ''
    if (form.status === original.status) form.status = latest.status
    if (!quotaChanged.value) form.monthly_credit_quota = latest.monthly_credit_quota ?? ''
    editing.value = latest
    editMonth.value = schoolMonth()
    editConflict.value = false
    editError.value = `已读取最新资料，当前月额度为 ${latest.monthly_credit_quota}。请核对草稿后再次保存。`
  } catch (e) {
    editError.value = msg(e)
  } finally {
    saving.value = false
  }
}

function closeProjectDialog() {
  drawer.value = false
  accessProject.value = null
  detailProject.value = null
  void nextTick(() => dialogOpener?.focus())
}

function openProjectDetails(project: Project, kind: 'quota' | 'access', event: MouseEvent) {
  dialogOpener = event.currentTarget as HTMLElement
  if (kind === 'quota') detailProject.value = project
  else accessProject.value = project
}

function openMentorManage(project: Project, event: MouseEvent) {
  dialogOpener = event.currentTarget as HTMLElement
  manageProject.value = project
  mentorWriteError.value = ''
  closeMentorPicker()
}

function closeMentorManage() {
  if (mentorSaving.value) return
  manageProject.value = null
  closeMentorPicker()
  void nextTick(() => dialogOpener?.focus())
}

function closeMentorPicker() {
  mentorPicker.value = null
  replacingMentor.value = null
  candidateQuery.value = ''
  invalidateCandidates()
}

function invalidateCandidates() {
  candidateRequest += 1
  candidateCursor.value = null
  candidates.value = []
  candidateLoading.value = false
  candidateError.value = ''
}

function openAddPicker() {
  mentorPicker.value = 'add'
  replacingMentor.value = null
  candidateQuery.value = ''
  candidateCursor.value = null
  void searchCandidates(true)
}

function openReplacePicker(mentor: MentorSummary) {
  mentorPicker.value = 'replace'
  replacingMentor.value = mentor
  candidateQuery.value = ''
  candidateCursor.value = null
  void searchCandidates(true)
}

async function refreshManageProject() {
  const projectID = manageProject.value?.id
  await load()
  if (projectID && manageProject.value?.id === projectID) {
    manageProject.value = projects.value.find(project => project.id === projectID) ?? manageProject.value
  }
}

async function searchCandidates(reset = true) {
  const projectID = manageProject.value?.id
  if (!projectID || !mentorPicker.value || (!reset && (candidateLoading.value || !candidateCursor.value))) return
  if (reset) invalidateCandidates()
  const request = ++candidateRequest
  candidateLoading.value = true
  candidateError.value = ''
  try {
    const page = await teacherAPI.projectMentorCandidates(projectID, candidateQuery.value, reset ? '' : candidateCursor.value ?? '', 20)
    if (request !== candidateRequest) return
    candidates.value = reset ? page.data : [...candidates.value, ...page.data]
    candidateCursor.value = page.meta.next_cursor ?? null
  } catch (e) {
    if (request === candidateRequest) candidateError.value = msg(e)
  } finally {
    if (request === candidateRequest) candidateLoading.value = false
  }
}

async function addMentor(candidate: MentorCandidate) {
  if (!manageProject.value || mentorSaving.value || !confirm(`确认添加 ${candidate.name} 为导师？`)) return
  mentorSaving.value = true
  mentorWriteError.value = ''
  try {
    await teacherAPI.assignProjectMentor(manageProject.value.id, candidate.id)
    toast.success('导师已添加')
    closeMentorPicker()
    await refreshManageProject()
  } catch (e) {
    mentorWriteError.value = accessError(e)
  } finally {
    mentorSaving.value = false
  }
}

async function replaceMentor(candidate: MentorCandidate) {
  const project = manageProject.value
  const original = replacingMentor.value
  if (!project || !original || mentorSaving.value || !confirm(`确认将 ${original.name} 更换为 ${candidate.name}？`)) return
  mentorSaving.value = true
  mentorWriteError.value = ''
  let added = false
  try {
    await teacherAPI.assignProjectMentor(project.id, candidate.id)
    added = true
    await teacherAPI.removeProjectMentor(project.id, original.id)
    toast.success('导师已更换')
    closeMentorPicker()
    await refreshManageProject()
  } catch (e) {
    mentorWriteError.value = added ? `新导师已添加，请重试移除原导师。${accessError(e)}` : accessError(e)
    if (added) {
      closeMentorPicker()
      await refreshManageProject()
    }
  } finally {
    mentorSaving.value = false
  }
}

async function removeMentor(mentor: MentorSummary) {
  if (!manageProject.value || mentorSaving.value || !confirm(`确认移除导师 ${mentor.name}？`)) return
  mentorSaving.value = true
  mentorWriteError.value = ''
  try {
    await teacherAPI.removeProjectMentor(manageProject.value.id, mentor.id)
    toast.success('导师已移除')
    await refreshManageProject()
  } catch (e) {
    mentorWriteError.value = accessError(e)
  } finally {
    mentorSaving.value = false
  }
}

function openMentorReview(application: Application, event: MouseEvent) {
  dialogOpener = event.currentTarget as HTMLElement
  mentorReviewError.value = ''
  comment.value = ''
  reviewing.value = application
}

function closeMentorReview() {
  reviewing.value = null
  void nextTick(() => {
    if (dialogOpener?.isConnected) dialogOpener.focus()
    else mentorTabButton.value?.focus()
  })
}

async function review(approve: boolean) {
  if (!reviewing.value || mentorReviewSaving.value) return
  if (!approve && !comment.value.trim()) {
    mentorReviewError.value = '请填写驳回原因。'
    return
  }
  mentorReviewSaving.value = true
  mentorReviewError.value = ''
  try {
    await teacherAPI.reviewMentor(reviewing.value.id, approve, comment.value.trim() || undefined)
    await load()
    closeMentorReview()
  } catch (e) {
    mentorReviewError.value = accessError(e)
  } finally {
    mentorReviewSaving.value = false
  }
}

function mentorLabel(project: Project) {
  if (!project.mentors?.length) return '暂无导师'
  return project.mentors.length > 1 ? `${project.mentors.length} 位导师` : `导师 ${project.mentors[0].name}`
}

function budgetStats(project: Project) {
  return budgetsById.value.get(project.id)
}

function orgName(id: string) {
  return orgs.value.find(org => org.id === id)?.name ?? ''
}

function statsLine(project: Project) {
  const stats = budgetStats(project)
  if (budgetErrors.value.some(error => error.project_id === project.id)) return '所选账月的额度读取失败'
  if (!stats) return month.value === schoolMonth() && project.monthly_credit_quota != null
    ? `月预算 ${formatCredits(project.monthly_credit_quota)} 积分` : '所选账月暂无额度报表'
  return `月预算 ${formatCredits(stats.quota)} · 可再分配 ${formatCredits(stats.available)} 积分`
}

function msg(e: unknown) {
  if (!(e instanceof APIError)) return '请求失败，请重试。'
  if (e.code === 'INVALID_STATE_TRANSITION') return e.serverMessage
  if (e.code === 'PROJECT_QUOTA_ALLOCATION_EXCEEDED' && e.details && 'minimum' in e.details && typeof e.details.minimum === 'string') {
    return `项目额度至少需 ${e.details.minimum} 积分。请修改后重试。`
  }
  return e.message
}

watch(candidateQuery, invalidateCandidates, { flush: 'sync' })
onMounted(load)
onBeforeUnmount(() => { listRequest += 1; candidateRequest += 1 })
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div class="project-tabs" role="group" aria-label="项目管理视图">
        <button type="button" class="button" :class="tab === 'projects' ? 'secondary' : 'ghost'" :aria-pressed="tab === 'projects'" @click="tab = 'projects'">项目列表</button>
        <button ref="mentorTabButton" type="button" class="button" :class="tab === 'pending' ? 'secondary' : 'ghost'" :aria-pressed="tab === 'pending'" @click="tab = 'pending'">导师申请</button>
      </div>
      <div class="row project-page-controls">
        <label v-if="tab === 'projects'">月份<input v-model="month" type="month" @change="load"></label>
        <button class="button secondary" @click="load">刷新</button>
        <button v-if="tab === 'projects'" class="button primary" @click="open(undefined, $event)">添加项目</button>
      </div>
    </div>
    <p v-if="error" class="error banner" role="alert">{{ error }}</p>
    <section class="panel">
      <template v-if="tab === 'projects'">
        <div class="filter-grid project-filters">
          <label>组织<select v-model="organization" @change="load"><option value="">全部组织</option><option v-for="org in orgs" :key="org.id" :value="org.id">{{ org.name }}</option></select></label>
          <label>项目名称<input v-model="query" placeholder="输入项目名称"></label>
        </div>
        <div v-if="loadState.initialLoading.value" class="empty">正在加载项目…</div>
        <template v-else>
          <article v-for="project in filtered" :key="project.id" class="project-entry">
            <div class="project-entry-line">
              <div class="project-row-main">
                <strong>{{ project.name }}</strong>
                <p class="muted">{{ orgName(project.organization_id) }} · {{ mentorLabel(project) }}</p>
                <p class="muted">{{ statsLine(project) }}</p>
              </div>
              <div class="project-entry-state">
                <StatusBadge v-if="project.status !== 'active'" :status="project.status" />
                <button
                  type="button"
                  class="button ghost"
                  :aria-expanded="expandedProject === project.id"
                  :aria-controls="`project-actions-${project.id}`"
                  @click="expandedProject = expandedProject === project.id ? '' : project.id"
                >{{ expandedProject === project.id ? '收起' : '管理项目' }}</button>
              </div>
            </div>
            <div v-show="expandedProject === project.id" :id="`project-actions-${project.id}`" class="project-entry-actions">
              <button v-if="!project.has_mentor" type="button" class="button secondary" @click="openMentorManage(project, $event)">指派导师</button>
              <button v-if="budgetErrors.some(item => item.project_id === project.id)" type="button" class="button secondary" @click="load">重读额度</button>
              <button type="button" class="button ghost" @click="open(project, $event)">编辑项目预算与资料</button>
              <button type="button" class="button ghost" @click="openProjectDetails(project, 'quota', $event)">学生额度</button>
              <button v-if="project.has_mentor" type="button" class="button ghost" @click="openMentorManage(project, $event)">导师管理</button>
              <button type="button" class="button ghost" @click="openProjectDetails(project, 'access', $event)">学生申请与审计</button>
            </div>
          </article>
          <EmptyState v-if="!filtered.length && !error" title="暂无项目" />
        </template>
      </template>

      <template v-else>
        <div v-if="loadState.initialLoading.value" class="empty">正在加载待审核申请…</div>
        <template v-else>
          <article v-for="app in pendingApps" :key="app.id" class="review-row">
            <div>
              <strong>{{ app.mentor.name }}</strong>
              <p>{{ app.project.name }} · {{ orgName(app.project.organization_id) }}</p>
            </div>
            <button type="button" class="button ghost" @click="openMentorReview(app, $event)">查看申请</button>
          </article>
          <EmptyState v-if="!pendingApps.length" title="暂无待审核申请" />
        </template>
      </template>
    </section>

    <AppDialog :open="drawer" :title="editing ? '编辑项目预算与资料' : '创建项目'" description="填写项目资料和月度积分预算。"
      @update:open="open => !open && !saving && closeProjectDialog()">
      <form @submit.prevent="save">
        <label>所属组织<select v-model="form.organization_id" :disabled="Boolean(editing) || saving" required><option value="">请选择</option><option v-for="org in orgs" :key="org.id" :value="org.id">{{ org.name }}</option></select></label>
        <label>名称<input v-model="form.name" :disabled="saving" required /></label>
        <label>月预算（积分）<input v-model="form.monthly_credit_quota" inputmode="decimal" :disabled="saving" required /></label>
        <p v-if="editing" class="muted">调整额度的账月为 {{ editMonth }}。</p>
        <label>说明<textarea v-model="form.description" rows="3" :disabled="saving" /></label>
        <label>状态<select v-model="form.status" :disabled="saving"><option value="active">启用</option><option value="inactive">停用</option></select></label>
        <p v-if="editError" class="error" role="alert">{{ editError }}</p>
        <button v-if="editConflict" type="button" class="button secondary" :disabled="saving" @click="refreshEditVersion">读取最新资料</button>
        <button class="button primary" :disabled="saving || editConflict">{{ saving ? '处理中…' : '保存' }}</button>
      </form>
    </AppDialog>

    <AppDialog :open="Boolean(manageProject)" :title="`导师管理 · ${manageProject?.name || ''}`" description="查看或更改本项目的导师指派。"
      wide @update:open="open => !open && closeMentorManage()">
      <div class="mentor-manage-toolbar">
        <button v-if="!mentorPicker" type="button" class="button primary" :disabled="mentorSaving" @click="openAddPicker">添加导师</button>
        <button v-else type="button" class="button ghost" :disabled="mentorSaving" @click="closeMentorPicker">取消</button>
      </div>
      <p v-if="mentorWriteError" class="error" role="alert">{{ mentorWriteError }}</p>

      <LoadingRegion
        v-if="mentorPicker"
        :initial-loading="false"
        :refreshing="candidateLoading"
        variant="list"
        label="正在加载导师"
      >
        <p v-if="mentorPicker === 'replace' && replacingMentor" class="muted picker-hint">更换 {{ replacingMentor.name }}</p>
        <form class="mentor-search" @submit.prevent="searchCandidates()">
          <label>姓名或邮箱<input v-model="candidateQuery" :disabled="mentorSaving"></label>
          <button type="submit" class="button secondary" :disabled="candidateLoading || mentorSaving">搜索</button>
        </form>
        <article v-for="candidate in pickerCandidates" :key="candidate.id" class="list-row">
          <div><strong>{{ candidate.name }}</strong><span class="muted"> · {{ candidate.email }}</span></div>
          <button
            type="button"
            class="button primary"
            :disabled="mentorSaving"
            @click="mentorPicker === 'replace' ? replaceMentor(candidate) : addMentor(candidate)"
          >
            选择
          </button>
        </article>
        <p v-if="candidateError" class="error" role="alert">{{ candidateError }}</p>
        <p v-else-if="!pickerCandidates.length && !candidateLoading" class="muted">没有可选择的导师</p>
        <button v-if="candidateCursor" type="button" class="button ghost wide" :disabled="candidateLoading" @click="searchCandidates(false)">加载更多</button>
      </LoadingRegion>

      <article v-for="mentor in manageProject?.mentors ?? []" :key="mentor.id" class="list-row mentor-row">
        <div><strong>{{ mentor.name }}</strong><span class="muted"> · {{ mentor.email }}</span></div>
        <div class="actions">
          <button type="button" class="button ghost" :disabled="mentorSaving" @click="openReplacePicker(mentor)">更换</button>
          <button type="button" class="button danger" :disabled="mentorSaving" @click="removeMentor(mentor)">移除</button>
        </div>
      </article>
      <p v-if="!(manageProject?.mentors?.length)" class="empty">暂无导师</p>
    </AppDialog>

    <AppDialog :open="Boolean(reviewing)" title="导师申请" description="审核负责项目的申请。"
      @update:open="open => !open && !mentorReviewSaving && closeMentorReview()">
      <form v-if="reviewing" @submit.prevent="review(true)">
        <p>{{ reviewing.mentor.name }} · {{ reviewing.project.name }}</p>
        <label>审核意见（驳回时必填）<textarea v-model="comment" :disabled="mentorReviewSaving" maxlength="1000" rows="2" /></label>
        <p v-if="mentorReviewError" class="error" role="alert">{{ mentorReviewError }}</p>
        <div class="actions">
          <button type="button" class="button danger" :disabled="mentorReviewSaving" @click="review(false)">驳回</button>
          <button type="submit" class="button primary" :disabled="mentorReviewSaving">通过导师申请</button>
        </div>
      </form>
    </AppDialog>

    <TeacherProjectQuotaDialog
      v-if="detailProject"
      :key="detailProject.id"
      :project="detailProject"
      :initial-month="month"
      :organization-status="orgs.find(org => org.id === detailProject?.organization_id)?.status"
      @close="closeProjectDialog"
      @saved="load"
    />
    <TeacherProjectAccessDialog v-if="accessProject" :project="accessProject" @close="closeProjectDialog" />
  </section>
</template>

<style scoped>
.project-tabs { display: flex; flex-wrap: wrap; gap: 8px; }
.project-page-controls { flex-wrap: wrap; justify-content: flex-start; max-width: 100%; }
.project-page-controls label { flex: 0 1 9rem; min-width: 0; }
.mentor-manage-toolbar {
  display: flex;
  justify-content: flex-end;
  margin-bottom: 16px;
}

.picker-hint {
  margin: 0 0 12px;
}

.mentor-row + .mentor-row {
  border-top: 1px solid var(--border-subtle, rgba(0, 0, 0, 0.08));
}
.project-entry { border-bottom: 1px solid var(--line); padding-block: 12px; }
.project-entry:last-child { border-bottom: 0; }
.project-entry-line, .project-entry-state, .project-entry-actions, .mentor-search {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
}
.project-entry-line { justify-content: space-between; }
.project-entry-actions { margin-top: 10px; }
.project-row-main { min-width: 0; overflow-wrap: anywhere; }
.project-row-main p { margin: 3px 0 0; }
.mentor-search { align-items: end; margin-bottom: 12px; }
.mentor-search label { flex: 1 1 12em; }
</style>
