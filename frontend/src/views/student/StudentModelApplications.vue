<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import { apiErrorMessage } from '../../api/client'
import { studentAPI, type StudentModelApplication } from '../../api/student'
import type { Organization } from '../../api/types'
import AppDialog from '../../components/AppDialog.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import { fullTime } from '../../utils/format'
import { studentProjectLabel } from '../../utils/studentModels'

const pageSize = 20
const statusLabels = {
  pending_mentor: '待项目导师审核',
  approved: '已批准',
  rejected: '未通过',
  withdrawn: '已撤回',
}
const blockedLabels: Record<string, string> = {
  PROJECT_INACTIVE: '项目已停用。',
  STUDENT_PROJECT_ACCESS_INACTIVE: '批准前需要有效的项目成员资格。',
  MODEL_NOT_READY: '模型尚未发布或已停用。',
}
const rows = shallowRef<StudentModelApplication[]>([])
const organizations = ref<Organization[]>([])
const before = ref<string>()
const loaded = ref(false)
const loading = ref(false)
const error = ref('')
const heading = ref<HTMLElement>()
let request: AbortController | undefined
let organizationsRead: AbortController | undefined

async function loadApplications(append = false) {
  request?.abort()
  const read = new AbortController()
  request = read
  loading.value = true
  error.value = ''
  try {
    const result = await studentAPI.modelApplications(pageSize + 1, append ? before.value : undefined, read.signal)
    if (read.signal.aborted) return
    const page = result.slice(0, pageSize)
    rows.value = append ? [...rows.value, ...page] : page
    before.value = result.length > pageSize ? page.at(-1)?.id : undefined
    loaded.value = true
  } catch {
    if (!read.signal.aborted) error.value = '模型申请记录读取失败，请重试。'
  } finally {
    if (!read.signal.aborted) loading.value = false
  }
}

function refresh() {
  organizationsRead?.abort()
  const read = new AbortController()
  organizationsRead = read
  void studentAPI.organizations(read.signal).then(result => {
    if (!read.signal.aborted) organizations.value = result
  }).catch(() => { /* Organization IDs are available in the application rows. */ })
  void loadApplications()
}

const withdrawal = shallowRef<StudentModelApplication>()
const reason = ref('')
const withdrawError = ref('')
const withdrawing = ref(false)
let trigger: HTMLElement | undefined

function openWithdrawal(item: StudentModelApplication, event: MouseEvent) {
  if (!item.allowed_actions?.includes('withdraw')) return
  trigger = event.currentTarget as HTMLElement
  withdrawal.value = item
  reason.value = ''
  withdrawError.value = ''
}

function restoreFocus(event: Event) {
  event.preventDefault()
  const target = trigger?.isConnected ? trigger : heading.value
  target?.focus()
}

async function withdraw() {
  const item = withdrawal.value
  const comment = reason.value.trim()
  if (!item?.allowed_actions?.includes('withdraw') || !comment || withdrawing.value) return
  withdrawing.value = true
  try {
    await studentAPI.withdrawModelApplication(item.id, comment)
    if (withdrawal.value === item) withdrawal.value = undefined
    rows.value = rows.value.map(row => row.id === item.id ? {
      ...row, status: 'withdrawn', allowed_actions: [], decision_note: comment,
      needs_reassignment: false, approval_blocked_reason: undefined,
    } : row)
    if (heading.value) void loadApplications()
  } catch (caught) {
    if (withdrawal.value === item) withdrawError.value = apiErrorMessage(caught, '撤回失败，请重试。')
  } finally {
    withdrawing.value = false
  }
}

onMounted(refresh)
onBeforeUnmount(() => {
  request?.abort()
  organizationsRead?.abort()
  withdrawal.value = undefined
})
</script>

