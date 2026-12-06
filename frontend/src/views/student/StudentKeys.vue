<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import { APIError, apiErrorMessage, token } from '../../api/client'
import { studentAPI, type StudentApplicationProject, type StudentKey, type StudentKeyConnection } from '../../api/student'
import type { Organization, SubmitApiKey } from '../../api/types'
import AppDialog from '../../components/AppDialog.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import StatusBadge from '../../components/StatusBadge.vue'
import StatusProgress from '../../components/StatusProgress.vue'
import { usePendingActions } from '../../composables/usePendingActions'
import { useToast } from '../../composables/useToast'
import { fullTime } from '../../utils/format'
import { parseApiKeyStatusEvent } from '../../utils/keyStatusEvents'
import { studentProjectBlockNote, usableStudentKeyModels } from '../../utils/studentModels'
import { formatUsageCredits } from '../../utils/studentUsage'
import StudentKeyManualConnection from './StudentKeyManualConnection.vue'
import StudentModelApplications from './StudentModelApplications.vue'

const route = useRoute()
const modelsTab = computed(() => route.query.tab === 'models')
const actions = usePendingActions()
const toast = useToast()
const heading = ref<HTMLElement>()
const orgs = ref<Organization[]>([])
const projects = ref<StudentApplicationProject[]>([])
const keys = shallowRef<StudentKey[]>([])
const keysLoading = ref(false)
const keysLoaded = ref(false)
const keysError = ref('')
const orgError = ref('')
const projectsLoading = ref(false)
const projectError = ref('')
const submitError = ref('')
const submitted = ref(false)
const form = reactive<SubmitApiKey>({ organization_id: '', project_id: '', name: '' })
let keysRead: AbortController | undefined
let orgRead: AbortController | undefined
let projectsRead: AbortController | undefined

const occupied = new Set(['pending_mentor', 'pending_teacher', 'approved', 'active', 'inactive'])
const occupiedProjectIDs = computed(() => new Set(keys.value.filter(key => occupied.has(key.status)).map(key => key.project.id)))
const selection = computed(() => projects.value.find(project => project.id === form.project_id))
const canSubmit = computed(() => Boolean(form.organization_id && form.name.trim() && selection.value && !projectNote(selection.value)))
const cards = computed(() => keys.value.map(key => ({ key, models: usableStudentKeyModels(key) })))

function projectNote(project: StudentApplicationProject) {
  return occupiedProjectIDs.value.has(project.id) ? '已有密钥或申请' : studentProjectBlockNote(project)
}

function keyStatus(key: StudentKey) {
  return key.progress.current === 'withdrawn' || key.audits?.some(audit => audit.action === 'student_withdrawn') ?
    'withdrawn' : key.status
}

function keyStateNote(key: StudentKey) {
  switch (keyStatus(key)) {
    case 'active': return key.access_active === false ? '项目资格已失效，密钥暂停调用。' : ''
    default: return ''
  }
}

async function refreshKeys() {
  keysRead?.abort()
  const read = new AbortController()
  keysRead = read
  keysLoading.value = true
  keysError.value = ''
  try {
    const rows = await studentAPI.keys(read.signal)
    if (read.signal.aborted) return
    if (dialog.value?.kind === 'connection') {
      const previous = dialogKey.value
      const latest = rows.find(row => row.id === previous?.id)
      if (!latest || (previous && (latest.status !== previous.status || latest.access_active !== previous.access_active)) ||
        (revealedPrefix.value && latest.key_prefix !== revealedPrefix.value)) invalidateConnection()
      else if (secret.value && !connection.value) claimedKeyModels.value = latest
    }
    keys.value = rows
    keysLoaded.value = true
  } catch (caught) {
    if (read.signal.aborted) return
    if (caught instanceof APIError && [401, 403].includes(caught.status)) closeDialog()
    keysError.value = apiErrorMessage(caught, '密钥申请读取失败，请刷新。')
  } finally {
    if (!read.signal.aborted) keysLoading.value = false
  }
}

