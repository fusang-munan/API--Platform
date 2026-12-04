<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import { teacherAPI } from '../../api/teacher'
import type { Organization, ProjectReadError, ProjectUsage, UsageSlice } from '../../api/types'
import { APIError } from '../../api/client'
import { calculateCredits, pendingReviewReserveLabel, quotaBalance, schoolMonth } from '../../utils/format'
import CreditDonut from '../../components/CreditDonut.vue'
import EmptyState from '../../components/EmptyState.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import AppDialog from '../../components/AppDialog.vue'
import { useVisibilityPolling } from '../../composables/useVisibilityPolling'
import { memberModelRows, studentSpend } from '../../utils/teacherSpend'
import BeichenReceiptSpend from './BeichenReceiptSpend.vue'

const rows = ref<ProjectUsage[]>([])
const organizations = ref<Organization[]>([])
const students = computed(() => studentSpend(rows.value))
const projectRows = computed(() => rows.value.map(row => ({
  row,
  overQuota: calculateCredits(row.charged, row.quota, 'subtract'),
})))
const projectId = ref('')
const selection = ref<{ projectId: string; userId: string } | null>(null)
const expanded = computed(() => rows.value.find(project => project.project_id === projectId.value))
const memberProject = computed(() => rows.value.find(project => project.project_id === selection.value?.projectId))
const memberDetail = computed(() => memberProject.value?.members.find(member => member.user_id === selection.value?.userId))
const month = ref(schoolMonth())
const organization = ref('')
const query = ref('')
const error = ref('')
const failures = ref<ProjectReadError[]>([])
const partial = ref(false)
const loading = ref(false)
const loaded = ref(false)
let applied = { month: month.value, organization: '', query: '' }
let projectOpener: HTMLButtonElement | null = null
let memberOpener: HTMLButtonElement | null = null

let latestRequest = 0
async function load() {
  const request = ++latestRequest
  const filters = applied
  loading.value = true
  error.value = ''
  try {
    const params = new URLSearchParams({
      month: filters.month,
      ...(filters.organization ? { organization_id: filters.organization } : {}),
      ...(filters.query ? { q: filters.query } : {}),
    })
    const [projects, orgs] = await Promise.all([
      teacherAPI.projectSpend(params.toString()),
      teacherAPI.organizations(),
    ])
    if (request !== latestRequest) return
    rows.value = projects.data
    failures.value = projects.meta.errors ?? []
    partial.value = projects.meta.partial === true
    organizations.value = orgs
    loaded.value = true
  } catch (caught) {
    if (request !== latestRequest) return
    error.value = caught instanceof APIError ? caught.message : '加载项目花费失败'
  } finally {
    if (request === latestRequest) loading.value = false
  }
}

function applyFilters(next: typeof applied) {
  if (applied.month !== next.month || applied.organization !== next.organization || applied.query !== next.query) {
    applied = next
    rows.value = []
    failures.value = []
    partial.value = false
    loaded.value = false
    clearDetails()
  }
  return load()
}

function applySearch() {
  return applyFilters({ month: month.value, organization: organization.value, query: query.value.trim() })
}

function applyMonth() {
  return applyFilters({ ...applied, month: month.value })
}

useVisibilityPolling(load)
onBeforeUnmount(() => { latestRequest += 1 })

function usagePercent(used: string, quota: string) {
  const total = Number(quota)
  if (total <= 0) return 0
  return Math.min(100, (Number(used) / total) * 100)
}

function segments(row: ProjectUsage) {
  return [
    ...row.models.map(model => ({ name: model.name, value: Number(model.credits), displayValue: model.credits })),
    ...(Number(row.pending) > 0 ? [{ name: '在途及待核预留', value: Number(row.pending), displayValue: row.pending, color: '#c79b57' }] : []),
    { name: '可用额度', value: Number(row.spendable), displayValue: row.spendable, color: '#dfe3ec' },
  ]
}

function initials(name: string) {
  return name.trim().charAt(0).toUpperCase() || '?'
}

