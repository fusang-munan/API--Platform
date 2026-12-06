<script lang="ts">
const reasonLabels: Record<string, string> = {
  response_conflict: '响应号已有冲突记录',
  duplicate_response: '同一响应号对应多次尝试或调用',
  duplicate_archive_rows: '时间窗内存在多条同号流水',
  receipt_row_conflict: '正式回执已关联其他流水或调用',
  receipt_account_ambiguous: '回执原官网账号存在多个候选，待核',
  receipt_account_unresolved: '回执原官网账号尚未核实，待核',
  student_probe_conflict: '响应号同时有学生调用和探活证据',
  probe_attribution_conflict: '先前确认的探活归属出现冲突',
  provider_mismatch: '供应商不一致',
  channel_mismatch: '学校渠道不一致',
  website_identity_mismatch: '官网账号或 Key 不一致',
  model_mismatch: '原上游型号不一致',
  missing_local_times: '缺少校内发出或结束时间',
  missing_dispatch_snapshot: '缺少派发时的渠道、官网 Key 或型号证据',
  outside_window: '流水发生时间超出核对窗口',
  missing_claim: '缺少写入的正式响应号声明',
  closed_without_evidence: '证据不足，已按 0 积分关闭',
  local_pending: '已定位校内调用，等待入账',
  local_charged: '校内已扣款',
  receipt_unverified: '正式回执尚未核实',
  receipt_staged: '已暂存回执，等待账务处理',
  binding_changed: '当前官网 Key 绑定与派发时不同',
  receipt_scan_missing: '该渠道尚无回执扫描记录',
  probe_expense_pending_scan: '探活身份已定位，等待费用核对',
  possible_local_call: '疑似校内调用',
  possible_probe: '疑似学校探活',
  ambiguous_source: '有多个可能来源',
  missing_request_id: '上游流水缺少请求号',
  unsupported_request_id: '请求号格式无法用来关联',
  no_local_evidence: '未见可核实的校内证据',
  unsupported_debit: '未确认是可核对的余额扣款',
  missing_actual_cost: '北辰未提供实扣金额',
  invalid_actual_cost: '北辰实扣超出可核对范围',
  missing_token_parts: '北辰流水缺少部分 Token',
  missing_school_debit: '校内扣分金额缺失',
  missing_base_credits: '校内基础积分缺失',
  missing_terminal_usage: '缺少可信结束用量',
  upstream_model_mismatch: '调用返回的上游型号不符',
  upstream_model_unconfirmed: '未确认调用返回的上游型号',
  unsupported_text_pricing: '原报价无法按文本用量计算',
}

export function archivedReasonLabel(code: string) {
  return reasonLabels[code] ?? '有待核对的凭证'
}
</script>

<script setup lang="ts">
import { onBeforeUnmount, ref, shallowRef, useId, watch } from 'vue'
import { ChevronRight } from 'lucide-vue-next'
import { APIError, apiErrorMessage, sessionExpired } from '../../api/client'
import { teacherAPI } from '../../api/teacher'
import type { BeichenReceiptPage, BeichenWebsiteSync } from '../../api/types'
import { schoolDay } from '../../utils/format'

const props = defineProps<{ providerId: string; websiteSync?: BeichenWebsiteSync | null; websiteSyncLoading?: boolean }>()
const emit = defineEmits<{ refreshOverview: []; accessLost: [message: string] }>()
const panelId = useId()
const expanded = ref(false)
const day = ref(schoolDay())
type Receipt = BeichenReceiptPage['items'][number] & {
  upstream_user_id?: string; row_id?: string; website_key_id?: number
  category?: string; school_status?: string; reason_codes?: string[]
  settlement_reason?: string | null; probe_id?: string | null; probe_cost_corrected?: boolean
}
const page = shallowRef<Omit<BeichenReceiptPage, 'items'> & { items: Receipt[] }>()
const loading = ref(false)
const error = ref('')
let activeRequest: AbortController | undefined

const timestamp = new Intl.DateTimeFormat('sv-SE', {
  timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
})

function beijingTime(value: string | null) {
  const date = value ? new Date(value) : null
  return date && Number.isFinite(date.getTime()) ? timestamp.format(date) : '未知'
}

