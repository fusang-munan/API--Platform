<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import { mentorAPI } from '../../api/mentor'
import type { Application, Organization, Project, ProjectUsage } from '../../api/types'
import { APIError } from '../../api/client'
import { pendingReviewReserveLabel, schoolMonth } from '../../utils/format'
import StatusBadge from '../../components/StatusBadge.vue'
import AppDialog from '../../components/AppDialog.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import CreditDonut, { type CreditSegment } from '../../components/CreditDonut.vue'
import EmptyState from '../../components/EmptyState.vue'
import ProjectModelGrants from '../../components/projectAccess/ProjectModelGrants.vue'
import ProjectQuotaSummary from '../../components/projectAccess/ProjectQuotaSummary.vue'
import { useLoadState } from '../../composables/useLoadState'
import { useToast } from '../../composables/useToast'
import { useAuthStore } from '../../store/auth'
import { formatCredits, shiftDecimal } from '../../utils/credits'
import { accessError, mentorQuotaIssue } from '../../utils/projectAccess'

type MemberUsage = ProjectUsage['members'][number]

const groups = ref<Array<{ org: Organization; projects: Project[] }>>([])
const applications = ref<Application[]>([])
const activeProject = ref<Project | null>(null)
const projectUsage = ref<ProjectUsage | null>(null)
const quotaMember = ref<MemberUsage | null>(null)
const grantMember = ref<MemberUsage | null>(null)
const grantSaving = ref(false)
const quota = ref('')
const month = ref(schoolMonth())
const error = ref('')
const usageError = ref('')
const quotaError = ref('')
const quotaSaving = ref(false)
const quotaConflict = ref(false)
const toast = useToast()
const auth = useAuthStore()
const loadState = useLoadState()
const usageLoadState = useLoadState()
let usageRequest = 0
let usageOpener: HTMLElement | null = null
let memberOpener: HTMLElement | null = null

const currentUsage = computed(() => !usageError.value && !usageLoadState.loading.value
  && projectUsage.value?.month === month.value && month.value === schoolMonth())
const quotaValidation = computed(() => projectUsage.value && quotaMember.value
  ? mentorQuotaIssue(quota.value, projectUsage.value, quotaMember.value) : '')

async function load() {
  await loadState.run(async () => {
    try {
      const organizations = await mentorAPI.organizations()
      groups.value = await Promise.all(organizations.map(async org => ({
        org,
        projects: await mentorAPI.projects(org.id),
      })))
      applications.value = await mentorAPI.applications()
      error.value = ''
    } catch (e) {
      error.value = msg(e)
    }
  })
}

async function apply(project: Project) {
  try {
    await mentorAPI.apply(project.id)
    toast.success('项目申请已提交')
    await load()
  } catch (e) {
    error.value = msg(e)
  }
}

async function showUsage(project: Project, event?: MouseEvent) {
  if (event) usageOpener = event.currentTarget as HTMLElement
  const request = ++usageRequest
  const selectedMonth = month.value
  if (activeProject.value?.id !== project.id || projectUsage.value?.month !== selectedMonth) projectUsage.value = null
  activeProject.value = project
  usageError.value = ''
  if (!/^\d{4}-(0[1-9]|1[0-2])$/.test(selectedMonth)) {
    usageError.value = '请选择有效月份。'
    return
  }
  await usageLoadState.run(async () => {
    try {
      const result = await mentorAPI.usage(project.id, selectedMonth)
      if (request === usageRequest) projectUsage.value = result
    } catch (e) {
      if (request === usageRequest) usageError.value = accessError(e)
    }
  })
}

function closeUsage() {
  activeProject.value = null
  usageRequest += 1
  void nextTick(() => usageOpener?.focus())
}

function isSelf(member: MemberUsage) {
  return auth.user?.id === member.user_id
}

function canAdjust(member: MemberUsage) {
  return Boolean(auth.user?.id && !isSelf(member) && member.is_student && currentUsage.value && activeProject.value?.is_responsible)
}

