<script setup lang="ts">
import { computed, ref } from 'vue'
import type { TeacherStudentUsageDetail } from '../../api/teacherUsage'
import { formatPercent } from '../../utils/credits'
import { statusLabel } from '../../utils/format'
import TeacherUsageMetrics from './TeacherUsageMetrics.vue'
import TeacherStudentUsageCalls from './TeacherStudentUsageCalls.vue'

const props = defineProps<{ detail: TeacherStudentUsageDetail }>()
const keys = computed(() => props.detail.projects.flatMap(project =>
  project.keys.map(key => ({ project, key }))))
const expandedModelCalls = ref<string>()
const historyTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short', timeZone: 'Asia/Shanghai' })

function callSectionId(projectId: string, keyId: string, modelId: string) {
  return `${projectId}/${keyId}/${modelId}`
}

function toggleModelCalls(projectId: string, keyId: string, modelId: string) {
  const id = callSectionId(projectId, keyId, modelId)
  expandedModelCalls.value = expandedModelCalls.value === id ? undefined : id
}

function tokenLabel(value: string | null) {
  if (value == null) return '未回报'
  try { return BigInt(value).toLocaleString('zh-CN') } catch { return value }
}

function historyTokenLabel(value: number) {
  return value > 0 ? value.toLocaleString('zh-CN') : '—'
}
</script>

<template>
  <section class="usage-rollups" aria-label="用量合计">
    <div class="rollup-group" aria-label="项目合计">
      <h4>项目合计</h4>
      <ul>
        <li v-for="project in detail.projects" :key="project.project_id">
          <strong>{{ project.project_name || project.project_id }}</strong>
          <span>{{ project.used }} 积分 · {{ project.calls }} 次 · 在途 {{ project.in_flight_credits }} 积分</span>
          <TeacherUsageMetrics :usage="project" :credits="project.used" />
        </li>
      </ul>
    </div>
    <div class="rollup-group" aria-label="跨 Key 同模型合计">
      <h4>跨 Key 同模型合计</h4>
      <ul>
        <li v-for="model in detail.models" :key="model.id">
          <strong>{{ model.name || model.id }}</strong>
          <span>{{ model.credits }} 积分 · {{ model.calls }} 次</span>
          <TeacherUsageMetrics :usage="model" :credits="model.credits" />
        </li>
        <li v-if="!detail.models.length" class="muted">没有跨 Key 的模型账目</li>
      </ul>
    </div>
  </section>
  <section v-if="detail.historical_turns?.length" class="historical-turns" aria-label="历史只读轮次">
    <div class="historical-heading">
      <h4>历史只读轮次</h4>
      <span class="muted">原提示词与积分来自历史快照，不随账月筛选；现存调用数单独显示</span>
    </div>
    <ul>
      <li v-for="turn in detail.historical_turns" :key="turn.id">
        <div class="historical-meta">
          <strong>{{ turn.project_name }} · {{ turn.api_key_name }} · {{ turn.model_name }}</strong>
          <span>{{ historyTime.format(new Date(turn.started_at)) }}</span>
          <span>{{ turn.credits }} 积分 · {{ historyTokenLabel(turn.total_tokens) }} Token</span>
          <span>历史 {{ turn.call_count }} 次 · 现存 {{ turn.linked_call_count }} 笔</span>
          <span class="chip">历史只读 / 归属待核</span>
        </div>
        <pre class="historical-prompt">{{ turn.root_prompt }}</pre>
      </li>
    </ul>
  </section>
  <ul class="usage-detail" aria-label="按 Key 汇总">
    <li v-for="{ project, key } in keys" :key="`${project.project_id}/${key.id}`">
      <details class="key-detail">
        <summary>
          <span class="key-summary">
            <span class="key-identity">
              <strong>{{ key.name || key.id }}</strong>
              <small class="muted">{{ project.project_name || project.project_id }} · {{ key.status === 'unknown' ? '历史 Key' : statusLabel(key.status) }}</small>
            </span>
            <span><strong>{{ key.used }}</strong> 积分 · 在途 {{ key.in_flight_credits }} 积分</span>
            <span>{{ key.calls }} 次</span>
            <span class="detail-label">详情</span>
          </span>
        </summary>
        <div class="key-metrics">
          <TeacherUsageMetrics :usage="key" :credits="key.used" />
        </div>
        <ul class="model-list" :aria-label="`${key.name || key.id} 的模型用量`">
          <li v-for="model in key.models" :key="model.id">
            <strong>{{ model.name || model.id }}</strong>
            <TeacherUsageMetrics :usage="model" :credits="model.credits" />
            <span class="parts muted">
              <span>普通输入（净输入）{{ tokenLabel(model.tokens.input) }}</span>
              <span>输出 {{ tokenLabel(model.tokens.output) }}</span>
              <span>缓存读 {{ tokenLabel(model.tokens.cache_read) }}</span>
              <span>缓存写 {{ tokenLabel(model.tokens.cache_write) }}</span>
              <span>缓存命中率 {{ model.cache_hit_rate == null ? '无样本' : formatPercent(model.cache_hit_rate) }}</span>
            </span>
            <button class="button ghost call-toggle" type="button"
              :aria-expanded="expandedModelCalls === callSectionId(project.project_id, key.id, model.id)"
              @click="toggleModelCalls(project.project_id, key.id, model.id)">
              {{ expandedModelCalls === callSectionId(project.project_id, key.id, model.id) ? '收起单笔调用' : '查看单笔调用' }}
            </button>
            <TeacherStudentUsageCalls
              v-if="expandedModelCalls === callSectionId(project.project_id, key.id, model.id)"
              :user-id="detail.user_id" :scope="{ month: detail.month }" :project-id="project.project_id"
              :key-id="key.id" :model-id="model.id" :model-name="model.name || model.id" />
          </li>
        </ul>
      </details>
    </li>
  </ul>