function clearDetails() {
  projectId.value = ''
  selection.value = null
  projectOpener = null
  memberOpener = null
}

function restoreFocus(opener: HTMLButtonElement | null) {
  void nextTick(() => {
    if (opener?.isConnected) opener.focus({ preventScroll: true })
  })
}

function openProjectDialog(id: string, event: MouseEvent) {
  projectOpener = event.currentTarget as HTMLButtonElement
  projectId.value = id
}

function updateProjectDialog(open: boolean) {
  if (open) return
  const opener = projectOpener
  clearDetails()
  restoreFocus(opener)
}

function openMemberDetail(projectId: string, userId: string, event: MouseEvent) {
  memberOpener = event.currentTarget as HTMLButtonElement
  selection.value = { projectId, userId }
}

function updateMemberDialog(open: boolean) {
  if (open) return
  const opener = memberOpener
  selection.value = null
  memberOpener = null
  restoreFocus(opener)
}

function modelDisplayLine(model: UsageSlice) {
  const title = model.name?.trim() || model.id
  const subtitle = title !== model.id ? model.id : ''
  return { title, subtitle }
}
</script>

<template>
  <section class="page">
    <p class="muted page-lead">已扣积分按校内账目显示，北辰实扣只计已匹配的回执。</p>

    <section class="panel filter-panel" aria-label="筛选项目用量">
      <div class="filter-toolbar">
        <label>月份<input v-model="month" type="month" @change="applyMonth"></label>
        <label>组织<select v-model="organization"><option value="">全部组织</option><option v-for="item in organizations" :key="item.id" :value="item.id">{{ item.name }}</option></select></label>
        <label>项目名称<input v-model="query" placeholder="输入项目名称" @keyup.enter="applySearch"></label>
        <div class="filter-actions">
          <button type="button" class="button primary" @click="applySearch">查询</button>
          <button type="button" class="button secondary" @click="load">刷新</button>
        </div>
      </div>
    </section>

    <p v-if="error" class="error banner" role="alert">{{ error }}</p>
    <div v-if="partial" class="error banner" role="alert">
      部分项目账目读取失败，项目报表和学生小计仅含已读取项目。
      <ul v-if="failures.length"><li v-for="item in failures" :key="item.project_id">{{ item.project_name }} · {{ item.message }}</li></ul>
    </div>

    <details v-if="students.length" class="panel student-summary">
      <summary>学生月度开销（{{ students.length }} 人）</summary>
      <p class="muted">汇总当前查询范围内已读取项目的校内积分。</p>
      <div class="model-table-wrap table-scroll" role="region" aria-label="学生月度开销明细" tabindex="0">
        <table class="usage-table">
          <thead><tr><th scope="col">学生</th><th scope="col">校内积分合计</th><th scope="col">北辰回执小计</th><th scope="col">分项目明细</th></tr></thead>
          <tbody>
            <tr v-for="student in students" :key="student.id">
              <th scope="row">{{ student.name }}<small class="muted model-id">{{ student.id }}</small></th>
              <td>{{ student.credits }}</td>
              <td><BeichenReceiptSpend :spend="student" /></td>
              <td><button v-for="entry in student.entries" :key="entry.project.project_id" type="button" class="button ghost"
                @click="openMemberDetail(entry.project.project_id, student.id, $event)">{{ entry.project.project_name }} · {{ entry.member.credits }} 积分</button></td>
            </tr>
          </tbody>
        </table>
      </div>
    </details>

    <section class="panel project-list">
      <LoadingRegion :initial-loading="loading && !loaded" :refreshing="loading && loaded" label="正在加载项目花费">
        <table v-if="projectRows.length" class="usage-table project-spend-table">
          <caption class="table-caption"><strong>项目级花费</strong></caption>
          <thead>
            <tr>
              <th scope="col">项目</th>
              <th scope="col">已扣 / 总额度</th>
              <th scope="col">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="{ row, overQuota } in projectRows" :key="row.project_id">
              <th scope="row">
                <div class="project-name-cell">
                  <strong>{{ row.project_name }}</strong>
                  <CreditDonut mini :segments="segments(row)" :total="Number(row.quota)" :label="`${row.project_name} 实际开销概览`" />
                </div>
              </th>
              <td class="project-amounts">
                <strong>{{ row.charged }} / {{ row.quota }}</strong>
                <small class="muted">可用 {{ row.spendable }} 积分</small>
                <small v-if="overQuota !== '0.000'" class="error over-quota">超额 {{ overQuota }} 积分</small>
              </td>
              <td><button type="button" class="button ghost detail-button" @click="openProjectDialog(row.project_id, $event)">查看详情</button></td>
            </tr>
          </tbody>
        </table>
        <EmptyState v-else-if="loaded && !loading && !error && !partial" title="暂无项目花费数据" />
      </LoadingRegion>
    </section>

    <AppDialog
      :open="Boolean(expanded)"
      :title="`${expanded?.project_name || ''} · 项目监控`"
      description="查看所选账月的成员开销、模型用量与北辰回执。"
      wide
      @update:open="updateProjectDialog"
    >
      <div v-if="expanded" class="project-monitor-dialog">
        <div class="usage-summary usage-dialog-summary dialog-stats">
          <div class="usage-stat">项目月额度<strong>{{ expanded.quota }}</strong></div>
          <div class="usage-stat">已发给学生<strong>{{ expanded.allocated }}</strong></div>
          <div class="usage-stat">可再分配<strong>{{ expanded.available }}</strong></div>
          <div class="usage-stat">
            可用额度<strong>{{ expanded.spendable }}</strong>
            <small v-if="Number(expanded.in_flight_credits) > 0">在途 {{ expanded.in_flight_credits }}</small>
            <small v-if="expanded.pending_review">{{ pendingReviewReserveLabel(expanded.pending_review_credits) }}</small>
          </div>
          <div class="usage-stat highlight">已扣积分<strong>{{ expanded.charged }}</strong></div>
        </div>

        <section class="dialog-section">
          <div class="section-heading">
            <div>
              <h2>成员用量</h2>
              <p class="muted">点击成员查看各模型调用明细</p>
            </div>
            <span class="section-badge">{{ expanded.members.length }} 人</span>
          </div>
          <div v-if="expanded.members.length" class="spend-member-grid">
            <article v-for="member in expanded.members" :key="member.user_id" class="spend-member-card">
              <div class="member-card-top">
                <div class="spend-member-identity">
                  <span class="member-avatar" aria-hidden="true">{{ initials(member.user_name) }}</span>
                  <div class="member-card-copy">
                    <h3>{{ member.user_name }}<small v-if="member.student_status === 'disabled'" class="muted"> · 已停用</small></h3>
                    <div class="member-metrics">
                      <span>月额度 <strong>{{ member.quota }}</strong></span>
                      <span>已用 <strong>{{ member.credits }}</strong></span>
                      <span>{{ quotaBalance(member.quota, member.credits, member.available).label }} <strong>{{ quotaBalance(member.quota, member.credits, member.available).amount }}</strong></span>
                      <BeichenReceiptSpend :spend="member" />
                    </div>
                    <div class="quota-progress member-progress" aria-hidden="true">
                      <span :style="{ width: `${usagePercent(member.credits, member.quota)}%` }"></span>
                    </div>
                  </div>
                </div>
                <button type="button" class="button primary member-detail-btn" @click="openMemberDetail(expanded.project_id, member.user_id, $event)">查看详情</button>
              </div>
              <div v-if="memberModelRows(member).length" class="model-chip-list">
                <span v-for="model in memberModelRows(member).slice(0, 4)" :key="model.id" class="model-chip">
                  {{ model.name }} · {{ model.calls ?? 0 }} 次
                </span>
                <span v-if="memberModelRows(member).length > 4" class="model-chip muted-chip">+{{ memberModelRows(member).length - 4 }}</span>
              </div>
            </article>
          </div>
          <EmptyState v-else title="暂无成员用量" description="该项目本月还没有学生活跃用量" />
        </section>

        <section class="dialog-section project-total-section">
          <div class="section-heading">
            <h2>项目总用量</h2>
          </div>
          <div class="project-total-layout">
            <div class="usage-chart-card project-total-chart">
              <CreditDonut
                :segments="segments(expanded)"
                :total="Number(expanded.quota)"
                :label="`${expanded.project_name} 按模型拆分的实际开销`"
              />
            </div>
            <div v-if="expanded.models.length || expanded.free_models.length" class="model-table-wrap table-scroll" role="region" aria-label="项目模型用量明细" tabindex="0">
              <table class="usage-table project-model-table">
                <caption class="table-caption"><strong>项目模型用量明细</strong></caption>
                <thead>
                  <tr>
                    <th scope="col">模型</th>
                    <th scope="col" class="numeric-cell">学校已用积分</th>
                    <th scope="col" class="numeric-cell">调用次数</th>
                    <th scope="col" class="numeric-cell">北辰回执</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="model in expanded.models" :key="model.id">
                    <th scope="row">{{ model.name }}</th>
                    <td class="numeric-cell">{{ model.credits }}</td>
                    <td class="numeric-cell"><span class="call-pill">{{ model.calls ?? 0 }}</span></td>
                    <td class="numeric-cell"><BeichenReceiptSpend :spend="model" /></td>
                  </tr>
                  <tr v-for="model in expanded.free_models" :key="`zero-${model.id}`">
                    <th scope="row">
                      {{ model.name }}
                      <span class="zero-call-label">零额调用</span>
                    </th>
                    <td class="numeric-cell">{{ model.credits }}</td>
                    <td class="numeric-cell"><span class="call-pill">{{ model.calls ?? 0 }}</span></td>
                    <td class="numeric-cell"><BeichenReceiptSpend :spend="model" /></td>
                  </tr>
                  <tr v-if="Number(expanded.pending) > 0" class="remaining-row">
                    <th scope="row">在途及待核预留</th>
                    <td class="numeric-cell">{{ expanded.pending }}</td>
                    <td class="numeric-cell" colspan="2">—</td>
                  </tr>
                  <tr v-if="Number(expanded.spendable) > 0" class="remaining-row">
                    <th scope="row">可用额度</th>
                    <td class="numeric-cell">{{ expanded.spendable }}</td>
                    <td class="numeric-cell" colspan="2">—</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <EmptyState v-else class="project-empty-side" title="暂无项目模型用量" />
          </div>
        </section>
      </div>
    </AppDialog>

    <AppDialog
      :open="Boolean(memberDetail)"
      :title="`${memberDetail?.user_name || ''} · ${memberProject?.project_name || ''} · 成员用量`"
      description="查看该学生在本项目的积分、北辰回执和各 Key 的模型明细。"
      wide
      @update:open="updateMemberDialog"
    >
      <div v-if="memberDetail" class="project-monitor-dialog">
        <div class="member-detail-hero">
          <span class="member-avatar member-avatar-large" aria-hidden="true">{{ initials(memberDetail.user_name) }}</span>
          <div class="member-detail-copy">
            <h3>{{ memberDetail.user_name }}</h3>
            <div class="member-hero-stats">
              <span>月额度 <strong>{{ memberDetail.quota }}</strong></span>
              <span>已用 <strong>{{ memberDetail.credits }}</strong></span>
              <span v-if="memberDetail.pending_review">有调用待核账 · {{ pendingReviewReserveLabel(memberDetail.pending_review_credits) }}</span>
              <span>{{ quotaBalance(memberDetail.quota, memberDetail.credits, memberDetail.available).label }} <strong>{{ quotaBalance(memberDetail.quota, memberDetail.credits, memberDetail.available).amount }}</strong></span>
              <BeichenReceiptSpend :spend="memberDetail" />
              <span>{{ memberModelRows(memberDetail).length }} 个模型</span>
            </div>
            <div class="quota-progress member-progress" aria-hidden="true">
              <span :style="{ width: `${usagePercent(memberDetail.credits, memberDetail.quota)}%` }"></span>
            </div>
          </div>
        </div>

        <section class="dialog-section member-detail-section">
          <div class="section-heading compact">
            <h2>模型调用明细</h2>
          </div>
          <div v-if="memberModelRows(memberDetail).length" class="table-scroll" role="region" aria-label="成员模型调用明细" tabindex="0">
            <table class="usage-table member-model-table">
              <thead>
                <tr>
                  <th scope="col">模型</th>
                  <th scope="col" class="numeric-cell">学校已用积分</th>
                  <th scope="col" class="numeric-cell">调用次数</th>
                  <th scope="col" class="numeric-cell">北辰回执</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="model in memberModelRows(memberDetail)" :key="model.id">
                  <th scope="row">
                    <span class="model-name">{{ modelDisplayLine(model).title }}</span>
                    <span v-if="modelDisplayLine(model).subtitle" class="muted model-id">{{ modelDisplayLine(model).subtitle }}</span>
                  </th>
                  <td class="numeric-cell">{{ model.credits }}</td>
                  <td class="numeric-cell">{{ model.calls ?? 0 }}</td>
                  <td class="numeric-cell"><BeichenReceiptSpend :spend="model" /></td>
                </tr>
              </tbody>
            </table>
          </div>
          <EmptyState v-else title="暂无模型调用" description="该成员本月还没有产生模型调用记录" />
        </section>

        <section v-if="memberDetail.keys.length" class="dialog-section member-detail-section">
          <div class="section-heading compact">
            <h2>按 Key 拆分</h2>
          </div>
          <div class="member-key-blocks">
            <article v-for="key in memberDetail.keys" :key="key.id" class="member-key-block">
              <div class="member-key-head">
                <strong>{{ key.name }}</strong>
                <span class="muted">已用 {{ key.used }} credits<template v-if="key.pending_review"> · 有调用待核账 · {{ pendingReviewReserveLabel(key.pending_review_credits) }}</template></span>
              </div>
              <div v-if="key.models.length" class="table-scroll" role="region" :aria-label="`${key.name} 模型用量`" tabindex="0">
                <table class="usage-table key-model-table">
                  <thead>
                    <tr>
                      <th scope="col">模型</th>
                      <th scope="col" class="numeric-cell">学校已用积分</th>
                      <th scope="col" class="numeric-cell">调用次数</th>
                      <th scope="col" class="numeric-cell">北辰回执</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr v-for="model in key.models" :key="model.id">
                      <th scope="row">{{ modelDisplayLine(model).title }}</th>
                      <td class="numeric-cell">{{ model.credits }}</td>
                      <td class="numeric-cell">{{ model.calls ?? 0 }}</td>
                      <td class="numeric-cell"><BeichenReceiptSpend :spend="model" /></td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <p v-else class="muted key-empty">暂无模型调用</p>
            </article>
          </div>
        </section>
      </div>
    </AppDialog>
  </section>
