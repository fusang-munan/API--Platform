<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useId } from 'vue'
import { APIError } from '../../api/client'
import { mentorAPI } from '../../api/mentor'
import { teacherAPI } from '../../api/teacher'
import type { ProjectUsage, ReviewAction, ReviewMentor } from '../../api/types'
import { useToast } from '../../composables/useToast'
import { formatCredits } from '../../utils/credits'
import { fullTime, schoolMonth } from '../../utils/format'
import {
  accessError, applicantId, applicantName, isPendingReview, mentorQuotaIssue, modelReviewReason, parseQuota,
  reviewName, reviewStatus, selfReviewReason, type AccessReview,
} from '../../utils/projectAccess'
import AppDialog from '../AppDialog.vue'
import LoadingRegion from '../LoadingRegion.vue'
import StatusBadge from '../StatusBadge.vue'
import ProjectModelGrants from './ProjectModelGrants.vue'
import ProjectQuotaSummary from './ProjectQuotaSummary.vue'

const props = defineProps<{ row: AccessReview; role: 'mentor' | 'teacher'; actorId?: string }>()
const emit = defineEmits<{ close: []; changed: []; models: [projectId: string, studentId: string] }>()
const detail = ref<AccessReview | null>(null)
const usage = ref<ProjectUsage | null>(null)
const mentors = ref<(ReviewMentor & { email?: string })[]>([])
const selectedMentor = ref('')
const comment = ref('')
const reassignComment = ref('')
const quota = ref('')
const loading = ref(true)
const saving = ref(false)
const grantSaving = ref(false)
const readIssue = ref('')
const readUnavailable = ref(false)
const contextIssue = ref('')
const writeIssue = ref('')
const stale = ref(false)
const justApproved = ref(false)
const fieldId = useId()
const toast = useToast()
let revision = 0
const accessAuditActions: Record<string, string> = {
  submitted: '已提交', student_submitted: '学生已提交', mentor_approved: '项目导师已通过',
  teacher_approved: '导师已通过', mentor_rejected: '项目导师已驳回', teacher_rejected: '导师已驳回',
  student_withdrawn: '学生已撤回', student_claimed: '学生已领取', mentor_deactivated: '项目导师已停用',
  mentor_activated: '项目导师已恢复', student_regenerated: '学生已重置 Key',
}

const subject = computed(() => detail.value ?? props.row)
const studentId = computed(() => applicantId(subject.value))
const isSelf = computed(() => Boolean(props.actorId && props.actorId === studentId.value))
const isSelfKey = computed(() => isSelf.value && subject.value.type === 'key')
const mayAct = computed(() => Boolean(props.actorId && studentId.value && !isSelfKey.value
  && (subject.value.type !== 'key' || subject.value.applicant?.status !== 'disabled')))
const member = computed(() => usage.value?.members.find(item => item.user_id === studentId.value))
const currentMentor = computed(() => subject.value.type === 'model' ? subject.value.mentor : subject.value.review_mentor)
const eligibleMentors = computed(() => mentors.value.filter(item => item?.id && item.id !== currentMentor.value?.id))
const managedKey = computed(() => {
  const row = detail.value
  return props.role === 'mentor' && row?.type === 'key' && ['approved', 'active', 'inactive'].includes(row.status) ? row : null
})
const canManageKey = computed(() => Boolean(managedKey.value && mayAct.value && !stale.value
  && managedKey.value.project.status === 'active' && managedKey.value.organization.status === 'active'))
const hasQuotaInput = computed(() => detail.value?.type === 'key' && Boolean(usage.value) && (
  permits('approve') || (canManageKey.value && member.value?.is_student)
))
const quotaIssue = computed(() => {
  if (!hasQuotaInput.value || !usage.value) return ''
  const value = !quota.value.trim() && permits('approve') ? member.value?.quota ?? '0' : quota.value
  return mentorQuotaIssue(value, usage.value, member.value)
})
const modelIssue = computed(() => subject.value.type === 'model' ? modelReviewReason(subject.value) : '')
const actions = computed(() => (['approve', 'reject', 'reassign'] as const).filter(permits))
const canDecide = computed(() => permits('approve') || permits('reject'))
const locked = computed(() => saving.value || grantSaving.value)

