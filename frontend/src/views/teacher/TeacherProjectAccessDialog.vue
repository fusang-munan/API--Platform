<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { teacherAPI } from '../../api/teacher'
import type { LegacyProjectModelGrant, Project, ProjectAccessAudit } from '../../api/types'
import AppDialog from '../../components/AppDialog.vue'
import EmptyState from '../../components/EmptyState.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import AccessReviewQueue from '../../components/projectAccess/AccessReviewQueue.vue'
import { useAccessPages } from '../../composables/useAccessPages'
import { fullTime, statusLabel } from '../../utils/format'

const props = defineProps<{ project: Project }>()
const emit = defineEmits<{ close: [] }>()
const view = ref<'reviews' | 'audits' | 'legacy'>('reviews')
const { rows, cursor, loading, error, load } = useAccessPages<ProjectAccessAudit | LegacyProjectModelGrant>((before) =>
  view.value === 'audits' ? teacherAPI.projectAccessAudits(props.project.id, before) : teacherAPI.legacyProjectModelGrants(props.project.id, before),
)
const visibleRows = computed(() => rows.value.filter(row => view.value === 'legacy' ? 'disposition' in row : 'action' in row))
const actions: Record<string, string> = {
  submission_blocked: '提交受阻', reassigned: '改派申请', submitted: '提交申请', approved: '模型申请通过',
  rejected: '模型申请驳回', withdrawn: '学生撤回申请', granted: '授予模型', revoked: '撤销模型授权',
  legacy_backfilled: '回填历史授权', mentor_approved: '项目导师通过 Key', mentor_rejected: '项目导师驳回 Key',
  teacher_approved: '导师通过 Key', teacher_rejected: '导师驳回 Key',
}
const actorRoles = { student: '学生', mentor: '项目导师', teacher: '导师' }

function actorIdentity(row: ProjectAccessAudit) {
  if (!row.actor_role) return ''
  if (row.actor_role === 'mentor' && row.actor_user_id === row.student_id && row.subject_type === 'model_application') {
    if (row.action === 'reassigned') return '本人以项目导师身份改派'
    if (row.action === 'approved' || row.action === 'rejected') return '本人以项目导师身份审批'
  }
  return actorRoles[row.actor_role]
}
const dispositions: Record<string, string> = {
  backfilled: '已回填项目授权',
  multiple_live_keys: '同一项目有多把 Key，保留历史',
  inactive_key: 'Key 已失效或缺少可核验凭据',
  ineligible_project_student: '项目成员资格无效',
  inactive_model: '模型未发布或已停用',
}

function auditStatus(value: string, subject: string) {
  if (value === 'approved' && subject === 'model_application') return '已通过'
  if (value === 'revoked') return '已撤销'
  return statusLabel(value)
}

watch(view, () => { if (view.value !== 'reviews') void load() })
</script>

<template>
  <AppDialog
    :open="true"
    :title="`${project.name} · 申请与审计`"
    description="查看学生申请、改派和授权记录。"
    wide
    @update:open="open => !open && emit('close')"
  >
    <div class="access-sections" role="group" aria-label="项目申请和审计">
      <button type="button" class="button" :class="view === 'reviews' ? 'secondary' : 'ghost'" :aria-pressed="view === 'reviews'" @click="view = 'reviews'">学生申请</button>
      <button type="button" class="button" :class="view === 'audits' ? 'secondary' : 'ghost'" :aria-pressed="view === 'audits'" @click="view = 'audits'">权限审计</button>
      <button type="button" class="button" :class="view === 'legacy' ? 'secondary' : 'ghost'" :aria-pressed="view === 'legacy'" @click="view = 'legacy'">历史授权回填</button>
    </div>
    <AccessReviewQueue v-if="view === 'reviews'" role="teacher" :project-id="project.id" />
    <LoadingRegion
      v-else
      :initial-loading="loading && !visibleRows.length"
      :refreshing="loading && Boolean(visibleRows.length)"
      label="正在读取审计记录"
    >
      <ul v-if="visibleRows.length" class="audit-list">
        <li v-for="row in visibleRows" :key="row.id">
          <template v-if="'action' in row">
            <div class="audit-row"><strong>{{ actions[row.action] ?? '权限变更' }}</strong><time class="muted" :datetime="row.created_at">{{ fullTime(row.created_at) }}</time></div>
            <p v-if="actorIdentity(row)" class="muted">{{ actorIdentity(row) }}</p>
            <p v-if="row.reason">{{ row.reason }}</p>
            <details>
              <summary>查看记录详情</summary>
              <dl>
                <div><dt>学生 ID</dt><dd>{{ row.student_id }}</dd></div>
                <div v-if="row.actor_user_id"><dt>操作人 ID</dt><dd>{{ row.actor_user_id }}</dd></div>
                <div v-if="row.school_model_id"><dt>校内模型 ID</dt><dd>{{ row.school_model_id }}</dd></div>
                <div v-if="row.subject_id"><dt>记录对象 ID</dt><dd>{{ row.subject_id }}</dd></div>
                <div v-if="row.from_status"><dt>原状态</dt><dd>{{ auditStatus(row.from_status, row.subject_type) }}</dd></div>
                <div v-if="row.to_status"><dt>新状态</dt><dd>{{ auditStatus(row.to_status, row.subject_type) }}</dd></div>
                <div v-if="row.previous_mentor_id"><dt>原项目导师 ID</dt><dd>{{ row.previous_mentor_id }}</dd></div>
                <div v-if="row.mentor_id"><dt>项目导师 ID</dt><dd>{{ row.mentor_id }}</dd></div>
              </dl>
            </details>
          </template>
          <template v-else>
            <div class="audit-row"><strong>{{ row.model_id }}</strong><time class="muted" :datetime="row.recorded_at">{{ fullTime(row.recorded_at) }}</time></div>
            <p>{{ dispositions[row.disposition] ?? '已记录历史授权' }}</p>
            <details>
              <summary>查看记录详情</summary>
              <dl>
                <div><dt>学生 ID</dt><dd>{{ row.student_id }}</dd></div>
                <div><dt>校内模型 ID</dt><dd>{{ row.school_model_id }}</dd></div>
                <div><dt>Key 记录 ID</dt><dd>{{ row.api_key_id }}</dd></div>
              </dl>
            </details>
          </template>
        </li>
      </ul>
      <EmptyState v-else-if="!error" :title="view === 'audits' ? '暂无权限审计记录' : '暂无历史授权回填记录'" />
      <p v-if="error" class="error" role="alert">{{ error }}</p>
      <button v-if="cursor || error" type="button" class="button secondary audit-more" :disabled="loading" @click="load(!cursor)">
        {{ error ? '重试读取记录' : '加载更多' }}
      </button>
    </LoadingRegion>
  </AppDialog>
</template>

<style scoped>
.access-sections { display: flex; flex-wrap: wrap; gap: 8px; margin-bottom: 14px; }
.audit-list { list-style: none; padding: 0; margin: 0; overflow-wrap: anywhere; }
.audit-list li { border-bottom: 1px solid var(--line); padding-block: 12px; }
.audit-row { display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: 4px 12px; }
.audit-list p { margin: 4px 0; white-space: pre-wrap; }
.audit-list details { margin-top: 4px; font-size: 13px; }
.audit-list dl { margin: 6px 0 0; }
.audit-list dl > div { display: grid; grid-template-columns: 6em minmax(0, 1fr); gap: 4px; }
.audit-list dd { margin: 0; }
.audit-more { margin-top: 12px; }
</style>