function canViewGrants(member: MemberUsage) {
  return Boolean(currentUsage.value && auth.user?.id && member.student_status !== 'historical')
}

function openQuota(member: MemberUsage, event: MouseEvent) {
  if (!canAdjust(member)) return
  memberOpener = event.currentTarget as HTMLElement
  quotaMember.value = member
  quota.value = member.quota
  quotaError.value = ''
  quotaConflict.value = false
}

async function adjustQuota() {
  const target = quotaMember.value
  const project = activeProject.value
  const balance = projectUsage.value
  if (!target || !project || !balance || quotaSaving.value || quotaConflict.value || quotaValidation.value) return
  if (balance.month !== schoolMonth()) {
    quotaError.value = '账月已变化，请关闭后选择本月。'
    return
  }
  if (!canAdjust(target)) return
  quotaSaving.value = true
  quotaError.value = ''
  try {
    await mentorAPI.updateMemberQuota(project.id, target.user_id, {
      monthly_credits: quota.value.trim(), expected_monthly_credits: target.quota, month: balance.month,
    })
    toast.success('学生月额度已调整')
    closeMember()
    await showUsage(project)
  } catch (e) {
    quotaError.value = accessError(e)
    quotaConflict.value = e instanceof APIError && [403, 404, 409].includes(e.status)
  } finally {
    quotaSaving.value = false
  }
}

async function refreshQuota() {
  const project = activeProject.value
  if (!project || !quotaMember.value) return
  await showUsage(project)
  const latest = projectUsage.value?.members.find(item => item.user_id === quotaMember.value?.user_id)
  if (!latest || !canAdjust(latest)) {
    quotaError.value = usageError.value || '当前无法调整该成员的额度。'
    return
  }
  quotaMember.value = latest
  quotaConflict.value = false
  quotaError.value = ''
}

function openGrants(member: MemberUsage, event: MouseEvent) {
  if (!canViewGrants(member)) return
  memberOpener = event.currentTarget as HTMLElement
  grantMember.value = member
}

function closeMember() {
  quotaMember.value = null
  grantMember.value = null
  void nextTick(() => memberOpener?.focus())
}

function allocationSegments(usage: ProjectUsage): CreditSegment[] {
  return [
    ...usage.members.map(member => ({ name: member.user_name, value: Number(member.quota) })).filter(item => item.value > 0),
    { name: '可再分配', value: Number(usage.available), color: '#dfe3ec' },
  ]
}

function spendSegments(usage: ProjectUsage): CreditSegment[] {
  return [
    ...usage.members.map(member => ({ name: member.user_name, value: Number(member.credits), displayValue: member.credits })).filter(item => item.value > 0),
    ...(Number(usage.pending) > 0 ? [{ name: '在途及待核预留', value: Number(usage.pending), displayValue: usage.pending, color: '#c79b57' }] : []),
    { name: '可用额度', value: Number(usage.spendable), displayValue: usage.spendable, color: '#dfe3ec' },
  ]
}

function msg(e: unknown) {
  if (!(e instanceof APIError)) return '请求失败'
  return e.code === 'INVALID_STATE_TRANSITION' ? e.serverMessage : e.message
}

onMounted(load)
onBeforeUnmount(() => { usageRequest += 1 })
</script>