function permits(action: ReviewAction) {
  return Boolean(mayAct.value && !stale.value && detail.value?.allowed_actions?.includes(action))
}

function canApprove() {
  if (!permits('approve')) return false
  if (detail.value?.type === 'model') return true
  return Boolean(usage.value?.month === schoolMonth() && member.value?.student_status !== 'disabled' && !quotaIssue.value)
}

async function loadDetail() {
  const request = ++revision
  const row = props.row
  const keepQuotaDraft = stale.value
  loading.value = true
  readIssue.value = ''
  readUnavailable.value = false
  contextIssue.value = ''
  writeIssue.value = ''
  usage.value = null
  mentors.value = []
  selectedMentor.value = ''
  detail.value = null
  try {
    let result: AccessReview
    if (row.type === 'model') {
      result = await (props.role === 'mentor' ? mentorAPI.modelReview(row.id) : teacherAPI.modelReview(row.id))
    } else if (props.role === 'teacher') {
      result = await teacherAPI.keyReview(row.id)
    } else if (isPendingReview(row) && !justApproved.value) {
      result = await mentorAPI.review(row.id)
    } else {
      result = await mentorAPI.key(row.id)
    }
    if (request !== revision) return
    if (result.project.id !== row.project.id || applicantId(result) !== applicantId(row)) {
      readIssue.value = '申请范围已变化。'
      readUnavailable.value = true
      return
    }
    detail.value = result
    stale.value = false
    if (!mayAct.value) return
    try {
      if (permits('reassign')) {
        if (result.type === 'model' && Array.isArray(result.reassignment_mentors)) {
          mentors.value = result.reassignment_mentors
        } else if (props.role === 'teacher') {
          const projects = await teacherAPI.projects()
          if (request !== revision) return
          const project = projects.find(project => project.id === result.project.id)
          if (!project || (project.has_mentor && !Array.isArray(project.mentors))) {
            contextIssue.value = '暂未取得该项目的项目导师名单，请重新读取。'
            return
          }
          if (project.status === 'active' && Array.isArray(project.mentors)) {
            mentors.value = project.mentors.filter(item => item?.id && item.id !== studentId.value)
          }
        } else {
          contextIssue.value = '暂未取得该项目的项目导师名单，请重新读取。'
          return
        }
      } else if (result.type === 'key' && (permits('approve') || managedKey.value)) {
        const month = schoolMonth()
        const balance = await (props.role === 'mentor' ? mentorAPI.usage(result.project.id, month) : teacherAPI.projectUsage(result.project.id, month))
        if (request !== revision) return
        if (balance.project_id !== result.project.id || balance.month !== month) {
          contextIssue.value = '额度账月或项目已变化，请重新读取。'
          return
        }
        usage.value = balance
        if (!keepQuotaDraft) quota.value = managedKey.value ? member.value?.quota ?? '' : ''
      }
    } catch (error) {
      if (request === revision) contextIssue.value = accessError(error)
    }
  } catch (error) {
    if (request === revision) {
      readIssue.value = accessError(error)
      readUnavailable.value = error instanceof APIError && error.status === 404
    }
  } finally {
    if (request === revision) loading.value = false
  }
}

function refreshList() {
  emit('changed')
  emit('close')
}

async function decide(action: ReviewAction) {
  const row = detail.value
  if (!row || !permits(action) || locked.value || loading.value) return
  if (action === 'approve' && row.type === 'key' && usage.value && usage.value.month !== schoolMonth()) {
    writeIssue.value = '账月已变化，请重新读取额度。'
    stale.value = true
    return
  }
  if (action === 'approve' && !canApprove()) return
  const note = (action === 'reassign' ? reassignComment.value : comment.value).trim()
  if (!note && (action !== 'approve' || props.role === 'teacher')) {
    writeIssue.value = action === 'reassign' ? '请填写改派原因。' : '请填写审核原因。'
    return
  }
  if (action === 'reassign' && !eligibleMentors.value.some(item => item.id === selectedMentor.value)) return
  const targetQuota = action === 'approve' && quota.value.trim() ? parseQuota(quota.value) ?? undefined : undefined
  await write(async () => {
    if (action === 'reassign') {
      const body = { mentor_id: selectedMentor.value, comment: note }
      if (row.type === 'key') await teacherAPI.reassignKeyReview(row.id, body)
      else if (props.role === 'mentor') await mentorAPI.reassignModelReview(row.id, body)
      else await teacherAPI.reassignModelReview(row.id, body)
    } else if (row.type === 'model') {
      await (props.role === 'mentor' ? mentorAPI.decideModelReview(row.id, action, note) : teacherAPI.decideModelReview(row.id, action, note))
    } else if (props.role === 'teacher') {
      await teacherAPI.decideKeyReview(row.id, action, note, targetQuota)
    } else if (action === 'approve') {
      await mentorAPI.approve(row.id, targetQuota, note || undefined)
    } else {
      await mentorAPI.reject(row.id, note)
    }
  }, action === 'reassign' ? '申请已改派' : action === 'approve' ? '申请已通过' : '申请已驳回',
  row.type === 'key' && props.role === 'mentor' && action === 'approve' ? 'approved' : 'close')
}