</template>

<style scoped>
.usage-detail, .model-list { display: grid; gap: .5rem; padding: 0; margin: 0; list-style: none; }
.usage-rollups { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .5rem; margin-bottom: .65rem; }
.historical-turns { margin-bottom: .75rem; border: 1px solid var(--line); border-radius: .65rem; padding: .65rem .8rem; background: var(--surface); }
.historical-heading { display: flex; flex-wrap: wrap; align-items: baseline; gap: .4rem .8rem; }
.historical-heading h4 { margin: 0; }
.historical-turns ul { display: grid; gap: .5rem; margin: .55rem 0 0; padding: 0; list-style: none; }
.historical-turns li { display: grid; gap: .4rem; padding: .55rem .65rem; border-radius: .45rem; background: var(--primary-soft); }
.historical-meta { display: flex; flex-wrap: wrap; gap: .2rem .75rem; align-items: baseline; }
.historical-meta span { color: var(--ink-soft); font-variant-numeric: tabular-nums; }
.historical-prompt { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; }
.rollup-group { border: 1px solid var(--line); border-radius: .65rem; padding: .65rem .8rem; background: var(--surface); }
.rollup-group h4 { margin: 0 0 .4rem; }
.rollup-group ul { display: grid; gap: .35rem; margin: 0; padding: 0; list-style: none; }
.rollup-group li { display: flex; flex-wrap: wrap; gap: .2rem .75rem; overflow-wrap: anywhere; }
.rollup-group span { color: var(--ink-soft); font-variant-numeric: tabular-nums; }
.key-detail { border: 1px solid var(--line); border-radius: .65rem; background: var(--surface); }
summary {
  display: flex; align-items: center; gap: .5rem; padding: .65rem .8rem; cursor: pointer;
  overflow-wrap: anywhere; font-variant-numeric: tabular-nums;
}
summary::before {
  content: ''; flex: none; width: .45rem; height: .45rem; border: solid currentColor;
  border-width: 0 1px 1px 0; transform: rotate(-45deg);
}
.key-detail[open] summary::before { transform: rotate(45deg); }
.key-summary {
  flex: 1; min-width: 0; display: grid; align-items: center; gap: .25rem .8rem;
  grid-template-columns: minmax(0, 2fr) minmax(0, 1fr) minmax(0, .65fr) auto;
}
.key-identity small { display: block; margin-top: .2rem; }
.detail-label { color: var(--primary-strong); }
.key-metrics, .model-list { margin: 0 .8rem .65rem; }
.model-list li { display: grid; gap: .25rem; padding: .55rem .7rem; border-radius: .45rem; background: var(--primary-soft); overflow-wrap: anywhere; }
.parts { display: flex; flex-wrap: wrap; gap: .15rem .7rem; }
.call-toggle { justify-self: start; min-height: 2rem; padding: .25rem .5rem; }
@media (max-width: 560px) {
  .usage-rollups { grid-template-columns: 1fr; }
  .key-summary { grid-template-columns: repeat(2, minmax(0, 1fr)) auto; }
  .key-identity { grid-column: 1 / -1; }
}
</style>