function reported(value: string | null | undefined) {
  return typeof value === 'string' && value.trim() !== '' ? value : null
}

function matchLabel(row: Receipt) {
  if (row.category === 'school_probe') return '已归属学校探活'
  if (row.category === 'conflict') return '关联冲突'
  if (row.matched && reported(row.actual_cost) !== null) return '已匹配'
  if (row.category === 'verified') return '回执已关联，实扣待核'
  if (row.category === 'local_call') return '已定位校内调用'
  if (row.category) return '来源待核'
  return '待核'
}

function receiptReasons(row: Receipt) {
  const codes = row.reason_codes ?? []
  const detail = row.settlement_reason
  return [...new Set([...codes, ...(detail ? [detail] : [])].map(archivedReasonLabel))]
}

function refresh() {
  emit('refreshOverview')
  void load()
}

function toggle() {
  expanded.value = !expanded.value
  if (expanded.value) emit('refreshOverview')
}

async function load(cursor: string | null = null) {
  if (cursor && loading.value) return
  activeRequest?.abort()
  error.value = ''
  if (!cursor) page.value = undefined
  if (!expanded.value || !day.value) {
    loading.value = false
    return
  }

  const controller = new AbortController()
  activeRequest = controller
  loading.value = true
  try {
    const result = await teacherAPI.beichenReceipts(props.providerId, day.value, cursor, controller.signal)
    if (controller.signal.aborted) return
    if (!Array.isArray(result?.items)) throw new Error('缺少逐笔记录列表')
    page.value = {
      items: cursor && page.value ? [...page.value.items, ...result.items] : result.items,
      next_cursor: result.next_cursor,
    }
  } catch (e) {
    if (controller.signal.aborted) return
    error.value = apiErrorMessage(e, '读取逐笔对账失败，请重试。')
    if (sessionExpired(e) || (e instanceof APIError && (e.status === 403 || e.code === 'SESSION_CHANGED'))) {
      page.value = undefined
      emit('accessLost', error.value)
    }
  } finally {
    if (!controller.signal.aborted) {
      loading.value = false
      activeRequest = undefined
    }
  }
}

watch([expanded, day, () => props.providerId], () => { void load() }, { flush: 'sync' })
onBeforeUnmount(() => activeRequest?.abort())
</script>