<template>
  <section class="page">
    <div class="page-heading mentor-project-toolbar">
      <button class="button secondary" @click="load">刷新</button>
    </div>
    <p v-if="error" class="error banner" role="alert">{{ error }}</p>
    <LoadingRegion
      :initial-loading="loadState.initialLoading.value"
      :refreshing="loadState.refreshing.value"
      variant="split"
      label="正在加载项目和申请"
    >
      <section v-for="group in groups" :key="group.org.id" class="panel mentor-project-group">
        <h2>{{ group.org.name }}</h2>
        <article v-for="project in group.projects" :key="project.id" class="list-row">
          <div class="mentor-project-identity">
            <strong>{{ project.name }}</strong>
            <StatusBadge v-if="project.status !== 'active'" :status="project.status" />
            <p v-if="project.monthly_credit_quota != null" class="muted">月预算 {{ formatCredits(project.monthly_credit_quota) }} 积分</p>
          </div>
          <button v-if="project.is_responsible" class="button ghost" @click="showUsage(project, $event)">查看额度与授权</button>
          <StatusBadge v-else-if="project.application_status === 'pending'" status="pending" />
          <button
            v-else-if="project.status === 'active'"
            class="button primary"
            @click="apply(project)"
          >申请负责</button>
        </article>
        <EmptyState v-if="!group.projects.length" title="暂无项目" />
      </section>
      <EmptyState v-if="!groups.length && !error" title="暂无可查看的项目" />
      <details class="panel">
        <summary>负责项目的申请历史</summary>
        <article v-for="item in applications" :key="item.id" class="list-row">
          <strong>{{ item.project.name }}</strong>
          <StatusBadge :status="item.status" />
        </article>
        <EmptyState v-if="!applications.length && !error" title="暂无负责项目的申请记录" />
      </details>
    </LoadingRegion>
  </section>

  <AppDialog
    :open="Boolean(activeProject)"
    :title="`${activeProject?.name || ''} · 额度与授权`"
    description="按北京时间查账。历史月份仅供查看。"
    wide
    @update:open="open => !open && closeUsage()"
  >
    <div class="row">
      <label>月份<input v-model="month" type="month" :max="schoolMonth()" @change="activeProject && showUsage(activeProject)"></label>
    </div>
    <div v-if="usageError">
      <p class="error" role="alert">{{ usageError }}</p>
      <button type="button" class="button secondary" @click="activeProject && showUsage(activeProject)">重新读取用量</button>
    </div>
    <p v-else-if="month !== schoolMonth()" class="muted">历史月份仅供查阅。</p>
    <LoadingRegion
      :initial-loading="usageLoadState.initialLoading.value"
      :refreshing="usageLoadState.refreshing.value"
      variant="list"
      label="正在加载项目用量"
    >
      <template v-if="projectUsage && !usageError">
        <ProjectQuotaSummary :balance="projectUsage" show-spendable />
        <details class="mentor-usage-charts">
          <summary>查看额度与用量图</summary>
          <div class="grid two">
            <section class="usage-chart-card">
              <h2>学生额度</h2>
              <CreditDonut
                :segments="allocationSegments(projectUsage)"
                :total="Number(projectUsage.quota)"
                :label="`${activeProject?.name || ''} 学生额度`"
              />
            </section>
            <section class="usage-chart-card">
              <h2>实际开销</h2>
              <CreditDonut
                :segments="spendSegments(projectUsage)"
                :total="Number(projectUsage.quota)"
                :label="`${activeProject?.name || ''} 实际开销`"
              />
            </section>
          </div>
        </details>
        <section class="member-usage-section">
          <div class="member-usage-heading">
            <h2>成员用量</h2>
          </div>
          <div class="member-usage-cards">
            <article
              v-for="member in projectUsage.members"
              :key="member.user_id"
              class="member-usage-card member-usage-card--compact"
            >
              <header class="member-card-identity">
                <span class="member-avatar" aria-hidden="true">{{ member.user_name.slice(0, 1).toUpperCase() }}</span>
                <div>
                  <h3>{{ member.user_name }}</h3>
                  <p>
                    已分配 {{ formatCredits(member.quota) }} · 已扣 {{ shiftDecimal(member.credits, 0) }} · 剩余 {{ shiftDecimal(member.available, 0) }}
                    <template v-if="member.pending_review">· 待核 {{ member.pending_review_calls }} 笔 · {{ pendingReviewReserveLabel(member.pending_review_credits) }}</template>
                  </p>
                  <p v-if="currentUsage && member.is_student">导师设定的上限 {{ member.teacher_quota_ceiling == null ? '未设置' : formatCredits(member.teacher_quota_ceiling) }}</p>
                  <p v-if="currentUsage && isSelf(member) && member.is_student">
                    请由其他项目导师调额或变更授权。若没有其他项目导师，请联系导师在「项目管理 → 学生额度」处理。
                  </p>
                </div>
              </header>
              <div v-if="canViewGrants(member)" class="member-controls">
                <button v-if="canAdjust(member)" type="button" class="button ghost" @click="openQuota(member, $event)">调整月额度</button>
                <button type="button" class="button ghost" @click="openGrants(member, $event)">{{ canAdjust(member) ? '模型授权' : '查看模型授权' }}</button>
              </div>
              <div v-if="member.keys.length" class="member-key-stack">
                <article v-for="key in member.keys" :key="key.id" class="member-key-row">
                  <div class="member-key-label">
                    <strong>{{ key.name }}</strong>
                    <StatusBadge :status="key.status" />
                    <small>已用 {{ key.used }} credits<template v-if="key.pending_review"> · 有调用待核账 · {{ pendingReviewReserveLabel(key.pending_review_credits) }}</template></small>
                  </div>
                </article>
              </div>
            </article>
          </div>
          <EmptyState v-if="!projectUsage.members.length" title="暂无成员用量" />
        </section>
      </template>
    </LoadingRegion>
  </AppDialog>

  <AppDialog
    :open="Boolean(quotaMember)"
    :title="`调整 ${quotaMember?.user_name || ''} 月额度`"
    description="提交时会核对账月和当前额度。出现冲突时请重新读取用量。"
    @update:open="open => !open && !quotaSaving && closeMember()"
  >
    <form v-if="quotaMember && projectUsage" @submit.prevent="adjustQuota">
      <ProjectQuotaSummary :balance="projectUsage" />
      <p class="muted">已分配 {{ formatCredits(quotaMember.quota) }} · 导师设定的上限 {{ quotaMember.teacher_quota_ceiling == null ? '未设置' : formatCredits(quotaMember.teacher_quota_ceiling) }}</p>
      <label>新月额度（积分）
        <input v-model="quota" inputmode="decimal" :disabled="quotaSaving" :aria-invalid="Boolean(quotaValidation)" :aria-describedby="quotaValidation ? 'mentor-quota-validation' : undefined">
      </label>
      <p v-if="quotaValidation" id="mentor-quota-validation" class="error" role="status">{{ quotaValidation }}</p>
      <p v-if="quotaError" class="error" role="alert">{{ quotaError }}</p>
      <button v-if="quotaConflict" type="button" class="button secondary" :disabled="usageLoadState.loading.value" @click="refreshQuota">读取最新额度</button>
      <button v-else type="submit" class="button primary" :disabled="quotaSaving || Boolean(quotaValidation) || !currentUsage">确认调额</button>
    </form>
  </AppDialog>

  <AppDialog
    :open="Boolean(grantMember)"
    :title="`${grantMember?.user_name || ''} · 模型授权`"
    :description="grantMember && canAdjust(grantMember) ? '查看和调整该学生在当前项目的模型授权。' : '查看该学生在当前项目的模型授权。'"
    @update:open="open => !open && !grantSaving && closeMember()"
  >
    <ProjectModelGrants
      v-if="grantMember && activeProject"
      :project-id="activeProject.id"
      :student-id="grantMember.user_id"
      :editable="canAdjust(grantMember)"
      @busy="grantSaving = $event"
    />
  </AppDialog>
</template>

<style scoped>
.mentor-project-group { margin-bottom: 12px; }
.mentor-project-toolbar { justify-content: flex-end; }
.mentor-project-identity { min-width: 0; overflow-wrap: anywhere; }
.mentor-project-identity .status-badge { margin-inline-start: 8px; }
.mentor-usage-charts { margin-block: 8px 16px; }
.mentor-usage-charts .grid { margin-top: 8px; }
.member-controls { display: flex; flex-wrap: wrap; gap: 8px; margin-block: 8px; }
</style>