</template>

<style scoped>
.student-summary summary { cursor: pointer; font-weight: 700; }

.page-lead {
  margin: 0 0 14px;
}

.filter-panel {
  padding: 14px 18px;
}

.filter-toolbar {
  display: grid;
  grid-template-columns: minmax(9rem, .7fr) minmax(0, 1fr) minmax(0, 1.3fr) auto;
  gap: 12px;
  align-items: end;
}

.filter-toolbar label {
  min-width: 0;
}

.filter-actions {
  display: flex;
  gap: 8px;
}

.filter-actions .button {
  flex: 1;
  white-space: nowrap;
}

.project-spend-table,
.table-scroll .usage-table {
  display: table;
}

.project-spend-table th,
.project-spend-table td {
  vertical-align: middle;
}

.project-spend-table tbody th {
  white-space: normal;
  overflow-wrap: anywhere;
}

.project-name-cell {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 10px;
}

.project-name-cell strong {
  min-width: 0;
  color: var(--ink);
  font-size: 14px;
}

.project-name-cell :deep(.credit-chart.mini .credit-donut) {
  width: 52px;
  height: 52px;
  min-width: 0;
}

.project-amounts {
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}

.project-amounts small,
.dialog-stats small {
  display: block;
}

.detail-button {
  white-space: nowrap;
}

