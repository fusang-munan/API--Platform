<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, watch } from 'vue'
import { APIError } from '../../api/client'
import { teacherAPI } from '../../api/teacher'
import type { Organization, Project, ProjectPendingBreakdown, ProjectUsage } from '../../api/types'
import AppDialog from '../../components/AppDialog.vue'
import CreditDonut, { type CreditSegment } from '../../components/CreditDonut.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import { useToast } from '../../composables/useToast'
import { formatCredits } from '../../utils/credits'
import { calculateCredits, quotaBalance, schoolMonth } from '../../utils/format'
import { accessError, greaterCredits as greater, memberQuotaMinimum, parseQuota, projectAllocationIssue } from '../../utils/projectAccess'

const props = defineProps<{ project: Project; initialMonth: string; organizationStatus?: Organization['status'] }>()
const emit = defineEmits<{ close: []; saved: [] }>()

type Member = ProjectUsage['members'][number]
type Draft = {
  value: string
  topUp: boolean
  state?: 'saving' | 'saved' | 'failed'
  error?: string
}

const quotaMonth = ref(props.initialMonth)
const usage = ref<ProjectUsage | null>(null)
const drafts = ref<Record<string, Draft>>({})
const batchAmount = ref('')
const batchError = ref('')
const loadError = ref('')
const writeError = ref('')
const loading = ref(false)
const saving = ref(false)
const toast = useToast()
const fieldId = useId()
let request = 0

const editable = computed(() => !loadError.value && props.project.status === 'active'
  && props.organizationStatus !== 'inactive' && quotaMonth.value === schoolMonth() && usage.value?.month === quotaMonth.value)
const busy = computed(() => loading.value || saving.value)

const rows = computed(() => {
  const current = usage.value
  if (!current) return []
  return current.members.map(member => {
    const draft = drafts.value[member.user_id]
    const minimum = memberQuotaMinimum(member)
    const mode = quotaMode(member)
    const value = draft && draft.state !== 'saved' ? draft.value : member.teacher_quota_ceiling ?? (mode === 'fallback' ? member.quota : '')
    const target = draft ? parseQuota(value) : null
    const dirty = Boolean(draft && draft.state !== 'saved'
      && (target === null || differentCredits(target, member.teacher_quota_ceiling ?? null)
        || (mode === 'fallback' && differentCredits(target, member.quota))))
    const shrinks = dirty && target !== null && greater(member.quota, target)
    return {
      member, draft, value, target, minimum, dirty, shrinks, mode,
      validation: dirty ? quotaError(target, member, minimum, current, draft?.topUp) : '',
      pending: pendingDisplay(member),
      balance: quotaBalance(member.quota, member.credits, member.available),
    }
  })
})
type QuotaRow = (typeof rows.value)[number]

const showBatch = computed(() => editable.value && rows.value.filter(row => row.member.is_student && row.mode !== 'unknown').length > 1)
const changedRows = computed(() => rows.value.filter(row => row.member.is_student && row.mode !== 'unknown' && row.dirty))
const canSaveBatch = computed(() => changedRows.value.some(row => !row.validation))
const batchShrinks = computed(() => changedRows.value.some(row => row.shrinks && !row.validation))
const projectPending = computed(() => usage.value ? pendingDisplay(usage.value) : null)
const allocation = computed<CreditSegment[]>(() => {
  const current = usage.value
  if (!current) return []
  const segments: CreditSegment[] = current.members.filter(member => greater(member.quota, '0'))
    .map(member => ({
      name: member.user_name + (member.student_status === 'disabled' ? '（停用）' : ''),
      value: chartMilli(member.quota), displayValue: formatCredits(member.quota),
    }))
  const recorded = segments.reduce((sum, item) => sum + item.value, 0)
  const other = chartMilli(current.allocated) - recorded
  if (other > 0) segments.push({ name: '历史分配', value: other, displayValue: formatCredits(String(other / 1000)) })
  const committed = calculateCredits(calculateCredits(current.quota, current.allocated, 'subtract'), current.available, 'subtract')
  if (greater(committed, '0')) segments.push({ name: '已扣及预留多占额度', value: chartMilli(committed), displayValue: formatCredits(committed) })
  segments.push({ name: '可再分配', value: chartMilli(current.available), color: '#dfe3ec', displayValue: formatCredits(current.available) })
  return segments
})