function refresh() {
  orgRead?.abort()
  const read = new AbortController()
  orgRead = read
  orgError.value = ''
  void studentAPI.organizations(read.signal).then(rows => {
    if (!read.signal.aborted) orgs.value = rows
  }).catch(() => {
    if (!read.signal.aborted) orgError.value = '组织列表读取失败，请刷新。'
  })
  void refreshKeys()
}

async function loadProjects() {
  projectsRead?.abort()
  const read = new AbortController()
  projectsRead = read
  form.project_id = ''
  projects.value = []
  projectError.value = ''
  submitError.value = ''
  projectsLoading.value = Boolean(form.organization_id)
  if (!form.organization_id) return
  try {
    const rows = await studentAPI.projects(form.organization_id, read.signal)
    if (!read.signal.aborted) projects.value = rows
  } catch {
    if (!read.signal.aborted) projectError.value = '项目列表读取失败。'
  } finally {
    if (!read.signal.aborted) projectsLoading.value = false
  }
}

function submit() {
  if (!canSubmit.value) return
  return actions.run('submit', async () => {
    submitError.value = ''
    try {
      const created = await studentAPI.submit({ ...form, name: form.name.trim() })
      keys.value = [created, ...keys.value.filter(key => key.id !== created.id)]
      submitted.value = true
      Object.assign(form, { organization_id: '', project_id: '', name: '' })
      projects.value = []
      if (!modelsTab.value && heading.value) await refreshKeys()
    } catch (caught) {
      submitError.value = apiErrorMessage(caught, '密钥申请提交失败，请重试。')
    }
  })
}

type DialogKind = 'claim' | 'withdraw' | 'review' | 'connection'
const dialog = shallowRef<{ kind: DialogKind; key: StudentKey }>()
const titles: Record<DialogKind, string> = {
  claim: '确认领取密钥', withdraw: '撤回密钥申请', review: '密钥审核状态', connection: '查看密钥',
}
const dialogKey = computed(() => keys.value.find(key => key.id === dialog.value?.key.id) ?? dialog.value?.key)
const review = shallowRef<StudentKey>()
const connection = shallowRef<Pick<StudentKeyConnection, 'status' | 'access_active' | 'models' | 'connection'>>()
const secret = ref<string>()
const revealedPrefix = ref<string | null>()
const claimedKeyModels = shallowRef<StudentKey>()
const copyButton = ref<HTMLButtonElement>()
const withdrawInput = ref<HTMLTextAreaElement>()
const dialogLoading = ref(false)
const dialogError = ref('')
const withdrawReason = ref('')
let dialogRead: AbortController | undefined
let trigger: HTMLElement | undefined
let connectionRevision = 0

const connectionModels = computed(() => {
  const key = connection.value ?? claimedKeyModels.value
  return key ? usableStudentKeyModels(key) : []
})
const canRegenerate = computed(() => connection.value?.connection?.can_regenerate === true)
const reasonLabels: Record<string, string> = {
  not_issued: '密钥尚未领取。',
  project_access_inactive: '项目资格已失效，暂时无法查看密钥。',
  credential_unavailable: '当前密钥无法读取。找回密钥需要重新生成。',
}
const connectionNote = computed(() => {
  const reason = connection.value?.connection?.credential_unavailable_reason
  if (reason) return reasonLabels[reason] ?? '暂时无法查看密钥。'
  return connection.value && !secret.value ? '服务端未提供可查看的密钥。' : ''
})
const reviewDecision = computed(() => review.value?.audits?.filter(audit =>
  ['student_withdrawn', 'mentor_rejected', 'teacher_rejected', 'mentor_approved', 'teacher_approved'].includes(audit.action),
).at(-1))

function clearDialogRead() {
  dialogRead?.abort()
  dialogLoading.value = false
  dialogError.value = ''
  review.value = undefined
  connection.value = undefined
  claimedKeyModels.value = undefined
  secret.value = undefined
  revealedPrefix.value = undefined
}

function closeDialog() {
  clearDialogRead()
  dialog.value = undefined
  withdrawReason.value = ''
}

function restoreFocus(event: Event) {
  event.preventDefault()
  const target = trigger?.isConnected ? trigger : heading.value
  target?.focus()
}