.project-monitor-dialog,
:global(.dialog-content:has(> .project-monitor-dialog) > .dialog-title) {
  overflow-wrap: anywhere;
}

.dialog-stats .usage-stat.highlight {
  border-color: rgba(108, 76, 232, 0.18);
  background: rgba(108, 76, 232, 0.06);
}

.dialog-stats .usage-stat.highlight strong {
  color: #5d42c7;
}

.dialog-section {
  margin-top: 24px;
  padding: 18px;
  border: 1px solid rgba(83, 99, 136, 0.12);
  border-radius: 16px;
  background: rgba(255, 255, 255, 0.72);
}

.project-total-section {
  background: linear-gradient(135deg, rgba(255, 255, 255, 0.96), rgba(247, 248, 253, 0.88));
}

.section-heading {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 16px;
}

.section-heading h2 {
  margin: 0 0 4px;
  font-size: 16px;
}

.section-heading p {
  margin: 0;
  font-size: 12px;
}

.section-badge {
  flex-shrink: 0;
  padding: 6px 10px;
  border-radius: 999px;
  background: rgba(108, 76, 232, 0.08);
  color: #6347ce;
  font-size: 12px;
  font-weight: 700;
}

.spend-member-grid {
  display: grid;
  gap: 14px;
}

.spend-member-card {
  display: grid;
  gap: 0;
  padding: 16px;
  border: 1px solid rgba(83, 99, 136, 0.12);
  border-radius: 14px;
  background: linear-gradient(135deg, rgba(255, 255, 255, 0.96), rgba(247, 248, 253, 0.88));
  box-shadow: 0 8px 22px rgba(29, 38, 73, 0.04);
}