function differentCredits(left: string | null, right: string | null) {
  if (left === null || right === null) return left !== right
  return greater(left, right) || greater(right, left)
}

function chartMilli(value: string) {
  const [whole, fraction = ''] = value.split('.')
  return Number(whole + fraction.padEnd(3, '0'))
}

function pendingDisplay(item: ProjectPendingBreakdown) {
  return {
    inFlight: formatCredits(item.in_flight_credits),
    credits: formatCredits(item.pending_review_credits),
    tokens: item.pending_review_tokens == null ? '未知' : BigInt(item.pending_review_tokens).toLocaleString('zh-CN'),
    calls: item.pending_review_calls,
  }
}

function quotaMode(member: Member) {
  const mentors = props.project.mentors
  if (mentors?.length) return mentors.some(mentor => mentor.id !== member.user_id) ? 'cap' : 'fallback'
  return props.project.has_mentor ? 'unknown' : 'fallback'
}

function quotaError(target: string | null, member: Member, minimum: string, current: ProjectUsage, topUp = false) {
  if (target === null) return '请输入非负积分，最多三位小数。'
  if (topUp && greater(member.quota, target)) return '当前额度已提高，请重新点击「补足已用」。'
  if (greater(target, current.quota)) return `上限不能超过项目月预算 ${formatCredits(current.quota)} 积分。`
  if (quotaMode(member) === 'cap' && !greater(member.quota, target)) {
    return greater(minimum, target) ? `上限至少需覆盖已扣及预留的 ${formatCredits(minimum)} 积分。` : ''
  }
  return projectAllocationIssue(target, member.quota, minimum, current.available)
}

async function loadUsage(reset = false) {
  const currentRequest = ++request
  const projectID = props.project.id
  const selectedMonth = quotaMonth.value
  loadError.value = ''
  if (reset) {
    usage.value = null
    drafts.value = {}
    batchAmount.value = ''
    batchError.value = ''
    writeError.value = ''
  }
  if (!/^\d{4}-(0[1-9]|1[0-2])$/.test(selectedMonth)) {
    loading.value = false
    loadError.value = '请选择有效月份。'
    return
  }
  loading.value = true
  try {
    const result = await teacherAPI.projectUsage(projectID, selectedMonth)
    if (currentRequest === request) {
      if (result.project_id !== projectID || result.month !== selectedMonth) {
        loadError.value = '读取结果与所选项目或账月不一致，请重新加载。'
      } else {
        usage.value = result
      }
    }
  } catch (error) {
    if (currentRequest === request) loadError.value = '读取学生额度失败。' + accessError(error)
  } finally {
    if (currentRequest === request) loading.value = false
  }
}

function editQuota(member: Member, value: string, topUp = false) {
  if (editable.value && !busy.value && member.is_student && quotaMode(member) !== 'unknown') {
    drafts.value[member.user_id] = { value, topUp }
  }
}

function fillBatch() {
  if (!showBatch.value || busy.value) return
  const target = parseQuota(batchAmount.value)
  batchError.value = target === null ? '请输入非负积分，最多三位小数。' : ''
  if (target === null) return
  for (const row of rows.value) editQuota(row.member, target)
}

function previewTopUp(row: QuotaRow) {
  if (row.mode === 'fallback' && greater(row.minimum, row.member.quota)) editQuota(row.member, row.minimum, true)
}

