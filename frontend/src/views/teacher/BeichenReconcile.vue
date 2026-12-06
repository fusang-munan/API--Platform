<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, useId, watch } from 'vue'
import { teacherAPI } from '../../api/teacher'
import { APIError, apiErrorMessage, request, sessionExpired } from '../../api/client'
import type { BeichenPendingSettlementStatus, BeichenReconcile, BeichenReconcileModel, BeichenReconcileSide, BeichenReconcileView, BeichenUsageRange, BeichenWebsiteSync } from '../../api/types'
import BeichenRecentReceipts, { archivedReasonLabel } from './BeichenRecentReceipts.vue'
import CompareBars from '../../components/CompareBars.vue'
import CreditDonut from '../../components/CreditDonut.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import { creditsToYuan, formatCredits, formatPercent, formatTokens, formatYuan, shiftDecimal } from '../../utils/credits'

type TokenSide = BeichenReconcileSide
type Margin = Pick<BeichenReconcile['totals']['money'], 'margin_available' | 'margin_yuan'>
type Channel = Pick<BeichenReconcileModel, 'credential_id' | 'label'>
const unmatchedLabels = {
  conflict: '冲突',
  local_call: '已定位校内调用',
  identity_incomplete: '身份线索存在，条件不齐',
  candidate: '可排查，证据不足',
  missing_evidence: '缺字段或无校内证据',
}
type Category = keyof typeof unmatchedLabels
type UnmatchedRow = BeichenReconcile['unmatched_upstream'][number] & {
  category?: Category; reason_codes?: string[]; actual_cost?: string | null; time_offset_seconds?: string | null
}
type SchoolProbeExpenses = { rows: number; known_actual_cost: string | null; unknown_cost_rows: number }
type SettlementStatus = Omit<BeichenPendingSettlementStatus, 'state'> & {
  state: BeichenPendingSettlementStatus['state'] | 'unavailable'; awaiting_enrollment_calls?: number
}
type ReconcileView = BeichenReconcileView & { school_probe_expenses?: SchoolProbeExpenses | null }
type Breakdown = {
  day: string; credential_id: string; website_key_id: number; reason: string
  rows: number; known_tokens: string | null; known_actual_cost: string | null; unknown_cost_rows: number
  earliest_offset_seconds?: string | null; latest_offset_seconds?: string | null
}
type ReconcilePage = Omit<BeichenReconcile, 'comparable_only' | 'pending_settlement' | 'unmatched_upstream'> & ReconcileView & {
  comparable_only: ReconcileView | null; pending_settlement?: SettlementStatus; unmatched_upstream: UnmatchedRow[]
  unmatched_category?: Category | ''; unmatched_category_counts?: Partial<Record<Category, number>> | null
  unmatched_filtered_total?: number; unmatched_breakdown?: Breakdown[]
}

const props = defineProps<{ providerId: string; websiteSync?: BeichenWebsiteSync | null; websiteSyncLoading?: boolean }>()
const emit = defineEmits<{ refreshOverview: [] }>()
const titleId = useId()
const range = ref<BeichenUsageRange>('all')
const ranges: Array<{ value: BeichenUsageRange; label: string }> = [
  { value: 'day', label: '当天' }, { value: 'month', label: '本月' }, { value: 'all', label: '总计' },
]
const metric = ref<'tokens' | 'money'>('tokens')
const modelDetailsOpen = ref(true)
const report = shallowRef<ReconcileView & Pick<ReconcilePage, 'start' | 'end' | 'comparable_only' | 'pending_settlement'>>()
const strict = ref(false)
const data = computed(() => strict.value ? report.value?.comparable_only : report.value)
const coverage = computed(() => data.value?.coverage ?? report.value?.coverage)
const settlement = computed(() => report.value?.pending_settlement)
const probeExpenses = computed(() => data.value?.school_probe_expenses)
const settlementAlert = computed(() => {
  const current = settlement.value
  return Boolean(current && (current.state !== 'running' || current.overdue_calls || current.terminal_policy_paused))
})
const settlementLabels: Record<SettlementStatus['state'], string> = {
  running: '后台运行中', retrying: '后台正在重试', paused: '校内自动收口已暂停',
  stale: '未收到近期扫描状态', failed: '最近一轮扫描失败，后台会再试', configuration_error: '证据等待期限配置无效',
  unavailable: '自动收口状态暂不可读',
}
const receiptView = ref(0)
const unmatchedRows = ref<UnmatchedRow[]>([])
const unmatchedTotal = ref(0)
const unmatchedFilteredTotal = ref(0)
const unmatchedCategory = ref<Category | ''>('')
const unmatchedCounts = shallowRef<ReconcilePage['unmatched_category_counts']>()
const unmatchedBreakdown = shallowRef<Breakdown[]>([])
const unmatchedNextCursor = ref<string | null>(null)
const unmatchedPage = ref(1)
const unmatchedPageSize = 50
let unmatchedCursors: string[] = []
const unmatchedLoading = ref(false)
const unmatchedFailure = ref<{ cursor: string; page: number; message: string; restart?: boolean } | null>(null)
let unmatchedRequest: AbortController | undefined
const currencyMismatch = computed(() => {
  const side = data.value?.totals.upstream
  return !!side && (!!side.mixed_units || (side.unit != null && side.unit !== 'CNY'))
})
const moneyUnit = computed(() => currencyMismatch.value ? '元（校内积分折算）' : '元（北辰余额单位）')
const marginAvailable = computed(() => {
  const totals = data.value?.totals
  return Boolean(totals?.money.margin_available && totals.money.margin_yuan != null && !currencyMismatch.value)
})
const chartMetric = computed(() => currencyMismatch.value ? 'tokens' : metric.value)
const loading = ref(true)
const error = ref('')
const models = computed(() => data.value?.models ?? [])
const keys = computed(() => data.value?.keys ?? [])
const empty = computed(() => !models.value.length && !keys.value.length && unmatchedTotal.value === 0
  && !unmatchedLoading.value && !unmatchedFailure.value)
