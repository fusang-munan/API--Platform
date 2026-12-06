<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { mentorAPI } from '../../api/mentor'
import { teacherAPI } from '../../api/teacher'
import { useAccessPages } from '../../composables/useAccessPages'
import { useAuthStore } from '../../store/auth'
import { applicantId, applicantName, isPendingReview, modelReviewReason, reviewName, reviewStatus, selfReviewReason, type AccessReview } from '../../utils/projectAccess'
import EmptyState from '../EmptyState.vue'
import LoadingRegion from '../LoadingRegion.vue'
import StatusBadge from '../StatusBadge.vue'
import AccessReviewDialog from './AccessReviewDialog.vue'

const props = defineProps<{ role: 'mentor' | 'teacher'; projectId?: string }>()
const auth = useAuthStore()
const kind = ref<'key' | 'model'>('key')
const showHistory = ref(false)
const projectId = ref('')
const studentId = ref('')
const linkedProject = ref<{ id: string; name: string }>()
const linkedStudent = ref<{ id: string; name: string }>()
const selected = ref<AccessReview | null>(null)
const refreshButton = ref<HTMLButtonElement | null>(null)
const filterId = useId()
let opener: HTMLElement | null = null

const historyAvailable = computed(() => props.role === 'mentor' || kind.value === 'model')
const { rows, cursor, loading, error, load } = useAccessPages<AccessReview>((before) => {
  if (kind.value === 'model') return props.role === 'mentor' ? mentorAPI.modelReviews(before) : teacherAPI.modelReviews(before)
  if (props.role === 'teacher') return teacherAPI.keyReviews(before)
  return showHistory.value ? mentorAPI.keys() : mentorAPI.reviews()
}, () => kind.value === 'model' || props.role === 'teacher')

const projects = computed(() => {
  const items = new Map(rows.value.map(row => [row.project.id, row.project]))
  if (linkedProject.value) items.set(linkedProject.value.id, { ...linkedProject.value, organization_id: '' })
  return [...items.values()].sort((a, b) => a.name.localeCompare(b.name))
})
const students = computed(() => {
  const items = new Map<string, string>()
  for (const row of rows.value) {
    const id = applicantId(row)
    if (id && (!projectId.value || projectId.value === row.project.id)) items.set(id, applicantName(row) ?? id)
  }
  if (linkedStudent.value) items.set(linkedStudent.value.id, linkedStudent.value.name)
  return [...items].sort((a, b) => a[1].localeCompare(b[1]))
})
const visibleRows = computed(() => rows.value.filter(row => {
  const project = props.projectId || projectId.value
  return (!project || project === row.project.id) && (!studentId.value || studentId.value === applicantId(row))
    && (showHistory.value ? !isPendingReview(row) : isPendingReview(row))
}))

function switchKind(next: 'key' | 'model') {
  if (kind.value === next) return
  kind.value = next
  showHistory.value = false
}

function selfKey(row: AccessReview) {
  return row.type === 'key' && Boolean(auth.user?.id && auth.user.id === applicantId(row))
}

function rowIssue(row: AccessReview) {
  if (selfKey(row)) return !isPendingReview(row) ? '本人 Key，请用学生身份管理。' : `${selfReviewReason}。`
  if (row.type === 'model' && row.reviewed_role === 'mentor' && row.reviewed_by === row.student_id) return '本人以项目导师身份审批'
  if (row.type === 'model' && isPendingReview(row)) {
    if (row.needs_reassignment && row.allowed_actions.includes('reassign')) return '原项目导师指派已失效。'
    return modelReviewReason(row)
  }
  return ''
}

function open(row: AccessReview, event: MouseEvent) {
  if (selfKey(row)) return
  opener = event.currentTarget as HTMLElement
  selected.value = row
}

function close() {
  const trigger = opener
  selected.value = null
  void nextTick(() => {
    if (trigger?.isConnected) trigger.focus()
    else refreshButton.value?.focus()
  })
}

function showStudentModels(project: string, student: string) {
  const row = selected.value
  if (!row) return
  linkedProject.value = { id: project, name: row.project.name }
  linkedStudent.value = { id: student, name: applicantName(row) ?? student }
  projectId.value = project
  studentId.value = student
  kind.value = 'model'
  showHistory.value = false
  close()
}

function changeProject() {
  linkedProject.value = projects.value.find(item => item.id === projectId.value)
  linkedStudent.value = undefined
  studentId.value = ''
}

function changeStudent() {
  const entry = students.value.find(([id]) => id === studentId.value)
  linkedStudent.value = entry ? { id: entry[0], name: entry[1] } : undefined
}

function refresh() {
  if (!selected.value && !loading.value) void load()
}

function afterWrite() {
  void load()
  if (props.role === 'mentor' && kind.value === 'key') window.dispatchEvent(new CustomEvent('nebula:refresh'))
}