.member-card-top {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.spend-member-identity {
  display: flex;
  align-items: flex-start;
  gap: 12px;
  flex: 1;
  min-width: 0;
}

.spend-member-card .member-avatar {
  flex: 0 0 42px;
}

.member-card-copy {
  flex: 1;
  min-width: 0;
}

.member-card-copy h3 {
  margin: 2px 0 8px;
  font-size: 16px;
}

.member-metrics {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 14px;
  color: var(--ink-soft);
  font-size: 12px;
}

.member-metrics strong {
  color: var(--ink);
}

.member-progress {
  margin-top: 10px;
}

.member-detail-btn {
  flex-shrink: 0;
}

.model-chip-list {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 14px;
  padding-top: 14px;
  border-top: 1px solid rgba(83, 99, 136, 0.08);
}

.model-chip-list.compact {
  margin-top: 10px;
  padding-top: 0;
  border-top: 0;
}

.model-chip {
  display: inline-flex;
  align-items: center;
  padding: 6px 10px;
  border-radius: 999px;
  background: rgba(108, 76, 232, 0.08);
  color: #5d42c7;
  font-size: 11px;
  font-weight: 650;
  line-height: 1.2;
}

.model-chip.muted-chip {
  background: rgba(83, 99, 136, 0.08);
  color: var(--ink-soft);
}

.project-total-layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 18px;
}

