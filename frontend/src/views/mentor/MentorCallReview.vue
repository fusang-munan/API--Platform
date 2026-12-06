<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { CircleAlert, CircleCheck, CircleDashed, CircleHelp, CircleX, ShieldAlert } from 'lucide-vue-next'
import { mentorAPI } from '../../api/mentor'
import type { CallTurn } from '../../api/types'
import { APIError } from '../../api/client'
import AppDialog from '../../components/AppDialog.vue'
import EmptyState from '../../components/EmptyState.vue'
import MentorUsageFilters, { type MentorResourceFilter } from '../../components/MentorUsageFilters.vue'
import { useVisibilityPolling } from '../../composables/useVisibilityPolling'

type ReviewFilter = MentorResourceFilter & { start: string; end: string }
type TimePreset = 'today' | 'seven-days' | 'custom'
const route = useRoute()
const router = useRouter()
const routeValue = (key: string) => typeof route.query[key] === 'string' ? route.query[key] as string : ''
const emptyFilter = (): ReviewFilter => ({ project_id: '', user_id: '', api_key_id: '', model_id: '', status: '', start: '', end: '' })
const filter = reactive<ReviewFilter>({ ...emptyFilter(), project_id: routeValue('project_id'), user_id: routeValue('user_id'), api_key_id: routeValue('api_key_id') })
const appliedFilter = ref<ReviewFilter>({ ...filter })
const rows = ref<CallTurn[]>([])
const selected = ref<CallTurn | null>(null)
const detailCalls = computed(() => Array.isArray(selected.value?.calls) ? selected.value.calls.filter(call => call && typeof call === 'object') : [])
const nextCursor = ref<string | null>(null)
const loading = ref(false)
const validationError = ref('')
const optionError = ref('')
const listError = ref('')
const detailError = ref('')
const notice = ref('')
const timePreset = ref<TimePreset>('custom')
const filterReloadKey = ref(0)
const expanded = ref<Record<string, boolean>>({})
const fullPrompts = ref<Record<string, string>>({})
let requestNumber = 0
let detailRequest = 0

const statusOptions = [
  { value: 'succeeded', label: '成功' },
  { value: 'upstream_failed', label: '上游失败' },
  { value: 'quota_rejected', label: '额度不足' },
  { value: 'pending_review', label: '待核账' },
  { value: 'pending', label: '进行中' },
  { value: 'outcome_unknown', label: '结果未知' },
]
const outcomeVisuals: Record<string, { label: string; tone: string; icon: typeof CircleCheck }> = {
  succeeded: { label: '成功', tone: 'success', icon: CircleCheck },
  upstream_failed: { label: '上游失败', tone: 'failure', icon: CircleX },
  quota_rejected: { label: '额度不足', tone: 'failure', icon: ShieldAlert },
  pending_review: { label: '待核账', tone: 'pending', icon: CircleDashed },
  pending: { label: '进行中', tone: 'pending', icon: CircleDashed },
  outcome_unknown: { label: '结果未知', tone: 'unknown', icon: CircleHelp },
}
function outcomeVisual(outcome: string | null | undefined) {
  return outcomeVisuals[outcome ?? ''] ?? { label: outcome || '未知状态', tone: 'unknown', icon: CircleAlert }
}

function query(snapshot: ReviewFilter, cursor = '') {
  const entries: Array<[string, string]> = Object.entries(snapshot)
    .filter(([, value]) => value)
    .map(([key, value]) => [key, (key === 'start' || key === 'end') ? new Date(value).toISOString() : value])
  const params = new URLSearchParams(entries)
  if (cursor) params.set('cursor', cursor)
  return params.toString()
}

function formatTokens(value: number | null | undefined) {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value.toLocaleString() : '—'
}

function formatTime(value: string | null | undefined) {
  if (typeof value !== 'string') return '—'
  const date = new Date(value)
  return Number.isFinite(date.getTime()) ? date.toLocaleString() : '—'
}