function openDialog(kind: DialogKind, key: StudentKey, event: MouseEvent) {
  clearDialogRead()
  trigger = event.currentTarget as HTMLElement
  withdrawReason.value = ''
  dialog.value = { kind, key }
  if (kind === 'review' || kind === 'connection') void readDialog()
}

async function beginWithdrawal() {
  const key = review.value
  if (!key?.allowed_actions?.includes('withdraw')) return
  clearDialogRead()
  dialog.value = { kind: 'withdraw', key }
  await nextTick()
  withdrawInput.value?.focus()
}

async function readDialog() {
  const current = dialog.value
  if (!current || (current.kind !== 'review' && current.kind !== 'connection')) return
  if (current.kind === 'connection' && actions.pending('regenerate')) return
  clearDialogRead()
  const read = new AbortController()
  dialogRead = read
  dialogLoading.value = true
  try {
    if (current.kind === 'review') {
      const result = await studentAPI.keyReview(current.key.id, read.signal)
      if (!read.signal.aborted) review.value = result
    } else {
      const result = await studentAPI.keyConnection(current.key.id, read.signal)
      if (read.signal.aborted) return
      connection.value = { status: result.status, access_active: result.access_active, models: result.models, connection: result.connection }
      if (result.connection?.can_view_key === true && result.api_key) {
        secret.value = result.api_key
        revealedPrefix.value = result.key_prefix
      }
    }
  } catch (caught) {
    if (!read.signal.aborted) dialogError.value = apiErrorMessage(caught, '读取失败，请重试。')
  } finally {
    if (!read.signal.aborted) dialogLoading.value = false
  }
}

function invalidateConnection() {
  connectionRevision++
  clearDialogRead()
  dialogError.value = '密钥状态已更新，请重新读取。'
}

function claim() {
  const current = dialog.value
  if (current?.kind !== 'claim' || !current.key.allowed_actions?.includes('claim')) return
  return actions.run('claim', async () => {
    dialogError.value = ''
    try {
      const result = await studentAPI.claim(current.key.id)
      const key: StudentKey = {
        ...current.key, status: 'active', access_active: true, key_prefix: result.key_prefix,
        claimed_at: result.claimed_at, allowed_actions: [],
        progress: { current: 'active', completed_steps: [...current.key.progress.completed_steps, 'claimed'] },
      }
      keys.value = keys.value.map(row => row.id === key.id ? key : row)
      if (dialog.value === current) {
        dialog.value = { kind: 'connection', key }
        secret.value = result.api_key
        revealedPrefix.value = result.key_prefix
        await nextTick()
        copyButton.value?.focus()
      }
      toast.success('密钥已领取')
      if (!modelsTab.value && heading.value) await refreshKeys()
    } catch (caught) {
      if (dialog.value === current) dialogError.value = apiErrorMessage(caught, '领取失败，请重试。')
    }
  })
}

function withdraw() {
  const current = dialog.value
  const reason = withdrawReason.value.trim()
  if (current?.kind !== 'withdraw' || !current.key.allowed_actions?.includes('withdraw') || !reason) return
  return actions.run('withdraw', async () => {
    dialogError.value = ''
    try {
      await studentAPI.withdraw(current.key.id, reason)
      if (dialog.value === current) closeDialog()
      toast.success('密钥申请已撤回')
      if (!modelsTab.value && heading.value) await refreshKeys()
    } catch (caught) {
      if (dialog.value === current) dialogError.value = apiErrorMessage(caught, '撤回失败，请重试。')
    }
  })
}

function regenerate() {
  const current = dialog.value
  if (current?.kind !== 'connection' || !canRegenerate.value || actions.pending('regenerate')) return
  if (!window.confirm('重新生成会使旧密钥立即失效，客户端需要更新密钥。确认继续？')) return
  return actions.run('regenerate', async () => {
    const revision = connectionRevision
    dialogError.value = ''
    secret.value = undefined
    revealedPrefix.value = undefined
    try {
      const result = await studentAPI.regenerate(current.key.id)
      keys.value = keys.value.map(row => row.id === current.key.id ? { ...row, key_prefix: result.key_prefix, claimed_at: result.claimed_at } : row)
      if (dialog.value === current && revision === connectionRevision) {
        secret.value = result.api_key
        revealedPrefix.value = result.key_prefix
        dialogError.value = ''
      }
      toast.success('密钥已重新生成')
      if (!modelsTab.value && heading.value) await refreshKeys()
    } catch (caught) {
      if (dialog.value === current) dialogError.value = apiErrorMessage(caught, '重新生成失败，请重新读取密钥状态。')
    }
  })
}