function saveBatch() {
  const decreases: QuotaRow[] = []
  const remaining: QuotaRow[] = []
  for (const row of changedRows.value) {
    if (row.shrinks) decreases.push(row)
    else remaining.push(row)
  }
  return saveQuotas([...decreases, ...remaining])
}

async function saveQuotas(queue: QuotaRow[]) {
  const current = usage.value
  if (!current || busy.value) return
  if (current.month !== schoolMonth()) {
    writeError.value = '账月已变化。请切换到本月并核对额度后重试。'
    return
  }
  if (!editable.value) return
  let revision = request
  const projectID = props.project.id
  let saved = 0
  saving.value = true
  writeError.value = ''
  try {
    for (const { member, draft, target, dirty, mode } of queue) {
      if (request !== revision || projectID !== props.project.id || !editable.value) break
      if (current.month !== schoolMonth()) {
        writeError.value = '账月已变化。请切换到本月并核对额度后重试。'
        break
      }
      const latest = usage.value
      const fresh = latest?.members.find(item => item.user_id === member.user_id)
      if (!latest || !fresh?.is_student || !draft || !dirty || target === null || mode === 'unknown') continue
      if (differentCredits(member.quota, fresh.quota)
        || differentCredits(member.teacher_quota_ceiling ?? null, fresh.teacher_quota_ceiling ?? null)) {
        draft.state = 'failed'
        draft.error = '该成员的额度或上限已变化，请核对后重试。'
        continue
      }
      if (quotaError(target, fresh, memberQuotaMinimum(fresh), latest, draft.topUp)) continue
      draft.state = 'saving'
      draft.error = ''
      try {
        await teacherAPI.updateMemberQuota(projectID, member.user_id, {
          monthly_credits: target, expected_monthly_credits: member.quota, month: current.month,
          expected_teacher_quota_ceiling: member.teacher_quota_ceiling ?? null,
          ...(draft.topUp ? { increase_only: true } : {}),
        })
      } catch (error) {
        if (request !== revision) return
        draft.state = 'failed'
        const outdated = draft.topUp && error instanceof APIError && error.serverMessage === 'member quota is already higher'
        draft.error = outdated ? '当前额度已提高，请核对最新的分配额度。' : accessError(error)
        if (error instanceof APIError && (error.status === 409 || error.code === 'VALIDATION_ERROR')) {
          const refreshed = loadUsage()
          revision = request
          await refreshed
        }
        continue
      }
      if (request !== revision) return
      draft.state = 'saved'
      saved += 1
      // A ceiling change can leave the actual allocation untouched. Use a fresh
      // server balance to validate the next row and display the committed result.
      const refreshed = loadUsage()
      revision = request
      await refreshed
    }
    if (request !== revision) return
    if (saved > 0) {
      toast.success(saved === 1 ? '学生额度上限已保存' : `已保存 ${saved} 位学生的额度上限`)
      emit('saved')
    }
  } finally {
    saving.value = false
  }
}

function closeDialog() {
  if (!saving.value) emit('close')
}

watch([() => props.project.id, quotaMonth], () => loadUsage(true), { immediate: true })
onBeforeUnmount(() => { request += 1 })
</script>