.project-total-chart {
  position: relative;
  margin: 0;
  overflow: hidden;
}

.project-total-chart :deep(.credit-chart) {
  grid-template-columns: minmax(150px, 190px) minmax(0, 1fr);
  align-items: center;
  width: 100%;
}

.project-total-chart :deep(.credit-donut) {
  width: 190px;
  height: 190px;
  min-width: 150px;
}

.project-total-chart :deep(.credit-legend) {
  min-width: 0;
}

.table-scroll {
  min-width: 0;
  overflow-x: auto;
}

.model-table-wrap {
  padding: 14px;
  border: 1px solid rgba(83, 99, 136, 0.1);
  border-radius: 14px;
  background: rgba(255, 255, 255, 0.82);
}

.project-model-table {
  margin: 0;
}

.call-pill {
  display: inline-flex;
  min-width: 34px;
  justify-content: center;
  padding: 4px 8px;
  border-radius: 999px;
  background: rgba(108, 76, 232, 0.1);
  color: #5d42c7;
  font-size: 12px;
  font-weight: 700;
}

.zero-call-label {
  display: inline-flex;
  margin-left: 8px;
  padding: 2px 8px;
  border-radius: 999px;
  background: rgba(154, 106, 23, 0.1);
  color: #9a6a17;
  font-size: 10px;
  font-weight: 700;
  vertical-align: middle;
}