async function copyKey() {
  if (!secret.value) return
  try {
    await navigator.clipboard.writeText(secret.value)
    toast.success('已复制密钥')
  } catch {
    toast.error('复制失败，请手动复制')
  }
}

function refreshFromEvent(event: Event) {
  if (modelsTab.value) return
  const payload = (event as CustomEvent).detail
  const keyEvent = payload?.event === 'api_key.status_changed' ? parseApiKeyStatusEvent(payload.data) : null
  const key = dialogKey.value
  if (key && keyEvent?.api_key_id === key.id) {
    if (dialog.value?.kind === 'review') void readDialog()
    if (dialog.value?.kind === 'connection') {
      const changed = keyStatus(key) !== keyEvent.status
      if (changed || keyEvent.action === 'student_regenerated') invalidateConnection()
    }
  }
  void refreshKeys()
}

watch(modelsTab, onModels => {
  if (onModels) {
    closeDialog()
    keysRead?.abort()
    orgRead?.abort()
    projectsRead?.abort()
    projectsLoading.value = false
  } else {
    refresh()
    if (form.organization_id && !projects.value.length) void loadProjects()
  }
}, { immediate: true })
watch(() => token.get(), value => { if (!value) closeDialog() })
onMounted(() => window.addEventListener('nebula:refresh', refreshFromEvent))
onBeforeUnmount(() => {
  closeDialog()
  keysRead?.abort()
  orgRead?.abort()
  projectsRead?.abort()
  window.removeEventListener('nebula:refresh', refreshFromEvent)
})
</script>