<template>
  <AppDialog
    :open="true"
    :title="`${project.name} · 学生额度`"
    description="查看项目积分分配和成员用量，在本月设置教师上限。"
    size="xwide"
    @update:open="!$event && closeDialog()"
  >
    <div class="quota-dialog">
      <div class="quota-toolbar">
        <label :for="`${fieldId}-month`">月份
          <input :id="`${fieldId}-month`" v-model="quotaMonth" type="month" :max="schoolMonth()" :disabled="saving">
        </label>
        <span class="muted">额度与用量以积分计</span>
      </div>
      <div class="quota-scroll" role="region" aria-label="项目额度和成员用量" tabindex="0">
        <p v-if="quotaMonth !== schoolMonth()" class="quota-notice" role="status">{{ quotaMonth < schoolMonth() ? '历史月份只读，不能调整额度。' : '仅可调整本月额度。' }}</p>
        <p v-else-if="project.status !== 'active' || organizationStatus === 'inactive'" class="quota-notice" role="status">{{ project.status !== 'active' ? '项目已停用' : '所属组织已停用' }}，额度仅供查看。</p>
        <p v-if="writeError" class="error" role="alert">{{ writeError }}</p>
        <div v-if="loadError" class="quota-load-error" role="alert">
          <p class="error">{{ loadError }}</p>
          <button type="button" class="button secondary" :disabled="busy" @click="loadUsage()">重新加载</button>
        </div>
        <LoadingRegion
          :initial-loading="loading && !usage"
          :refreshing="loading && Boolean(usage)"
          label="正在加载额度分配"
          variant="cards"
        >
          <div v-if="usage" class="quota-layout">
            <section class="quota-overview" :aria-labelledby="`${fieldId}-overview`">
              <h2 :id="`${fieldId}-overview`">项目额度总览</h2>
              <dl class="quota-summary" aria-label="项目额度汇总">
                <div><dt>项目月额度</dt><dd>{{ formatCredits(usage.quota) }}</dd></div>
                <div><dt>已分配</dt><dd>{{ formatCredits(usage.allocated) }}</dd></div>
                <div class="quota-available"><dt>可再分配</dt><dd>{{ formatCredits(usage.available) }}</dd></div>
                <div><dt>本月已消耗</dt><dd>{{ formatCredits(usage.charged) }}</dd></div>
                <div>
                  <dt>在途与待核</dt>
                  <dd class="quota-pending" :class="{ 'needs-review': usage.pending_review }">
                    <span>在途 {{ projectPending?.inFlight }} 积分</span>
                    <span>待核预留 {{ projectPending?.credits }} 积分</span>
                    <small v-if="projectPending?.calls">待核 {{ projectPending.calls }} 笔 · Token {{ projectPending.tokens }}</small>
                  </dd>
                </div>
              </dl>
              <details class="quota-allocation">
                <summary>成员分配占比</summary>
                <CreditDonut
                  v-if="greater(usage.allocated, '0') || usage.members.some(member => greater(member.quota, '0'))"
                  :segments="allocation"
                  :total="chartMilli(usage.quota)"
                  label="项目额度中已分配与可再分配的积分"
                  unit="积分"
                />
                <p v-else-if="!loading && !loadError" class="muted quota-empty">尚未分配</p>
              </details>
            </section>
            <section class="quota-members" :aria-labelledby="`${fieldId}-members`">
              <div class="quota-members-heading">
                <h2 :id="`${fieldId}-members`">成员用量</h2>
              </div>
              <form v-if="showBatch" class="quota-batch" @submit.prevent="fillBatch">
                <label :for="`${fieldId}-batch`">批量设置上限</label>
                <input
                  :id="`${fieldId}-batch`"
                  v-model="batchAmount"
                  inputmode="decimal"
                  :disabled="busy"
                  :aria-invalid="Boolean(batchError)"
                  :aria-describedby="batchError ? `${fieldId}-batch-error` : undefined"
                  @input="batchError = ''"
                >
                <button type="submit" class="button secondary" :disabled="busy">批量填入</button>
                <p v-if="batchError" :id="`${fieldId}-batch-error`" class="quota-feedback error" role="alert">{{ batchError }}</p>
              </form>
              <table v-if="rows.length" class="quota-table" role="table" :aria-labelledby="`${fieldId}-members`">
                <thead role="rowgroup">
                  <tr role="row">
                    <th role="columnheader" scope="col">成员</th>
                    <th role="columnheader" scope="col">已分配</th>
                    <th role="columnheader" scope="col">已用</th>
                    <th role="columnheader" scope="col">在途与待核</th>
                    <th role="columnheader" scope="col">剩余</th>
                    <th role="columnheader" scope="col">{{ quotaMonth === schoolMonth() ? '教师上限' : '调整' }}</th>
                  </tr>
                </thead>
                <tbody role="rowgroup">
                  <tr v-for="row in rows" :key="row.member.user_id" class="quota-member" role="row" :data-member-id="row.member.user_id">
                    <th scope="row" role="rowheader" class="quota-name">
                      {{ row.member.user_name }}
                      <small>{{ row.member.is_student ? '学生' : row.member.student_status === 'disabled' ? '学生已停用' : '历史成员' }}</small>
                    </th>
                    <td role="cell"><span class="quota-cell-label" aria-hidden="true">已分配</span>{{ formatCredits(row.member.quota) }}</td>
                    <td role="cell"><span class="quota-cell-label" aria-hidden="true">已用</span>{{ formatCredits(row.member.credits) }}</td>
                    <td role="cell">
                      <span class="quota-cell-label" aria-hidden="true">在途与待核</span>
                      <div class="quota-pending" :class="{ 'needs-review': row.member.pending_review }">
                        <span>在途 {{ row.pending.inFlight }} 积分</span>
                        <span>待核预留 {{ row.pending.credits }} 积分</span>
                        <small v-if="row.pending.calls">待核 {{ row.pending.calls }} 笔 · Token {{ row.pending.tokens }}</small>
                      </div>
                    </td>
                    <td role="cell">
                      <span class="quota-cell-label" aria-hidden="true">剩余</span>{{ formatCredits(row.member.available) }}
                      <small v-if="row.balance.label === '已超用'" class="quota-overused">已超用 {{ formatCredits(row.balance.amount) }}</small>
                    </td>
                    <td role="cell" class="quota-entry">
                      <span class="quota-cell-label" aria-hidden="true">{{ quotaMonth === schoolMonth() ? '教师上限' : '调整' }}</span>
                      <template v-if="editable && row.member.is_student && row.mode !== 'unknown'">
                        <p class="muted quota-cap">当前 {{ row.member.teacher_quota_ceiling == null ? '未设置' : formatCredits(row.member.teacher_quota_ceiling) }}
                          · {{ row.mode === 'cap' ? '导师负责分配' : '教师兜底分配' }}
                        </p>
                        <form class="quota-row-form" @submit.prevent="saveQuotas([row])">
                          <div class="quota-row-actions">
                            <input
                              :value="row.value"
                              inputmode="decimal"
                              :aria-label="`${row.member.user_name}本月教师上限`"
                              :aria-invalid="Boolean(row.validation)"
                              :aria-describedby="row.validation || row.draft?.error ? `${fieldId}-${row.member.user_id}-feedback` : undefined"
                              :disabled="busy"
                              @input="editQuota(row.member, ($event.target as HTMLInputElement).value)"
                            >
                            <button type="submit" class="button secondary quota-save-row" :disabled="busy || !row.dirty || Boolean(row.validation)">
                              {{ row.shrinks ? '确认收紧' : row.draft?.state === 'failed' ? '重试' : '保存' }}
                            </button>
                          </div>
                          <button v-if="row.mode === 'fallback' && greater(row.minimum, row.member.quota) && !row.draft?.topUp" type="button" class="button ghost quota-top-up" :disabled="busy" @click="previewTopUp(row)">补足已用</button>
                          <p v-if="row.shrinks && !row.validation" class="quota-preview">
                            实际分配将从 {{ formatCredits(row.member.quota) }} 收紧至 {{ formatCredits(row.target) }} 积分。
                          </p>
                          <p v-else-if="row.draft?.topUp && row.draft.state !== 'saved' && !row.validation" class="quota-preview">
                            补足预览 <strong>{{ formatCredits(row.member.quota) }} → {{ formatCredits(row.value) }} 积分</strong>
                          </p>
                          <div v-if="row.validation || row.draft?.error" :id="`${fieldId}-${row.member.user_id}-feedback`">
                            <p v-if="row.validation" class="quota-feedback error" role="alert">{{ row.validation }}</p>
                            <p v-else-if="row.draft?.error" class="quota-feedback error" role="alert">保存失败。{{ row.draft.error }}</p>
                          </div>
                          <p v-else-if="row.draft" class="quota-feedback" role="status">
                            {{ row.draft.state === 'saved' ? '已保存' : row.draft.state === 'saving' ? '正在保存…' : row.dirty ? '待保存' : '' }}
                          </p>
                        </form>
                      </template>
                      <span v-else class="muted">
                        <template v-if="row.mode === 'unknown' && editable && row.member.is_student">请重新读取导师指派</template>
                        <template v-else>
                          <template v-if="row.member.teacher_quota_ceiling != null">当前 {{ formatCredits(row.member.teacher_quota_ceiling) }} · </template>只读
                        </template>
                      </span>
                    </td>
                  </tr>
                </tbody>
              </table>
              <p v-else-if="!loading && !loadError" class="muted quota-empty">该项目暂无成员用量。</p>
            </section>
          </div>
        </LoadingRegion>
      </div>
      <footer class="quota-footer">
        <span v-if="editable && changedRows.length" class="muted">{{ changedRows.length }} 位学生的上限待保存</span>
        <div class="quota-footer-actions">
          <button type="button" class="button ghost" :disabled="saving" @click="closeDialog">关闭</button>
          <button v-if="showBatch && changedRows.length > 1" type="button" class="button primary quota-save-batch" :disabled="busy || !canSaveBatch" @click="saveBatch">{{ batchShrinks ? '批量确认收紧' : '批量保存' }}</button>
        </div>
      </footer>
    </div>
  </AppDialog>