.remaining-row th,
.remaining-row td {
  color: var(--ink-soft);
}

.member-detail-hero {
  display: flex;
  align-items: flex-start;
  gap: 14px;
  margin-bottom: 18px;
  padding: 16px;
  border: 1px solid rgba(83, 99, 136, 0.12);
  border-radius: 14px;
  background: rgba(249, 250, 253, 0.88);
}

.member-avatar-large {
  flex: 0 0 48px;
  width: 48px;
  height: 48px;
  font-size: 18px;
}

.member-detail-copy {
  flex: 1;
  min-width: 0;
}

.member-detail-copy h3 {
  margin: 0 0 8px;
  font-size: 18px;
}

.member-hero-stats {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 16px;
  margin-bottom: 10px;
  color: var(--ink-soft);
  font-size: 13px;
}

.member-hero-stats strong {
  color: var(--ink);
}

.member-detail-section {
  margin-top: 16px;
}

.section-heading.compact {
  margin-bottom: 12px;
}

.section-heading.compact h2 {
  margin: 0;
}

.member-model-table th[scope='row'] {
  font-weight: 600;
}

.model-name {
  display: block;
}

.model-id {
  display: block;
  margin-top: 2px;
  font-size: 12px;
}

.member-key-blocks {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 12px;
}

.member-key-block {
  padding: 14px;
  border: 1px solid rgba(83, 99, 136, 0.1);
  border-radius: 12px;
  background: rgba(255, 255, 255, 0.82);
}

.member-key-head {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 10px;
}

.key-model-table {
  margin: 0;
}

.key-empty {
  margin: 0;
  font-size: 12px;
}

.project-empty-side {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 220px;
  padding: 14px;
  border: 1px dashed rgba(83, 99, 136, 0.18);
  border-radius: 14px;
}

@media (max-width: 900px) {
  .filter-toolbar {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .member-card-top {
    flex-direction: column;
  }

  .member-detail-btn {
    width: 100%;
  }

  .project-total-chart :deep(.credit-chart) {
    grid-template-columns: 1fr;
    justify-items: center;
  }
}

@media (max-width: 560px) {
  .filter-toolbar {
    grid-template-columns: minmax(0, 1fr);
  }

  .project-list {
    padding: 12px;
  }

  .project-spend-table {
    table-layout: fixed;
  }

  .project-spend-table th,
  .project-spend-table td {
    padding: 8px 4px;
  }

  .project-spend-table thead th {
    white-space: normal;
  }

  .project-spend-table thead th:first-child {
    width: 30%;
  }

  .project-spend-table thead th:last-child {
    width: 5rem;
  }

  .project-name-cell {
    flex-direction: column;
    align-items: flex-start;
  }

  .project-name-cell :deep(.credit-chart.mini .credit-donut) {
    width: 42px;
    height: 42px;
  }

  .detail-button {
    padding-inline: 6px;
  }

  .dialog-section {
    padding: 12px;
  }
}
</style>