<template>
  <section class="page">
    <nav ref="heading" class="application-tabs" aria-label="申请类型" tabindex="-1">
      <RouterLink :to="{ name: 'student-api-keys' }" custom v-slot="{ href, navigate }">
        <a :href="href" :aria-current="!modelsTab ? 'page' : undefined" class="button"
          :class="modelsTab ? 'ghost' : 'secondary'" @click="navigate">密钥申请</a>
      </RouterLink>
      <RouterLink :to="{ name: 'student-api-keys', query: { tab: 'models' } }" custom v-slot="{ href, navigate }">
        <a :href="href" :aria-current="modelsTab ? 'page' : undefined" class="button"
          :class="modelsTab ? 'secondary' : 'ghost'" @click="navigate">模型申请</a>
      </RouterLink>
      <button v-if="!modelsTab" class="button ghost refresh-applications" type="button" :disabled="keysLoading" @click="refresh">刷新</button>
    </nav>

    <StudentModelApplications v-if="modelsTab" />
    <div v-else class="key-workspace">
      <section class="panel key-request">
        <h2>新密钥申请</h2>
        <p v-if="orgError" class="error banner" role="alert">{{ orgError }}</p>
        <form @submit.prevent="submit">
          <fieldset class="key-form" :disabled="actions.pending('submit')">
            <label>组织<select v-model="form.organization_id" required @change="loadProjects">
              <option value="" disabled>请选择组织</option>
              <option v-for="org in orgs" :key="org.id" :value="org.id">{{ org.name }}</option>
            </select></label>
            <label>项目<select v-model="form.project_id" :disabled="!form.organization_id || projectsLoading" required>
              <option value="" disabled>请选择项目</option>
              <option v-for="project in projects" :key="project.id" :value="project.id" :disabled="Boolean(projectNote(project))">
                {{ project.name }}{{ projectNote(project) ? `（${projectNote(project)}）` : '' }}
              </option>
            </select></label>
            <p v-if="projectsLoading" class="muted" role="status">正在读取项目…</p>
            <div v-if="projectError" class="error banner" role="alert">
              {{ projectError }} <button class="button ghost" type="button" @click="loadProjects">重读项目</button>
            </div>
            <label>密钥名称<input v-model="form.name" maxlength="128" required></label>
            <p v-if="submitError" class="error banner" role="alert">{{ submitError }}</p>
            <button class="button primary" type="submit" :disabled="!canSubmit || actions.pending('submit')">
              {{ actions.pending('submit') ? '提交中…' : '提交密钥申请' }}
            </button>
          </fieldset>
        </form>
        <p v-if="submitted" role="status">密钥申请已提交。</p>
        <RouterLink :to="{ name: 'student-models' }">到模型广场另行申请模型</RouterLink>
      </section>

      <section class="panel key-applications">
        <h2>我的申请</h2>
        <p v-if="keysError" class="error banner" role="alert">
          {{ keysError }}<template v-if="keysLoaded"> 当前显示上次读取的记录。</template>
        </p>
        <LoadingRegion :initial-loading="keysLoading && !keysLoaded" :refreshing="keysLoading && keysLoaded" label="正在读取密钥申请">
          <p v-if="keysLoaded && !keys.length" class="muted" role="status">暂无密钥申请。</p>
          <article v-for="{ key, models } in cards" :key="key.id" class="key-card">
            <div class="key-card-heading">
              <div>
                <h3>{{ key.name }}</h3>
                <p class="muted">{{ key.project.name }} · {{ key.organization.name }}</p>
              </div>
              <button class="key-review-status" type="button" :aria-label="`审核状态 ${key.name}`"
                :aria-describedby="`key-status-${key.id}`" @click="openDialog('review', key, $event)">
                <StatusBadge :id="`key-status-${key.id}`" :status="keyStatus(key)" />
                <span>审核状态</span>
              </button>
            </div>
            <StatusProgress :current="key.progress.current" :completed="key.progress.completed_steps" />
            <p v-if="keyStateNote(key)" class="muted">{{ keyStateNote(key) }}</p>
            <details v-if="key.status === 'active' || key.status === 'inactive'" class="key-whitelist">
              <summary>模型白名单（{{ models.length }}）</summary>
              <ul v-if="models.length">
                <li v-for="model in models" :key="model.model_id"><code>{{ model.model_id }}</code></li>
              </ul>
              <p v-else class="muted">当前没有可用模型。</p>
            </details>
            <div class="actions key-card-actions">
              <button v-if="key.status === 'active' || key.status === 'inactive'" class="button secondary"
                type="button" @click="openDialog('connection', key, $event)">查看密钥</button>
              <button v-if="key.allowed_actions?.includes('claim')" class="button primary"
                type="button" @click="openDialog('claim', key, $event)">领取并启用</button>
            </div>
          </article>
        </LoadingRegion>
      </section>
    </div>

    <AppDialog :open="Boolean(dialog)" :title="dialog ? titles[dialog.kind] : '密钥申请'" content-class="student-dialog"
      :wide="dialog?.kind === 'connection'" :description="dialogKey?.name"
      @update:open="open => { if (!open) closeDialog() }" @close-auto-focus="restoreFocus">
      <template v-if="dialog && dialogKey">
        <p v-if="dialogLoading" class="muted" role="status">正在读取…</p>
        <p v-if="dialogError" class="error banner" role="alert">{{ dialogError }}</p>
        <button v-if="dialogError && (dialog.kind === 'review' || dialog.kind === 'connection')" class="button ghost"
          type="button" :disabled="actions.pending('regenerate')" @click="readDialog">重新读取</button>
        <template v-if="dialog.kind === 'review' && review">
          <p>{{ review.name }} · {{ review.project.name }} · {{ review.organization.name }}</p>
          <StatusProgress :current="review.progress.current" :completed="review.progress.completed_steps" />
          <p v-if="keyStateNote(review)" class="muted">{{ keyStateNote(review) }}</p>
          <p v-if="review.review_mentor">审核项目导师 {{ review.review_mentor.name }}</p>
          <p>提交于 <time :datetime="review.created_at">{{ fullTime(review.created_at) }}</time></p>
          <p v-if="reviewDecision?.comment">{{ keyStatus(review) === 'withdrawn' ? '撤回原因' : '审核意见' }} {{ reviewDecision.comment }}</p>
          <p v-if="review.member_used_credits != null || review.available_effective != null" class="muted review-balance">
            <span v-if="review.member_used_credits != null">项目本月已扣 {{ formatUsageCredits(review.member_used_credits) }} 积分</span>
            <span v-if="review.available_effective != null">项目个人余额 {{ formatUsageCredits(review.available_effective) }} 积分</span>
          </p>
          <button v-if="review.allowed_actions?.includes('withdraw')" class="button ghost"
            type="button" @click="beginWithdrawal">撤回申请</button>
        </template>
        <template v-else-if="dialog.kind === 'connection' && !dialogLoading">
          <p v-if="dialogKey.status === 'inactive'" class="muted">密钥已停用。</p>
          <div v-if="secret" class="key-material">
            <p class="secret" data-testid="api-key-detail">{{ secret }}</p>
            <button ref="copyButton" class="button secondary" type="button" @click="copyKey">复制密钥</button>
          </div>
          <p v-else-if="connectionNote && !actions.pending('regenerate')" class="muted">{{ connectionNote }}</p>
          <button v-if="canRegenerate" class="button ghost" type="button" :disabled="actions.pending('regenerate')" @click="regenerate">
            {{ actions.pending('regenerate') ? '重新生成中…' : '重新生成密钥' }}
          </button>
          <StudentKeyManualConnection :models="connectionModels" :models-known="Boolean(connection || claimedKeyModels)" />
        </template>
        <template v-else-if="dialog.kind === 'claim'">
          <p>领取后可在「查看密钥」中手动复制。模型使用范围由项目授权决定。</p>
          <button class="button primary" type="button" :disabled="actions.pending('claim')" @click="claim">
            {{ actions.pending('claim') ? '领取中…' : '确认领取' }}
          </button>
        </template>
        <form v-else-if="dialog.kind === 'withdraw'" @submit.prevent="withdraw">
          <label>撤回原因<textarea ref="withdrawInput" v-model="withdrawReason" required maxlength="1000" rows="3" /></label>
          <button class="button primary" type="submit" :disabled="!withdrawReason.trim() || actions.pending('withdraw')">
            {{ actions.pending('withdraw') ? '撤回中…' : '确认撤回' }}
          </button>
        </form>
      </template>
    </AppDialog>
  </section>