function localInput(date: Date) {
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function chooseTime(preset: TimePreset) {
  timePreset.value = preset
  if (preset === 'custom') return
  const start = new Date()
  start.setHours(0, 0, 0, 0)
  const end = new Date(start)
  end.setDate(end.getDate() + 1)
  if (preset === 'seven-days') start.setDate(start.getDate() - 6)
  filter.start = localInput(start)
  filter.end = localInput(end)
}

type ParsedPage = { items: CallTurn[]; skipped: number; cursorInvalid: boolean }
function parsePage(value: unknown): ParsedPage {
  if (!value || typeof value !== 'object' || !Array.isArray((value as { items?: unknown }).items)) {
    throw new Error('调用审查数据格式异常')
  }
  const rawItems = (value as { items: unknown[] }).items
  const items = rawItems.filter((row): row is CallTurn =>
    Boolean(row && typeof row === 'object' && typeof (row as { id?: unknown }).id === 'string' && (row as { id: string }).id))
  const cursor = (value as { next_cursor?: unknown }).next_cursor
  return { items, skipped: rawItems.length - items.length, cursorInvalid: cursor != null && typeof cursor !== 'string' }
}

function partialListMessage(skipped: number, cursorInvalid: boolean) {
  const messages: string[] = []
  if (skipped > 0) messages.push(`已跳过 ${skipped} 条格式异常的调用记录`)
  if (cursorInvalid) messages.push('下一页游标格式异常，已停止加载更多')
  return messages.length ? `部分调用审查数据格式异常：${messages.join('；')}` : ''
}

async function load(append = false, replacePending = false, nextFilter?: ReviewFilter, resetView = false) {
  if (loading.value && !replacePending) return
  const cursor = append ? nextCursor.value : null
  if (append && !cursor) return
  const request = ++requestNumber
  const snapshot = append ? { ...appliedFilter.value } : { ...(nextFilter ?? appliedFilter.value) }
  loading.value = true
  try {
    const page: unknown = await mentorAPI.callTurns(query(snapshot, cursor ?? ''))
    if (request !== requestNumber) return
    const parsed = parsePage(page)
    const items = parsed.items
    const hadRows = rows.value.length > 0
    if (!append && items.length === 0 && parsed.skipped > 0 && hadRows) {
      listError.value = '调用审查数据格式异常，未能识别本页记录，已保留当前结果'
      return
    }
    if (append) {
      const existing = new Set(rows.value.map(row => row.id))
      rows.value = rows.value.concat(items.filter(row => !existing.has(row.id)))
    } else {
      appliedFilter.value = snapshot
      rows.value = items
    }
    const next = (page as { next_cursor?: unknown }).next_cursor
    nextCursor.value = typeof next === 'string' && next ? next : null
    if (resetView && !append) {
      detailRequest++
      selected.value = null
      detailError.value = ''
      expanded.value = {}
      fullPrompts.value = {}
    }
    listError.value = partialListMessage(parsed.skipped, parsed.cursorInvalid)
  } catch (caught) {
    if (request === requestNumber) {
      const message = caught instanceof APIError ? caught.message : caught instanceof Error ? caught.message : '加载调用审查失败'
      listError.value = message === '调用审查数据格式异常'
        ? `${message}${rows.value.length ? '，已保留当前结果' : '，请重试'}`
        : message
    }
  } finally {
    if (request === requestNumber) loading.value = false
  }
}

function applyFilters() {
  const start = filter.start ? new Date(filter.start).getTime() : null
  const end = filter.end ? new Date(filter.end).getTime() : null
  if ((start !== null && !Number.isFinite(start)) || (end !== null && !Number.isFinite(end))) {
    validationError.value = '请输入有效的开始和结束时间'
    return
  }
  if (start !== null && end !== null && start >= end) {
    validationError.value = '结束时间必须晚于开始时间'
    return
  }
  validationError.value = ''
  notice.value = ''
  void load(false, true, { ...filter }, true)
}

function resetFilters() {
  Object.assign(filter, emptyFilter())
  timePreset.value = 'custom'
  validationError.value = ''
  filterReloadKey.value += 1
  const remainingQuery = { ...route.query }
  delete remainingQuery.project_id
  delete remainingQuery.user_id
  delete remainingQuery.api_key_id
  void router.replace({ query: remainingQuery }).catch(() => {})
  applyFilters()
}

async function promptText(row: CallTurn): Promise<string | null> {
  if (typeof row.root_prompt === 'string' && (row.root_prompt || !row.root_prompt_preview)) return row.root_prompt
  if (typeof fullPrompts.value[row.id] === 'string') return fullPrompts.value[row.id]
  try {
    const result = await mentorAPI.callTurn(row.id)
    if (typeof result?.root_prompt !== 'string') throw new Error('提示词不可用')
    fullPrompts.value = { ...fullPrompts.value, [row.id]: result.root_prompt }
    detailError.value = ''
    return result.root_prompt
  } catch (caught) {
    detailError.value = caught instanceof APIError ? caught.message : caught instanceof Error ? caught.message : '加载完整提示词失败'
    return null
  }
}

async function togglePrompt(row: CallTurn) {
  if (expanded.value[row.id]) {
    expanded.value = { ...expanded.value, [row.id]: false }
    return
  }
  const text = await promptText(row)
  if (text !== null && rows.value.some(item => item.id === row.id)) {
    fullPrompts.value = { ...fullPrompts.value, [row.id]: text }
    expanded.value = { ...expanded.value, [row.id]: true }
  }
}

async function copyPrompt(row: CallTurn) {
  const text = await promptText(row)
  if (text === null) return
  try {
    if (!navigator.clipboard?.writeText) throw new Error('剪贴板不可用')
    await navigator.clipboard.writeText(text)
    detailError.value = ''
    notice.value = '提示词已复制'
  } catch {
    detailError.value = '复制失败，请展开提示词后手动复制'
  }
}

async function detail(id: string) {
  const request = ++detailRequest
  try {
    const result = await mentorAPI.callTurn(id)
    if (request === detailRequest) {
      if (!result || typeof result !== 'object') throw new Error('详情不可用')
      selected.value = result
      detailError.value = ''
    }
  } catch (caught) {
    if (request === detailRequest) detailError.value = caught instanceof APIError ? caught.message : caught instanceof Error ? caught.message : '加载任务详情失败'
  }
}

useVisibilityPolling(() => load())
</script>

<template>
  <section class="page call-review-page">
    <div class="call-review-toolbar"><button class="button secondary" type="button" :disabled="loading" @click="load()">刷新</button></div>
    <p v-if="validationError" class="error banner" role="alert">{{ validationError }}</p>
    <p v-if="optionError" class="error banner" role="alert">{{ optionError }}</p>
    <p v-if="listError" class="error banner" role="alert">{{ listError }}</p>
    <p v-if="detailError" class="error banner" role="alert">{{ detailError }}</p>
    <p v-if="notice" class="success" role="status">{{ notice }}</p>
    <form class="panel review-filters" @submit.prevent="applyFilters">
      <MentorUsageFilters :filter="filter" :status-options="statusOptions" :reload-key="filterReloadKey" @error="optionError = $event" />
      <div class="review-filter-bottom">
        <div class="review-time-range">
          <div class="review-time-presets" aria-label="时间快捷筛选">
            <span>时间范围</span>
            <button v-for="preset in [{ id: 'today', label: '今天' }, { id: 'seven-days', label: '近 7 天' }, { id: 'custom', label: '自定义' }]" :key="preset.id" class="review-preset" type="button" :aria-pressed="timePreset === preset.id" @click="chooseTime(preset.id as TimePreset)">{{ preset.label }}</button>
          </div>
          <div class="review-time-inputs">
            <label>开始时间<input v-model="filter.start" type="datetime-local" @input="timePreset = 'custom'"></label>
            <label>结束时间<input v-model="filter.end" type="datetime-local" @input="timePreset = 'custom'"></label>
          </div>
          <small class="muted">使用本地时间，结束时间不包含在范围内</small>
        </div>
        <div class="review-filter-actions"><button class="button primary" type="submit">查询</button><button class="button ghost" type="button" @click="resetFilters">重置</button></div>
      </div>
    </form>
    <section class="panel review-results" aria-label="调用审查结果" :aria-busy="loading">
      <div v-if="rows.length" class="review-table-wrap">
        <table class="usage-table review-table">
          <colgroup><col class="review-col-time"><col class="review-col-user"><col class="review-col-project"><col class="review-col-prompt"><col class="review-col-calls"><col class="review-col-tokens"><col class="review-col-result"><col class="review-col-action"></colgroup>
          <thead><tr><th>时间</th><th>用户 / Key</th><th>项目 / 模型</th><th>用户 prompt</th><th>模型调用</th><th>Token</th><th>结果</th><th class="review-action-cell">操作</th></tr></thead>
          <tbody>
            <tr v-for="row in rows" :key="row.id">
              <td>{{ formatTime(row.started_at) }}</td>
              <td>{{ row.user_name || '—' }}<br><span class="muted">{{ row.api_key_name || '—' }}</span></td>
              <td>{{ row.project_name || '—' }}<br><span class="muted">{{ row.model_name || '—' }}</span></td>
              <td class="review-prompt-cell">
                <div v-if="expanded[row.id]" class="review-prompt-full">{{ fullPrompts[row.id] || '—' }}</div>
                <div v-else class="review-prompt-preview">{{ row.root_prompt_preview || row.root_prompt || '—' }}</div>
                <small class="muted">{{ row.root_prompt_bytes ?? '—' }} bytes<span v-if="row.history_read_only"> · 历史只读/归属待核</span></small>
                <div class="review-prompt-actions"><button class="review-text-button review-prompt-toggle" type="button" :aria-expanded="Boolean(expanded[row.id])" @click="togglePrompt(row)">{{ expanded[row.id] ? '收起' : '展开' }}</button><button class="review-text-button" type="button" @click="copyPrompt(row)">复制</button></div>
              </td>
              <td><strong>{{ row.call_count ?? '—' }}</strong> 次<br><span class="muted">已结算 {{ row.credits ?? '—' }} credits</span><span v-if="row.history_read_only" class="muted"> · 现存 {{ row.linked_call_count ?? '—' }} 笔</span></td>
              <td>{{ formatTokens(row.total_tokens) }}<br><span class="muted">in {{ formatTokens(row.prompt_tokens) }} / out {{ formatTokens(row.completion_tokens) }}</span></td>
              <td><span class="review-result" :class="`review-result--${outcomeVisual(row.outcome).tone}`"><component :is="outcomeVisual(row.outcome).icon" :size="14" aria-hidden="true" />{{ outcomeVisual(row.outcome).label }}</span></td>
              <td class="review-action-cell"><button class="button ghost" type="button" @click="detail(row.id)">详情</button></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else-if="loading" class="muted review-loading" role="status">正在加载调用审查…</p>
      <EmptyState v-else-if="!listError" title="暂无调用任务" />
      <button v-if="nextCursor" class="button secondary wide review-load-more" type="button" :disabled="loading" @click="load(true)">加载更多</button>
    </section>
    <AppDialog :open="Boolean(selected)" title="任务详情" wide @update:open="selected = $event ? selected : null">
      <template v-if="selected">
        <div class="usage-summary">
          <div class="usage-stat">模型调用<strong>{{ selected.call_count }} 次</strong><span v-if="selected.history_read_only" class="muted">历史只读，现存 {{ selected.linked_call_count }} 笔</span></div>
          <div class="usage-stat">已结算 credits<strong>{{ selected.credits }}</strong></div>
          <div class="usage-stat">total tokens<strong>{{ formatTokens(selected.total_tokens) }}</strong></div>
        </div>
        <p>{{ selected.user_name }} · {{ selected.project_name }} · {{ selected.model_name }} <span v-if="selected.history_scope_unknown" class="muted">· 历史归属待核</span></p>
        <h3>用户 prompt</h3>
        <pre class="sensitive-text">{{ selected.root_prompt || '—' }}</pre>
        <h3>每次模型调用</h3>
        <table class="usage-table">
          <thead><tr><th>#</th><th>时间</th><th>模型</th><th>路径</th><th>Token</th><th>credits</th><th>结果</th></tr></thead>
          <tbody><tr v-for="call in detailCalls" :key="call.id"><td>{{ call.call_index || '—' }}</td><td>{{ formatTime(call.created_at) }}</td><td>{{ call.model_name || '—' }}</td><td>{{ call.path }}</td><td>{{ formatTokens(call.total_tokens) }}</td><td>{{ call.outcome === 'pending_review' ? '—' : call.credits }}</td><td><span class="review-result" :class="`review-result--${outcomeVisual(call.outcome).tone}`"><component :is="outcomeVisual(call.outcome).icon" :size="14" aria-hidden="true" />{{ outcomeVisual(call.outcome).label }}</span></td></tr></tbody>
        </table>
      </template>
    </AppDialog>
  </section>
</template>

<style scoped>
.call-review-toolbar{display:flex;justify-content:flex-end;margin-bottom:14px}
.review-filters{display:grid;gap:18px}
.review-filters :deep(.cascade-filter-grid label){min-width:0}
.review-filter-bottom{display:flex;align-items:flex-end;justify-content:space-between;gap:20px}
.review-time-range{display:grid;gap:9px;min-width:0}
.review-time-presets,.review-prompt-actions,.review-filter-actions{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
.review-time-presets>span{font-size:12px;font-weight:700;color:var(--ink-soft);margin-right:4px}
.review-preset{border:1px solid var(--line);border-radius:8px;background:#fff;color:var(--ink-soft);padding:6px 10px;font-size:12px}
.review-preset[aria-pressed=true]{background:var(--primary-soft);color:var(--primary-strong);border-color:rgba(108,76,232,.25)}
.review-time-inputs{display:grid;grid-template-columns:repeat(2,minmax(180px,1fr));gap:12px}
.review-filter-actions{flex-shrink:0}
.review-table-wrap{max-width:100%;overflow-x:auto}
.review-table{display:table;table-layout:fixed;min-width:1250px}
.review-col-time{width:150px}.review-col-user{width:150px}.review-col-project{width:175px}.review-col-prompt{width:260px}.review-col-calls{width:145px}.review-col-tokens{width:160px}.review-col-result{width:115px}.review-col-action{width:95px}
.review-table td{overflow-wrap:anywhere}
.review-table .review-action-cell{position:sticky;right:0;background:#fff;text-align:center;z-index:1}
.review-table th.review-action-cell{z-index:2}
.review-prompt-preview{display:-webkit-box;-webkit-box-orient:vertical;-webkit-line-clamp:2;overflow:hidden;white-space:pre-wrap;overflow-wrap:anywhere}
.review-prompt-full{max-height:240px;overflow:auto;white-space:pre-wrap;overflow-wrap:anywhere}
.review-prompt-cell small{display:block;margin-top:5px}
.review-prompt-actions{margin-top:7px}
.review-text-button{padding:2px 0;border:0;background:transparent;color:var(--primary-strong);font-size:12px;font-weight:700}
.review-result{display:inline-flex;align-items:center;gap:5px;padding:6px 9px;border-radius:999px;font-size:11px;font-weight:700;white-space:nowrap}
.review-result--success{background:#e3f8ef;color:#16765e}.review-result--failure{background:#fdecef;color:#a32e49}.review-result--pending{background:#fff4dd;color:#87580d}.review-result--unknown{background:#eef1f6;color:#4d5a72}
.review-load-more{margin-top:14px}.review-loading{text-align:center;padding:30px 0}
@media(max-width:1050px){.review-filter-bottom{align-items:flex-start;flex-direction:column}}
@media(max-width:560px){.review-time-inputs{grid-template-columns:1fr}.review-time-range,.review-time-inputs{width:100%}}
</style>