<template>
  <section class="receipt-section" aria-label="近期逐笔对账">
    <button type="button" class="receipt-toggle" :aria-expanded="expanded" :aria-controls="panelId"
      @click="toggle">
      <ChevronRight :size="16" aria-hidden="true" />近期逐笔对账
    </button>
    <div :id="panelId">
      <div v-if="expanded" class="receipt-body">
        <div class="sync-status">
          <h3>官网同步近况（北京时间）</h3>
          <dl v-if="websiteSync" class="sync-facts">
            <div><dt>当前有有效网页报价</dt><dd>{{ websiteSync.priced_channels }} / {{ websiteSync.channels }} 个渠道</dd></div>
            <div><dt>成功读取过流水页</dt><dd>{{ websiteSync.receipt_checked_channels }} / {{ websiteSync.channels }} 个渠道</dd></div>
            <div><dt>最近一次扫描已到末页</dt><dd>{{ websiteSync.receipt_caught_up_channels }} / {{ websiteSync.channels }} 个渠道</dd></div>
            <div><dt>最近记录报价时间</dt><dd>{{ beijingTime(websiteSync.price_last_seen) }}</dd></div>
            <div><dt>最近一页流水读取成功时间</dt><dd>{{ beijingTime(websiteSync.receipt_last_checked) }}</dd></div>
          </dl>
          <p v-else class="muted">{{ websiteSyncLoading ? '正在读取官网同步近况…' : '官网同步状态未知。' }}</p>
        </div>

        <div class="receipt-tools">
          <label>对账日期（北京时间）<input v-model="day" type="date" required></label>
          <button type="button" class="button secondary" :disabled="!day" @click="refresh">刷新逐笔</button>
        </div>
        <p v-if="error" class="error" role="alert">{{ error }}</p>
        <p v-if="loading" class="muted" role="status">正在读取逐笔流水…</p>
        <p v-else-if="!day" class="muted">请选择对账日期。</p>
        <p v-else-if="page && !page.items.length && !page.next_cursor && !error" class="muted">学校尚未归档所选日期的北辰流水</p>
        <div v-if="page?.items.length" class="receipt-scroll" tabindex="0" role="region" aria-label="按日归档流水表">
          <table class="usage-table receipt-table" aria-label="北辰逐笔流水">
            <thead><tr>
              <th scope="col">发生时间（北京时间）</th><th scope="col">模型与学生</th><th scope="col">学校记账</th>
              <th scope="col">北辰实扣（余额单位）</th><th scope="col">差额（积分）</th><th scope="col">匹配状态</th>
            </tr></thead>
            <tbody>
              <tr v-for="(row, index) in page.items" :key="row.row_id ? row.upstream_user_id + ':' + row.row_id : index">
                <td><time :datetime="row.occurred_at" :title="row.occurred_at">{{ beijingTime(row.occurred_at) }}</time></td>
                <th scope="row">
                  {{ row.model }}
                  <small v-if="row.student_name || !row.category">学生 {{ row.student_name?.trim() || '待核' }}</small>
                  <small v-if="row.row_id">官网 Key {{ row.website_key_id }} · 流水 {{ row.row_id }}</small>
                </th>
                <td>
                  <template v-if="row.school_status === 'school_probe'">
                    <span>学校探活费用</span>
                    <small v-if="row.probe_id">探活尝试 {{ row.probe_id }}</small>
                  </template>
                  <template v-else-if="!row.category || row.school_status !== 'unknown'">
                    <span v-if="row.school_status === 'pending'">校内待入账</span>
                    <span v-else>已扣积分 {{ reported(row.charged_credits) ?? '待核' }}</span>
                    <small>基础积分 {{ reported(row.base_credits) ?? '待核' }}</small>
                    <small>学校倍率 {{ reported(row.school_multiplier) ?? '待核' }}</small>
                  </template>
                  <span v-else>校内账务未确认</span>
                </td>
                <td>{{ reported(row.actual_cost) ?? '待核' }}<small v-if="row.probe_cost_corrected">官网实扣已更正</small></td>
                <td>{{ row.category === 'school_probe' ? '—' : (row.matched ? reported(row.difference_credits) : null) ?? '待核' }}</td>
                <td>
                  {{ matchLabel(row) }}
                  <small v-for="reason in receiptReasons(row)" :key="reason">{{ reason }}</small>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <button v-if="page?.next_cursor" type="button" class="button ghost" :disabled="loading"
          @click="load(page.next_cursor)">加载更多</button>
      </div>
    </div>
  </section>
</template>

<style scoped>
.receipt-section { min-width: 0; }
.receipt-toggle { display: flex; align-items: center; gap: .4rem; width: 100%; padding: 10px 12px; border: 0; border-block-end: 1px solid var(--line); background: transparent; color: inherit; font-weight: 650; text-align: start; }
.receipt-toggle:focus-visible { outline: 2px solid var(--primary, #0071e3); outline-offset: 3px; }
.receipt-toggle[aria-expanded="true"] svg { transform: rotate(90deg); }
.receipt-body { display: grid; gap: .75rem; min-width: 0; margin-top: .75rem; }
.receipt-body p, .sync-status h3 { margin: 0; }
.sync-status h3 { font-size: .95rem; margin-bottom: .5rem; }
.sync-facts { grid-template-columns: repeat(auto-fit, minmax(min(100%, 11rem), 1fr)); margin: 0; }
.sync-facts dd { font-variant-numeric: tabular-nums; }
.receipt-tools { display: flex; align-items: end; flex-wrap: wrap; gap: .75rem; }
.receipt-tools label { margin: 0; }
.receipt-scroll { min-width: 0; overflow-x: auto; }
.receipt-table { display: table; min-width: 34rem; overflow: visible; font-variant-numeric: tabular-nums; }
.receipt-table th[scope="row"] { overflow-wrap: anywhere; white-space: normal; }
.receipt-table small { display: block; color: var(--ink-soft); font-weight: 400; }
.receipt-body > button { justify-self: start; }
</style>