</template>

<style scoped>
.application-tabs, .key-card-actions, .key-card-heading { display: flex; flex-wrap: wrap; gap: .5rem; }
.application-tabs { margin-bottom: 1rem; }
.refresh-applications { margin-inline-start: auto; }
.key-workspace { display: grid; grid-template-columns: minmax(0, 3fr) minmax(0, 5fr); gap: 1rem; align-items: start; }
.key-request, .key-applications { min-width: 0; }
.key-form { display: grid; gap: .75rem; padding: 0; margin: 0; border: 0; min-width: 0; }
.key-form label, .key-form p { margin: 0; }
.key-form select { width: 100%; min-width: 0; }
.key-request > a { display: inline-block; margin-top: 1rem; text-decoration: underline; }
.key-card { overflow-wrap: anywhere; }
.key-card-heading { justify-content: space-between; align-items: flex-start; }
.key-card-heading h3, .key-card-heading p { margin: 0; }
.key-review-status { display: flex; flex-wrap: wrap; gap: .375rem; align-items: center; padding: .125rem 0; border: 0; background: transparent; color: var(--ink-soft); }
.key-review-status > span:last-child { text-decoration: underline; text-underline-offset: .2em; }
.key-card-actions:empty { display: none; }
.review-balance > span + span { margin-inline-start: .75rem; }
.key-whitelist { margin-block: .5rem; }
.key-whitelist summary { cursor: pointer; width: fit-content; padding-block: .375rem; }
.key-whitelist ul { margin: .25rem 0; padding-left: 1.125rem; }
.key-material .secret { overflow-wrap: anywhere; white-space: normal; user-select: text; }
@media (max-width: 940px) {
  .key-workspace { grid-template-columns: minmax(0, 1fr); }
}
</style>

<style>
@media (prefers-reduced-motion: reduce) {
  .dialog-content.student-dialog { transform: translate(-50%, -50%) !important; }
}
</style>