watch([kind, showHistory, () => props.projectId], () => { void load() }, { immediate: true })
onMounted(() => { if (props.role === 'mentor') window.addEventListener('nebula:refresh', refresh) })
onBeforeUnmount(() => window.removeEventListener('nebula:refresh', refresh))
</script>

<template>
  <div class="access-queue">
    <div class="queue-controls">
      <div class="queue-switch" role="group" aria-label="申请类型">
        <button type="button" class="button" :class="kind === 'key' ? 'secondary' : 'ghost'" :aria-pressed="kind === 'key'" @click="switchKind('key')">Key 申请</button>
        <button type="button" class="button" :class="kind === 'model' ? 'secondary' : 'ghost'" :aria-pressed="kind === 'model'" @click="switchKind('model')">模型申请</button>
      </div>
      <button ref="refreshButton" type="button" class="button ghost" :aria-disabled="loading" @click="refresh">刷新申请</button>
    </div>

    <div class="queue-filters">
      <div v-if="historyAvailable" class="queue-switch" role="group" aria-label="申请进度">
        <button type="button" class="button" :class="!showHistory ? 'secondary' : 'ghost'" :aria-pressed="!showHistory" @click="showHistory = false">待审核</button>
        <button type="button" class="button" :class="showHistory ? 'secondary' : 'ghost'" :aria-pressed="showHistory" @click="showHistory = true">历史记录</button>
      </div>
      <div v-if="role === 'mentor'" class="queue-selects">
        <div>
          <label :for="`${filterId}-project`">项目</label>
          <select :id="`${filterId}-project`" v-model="projectId" @change="changeProject">
            <option value="">全部项目</option>
            <option v-for="project in projects" :key="project.id" :value="project.id">{{ project.name }}</option>
          </select>
        </div>
        <div>
          <label :for="`${filterId}-applicant`">申请人</label>
          <select :id="`${filterId}-applicant`" v-model="studentId" @change="changeStudent">
            <option value="">全部申请人</option>
            <option v-for="[id, name] in students" :key="id" :value="id">{{ name }}</option>
          </select>
        </div>
      </div>
    </div>

    <LoadingRegion :initial-loading="loading && !rows.length" :refreshing="loading && Boolean(rows.length)" label="正在加载申请">
      <ul v-if="visibleRows.length" class="queue-list">
        <li v-for="row in visibleRows" :key="row.id" class="queue-row">
          <div class="queue-identity">
            <strong>{{ reviewName(row) }}</strong>
            <p class="muted">
              {{ applicantName(row) || '申请人未知' }}<template v-if="!props.projectId"> · {{ row.project.name }}</template>
              <template v-if="row.type === 'key' && row.key_prefix"> · {{ row.key_prefix }}…</template>
            </p>
            <p v-if="rowIssue(row)" class="muted">{{ rowIssue(row) }}</p>
          </div>
          <div class="queue-actions">
            <StatusBadge :status="reviewStatus(row)" :label="row.type === 'model' && row.status === 'approved' ? '已通过' : undefined" />
            <button v-if="!selfKey(row)" type="button" class="button ghost" :aria-label="`查看 ${reviewName(row)} 的申请详情`" @click="open(row, $event)">
              {{ row.allowed_actions?.includes('reassign') ? '查看与改派' : '查看详情' }}
            </button>
          </div>
        </li>
      </ul>
      <EmptyState v-else-if="!error" :title="cursor ? '已加载的记录中没有匹配申请' : showHistory ? '暂无历史记录' : '暂无待审核申请'" />
      <p v-if="error" class="error" role="alert">{{ error }}</p>
      <button v-if="cursor || error" type="button" class="button secondary queue-more" :disabled="loading" @click="load(!cursor)">
        {{ error ? (cursor ? '重试加载更多' : '重新加载申请') : '加载更多' }}
      </button>
    </LoadingRegion>
    <AccessReviewDialog v-if="selected" :row="selected" :role="role" :actor-id="auth.user?.id" @close="close" @changed="afterWrite" @models="showStudentModels" />
  </div>
</template>

<style scoped>
.access-queue { min-width: 0; }
.queue-controls, .queue-filters, .queue-switch, .queue-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.queue-controls { justify-content: space-between; border-bottom: 1px solid var(--line); padding-bottom: 12px; }
.queue-filters { justify-content: space-between; align-items: end; padding-block: 12px; gap: 12px; }
.queue-selects { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; width: min(100%, 360px); }
.queue-selects select { margin-top: 4px; }
.queue-list { list-style: none; margin: 0; padding: 0; }
.queue-row { display: flex; align-items: center; justify-content: space-between; gap: 8px 16px; padding-block: 12px; border-bottom: 1px solid var(--line); }
.queue-identity { min-width: 0; overflow-wrap: anywhere; }
.queue-identity p { margin: 3px 0 0; }
.queue-actions { flex: none; }
.queue-more { margin-top: 12px; }
@media (max-width: 580px) {
  .queue-row { align-items: flex-start; flex-direction: column; }
  .queue-actions { width: 100%; justify-content: space-between; }
}
</style>