</template>

<style scoped>
:global(.dialog-content:has(> .quota-dialog)) {
  display: flex;
  flex-direction: column;
  max-height: min(780px, calc(100vh - 30px));
  max-height: min(780px, calc(100dvh - 30px));
  overflow: hidden;
}
:global(.dialog-content:has(> .quota-dialog) > .dialog-title) { flex: none; overflow-wrap: anywhere; }
.quota-dialog { display: flex; flex-direction: column; min-width: 0; min-height: 0; }
.quota-toolbar, .quota-members-heading { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 16px; }
.quota-toolbar { flex: none; margin-bottom: 12px; font-size: 13px; }
.quota-toolbar label { display: flex; align-items: center; gap: 8px; }
.quota-toolbar input { width: 156px; min-width: 0; margin: 0; padding: 8px; }
.quota-scroll {
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
  overflow-x: hidden;
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-gutter: stable;
  padding: 4px;
  margin-inline: -4px;
}
.quota-layout { display: grid; grid-template-columns: minmax(0, 220px) minmax(0, 1fr); gap: 20px; align-items: start; }
.quota-layout h2 { font-size: 15px; margin: 0; }
.quota-overview, .quota-members { min-width: 0; }
.quota-overview { border-right: 1px solid var(--line); padding-right: 16px; }
.quota-summary { display: grid; gap: 10px; margin: 12px 0 16px; font-size: 13px; }
.quota-summary > div { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.1fr); gap: 6px; }
.quota-summary dt { color: var(--ink-soft); }
.quota-summary dd { margin: 0; text-align: right; font-weight: 650; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.quota-available dd { color: var(--primary-strong); }
.quota-allocation { border-top: 1px solid var(--line); padding-top: 12px; }
.quota-allocation summary { font-size: 13px; font-weight: 650; }
.quota-allocation :deep(.credit-chart) { grid-template-columns: minmax(0, 1fr); justify-items: center; gap: 8px; }
.quota-allocation :deep(.credit-donut) { width: min(100%, 172px); min-width: 0; height: 144px; }
.quota-allocation :deep(.credit-legend) { width: 100%; }
.quota-allocation :deep(.credit-legend li) { grid-template-columns: 10px minmax(0, 1fr) minmax(0, auto); }
.quota-allocation :deep(.credit-legend strong) { overflow-wrap: anywhere; }
.quota-allocation :deep(table.sr-only) { display: block; }

.quota-members-heading { margin-bottom: 10px; }
.quota-members-heading .muted { font-size: 12px; }
.quota-batch { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; margin-bottom: 12px; }
.quota-batch label { font-size: 13px; }
.quota-batch input { width: 112px; max-width: 100%; min-width: 0; }
.quota-batch input, .quota-row-actions input { margin: 0; padding: 7px 8px; font-size: 13px; }
.quota-batch .quota-feedback { flex-basis: 100%; }
.quota-table { width: 100%; table-layout: fixed; border-collapse: collapse; font-size: 13px; }
.quota-table th, .quota-table td { text-align: left; padding: 10px 6px; border-bottom: 1px solid var(--line); vertical-align: top; overflow-wrap: anywhere; }
.quota-table thead th { color: var(--ink-soft); background: var(--primary-soft); font-weight: 650; }
.quota-table thead th:first-child { width: 19%; }
.quota-table thead th:nth-child(4) { width: 17%; }
.quota-table thead th:last-child { width: 30%; }
.quota-table td { font-variant-numeric: tabular-nums; }
.quota-name small, .quota-overused { display: block; margin-top: 4px; font-weight: 500; }
.quota-name small { color: var(--ink-soft); }
.quota-overused { color: #a7354c; }
.quota-cell-label { display: none; }
.quota-pending { display: grid; gap: 3px; font-size: 12px; font-weight: 500; }
.quota-pending.needs-review { color: #795419; }
.quota-pending small { font-size: 11px; }
.quota-row-actions { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 6px; }
.quota-row-actions input { min-width: 0; }
.quota-cap { margin: 0 0 4px; font-size: 12px; }
.quota-row-actions button, .quota-top-up { padding: 7px 8px; }
.quota-top-up { margin-top: 4px; }
.quota-preview, .quota-feedback { margin: 4px 0 0; line-height: 1.5; font-size: 12px; overflow-wrap: anywhere; }
.quota-preview { color: var(--ink-soft); }
.quota-preview strong, .quota-preview small { display: block; }
.quota-preview strong { color: var(--ink); }
.quota-empty { padding: 16px 8px; margin: 0; text-align: center; font-size: 13px; }
.quota-notice { margin: 0 0 12px; padding: 8px 10px; background: #fff8e8; color: #795419; border-radius: 8px; font-size: 13px; }
.quota-load-error { margin-bottom: 12px; }
.quota-footer {
  position: sticky;
  bottom: 0;
  flex: none;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding-top: 12px;
  border-top: 1px solid var(--line);
  background: var(--surface-raised, #fff);
  font-size: 12px;
}
.quota-footer-actions { margin-left: auto; display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }

@media (max-width: 880px) {
  .quota-layout { grid-template-columns: minmax(0, 1fr); }
  .quota-overview { border-right: 0; border-bottom: 1px solid var(--line); padding: 0 0 12px; }
  .quota-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px 16px; }
  .quota-allocation :deep(.credit-chart) { grid-template-columns: minmax(0, 172px) minmax(0, 1fr); }
}
@media (max-width: 640px) {
  .quota-table, .quota-table tbody { display: block; }
  .quota-table thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
  .quota-table .quota-member {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px 12px;
    padding: 12px 0;
    border-bottom: 1px solid var(--line);
  }
  .quota-table .quota-member > * { padding: 0; border: 0; min-width: 0; }
  .quota-name, .quota-entry { grid-column: 1 / -1; }
  .quota-name small { display: inline; margin-left: 6px; }
  .quota-cell-label { display: block; color: var(--ink-soft); font-size: 12px; margin-bottom: 2px; }
  .quota-row-actions { grid-template-columns: minmax(0, 12em) auto; justify-content: start; }
  .quota-summary { grid-template-columns: minmax(0, 1fr); }
}
</style>