async function adjustQuota() {
  const row = managedKey.value
  const current = member.value
  const balance = usage.value
  if (!row || !current?.is_student || !balance || !canManageKey.value || locked.value || loading.value || quotaIssue.value) return
  if (balance.month !== schoolMonth()) {
    writeIssue.value = '账月已变化，请重新读取额度。'
    stale.value = true
    return
  }
  await write(() => mentorAPI.updateQuota(row.id, {
    monthly_credits: quota.value.trim(), expected_monthly_credits: current.quota, month: balance.month,
  }), '学生月额度已调整')
}

async function toggleKey() {
  const key = managedKey.value
  if (!key || !canManageKey.value || locked.value || loading.value) return
  if (key.status === 'active') await write(() => mentorAPI.deactivate(key.id), 'Key 已停用')
  if (key.status === 'inactive') await write(() => mentorAPI.activate(key.id), 'Key 已恢复')
}

async function write(operation: () => Promise<void>, success: string, next: 'reload' | 'approved' | 'close' = 'reload') {
  const request = revision
  saving.value = true
  writeIssue.value = ''
  try {
    await operation()
    if (request !== revision) return
    toast.success(success)
    if (next === 'approved') justApproved.value = true
    emit('changed')
    if (next === 'close') emit('close')
    else await loadDetail()
  } catch (error) {
    if (request !== revision) return
    writeIssue.value = accessError(error)
    if (error instanceof APIError && ([403, 404].includes(error.status) || error.code === 'INVALID_STATE_TRANSITION')) {
      stale.value = true
    }
  } finally {
    saving.value = false
  }
}

onMounted(loadDetail)
onBeforeUnmount(() => { revision += 1 })
</script>