const palette = ['#0071e3', '#168473', '#b77916', '#b44d76', '#7657b7', '#427886', '#646f80']
const matchLabels: Record<BeichenReconcileModel['match_status'], string> = {
  matched: '两边均有记录', local_only: '仅本地有记录', upstream_only: '仅北辰有记录',
}
const completenessLabels: Record<TokenSide['completeness'], string> = {
  complete: 'Token 回报完整', partial: 'Token 部分回报', missing: 'Token 待核',
}
const coverageLabels: Record<NonNullable<BeichenReconcile['coverage']['coverage_kind']>, string> = {
  full: '同步完整', partial: '部分同步', none: '暂无已同步账日',
}
const exclusionLabels: Record<string, string> = {
  open_day: '账日尚未结束', incomplete_sync: '渠道未同步完整', stale: '账单已陈旧',
  missing_cost: '缺少实扣金额', incompatible_unit: '金额单位不可比',
}
const rejectionLabels: Record<string, string> = {
  invalid_actual_cost: '实扣金额格式无效',
  conflicting_cache_creation: '缓存写入计数冲突',
  invalid_row_json: '流水结构无效',
}
const period = computed(() => {
  if (!report.value) return ''
  const end = beijingDate(report.value.end, true)
  const start = report.value.start ? `${beijingDate(report.value.start)} 起` : '全部已记录数据'
  return `${start} · 截至 ${end}（北京时间，截止时刻不含在内）`
})
const localSegments = computed(() => models.value.map((row, index) => ({
  name: modelLabel(row), value: row.local.tokens, color: palette[index % palette.length], displayValue: formatPercent(row.local_share),
})))
const upstreamSegments = computed(() => models.value.map((row, index) => ({
  name: modelLabel(row), value: row.upstream.tokens, color: palette[index % palette.length], displayValue: formatPercent(row.upstream_share),
})))
const bars = computed(() => ({
  categories: models.value.map(modelLabel),
  left: models.value.map(row => chartMetric.value === 'tokens' ? reportedTokens(row.local) : chartNumber(row.student_yuan)),
  right: models.value.map(row => chartMetric.value === 'tokens' ? reportedTokens(row.upstream) : chartNumber(row.actual_yuan)),
}))
const yuan = (value: string | number | null | undefined) => formatYuan(value, 6)
let summaryRequest: AbortController | undefined

function channelLabel(row: Channel) {
  return row.label || `渠道 ${row.credential_id.slice(0, 8)}`
}

function modelLabel(row: BeichenReconcileModel) {
  return `${row.model} · ${channelLabel(row)}`
}

function reportedTokens(side: TokenSide) {
  return side.completeness === 'missing' ? null : side.tokens
}

function displayCurrency(unit: string | null) {
  return unit == null ? '北辰余额单位' : unit === 'unknown' ? '币种未知' : unit
}

function originalAmounts(amounts: NonNullable<TokenSide['amounts_by_unit']>) {
  return amounts.map(row => (row.actual_cost ?? '—') + ' ' + displayCurrency(row.unit)).join(' / ')
}

function actualAmount(side: TokenSide, legacy: string | null) {
  if (side.mixed_units) {
    return originalAmounts(side.amounts_by_unit ?? []) || '多种单位'
  }
  if (side.unit == null) return yuan(legacy)
  if (side.actual_cost == null) return '—'
  return side.actual_cost + ' ' + displayCurrency(side.unit)
}

function localLinkLabel(row: UnmatchedRow) {
  if (row.local_source === 'unique_claim') {
    const states: Record<string, string> = { pending_review: '本地待核', charged: '已扣款但未通过严格关联' }
    return `唯一认领 · ${states[row.local_status ?? ''] ?? (row.local_status ?? '状态未知')}`
  }
  if (row.local_source === 'receipt_without_unique_claim') return '有回执 · 未唯一认领'
  return '未确认本地关联'
}

function windowOffset(value: string) {
  return value.startsWith('-') ? '早 ' + value.slice(1) + ' 秒' : '晚 ' + value + ' 秒'
}

function sourceLabel(side: TokenSide) {
  const labels: Record<string, string> = { key_usage: 'Key 公开用量', website_receipts: '网页流水', usage: '北辰日账', export: '明细导入', csv: '用量导入' }
  const sources = side.source?.split(',').map(source => labels[source] ?? source).join('、')
  return [sources, side.stale ? '已陈旧' : null].filter(Boolean).join(' · ')
}

function schoolAbsorbed(value: string | null | undefined) {
  if (value == null) return '未统计'
  const amount = shiftDecimal(value, -2)
  return amount === '0' ? '未触顶' : amount
}

function trialCredits(row: BeichenReconcileModel) {
  if (row.trial_credits != null) return `${formatCredits(row.trial_credits)} 积分`
  if (row.trial_unpriced_calls) return `无法定价 ${row.trial_unpriced_calls} 笔`
  return '—'
}