<template>
  <section class="panel application-list" aria-labelledby="student-model-applications">
    <header class="application-heading">
      <h2 id="student-model-applications" ref="heading" tabindex="-1">我的模型申请</h2>
      <div class="actions">
        <RouterLink class="button secondary" :to="{ name: 'student-models' }">去模型广场</RouterLink>
        <button type="button" class="button ghost" :disabled="loading" @click="refresh">刷新申请</button>
      </div>
    </header>
    <p v-if="error" class="error banner" role="alert">
      {{ error }}<template v-if="loaded"> 当前显示上次读取的记录。</template>
    </p>
    <LoadingRegion :initial-loading="loading && !loaded" :refreshing="loading && loaded" label="正在读取模型申请">
      <p v-if="loaded && !rows.length" class="muted" role="status">暂无模型申请。</p>
      <article v-for="item in rows" :key="item.id" class="application-row">
        <header>
          <div>
            <h3>{{ item.display_name || item.model_id }}</h3>
            <p class="muted">{{ studentProjectLabel(item.project, organizations) }} · 项目导师 {{ item.mentor.name }}</p>
          </div>
          <span class="status-badge" :class="item.status">{{ statusLabels[item.status] }}</span>
        </header>
        <p v-if="item.needs_reassignment" class="muted">需要重新指派审核项目导师。</p>
        <p v-if="item.approval_blocked_reason" class="muted">{{ blockedLabels[item.approval_blocked_reason] ?? '当前无法批准，请联系项目导师。' }}</p>
        <p v-if="item.reviewed_role === 'mentor' && item.student_id && item.reviewed_by === item.student_id" class="muted">本人以项目导师身份审批</p>
        <details>
          <summary>申请详情</summary>
          <p class="muted">
            提交于 <time :datetime="item.created_at">{{ fullTime(item.created_at) }}</time>
            <template v-if="item.reviewed_at"> · 处理于 <time :datetime="item.reviewed_at">{{ fullTime(item.reviewed_at) }}</time></template>
          </p>
          <p v-if="item.request_note">申请说明 {{ item.request_note }}</p>
          <p v-if="item.decision_note">{{ item.status === 'withdrawn' ? '撤回原因' : '审核意见' }} {{ item.decision_note }}</p>
          <button v-if="item.allowed_actions?.includes('withdraw')" type="button" class="button ghost"
            @click="openWithdrawal(item, $event)">撤回模型申请</button>
        </details>
      </article>
      <button v-if="before" type="button" class="button ghost" :disabled="loading" @click="loadApplications(true)">加载更多</button>
    </LoadingRegion>
    <AppDialog :open="Boolean(withdrawal)" title="撤回模型申请" description="填写撤回原因并确认" content-class="student-dialog"
      @update:open="open => { if (!open) withdrawal = undefined }" @close-auto-focus="restoreFocus">
      <form @submit.prevent="withdraw">
        <label>撤回原因<textarea v-model="reason" required maxlength="1000" rows="3" /></label>
        <p v-if="withdrawError" class="error banner" role="alert">{{ withdrawError }}</p>
        <button type="submit" class="button primary" :disabled="!reason.trim() || withdrawing">
          {{ withdrawing ? '撤回中…' : '确认撤回' }}
        </button>
      </form>
    </AppDialog>
  </section>
</template>

<style scoped>
.application-list { min-width: 0; }
.application-heading, .application-row header { display: flex; flex-wrap: wrap; gap: .5rem 1rem; justify-content: space-between; align-items: flex-start; }
.application-heading { margin-bottom: .75rem; }
.application-heading h2, .application-row h3 { margin: 0; }
.application-heading .actions { display: flex; flex-wrap: wrap; }
.application-row { border-top: 1px solid var(--line); padding: .875rem 0; overflow-wrap: anywhere; }
.application-row p { margin: .25rem 0; white-space: pre-wrap; }
.application-row summary { cursor: pointer; padding-block: .375rem; width: fit-content; }
.application-row button { margin-top: .5rem; }
</style>