<template>
  <AppDialog
    :open="true"
    :title="reviewName(subject)"
    :description="subject.type === 'key' ? 'Key 申请详情' : '模型申请详情'"
    @update:open="open => !open && !locked && emit('close')"
  >
    <div class="access-review-detail">
      <p class="review-meta">
        <span>{{ applicantName(subject) || '申请人未知' }}{{ isSelf && subject.type === 'model' ? '（本人，学生身份）' : '' }} · {{ subject.project.name }}</span>
        <StatusBadge :status="reviewStatus(subject)" :label="subject.type === 'model' && subject.status === 'approved' ? '已通过' : undefined" />
      </p>
      <p v-if="isSelfKey" class="error" role="status">{{ selfReviewReason }}。本人 Key 请使用学生身份管理。</p>
      <p v-if="justApproved" class="success" role="status">Key 已通过审批，学生可以领取。</p>
      <LoadingRegion :initial-loading="loading" variant="form" :rows="3" label="正在读取申请详情">
        <div v-if="readIssue" role="alert">
          <p class="error">{{ readIssue }}</p>
          <button v-if="readUnavailable" type="button" class="button secondary" @click="refreshList">返回并刷新列表</button>
          <button v-else-if="!isSelfKey" type="button" class="button secondary" @click="loadDetail">重新读取申请</button>
        </div>
        <template v-else-if="detail">
          <dl class="review-facts">
            <div v-if="currentMentor"><dt>审核项目导师</dt><dd>{{ currentMentor.name }}{{ currentMentor.id === actorId && role === 'mentor' ? '（你）' : '' }}</dd></div>
            <div v-else-if="detail.type === 'key' && isPendingReview(detail)"><dt>审核项目导师</dt><dd>未指定</dd></div>
            <div v-if="detail.type === 'model' && detail.display_name && detail.display_name !== detail.model_id">
              <dt>模型 ID</dt><dd>{{ detail.model_id }}</dd>
            </div>
            <div><dt>提交时间</dt><dd>{{ fullTime(detail.created_at) }}</dd></div>
            <div v-if="detail.type === 'model' && detail.request_note"><dt>申请说明</dt><dd>{{ detail.request_note }}</dd></div>
            <div v-if="detail.type === 'model' && detail.reviewed_at"><dt>审核时间</dt><dd>{{ fullTime(detail.reviewed_at) }}</dd></div>
            <div v-if="detail.type === 'model' && detail.reviewed_role">
              <dt>审批身份</dt>
              <dd>{{ detail.reviewed_role === 'teacher' ? '导师' : detail.reviewed_by === detail.student_id ? '本人以项目导师身份审批' : '项目导师' }}</dd>
            </div>
            <div v-if="detail.type === 'model' && detail.decision_note"><dt>审核意见</dt><dd>{{ detail.decision_note }}</dd></div>
            <div v-if="detail.type === 'key' && detail.key_prefix"><dt>Key 前缀</dt><dd>{{ detail.key_prefix }}…</dd></div>
          </dl>
          <details v-if="detail.type === 'key' && detail.audits?.length" class="key-audits">
            <summary>审核记录</summary>
            <ul>
              <li v-for="(item, index) in detail.audits" :key="index">
                {{ fullTime(item.created_at) }} · {{ accessAuditActions[item.action] ?? '审批记录' }}<template v-if="item.comment"> · {{ item.comment }}</template>
              </li>
            </ul>
          </details>
          <p v-if="modelIssue" class="muted" role="status">{{ modelIssue }}</p>
          <p v-else-if="detail.type === 'model' && detail.needs_reassignment && isPendingReview(detail)" class="muted">
            {{ permits('reassign') ? '原项目导师的指派已失效，请选择接手项目导师。' : '原项目导师的指派已失效，请由导师处理。' }}
          </p>
          <p v-if="!isSelfKey && isPendingReview(detail) && !actions.length && !stale && !modelIssue" class="muted">当前没有可执行的审核动作。</p>
          <div v-if="contextIssue" role="alert">
            <p class="error">{{ contextIssue }}</p>
            <button v-if="!stale" type="button" class="button secondary" @click="loadDetail">重新读取资料</button>
          </div>

          <template v-if="usage">
            <h3 class="review-subheading">{{ usage.month }} 项目额度 <span class="muted">积分</span></h3>
            <ProjectQuotaSummary :balance="usage" />
            <p v-if="member" class="muted">
              学生当前分配 {{ formatCredits(member.quota) }} · 导师设定的上限
              {{ member.teacher_quota_ceiling == null ? '未设置' : formatCredits(member.teacher_quota_ceiling) }}
            </p>
            <p v-else class="muted">该学生暂无成员额度。</p>
          </template>

          <form v-if="canDecide" class="review-form" @submit.prevent="decide('approve')">
            <div v-if="hasQuotaInput">
              <label :for="`${fieldId}-approve-quota`">审批后学生月额度（积分）</label>
              <input :id="`${fieldId}-approve-quota`" v-model="quota" inputmode="decimal" :disabled="locked" :aria-invalid="Boolean(quotaIssue)" :aria-describedby="`${fieldId}-quota-help`">
              <small :id="`${fieldId}-quota-help`" :class="quotaIssue ? 'error' : 'muted'">{{ quotaIssue || '留空沿用当前额度。' }}</small>
            </div>
            <label>{{ role === 'teacher' ? '导师审核原因' : '审核意见（驳回时必填）' }}
              <textarea v-model="comment" maxlength="1000" rows="2" :disabled="locked"></textarea>
            </label>
            <div class="actions">
              <button v-if="permits('reject')" type="button" class="button danger" :disabled="locked" @click="decide('reject')">驳回</button>
              <button v-if="permits('approve')" type="submit" class="button primary" :disabled="locked || !canApprove()">
                {{ detail.type === 'key' ? '通过 Key 审批' : isSelf ? '以项目导师身份批准模型授权' : '批准模型授权' }}
              </button>
            </div>
          </form>

          <form v-if="permits('reassign')" class="review-form review-reassignment" @submit.prevent="decide('reassign')">
            <template v-if="eligibleMentors.length">
              <label :for="`${fieldId}-mentor`">接手项目导师</label>
              <select :id="`${fieldId}-mentor`" v-model="selectedMentor" :disabled="locked" required>
                <option value="">请选择</option>
                <option v-for="item in eligibleMentors" :key="item.id" :value="item.id">
                  {{ item.name }}{{ item.email ? ` · ${item.email}` : '' }}{{ item.id === actorId ? '（本人，项目导师身份）' : item.id === studentId ? '（申请人，项目导师身份）' : '' }}
                </option>
              </select>
              <label>改派原因
                <textarea v-model="reassignComment" maxlength="1000" rows="2" :disabled="locked"></textarea>
              </label>
              <button type="submit" class="button primary" :disabled="locked || !selectedMentor">
                {{ selectedMentor === actorId ? '以项目导师身份接手' : '确认改派' }}
              </button>
            </template>
            <p v-else-if="!contextIssue" class="muted">暂无其他可接手的项目导师。可在项目页指派项目导师后重试。</p>
          </form>

          <form v-if="hasQuotaInput && canManageKey && member?.is_student" class="review-form" @submit.prevent="adjustQuota">
            <div>
              <label :for="`${fieldId}-member-quota`">新的学生月额度（积分）</label>
              <input :id="`${fieldId}-member-quota`" v-model="quota" inputmode="decimal" :disabled="locked" :aria-invalid="Boolean(quotaIssue)" :aria-describedby="quotaIssue ? `${fieldId}-quota-help` : undefined">
              <small v-if="quotaIssue" :id="`${fieldId}-quota-help`" class="error">{{ quotaIssue }}</small>
            </div>
            <button type="submit" class="button secondary" :disabled="locked || Boolean(quotaIssue)">保存额度</button>
          </form>

          <template v-if="role === 'mentor' && detail.type === 'key' && studentId && mayAct && usage">
            <ProjectModelGrants
              v-if="member?.is_student"
              :project-id="detail.project.id"
              :student-id="studentId"
              :editable="!stale && !saving"
              @busy="grantSaving = $event"
            />
            <p v-else-if="isPendingReview(detail)" class="muted">学生取得项目成员资格后可批准模型授权。</p>
            <button type="button" class="button ghost" :disabled="locked" @click="emit('models', detail.project.id, studentId)">查看该学生的模型申请</button>
          </template>

          <p v-if="role === 'mentor' && detail.type === 'model' && isPendingReview(detail) && !isSelf" class="muted review-handoff">如需交接，请联系导师处理。</p>
          <div v-if="canManageKey && managedKey?.status !== 'approved'" class="actions">
            <button type="button" class="button" :class="managedKey?.status === 'active' ? 'danger' : 'secondary'" :disabled="locked" @click="toggleKey">
              {{ managedKey?.status === 'active' ? '停用 Key' : '恢复 Key' }}
            </button>
          </div>
          <p v-if="saving" class="muted" role="status">正在提交…</p>
          <p v-if="writeIssue" class="error" role="alert">{{ writeIssue }}</p>
          <button v-if="stale" type="button" class="button secondary" :disabled="locked" @click="loadDetail">读取最新资料</button>
        </template>
      </LoadingRegion>
    </div>
  </AppDialog>
</template>

<style scoped>
.access-review-detail { overflow-wrap: anywhere; }
.review-meta { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 12px; margin-block: 0 12px; }
.review-facts { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; margin-block: 12px; }
.review-facts > div { display: grid; grid-template-columns: 5.5em minmax(0, 1fr); gap: 8px; }
.review-facts dt { color: var(--ink-soft); font-size: 13px; }
.review-facts dd { margin: 0; white-space: pre-wrap; }
.review-subheading { margin-block: 16px 4px; font-size: 15px; }
.review-form { display: grid; gap: 12px; margin-block: 16px; }
.review-form small { display: block; margin-top: 4px; }
.review-form > .button { justify-self: start; }
.review-form .actions { margin-top: 0; }
.key-audits, .review-handoff { font-size: 13px; }
</style>