function beijingDate(value: string, includeTime = false, includeSeconds = false) {
  const date = new Date(value)
  return Number.isFinite(date.getTime())
    ? new Intl.DateTimeFormat('sv-SE', {
      timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit',
      ...(includeTime ? { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' } : {}),
      ...(includeSeconds ? { second: '2-digit' } : {}),
    }).format(date)
    : '—'
}

function evidenceWindow(seconds: number) {
  if (seconds % 3600 === 0) return `${formatTokens(seconds / 3600)} 小时`
  if (seconds % 60 === 0) return `${formatTokens(seconds / 60)} 分钟`
  return `${seconds} 秒`
}

function chartNumber(value: string | null | undefined) {
  if (value == null || value.trim() === '') return null
  const number = Number(value)
  return Number.isFinite(number) ? number : null
}

function marginClass(line: Margin) {
  const number = line.margin_available ? chartNumber(line.margin_yuan) : null
  return number != null && number > 0 ? 'positive' : number != null && number < 0 ? 'negative' : ''
}

function margin(line: Margin) {
  if (!line.margin_available || line.margin_yuan == null) return '不可比'
  return `${(chartNumber(line.margin_yuan) ?? 0) > 0 ? '+' : ''}${yuan(line.margin_yuan)}`
}

function clearUnmatched() {
  unmatchedRequest?.abort()
  unmatchedCursors = []
  unmatchedRows.value = []
  unmatchedTotal.value = 0
  unmatchedFilteredTotal.value = 0
  unmatchedCounts.value = undefined
  unmatchedBreakdown.value = []
  unmatchedNextCursor.value = null
  unmatchedPage.value = 1
  unmatchedLoading.value = false
  unmatchedFailure.value = null
}

function clearUnmatchedAccess(message: string) {
  if (loading.value) {
    summaryRequest?.abort()
    loading.value = false
    error.value = message
  }
  if (report.value?.pending_settlement) report.value = { ...report.value, pending_settlement: undefined }
  clearUnmatched()
  unmatchedCategory.value = ''
  unmatchedFailure.value = { cursor: '', page: 1, message }
}

function accessDenied(error: unknown) {
  return sessionExpired(error) || (error instanceof APIError && (error.status === 403 || error.code === 'SESSION_CHANGED'))
}

function applyReconciliationPage(result: ReconcilePage, cursor: string, page: number) {
  const { start, end, coverage, totals, models, keys, comparable_only, pending_settlement, school_probe_expenses } = result
  report.value = { start, end, coverage, totals, models, keys, comparable_only, pending_settlement, school_probe_expenses }
  unmatchedRows.value = result.unmatched_upstream
  unmatchedTotal.value = result.unmatched_total
  unmatchedFilteredTotal.value = result.unmatched_filtered_total ?? result.unmatched_total
  unmatchedCounts.value = result.unmatched_category_counts
  unmatchedBreakdown.value = result.unmatched_breakdown ?? []
  unmatchedNextCursor.value = result.unmatched_next_cursor
  if (unmatchedCategory.value && result.unmatched_category !== unmatchedCategory.value) {
    unmatchedCategory.value = ''
    unmatchedCursors = []
    cursor = ''
    page = 1
  }
  unmatchedCursors[page - 1] = cursor
  unmatchedPage.value = page
  unmatchedFailure.value = null
}

function requestReconciliation(cursor: string, signal: AbortSignal): Promise<ReconcilePage> {
  const scope = strict.value ? 'comparable' : 'observed'
  if (unmatchedCategory.value) {
    const query = new URLSearchParams({ range: range.value, unmatched_scope: scope, unmatched_category: unmatchedCategory.value })
    if (cursor) query.set('unmatched_cursor', cursor)
    return request<ReconcilePage>(`/api/v1/teacher/providers/${encodeURIComponent(props.providerId)}/beichen/reconciliation?${query}`, { signal })
  }
  return teacherAPI.beichenReconciliation(props.providerId, range.value, {
    unmatchedScope: scope, ...(cursor ? { unmatchedCursor: cursor } : {}), signal,
  })
}

async function load() {
  summaryRequest?.abort()
  clearUnmatched()
  const controller = new AbortController()
  summaryRequest = controller
  loading.value = true
  error.value = ''
  report.value = undefined
  try {
    const result = await requestReconciliation('', controller.signal)
    if (controller.signal.aborted) return
    applyReconciliationPage(result, '', 1)
  } catch (e) {
    if (!controller.signal.aborted) {
      if (accessDenied(e)) receiptView.value++
      error.value = apiErrorMessage(e, '北辰对账读取失败，请重试。')
    }
  } finally {
    if (!controller.signal.aborted) loading.value = false
  }
}

async function loadUnmatched(cursor: string, targetPage: number) {
  unmatchedRequest?.abort()
  const controller = new AbortController()
  unmatchedRequest = controller
  unmatchedLoading.value = true
  unmatchedFailure.value = null
  try {
    const result = await requestReconciliation(cursor, controller.signal)
    if (!controller.signal.aborted) applyReconciliationPage(result, cursor, targetPage)
  } catch (e) {
    if (controller.signal.aborted) return
    const message = apiErrorMessage(e, '北辰未关联流水读取失败，请重试。')
    if (accessDenied(e)) {
      clearUnmatchedAccess(message)
      receiptView.value++
    } else if (cursor && e instanceof APIError && e.status === 400 && e.code === 'VALIDATION_ERROR') {
      unmatchedFailure.value = { cursor: '', page: 1, message: '分页位置已失效。请重新读取当前范围。', restart: true }
    } else unmatchedFailure.value = { cursor, page: targetPage, message }
  } finally {
    if (!controller.signal.aborted) unmatchedLoading.value = false
  }
}

function selectStrict(value: boolean) {
  if (strict.value === value) return
  strict.value = value
  clearUnmatched()
  if (report.value) void loadUnmatched('', 1)
  else void load()
}

function selectCategory(event: Event) {
  unmatchedCategory.value = (event.target as HTMLSelectElement).value as Category | ''
  unmatchedCursors = []
  unmatchedRows.value = []
  unmatchedBreakdown.value = []
  unmatchedNextCursor.value = null
  unmatchedPage.value = 1
  void loadUnmatched('', 1)
}

function nextUnmatchedPage() {
  const next = unmatchedNextCursor.value
  if (!next || unmatchedLoading.value) return
  void loadUnmatched(next, unmatchedPage.value + 1)
}

function previousUnmatchedPage() {
  if (unmatchedPage.value <= 1 || unmatchedLoading.value) return
  const page = unmatchedPage.value - 1
  const cursor = unmatchedCursors[page - 1]
  if (cursor !== undefined) void loadUnmatched(cursor, page)
}

function retryUnmatchedPage() {
  const failed = unmatchedFailure.value
  if (!failed) return
  if (failed.restart) void load()
  else void loadUnmatched(failed.cursor, failed.page)
}

watch([() => props.providerId, range], () => { void load() }, { immediate: true })
onBeforeUnmount(() => { summaryRequest?.abort(); unmatchedRequest?.abort() })
</script>

<template>
  <section class="beichen-stack reconcile" :aria-labelledby="titleId">
    <header class="beichen-toolbar reconcile-header">
      <h2 :id="titleId">北辰对账</h2>
      <button type="button" class="button secondary" :disabled="loading" @click="load">{{ loading ? '读取中…' : error ? '重试' : '刷新对账' }}</button>
    </header>

    <p v-if="error" class="reconcile-error" role="alert">{{ error }}</p>
    <LoadingRegion :initial-loading="loading" variant="cards" label="正在读取北辰对账" :rows="2">
      <div v-if="report && coverage" class="beichen-stack reconcile-body">
        <section class="beichen-card reconcile-verdict" aria-label="对账结论">
          <p class="beichen-note">
            {{ ranges.find(item => item.value === range)?.label }} · {{ strict ? '仅完整可比账日' : '全部已观察' }} ·
            <template v-if="coverage.days_expected">渠道账日已同步 {{ formatTokens(coverage.days_present) }} / {{ formatTokens(coverage.days_expected) }}</template>
            <template v-else>暂无应同步账日</template>
          </p>
          <p v-if="strict && !data" class="coverage-warning" role="status">当前范围无完整可比账日，金额差额不可比。</p>
          <p v-else-if="empty" role="status">当前范围暂无对账记录。</p>
          <p v-else-if="data && marginAvailable">
            金额差额 <strong :class="marginClass(data.totals.money)">{{ margin(data.totals.money) }}</strong> 元
          </p>
          <p v-else class="coverage-warning">金额不可比。</p>
          <p v-if="coverage.rejected_rows" class="coverage-warning">已隔离 {{ formatTokens(coverage.rejected_rows) }} 条异常流水。</p>
        </section>
        <p v-if="settlement" class="settlement-status" :class="{ 'coverage-warning': settlementAlert }"
          :role="settlementAlert ? 'alert' : 'status'" aria-label="自动结算状态">
          <strong>自动结算</strong>
          <span v-if="settlement.state === 'retrying' && settlement.retrying_calls">后台将重试 {{ formatTokens(settlement.retrying_calls) }} 笔</span>
          <span v-else>{{ settlementLabels[settlement.state] }}</span>
          <span v-if="settlement.state !== 'unavailable'">{{ settlement.pending_calls ? `校内待结算 ${formatTokens(settlement.pending_calls)} 笔` : '当前无校内待结算调用' }}</span>
          <span v-if="settlement.awaiting_enrollment_calls">等待加入后台队列 {{ formatTokens(settlement.awaiting_enrollment_calls) }} 笔</span>
          <span v-if="settlement.overdue_calls">到期未结 {{ formatTokens(settlement.overdue_calls) }} 笔</span>
          <span v-if="settlement.state !== 'retrying' && settlement.retrying_calls">待重试 {{ formatTokens(settlement.retrying_calls) }} 笔</span>
          <span v-if="settlement.terminal_policy_paused">缺终态收口已暂停</span>
        </p>
        <p class="settlement-status" aria-label="北辰流水待对账">
          <strong>北辰流水待对账</strong>
          <span v-if="unmatchedLoading">读取中…</span>
          <span v-else-if="!unmatchedFailure || unmatchedRows.length">{{ formatTokens(unmatchedTotal) }} 笔（所选账日）</span>
          <span v-else>当前列表暂不可读</span>
        </p>
        <p v-if="probeExpenses" class="settlement-status" aria-label="学校探活费用">
          <strong>学校探活费用</strong>
          <span>已核实归属 {{ formatTokens(probeExpenses.rows) }} 笔</span>
          <span v-if="probeExpenses.known_actual_cost != null">已知实扣 {{ probeExpenses.known_actual_cost }} 余额单位</span>
          <span v-if="probeExpenses.unknown_cost_rows">实扣未知 {{ formatTokens(probeExpenses.unknown_cost_rows) }} 笔</span>
        </p>
        <p v-else-if="data?.school_probe_expenses === null" class="beichen-note">学校探活费用暂不可读。</p>
      </div>
    </LoadingRegion>

    <details class="reconcile-disclosure">
      <summary>账日范围与覆盖</summary>
      <section class="coverage-card" aria-label="范围与覆盖">
          <div class="beichen-toolbar">
            <div class="range-switch" role="group" aria-label="对账时间范围">
              <button v-for="item in ranges" :key="item.value" type="button" :aria-pressed="range === item.value" @click="range = item.value">{{ item.label }}</button>
            </div>
            <div class="range-switch" role="group" aria-label="账日口径">
              <button type="button" :aria-pressed="!strict" @click="selectStrict(false)">全部已观察</button>
              <button type="button" :aria-pressed="strict" @click="selectStrict(true)">仅完整可比账日</button>
            </div>
          </div>
          <template v-if="report && coverage">
          <p class="beichen-note">{{ period }}。
            <template v-if="strict">纳入已结束、账单齐全且金额可比的账日。</template>
          </p>

          <dl class="coverage-days">
            <div>
              <dt>渠道账日 <span v-if="coverage.coverage_kind" class="status-pill" :class="coverage.coverage_kind === 'full' ? 'confirmed' : 'pending'">{{ coverageLabels[coverage.coverage_kind] }}</span></dt>
              <dd>{{ formatTokens(coverage.days_present) }} / {{ formatTokens(coverage.days_expected) }} <small>已同步 / 应同步，每渠道每天计一次</small></dd>
            </div>
            <div>
              <dt>渠道均已同步的日期</dt>
              <dd>{{ formatTokens(coverage.covered_dates?.length ?? coverage.comparable_days) }} 天</dd>
            </div>
          </dl>
          <div class="coverage-notes">
            <p v-if="coverage.missing_days?.length" class="coverage-warning">待同步日期 {{ coverage.missing_days.join('、') }}</p>
            <p v-if="coverage.covered_dates?.length">渠道均已同步的日期 {{ coverage.covered_dates.join('、') }}</p>
            <p v-if="strict && data && report.coverage.eligible_dates?.length">
              纳入严格汇总的账日（{{ report.coverage.eligible_dates.length }} 天）{{ report.coverage.eligible_dates.join('、') }}
            </p>
            <div v-if="report.coverage.excluded_days?.length" class="coverage-dates">
              <p>未纳入严格汇总的账日（{{ report.coverage.excluded_days.length }} 天）</p>
              <ul><li v-for="day in report.coverage.excluded_days" :key="day.date">{{ day.date }} · {{ day.reasons.map(reason => exclusionLabels[reason] ?? '待核实').join('、') }}</li></ul>
            </div>
          </div>
          <p v-if="coverage.key_usage_days" class="beichen-note">
            Key 公开用量覆盖 {{ coverage.key_usage_days }} 个渠道账日，模型明细已核对 {{ coverage.key_usage_model_days ?? 0 }} / {{ coverage.key_usage_days }}（{{ formatPercent(String((coverage.key_usage_model_days ?? 0) / coverage.key_usage_days)) }}）。
            <template v-if="coverage.stale_key_usage_days">{{ coverage.stale_key_usage_days }} 个渠道账日保留上次数据（已陈旧）。</template>
          </p>
          <p v-if="coverage.rejected_rows" class="coverage-warning">
            异常流水隔离原因 {{ [...new Set(coverage.rejection_reasons?.map(reason => rejectionLabels[reason] ?? '其他格式异常'))].join('、') || '未知' }}
          </p>
          <div v-if="data" class="coverage-facts">
            <span>所选账日校内待结算 {{ formatTokens(coverage.pending_calls) }} 笔</span>
            <span>可逐笔关联 {{ formatTokens(coverage.verified_matched_calls) }} 笔，其中本地 Token 四项完整 {{ formatTokens(coverage.verified_matched_complete_token_calls) }} 笔</span>
            <span :class="{ 'coverage-warning': data.totals.local.charged_tokens_missing_calls > 0 }">已扣款但 Token 不完整 {{ formatTokens(data.totals.local.charged_tokens_missing_calls) }} 笔</span>
            <span :class="{ 'coverage-warning': coverage.unpriced_calls > 0 }">无报价调用 {{ formatTokens(coverage.unpriced_calls) }} 笔</span>
          </div>
          <div v-if="settlement" class="coverage-facts beichen-note">
            <span v-if="settlement.window_seconds && settlement.state !== 'paused' && settlement.state !== 'configuration_error'">
              证据等待期 {{ evidenceWindow(settlement.window_seconds) }}
            </span>
            <span v-if="settlement.state === 'retrying' && settlement.next_retry_at">
              最早重试 <time :datetime="settlement.next_retry_at">{{ beijingDate(settlement.next_retry_at, true) }}</time>（北京时间）
            </span>
            <span v-if="settlement.last_scan_at">
              后台最近更新 <time :datetime="settlement.last_scan_at">{{ beijingDate(settlement.last_scan_at, true) }}</time>（北京时间）
            </span>
          </div>
          </template>
      </section>
    </details>

    <div v-if="report && coverage" class="beichen-stack reconcile-body">
        <details v-if="data" class="reconcile-disclosure" open>
          <summary>金额与 Token 明细</summary>
          <section class="reconcile-summary" aria-label="两侧 Token 与笔数">
            <div class="beichen-section-head">
              <h3>两侧 Token 与笔数</h3>
              <p class="beichen-note">两侧各自汇总。即使账日完整，汇总 Token 也不能直接相减。</p>
            </div>
            <div class="beichen-summary reconcile-token-kpis">
              <div class="beichen-stat" data-kpi="local-tokens">
                <span>学校网关</span>
                <div class="token-value"><strong>{{ formatTokens(data.totals.local.requests === 0 ? 0 : reportedTokens(data.totals.local)) }}</strong><small>{{ data.totals.local.completeness === 'partial' ? '已知 Token 小计' : 'Token' }}</small></div>
                <small>已记录 {{ formatTokens(data.totals.local.requests) }} 笔<template v-if="data.totals.local.requests"> · {{ completenessLabels[data.totals.local.completeness] }}</template></small>
                <small v-if="data.totals.local.tokens_missing > 0">已计入本地总量、待归类 {{ formatTokens(data.totals.local.tokens_missing) }} Token。</small>
              </div>
              <div class="beichen-stat" data-kpi="upstream-tokens">
                <span>北辰账单</span>
                <div class="token-value"><strong>{{ formatTokens(reportedTokens(data.totals.upstream)) }}</strong><small>{{ data.totals.upstream.completeness === 'partial' ? '已知 Token 小计' : 'Token' }}</small></div>
                <small>已观察 {{ formatTokens(data.totals.upstream.requests) }} 笔 · {{ completenessLabels[data.totals.upstream.completeness] }}</small>
                <small v-if="sourceLabel(data.totals.upstream)">{{ sourceLabel(data.totals.upstream) }}</small>
              </div>
            </div>
          </section>

          <section class="reconcile-summary" aria-label="金额与可比状态">
            <h3>金额与可比状态</h3>
            <div class="beichen-summary reconcile-money-kpis">
              <div class="beichen-stat" data-kpi="student-yuan">
                <span>学生已扣</span><strong>{{ yuan(data.totals.money.student_yuan) }}</strong>
                <small v-if="data.totals.local.credits != null">{{ formatCredits(data.totals.local.credits, 6) }} 积分 ÷ 100 = {{ creditsToYuan(data.totals.local.credits, 6) }} {{ moneyUnit }}</small>
                <small v-else>已扣积分 ÷ 100</small>
              </div>
              <div class="beichen-stat" data-kpi="actual-yuan" :data-source="data.totals.upstream.source">
                <span>北辰实扣</span><strong>{{ actualAmount(data.totals.upstream, data.totals.money.actual_yuan) }}</strong>
                <small v-if="sourceLabel(data.totals.upstream)">{{ sourceLabel(data.totals.upstream) }}</small>
                <small v-if="data.totals.upstream.mixed_units">见渠道明细。</small>
              </div>
              <div class="beichen-stat" data-kpi="margin-yuan">
                <span>金额差额</span>
                <strong :class="marginAvailable ? marginClass(data.totals.money) : 'coverage-warning'">{{ marginAvailable ? margin(data.totals.money) : '差额不可比' }}</strong>
                <small v-if="marginAvailable">学生已扣折合金额 − 北辰实扣</small>
                <small v-else-if="currencyMismatch">北辰实扣保留原单位。</small>
                <small v-else-if="coverage.missing_days?.length">部分账日尚未同步。</small>
                <small v-else-if="data.totals.upstream.stale">账单仍在使用上次同步的数据。</small>
                <small v-else>缺少用于比较的实扣金额或账单覆盖。</small>
              </div>
            </div>
            <p class="beichen-note">基础成本 {{ yuan(data.totals.money.base_yuan) }} {{ moneyUnit }}<template v-if="marginAvailable && data.totals.money.margin_rate != null"> · 差额率 {{ formatPercent(data.totals.money.margin_rate) }}</template>。学校承担含超过学生额度上限的部分和关账后核实的成本。</p>
            <p v-if="coverage.multiplier_mixed" class="coverage-warning">当前范围包含不同学校扣费倍率，不能统一按 1.10 倍推算差额。</p>
          </section>
        </details>

        <details v-if="data && (models.length || keys.length)" class="reconcile-disclosure model-reconciliation"
          :open="modelDetailsOpen" @toggle="modelDetailsOpen = ($event.currentTarget as HTMLDetailsElement).open">
        <summary>模型与渠道明细</summary>
        <template v-if="models.length">
          <div v-if="modelDetailsOpen" class="compare-grid reconcile-donuts">
            <section class="compare-card">
              <h3>本地 Token 模型占比</h3>
              <CreditDonut v-if="data.totals.local.tokens > 0" :segments="localSegments" :total="data.totals.local.tokens" label="本地 Token 模型占比" unit="Token" />
              <p v-else class="beichen-empty">当前范围没有本地 Token 记录。</p>
            </section>
            <section class="compare-card">
              <h3>北辰 Token 模型占比</h3>
              <CreditDonut v-if="data.totals.upstream.tokens > 0" :segments="upstreamSegments" :total="data.totals.upstream.tokens" label="北辰 Token 模型占比" unit="Token" />
              <p v-else class="beichen-empty">当前范围没有北辰 Token 记录。</p>
            </section>
          </div>

          <section class="beichen-card compare-section">
            <div class="beichen-section-head">
              <h3>按模型查看</h3>
              <div class="range-switch" role="group" aria-label="对账图表指标">
                <button type="button" :aria-pressed="chartMetric === 'tokens'" @click="metric = 'tokens'">各侧 Token</button>
                <button type="button" :aria-pressed="chartMetric === 'money'" :disabled="currencyMismatch" @click="metric = 'money'">金额对比</button>
              </div>
            </div>
            <CompareBars v-if="modelDetailsOpen" :categories="bars.categories" :left="bars.left" :right="bars.right" :left-label="chartMetric === 'tokens' ? '本地 Token' : '学生已扣'" :right-label="chartMetric === 'tokens' ? '北辰 Token' : '北辰实扣'" :value-formatter="chartMetric === 'tokens' ? formatTokens : yuan" :unit="chartMetric === 'tokens' ? 'Token' : moneyUnit" />
          </section>

          <section class="beichen-card reconcile-detail">
            <h3>模型对账明细</h3>
            <p class="beichen-note">每行对应一条渠道的上游模型。两侧占比按各自已回报的 Token 总量计算。<template v-if="currencyMismatch">北辰金额显示原单位。</template><template v-else>金额单位为{{ moneyUnit }}。</template></p>
            <div class="reconcile-table-wrap">
              <table class="beichen-table reconcile-table model-details">
                <caption class="sr-only">模型对账明细，金额单位为{{ moneyUnit }}</caption>
                <thead><tr>
                  <th scope="col">模型</th>
                  <th scope="col" class="numeric-cell">本地 Token</th>
                  <th scope="col" class="numeric-cell">北辰 Token</th>
                  <th scope="col" class="numeric-cell">本地占比</th>
                  <th scope="col" class="numeric-cell">北辰占比</th>
                  <th scope="col" class="numeric-cell">学生已扣</th>
                  <th scope="col" class="numeric-cell">历史试算</th>
                  <th scope="col" class="numeric-cell">北辰实扣</th>
                  <th scope="col" class="numeric-cell">学校承担</th>
                  <th scope="col" class="numeric-cell">金额差额</th>
                  <th scope="col">记录情况</th>
                </tr></thead>
                <tbody>
                  <tr v-for="row in models" :key="`${row.credential_id}:${row.model}`" :class="{ 'unmatched-row': row.match_status !== 'matched' }">
                    <th scope="row">
                      {{ row.model }}<small class="beichen-note model-channel">{{ channelLabel(row) }}</small>
                      <small v-if="row.upstream.website_key_ids?.length" class="beichen-note model-channel">
                        官网 Key {{ row.upstream.website_key_ids.join('、') }}
                      </small>
                    </th>
                    <td class="numeric-cell" data-label="本地 Token">{{ formatTokens(reportedTokens(row.local)) }}</td>
                    <td class="numeric-cell" data-label="北辰 Token">{{ formatTokens(reportedTokens(row.upstream)) }}</td>
                    <td class="numeric-cell" data-label="本地占比">{{ formatPercent(reportedTokens(row.local) == null ? null : row.local_share) }}</td>
                    <td class="numeric-cell" data-label="北辰占比">{{ formatPercent(reportedTokens(row.upstream) == null ? null : row.upstream_share) }}</td>
                    <td class="numeric-cell" data-label="学生已扣">{{ yuan(row.student_yuan) }}</td>
                    <td class="numeric-cell" data-label="历史试算">{{ trialCredits(row) }}</td>
                    <td class="numeric-cell" data-label="北辰实扣">{{ actualAmount(row.upstream, row.actual_yuan) }}</td>
                    <td class="numeric-cell" data-label="学校承担">{{ schoolAbsorbed(row.school_absorbed_credits) }}</td>
                    <td class="numeric-cell" :class="marginClass(row)" data-label="金额差额">{{ margin(row) }}</td>
                    <td data-label="记录情况">
                      <div class="reconcile-row-status">
                        <span class="status-pill" :class="row.match_status === 'matched' ? 'confirmed' : row.match_status">{{ matchLabels[row.match_status] }}</span>
                        <small v-if="row.completeness" class="beichen-note">{{ completenessLabels[row.completeness] }}</small>
                        <small v-if="row.upstream.source" class="beichen-note">{{ sourceLabel(row.upstream) }}</small>
                        <small v-if="row.local.charged_tokens_missing_calls" class="beichen-note">已扣款但 Token 不完整 {{ formatTokens(row.local.charged_tokens_missing_calls) }} 笔</small>
                      </div>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </section>
        </template>

        <section v-if="!empty" class="beichen-card reconcile-detail">
          <h3>按渠道 Key 对账</h3>
          <p class="beichen-note">此处的 Key 是学校配置的北辰渠道。<template v-if="currencyMismatch">北辰金额显示原单位。</template><template v-else>金额单位为{{ moneyUnit }}。</template></p>
          <div v-if="keys.length" class="reconcile-table-wrap">
            <table class="beichen-table reconcile-table key-details">
              <caption class="sr-only">按渠道 Key 对账，金额单位为{{ moneyUnit }}</caption>
              <thead><tr>
                <th scope="col">Key 名称</th>
                <th scope="col" class="numeric-cell">本地 Token</th>
                <th scope="col" class="numeric-cell">北辰 Token</th>
                <th scope="col" class="numeric-cell">学生已扣</th>
                <th scope="col" class="numeric-cell">北辰实扣</th>
                <th scope="col" class="numeric-cell">学校承担</th>
                <th scope="col" class="numeric-cell">金额差额</th>
                <th scope="col">Token 回报</th>
              </tr></thead>
              <tbody>
                <tr v-for="row in keys" :key="row.credential_id">
                  <th scope="row">
                    {{ channelLabel(row) }}
                    <small v-if="row.upstream.website_key_ids?.length && (row.upstream.website_keys?.length ?? 0) <= 1" class="beichen-note model-channel">
                      官网 Key {{ row.upstream.website_key_ids.join('、') }}
                    </small>
                    <div v-if="(row.upstream.website_keys?.length ?? 0) > 1" class="beichen-note model-channel">
                      <div v-for="key in row.upstream.website_keys" :key="key.website_key_id">
                        官网 Key {{ key.website_key_id }} · {{ formatTokens(key.requests) }} 笔 · {{ originalAmounts(key.amounts) || '—' }}
                      </div>
                    </div>
                  </th>
                  <td class="numeric-cell" data-label="本地 Token">{{ formatTokens(reportedTokens(row.local)) }}</td>
                  <td class="numeric-cell" data-label="北辰 Token">{{ formatTokens(reportedTokens(row.upstream)) }}</td>
                  <td class="numeric-cell" data-label="学生已扣">{{ yuan(row.student_yuan) }}</td>
                  <td class="numeric-cell" data-label="北辰实扣">{{ actualAmount(row.upstream, row.actual_yuan) }}</td>
                  <td class="numeric-cell" data-label="学校承担">{{ schoolAbsorbed(row.school_absorbed_credits) }}</td>
                  <td class="numeric-cell" :class="marginClass(row)" data-label="金额差额">{{ margin(row) }}</td>
                  <td data-label="Token 回报">
                    <div class="reconcile-row-status">
                      <span>{{ row.completeness ? completenessLabels[row.completeness] : '—' }}</span>
                      <small v-if="row.upstream.unit" class="beichen-note">{{ sourceLabel(row.upstream) }}</small>
                      <small v-if="row.local.charged_tokens_missing_calls" class="beichen-note">已扣款但 Token 不完整 {{ formatTokens(row.local.charged_tokens_missing_calls) }} 笔</small>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <p v-else class="beichen-empty">当前范围暂无按渠道 Key 汇总的记录。</p>
        </section>
        </details>
        <details class="reconcile-disclosure">
          <summary>未关联流水 <small v-if="unmatchedTotal">{{ formatTokens(unmatchedTotal) }} 笔</small></summary>
          <section class="reconcile-detail" aria-label="尚未关联到已验证扣款的北辰流水">
          <p class="beichen-note">此处显示尚未关联到正式校内扣款或学校探活费用的已归档流水。疑似来源供核查。</p>
          <label v-if="unmatchedCounts" class="unmatched-filter">
            未关联流水类别
            <select :value="unmatchedCategory" @change="selectCategory">
              <option value="">全部类别（{{ formatTokens(unmatchedTotal) }} 笔）</option>
              <option v-for="(label, category) in unmatchedLabels" :key="category" :value="category">
                {{ label }}（{{ formatTokens(unmatchedCounts[category] ?? 0) }} 笔）
              </option>
            </select>
          </label>
          <p v-else-if="unmatchedCounts === null" class="beichen-note">流水分类暂不可读，仍可查看已归档记录。</p>
          <p v-if="unmatchedFailure" class="coverage-warning" role="alert">
            {{ unmatchedFailure.message }}
            <button type="button" @click="retryUnmatchedPage">{{ unmatchedFailure.restart ? '从第一页刷新' : '重试本页' }}</button>
          </p>
          <div v-if="unmatchedRows.length" class="reconcile-table-wrap" :aria-busy="unmatchedLoading">
            <table class="beichen-table reconcile-table">
              <caption>已归档未关联 {{ formatTokens(unmatchedFilteredTotal) }} 笔，本页最多 {{ unmatchedPageSize }} 笔</caption>
              <thead><tr><th scope="col">北京时间</th><th scope="col">模型</th><th scope="col">渠道</th><th scope="col">普通输入</th><th scope="col">输出</th><th scope="col">缓存读</th><th scope="col">缓存写</th><th scope="col">本地关联</th><th scope="col">北辰实扣</th><th scope="col">北辰请求号</th><th scope="col">回执号</th></tr></thead>
              <tbody>
                <tr v-for="row in unmatchedRows" :key="row.upstream_user_id + ':' + row.row_id">
                  <th scope="row"><time :datetime="row.occurred_at">{{ beijingDate(row.occurred_at, true, true) }}</time></th>
                  <td data-label="模型">{{ row.model }}</td>
                  <td data-label="渠道">
                    {{ channelLabel(row) }}
                    <small v-if="row.website_key_id" class="beichen-note model-channel">官网 Key {{ row.website_key_id }}</small>
                  </td>
                  <td data-label="普通输入">{{ formatTokens(row.input_tokens) }}</td><td data-label="输出">{{ formatTokens(row.output_tokens) }}</td>
                  <td data-label="缓存读">{{ formatTokens(row.cache_read_tokens) }}</td><td data-label="缓存写">{{ formatTokens(row.cache_write_tokens) }}</td>
                  <td data-label="本地关联">
                    {{ (row.category && unmatchedLabels[row.category]) || localLinkLabel(row) }}
                    <small v-for="reason in row.reason_codes" :key="reason" class="beichen-note model-channel">{{ archivedReasonLabel(reason) }}</small>
                    <small v-if="row.time_offset_seconds" class="beichen-note model-channel">距核对窗口{{ windowOffset(row.time_offset_seconds) }}</small>
                  </td>
                  <td data-label="北辰实扣">{{ row.actual_cost == null ? '未知' : row.actual_cost + ' 余额单位' }}</td>
                  <td data-label="北辰请求号">{{ row.request_id || '—' }}</td><td data-label="回执号">{{ row.receipt_id || '—' }}</td>
                </tr>
              </tbody>
            </table>
            <nav v-if="unmatchedFilteredTotal > unmatchedPageSize" aria-label="未关联流水翻页">
              <button type="button" :disabled="unmatchedPage === 1 || unmatchedLoading || unmatchedFailure?.restart" @click="previousUnmatchedPage">上一页</button>
              第 {{ unmatchedPage }} / {{ Math.ceil(unmatchedFilteredTotal / unmatchedPageSize) }} 页<template v-if="unmatchedLoading"> · 读取中…</template>
              <button type="button" :disabled="!unmatchedNextCursor || unmatchedLoading || unmatchedFailure?.restart" @click="nextUnmatchedPage">下一页</button>
            </nav>
          </div>
          <p v-else-if="unmatchedLoading" class="beichen-note" role="status">读取未关联流水中…</p>
          <p v-else-if="!unmatchedFailure" class="beichen-note">{{ unmatchedCategory ? '所选类别暂无记录。' : '所选账日的已归档流水中暂无未关联记录。仅有日汇总的调用无法逐笔核对。' }}</p>
          <details v-if="unmatchedBreakdown.length">
            <summary>所选类别按渠道和账日汇总</summary>
            <div class="reconcile-table-wrap">
              <table class="beichen-table reconcile-table">
                <caption>按北京时间账日、官网 Key 和首个核对原因</caption>
                <thead><tr><th scope="col">账日</th><th scope="col">渠道</th><th scope="col">原因</th><th scope="col">笔数</th><th scope="col">已知 Token</th><th scope="col">已知实扣（余额单位）</th><th scope="col">实扣未知笔数</th></tr></thead>
                <tbody>
                  <tr v-for="row in unmatchedBreakdown" :key="[row.day, row.credential_id, row.website_key_id, row.reason].join(':')">
                    <th scope="row">{{ row.day }}</th>
                    <td>{{ channelLabel(keys.find(key => key.credential_id === row.credential_id) ?? { credential_id: row.credential_id, label: null }) }} · 官网 Key {{ row.website_key_id }}</td>
                    <td>
                      {{ archivedReasonLabel(row.reason) }}
                      <small v-if="row.earliest_offset_seconds" class="beichen-note model-channel">
                        {{ windowOffset(row.earliest_offset_seconds) }}<template v-if="row.latest_offset_seconds && row.latest_offset_seconds !== row.earliest_offset_seconds">至{{ windowOffset(row.latest_offset_seconds) }}</template>
                      </small>
                    </td>
                    <td>{{ formatTokens(row.rows) }}</td>
                    <td>{{ row.known_tokens ?? '未知' }}</td><td>{{ row.known_actual_cost ?? '未知' }}</td>
                    <td>{{ formatTokens(row.unknown_cost_rows) }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </details>
          </section>
        </details>
    </div>
    <BeichenRecentReceipts :key="providerId + ':' + receiptView" :provider-id="providerId"
      :website-sync="websiteSync" :website-sync-loading="websiteSyncLoading"
      @refresh-overview="emit('refreshOverview')" @access-lost="clearUnmatchedAccess" />
  </section>
</template>

<style scoped>
.reconcile-header h2 { margin: 0; font-size: 20px; }
.unmatched-filter { display: grid; gap: .35rem; width: fit-content; }
.reconcile { gap: 12px; }
.reconcile-body { gap: 12px; }
.reconcile-verdict { display: grid; gap: 6px; padding-block: 12px; }
.reconcile-verdict p { margin: 0; }
.reconcile-disclosure { min-width: 0; border-block-end: 1px solid var(--line); padding-inline: 12px; }
.reconcile-disclosure > summary { padding-block: 10px; cursor: pointer; font-weight: 650; }
.reconcile-disclosure > summary small { margin-inline-start: 4px; color: var(--ink-soft); font-weight: 400; white-space: nowrap; }
.reconcile-disclosure[open] { padding-block-end: 12px; }
.model-reconciliation > :not(summary) { margin-block-start: 8px; }
.settlement-status { display: flex; flex-wrap: wrap; gap: 4px 12px; margin: 0; padding: 8px 12px; border-inline-start: 2px solid currentColor; color: var(--ink-soft); font-size: 12px; }
.settlement-status time { font-variant-numeric: tabular-nums; }
.reconcile-summary { display: grid; gap: 8px; padding-block: 12px; }
.reconcile-summary h3, .reconcile-summary p { margin: 0; }
.reconcile-token-kpis { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.reconcile-money-kpis { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.reconcile-summary .beichen-stat { padding-block: 8px; overflow-wrap: anywhere; font-variant-numeric: tabular-nums; }
.token-value { display: flex; align-items: baseline; flex-wrap: wrap; column-gap: 6px; }
.reconcile .positive { color: #16765e; }
.reconcile .negative { color: #b4233d; }
.reconcile-error { margin: 0; padding: 12px 16px; border-radius: 12px; background: #fff0f1; color: #b4233d; }
.coverage-card { display: grid; gap: 8px; padding-block: 12px; font-size: 12px; line-height: 1.6; overflow-wrap: anywhere; }
.coverage-card h3, .coverage-card p, .coverage-days { margin: 0; }
.coverage-days { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.coverage-days div { display: flex; align-items: baseline; flex-wrap: wrap; gap: 2px 12px; padding: 8px 10px; border-radius: 10px; background: #f6f8fc; }
.coverage-days dt, .coverage-days small { color: var(--ink-soft); }
.coverage-days dd { margin: 0; font-size: 17px; font-weight: 700; font-variant-numeric: tabular-nums; }
.coverage-days small { font-size: 11px; font-weight: 400; }
.coverage-facts, .coverage-notes { display: flex; flex-wrap: wrap; gap: 4px 16px; }
.coverage-notes:empty { display: none; }
.coverage-dates ul { margin-block: 4px 0; }
.coverage-warning { color: #8a5b10; }
.compare-section { display: grid; gap: 16px; }
.reconcile-donuts > *, .compare-section, .reconcile-table-wrap { min-width: 0; }
.reconcile-donuts :deep(.credit-chart) { grid-template-columns: 140px minmax(0, 1fr); }
.reconcile-donuts :deep(.credit-donut) { width: 140px; min-width: 0; height: 150px; }
.reconcile-donuts :deep(.credit-legend) { min-width: 0; max-height: 260px; overflow-y: auto; padding-inline: 0; }
.reconcile-donuts :deep(.credit-legend-name) { min-width: 0; overflow-wrap: anywhere; }
.reconcile-detail { display: grid; gap: 10px; }
.reconcile-detail h3 { margin: 0; font-size: 15px; }
.reconcile-table-wrap { border: 1px solid var(--line); border-radius: 14px; }
.reconcile-table { table-layout: fixed; }
.reconcile-table th, .reconcile-table td { padding: 12px 8px; overflow-wrap: anywhere; }
.reconcile-table thead th { white-space: normal; }
.reconcile-table .numeric-cell { text-align: right; font-variant-numeric: tabular-nums; white-space: normal; }
.model-details th:first-child { width: 17%; }
.model-details th:last-child { width: 15%; }
.model-channel { display: block; margin-top: 4px; }
.reconcile-row-status { display: grid; gap: 4px; justify-items: start; }
.reconcile-table .status-pill { max-width: 100%; white-space: normal; }
.reconcile-table .unmatched-row, .reconcile-table .unmatched-row:hover { background: #fff8f0; }
/* 隐藏表格按块裁切，避免表格的最小内容宽度撑开窄屏。 */
.reconcile :deep(table.sr-only), .reconcile-table caption.sr-only { display: block; }
.reconcile :is(button, summary):focus-visible { outline: 2px solid var(--primary, #0071e3); outline-offset: 3px; }
@media (min-width: 901px) and (max-width: 1180px) {
  .reconcile-donuts :deep(.credit-chart) { grid-template-columns: 1fr; }
  .reconcile-donuts :deep(.credit-donut) { margin-inline: auto; }
}
@media (max-width: 900px) {
  .reconcile-donuts { grid-template-columns: 1fr; }
  .reconcile-table thead { display: none; }
  .reconcile-table, .reconcile-table tbody, .reconcile-table tr, .reconcile-table th, .reconcile-table td { display: block; width: 100%; }
  .reconcile-table tr { padding: 12px 0; }
  .reconcile-table th[scope="row"] { width: 100%; padding: 4px 12px 10px; }
  .reconcile-table td { display: flex; align-items: baseline; justify-content: space-between; gap: 16px; padding: 5px 12px; border: 0; text-align: right; }
  .reconcile-table td::before { content: attr(data-label); flex: 0 0 45%; color: var(--ink-soft); text-align: left; }
  .reconcile-row-status { justify-items: end; }
}
@media (max-width: 480px) {
  .range-switch { flex-wrap: wrap; }
  .coverage-days small { display: block; }
  .reconcile-money-kpis { grid-template-columns: 1fr; }
  .reconcile-donuts :deep(.credit-chart) { grid-template-columns: 1fr; }
  .reconcile-donuts :deep(.credit-donut) { margin-inline: auto; }
}
</style>
