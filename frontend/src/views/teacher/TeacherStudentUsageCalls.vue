<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { apiErrorMessage } from '../../api/client'
import AppDialog from '../../components/AppDialog.vue'
import { teacherUsageAPI, type TeacherStudentUsageCall, type TeacherUsageScope } from '../../api/teacherUsage'

const props = defineProps<{
  userId: string
  scope: TeacherUsageScope
  projectId: string
  keyId: string
  modelId: string
  modelName: string
}>()

const calls = ref<TeacherStudentUsageCall[]>([])
const nextCursor = ref<string | null>(null)
const loading = ref(false)
const error = ref('')
const selected = ref<TeacherStudentUsageCall>()
let request: AbortController | undefined
const timeoutMs = 8_000
const callTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium', timeZone: 'Asia/Shanghai' })

const sourceLabels: Record<string, string> = {
  gateway_usage_price: '网关用量和报价',
  receipt_usage_price: '北辰回报用量和报价',
  receipt_actual_cost: '北辰实扣回执折算',
  confirmed_tokens_only: '仅按已确认 Token 计价',
  estimated_unique_amount: '已确认唯一金额自动结算',
  insufficient_evidence_closed: '证据不足关闭',
}
const outcomeLabels: Record<string, string> = {
  succeeded: '成功', upstream_failed: '上游失败', quota_rejected: '额度拒绝',
  outcome_unknown: '结果未确认', pending: '处理中', pending_review: '待核账',
}
const billingLabels: Record<string, string> = {
  charged: '已结算', failed: '结算失败', released: '已释放', pending: '处理中',
  pending_review: '待核账', reserved: '处理中',
}
const usageStateLabels: Record<string, string> = {
  reported: '已回报', partial: '部分回报', missing: '无回报', interrupted: '响应中断',
}
const settlementLabels: Record<string, string> = {
  charged: '已扣费（已结算）', pending_review: '待核账', released: '未扣费（已释放）',
  failed: '未扣费（结算失败）', pending: '处理中',
}
const settlementSourceLabels: Record<string, string> = {
  receipt_actual_cost: '北辰实扣回执折算', receipt_usage_price: '北辰回报用量与报价',
  gateway_usage_price: '网关用量与报价', teacher_manual_price: '教师手动价', legacy: '历史账目',
}

function sourceLabel(value: string | null | undefined) {
  if (!value) return '未回报'
  return sourceLabels[value] ?? value
}

function settlementSource(call: TeacherStudentUsageCall) {
  if (call.amount_source === 'insufficient_evidence_closed') return sourceLabel(call.amount_source)
  const source = call.settlement_source
  return source ? settlementSourceLabels[source] ?? source : '未记录'
}

function amountLabel(call: TeacherStudentUsageCall) {
  if (call.amount_source === 'insufficient_evidence_closed') {
    return `${call.charged_credits ?? '—'} 积分 · 证据不足关闭`
  }
  if (call.charged_credits != null) {
    return `${call.charged_credits} 积分 · ${call.receipt_applied ? '回执补记' : '已结算'}`
  }
  if (call.settlement_state === 'pending_review' || call.billing_state === 'pending_review') {
    return call.pending_credits == null ? '待核 · 预留未回报' : `待核 · 预留 ${call.pending_credits} 积分`
  }
  if (call.settlement_state === 'released' || call.settlement_state === 'failed' ||
    call.billing_state === 'released' || call.billing_state === 'failed') return '未扣费'
  return call.reason_code ? `未回报 · ${call.reason_code}` : '未回报'
}

function tokenLabel(value: string | null) {
  if (value == null) return '未回报'
  try { return BigInt(value).toLocaleString('zh-CN') } catch { return value }
}

async function loadCalls() {
  if (loading.value) return
  request?.abort()
  const controller = request = new AbortController()
  let timedOut = false
  const timer = window.setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)
  loading.value = true
  error.value = ''
  try {
    const page = await teacherUsageAPI.calls(props.userId, {
      ...props.scope, project_id: props.projectId,
    }, props.keyId, props.modelId, nextCursor.value, controller.signal)
    if (controller.signal.aborted) return
    if (!Array.isArray(page?.items) || !page.items.every(call => typeof call.id === 'string')) {
      throw new Error('学生调用记录格式无效')
    }
    calls.value = [...calls.value, ...page.items]
    nextCursor.value = typeof page.next_cursor === 'string' && page.next_cursor ? page.next_cursor : null
  } catch (caught) {
    const message = timedOut ? '单笔记录查询超时' : controller.signal.aborted ? '' : apiErrorMessage(caught, '单笔记录读取失败')
    if (message) {
      error.value = calls.value.length
        ? `单笔记录陈旧：${message}；已读结果保留，可重试。`
        : `${message}，可重试。`
    }
  } finally {
    window.clearTimeout(timer)
    if (request === controller) {
      request = undefined
      loading.value = false
    }
  }
}

function retry() {
  void loadCalls()
}

function setSelectedOpen(open: boolean) {
  if (!open) selected.value = undefined
}

onBeforeUnmount(() => request?.abort())
onMounted(() => { void loadCalls() })
</script>

<template>
  <section class="call-list" :aria-label="`${modelName} 单笔调用`" :aria-busy="loading">
    <p v-if="loading" class="muted" role="status">正在读取单笔调用…</p>
    <ul v-if="calls.length" class="call-rows">
      <li v-for="call in calls" :key="call.id">
        <button class="button ghost call-row" type="button" @click="selected = call">
          <span>
            <strong>{{ callTime.format(new Date(call.created_at)) }}</strong>
            <small>{{ call.request_id }}</small>
          </span>
          <span>{{ outcomeLabels[call.outcome] ?? call.outcome }} · {{ billingLabels[call.billing_state] ?? call.billing_state }}</span>
          <strong>{{ amountLabel(call) }}</strong>
          <span class="call-open">查看</span>
        </button>
      </li>
    </ul>
    <p v-if="error" class="error" role="alert">{{ error }}</p>
    <p v-else-if="!loading && !calls.length" class="muted" role="status">该模型在所选账月没有单笔记录</p>
    <button v-if="error || nextCursor" class="button ghost" type="button" :disabled="loading" @click="retry">
      {{ error ? '重试单笔记录' : '加载更早记录' }}
    </button>

    <AppDialog :open="Boolean(selected)" title="单笔调用核对" description="按这笔调用实际保存的账本、倍率、回执和用量证据展示。"
      wide @update:open="setSelectedOpen">
      <div v-if="selected" class="call-receipt" data-testid="teacher-call-receipt">
          <dl>
            <div><dt>项目</dt><dd>{{ selected.project_name || projectId }}</dd></div>
            <div><dt>Key</dt><dd>{{ selected.api_key_name || keyId }}</dd></div>
            <div><dt>模型</dt><dd>{{ selected.model_name || selected.model_id }}</dd></div>
            <div><dt>请求编号</dt><dd><code>{{ selected.request_id }}</code></dd></div>
            <div><dt>调用结果</dt><dd>{{ outcomeLabels[selected.outcome] ?? selected.outcome }}</dd></div>
            <div><dt>结算状态</dt><dd>{{ settlementLabels[selected.settlement_state] ?? selected.billing_state }}</dd></div>
            <div><dt>结算依据</dt><dd>{{ settlementSource(selected) }}</dd></div>
            <div v-if="selected.reason_code"><dt>结算原因</dt><dd>{{ selected.reason_code }}</dd></div>
            <div><dt>已扣积分</dt><dd>{{ selected.charged_credits == null ? '—' : amountLabel(selected) }}</dd></div>
            <div v-if="selected.pending_credits != null"><dt>待核预留</dt><dd>{{ selected.pending_credits }} 积分</dd></div>
            <div><dt>基础积分</dt><dd>{{ selected.base_credits ?? '未回报' }}</dd></div>
            <div><dt>学校倍率</dt><dd>{{ selected.school_multiplier ?? '未回报' }}</dd></div>
            <div><dt>北辰实扣（余额单位）</dt><dd>{{ selected.actual_cost ?? '未回报' }}</dd></div>
            <div><dt>金额来源</dt><dd>{{ sourceLabel(selected.amount_source) }}</dd></div>
            <div><dt>基础积分来源</dt><dd>{{ sourceLabel(selected.base_source) }}</dd></div>
            <div><dt>回执是否补记</dt><dd>{{ selected.receipt_applied == null ? '未回报' : selected.receipt_applied ? '是' : '否' }}</dd></div>
            <div><dt>Token 回报</dt><dd>{{ selected.usage_state ? usageStateLabels[selected.usage_state] ?? selected.usage_state : '未回报' }}</dd></div>
            <div v-if="selected.usage_reason"><dt>缺项原因</dt><dd>{{ selected.usage_reason }}</dd></div>
          </dl>
          <dl class="call-tokens" aria-label="Token 分项">
            <div><dt>普通输入（净输入）</dt><dd>{{ tokenLabel(selected.tokens.input) }}</dd></div>
            <div><dt>输出</dt><dd>{{ tokenLabel(selected.tokens.output) }}</dd></div>
            <div><dt>缓存读</dt><dd>{{ tokenLabel(selected.tokens.cache_read) }}</dd></div>
            <div><dt>缓存写</dt><dd>{{ tokenLabel(selected.tokens.cache_write) }}</dd></div>
            <div><dt>已知总量</dt><dd>{{ tokenLabel(selected.tokens.total) }}</dd></div>
          </dl>
      </div>
    </AppDialog>
  </section>
</template>

<style scoped>
.call-list, .call-rows { display: grid; gap: .45rem; }
.call-rows { margin: 0; padding: 0; list-style: none; }
.call-row { display: grid; width: 100%; grid-template-columns: minmax(0, 2fr) minmax(0, 1.3fr) minmax(0, 1fr) auto; gap: .4rem .8rem; align-items: center; text-align: left; }
.call-row > span:first-child { min-width: 0; }
.call-row small { display: block; overflow-wrap: anywhere; }
.call-open { color: var(--primary-strong); }
.call-receipt dl { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .6rem; margin: 0; }
.call-receipt dl + dl { margin-top: .8rem; }
.call-receipt dl > div { min-width: 0; padding: .55rem; border-radius: .45rem; background: var(--primary-soft); }
.call-receipt dt { color: var(--ink-soft); font-size: .78rem; }
.call-receipt dd { margin: .2rem 0 0; overflow-wrap: anywhere; font-variant-numeric: tabular-nums; }
@media (max-width: 620px) {
  .call-row { grid-template-columns: minmax(0, 1fr) auto; }
  .call-row > span:nth-child(2) { grid-column: 1; }
  .call-row > strong { grid-column: 2; grid-row: 1 / span 2; }
  .call-receipt dl { grid-template-columns: minmax(0, 1fr); }
}
</style>
