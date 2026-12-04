<script setup lang="ts">
import { onBeforeUnmount, ref, useId, watch } from 'vue'
import { APIError } from '../../api/client'
import { mentorAPI } from '../../api/mentor'
import type { ProjectModelGrant } from '../../api/types'
import LoadingRegion from '../LoadingRegion.vue'
import { useToast } from '../../composables/useToast'
import { accessError } from '../../utils/projectAccess'

const props = defineProps<{ projectId: string; studentId: string; editable: boolean }>()
const emit = defineEmits<{ busy: [value: boolean] }>()
const rows = ref<ProjectModelGrant[]>([])
const loading = ref(true)
const loadError = ref('')
const target = ref<ProjectModelGrant | null>(null)
const comment = ref('')
const issue = ref('')
const saving = ref(false)
const headingId = useId()
const toast = useToast()
let revision = 0

async function load() {
  const request = ++revision
  loading.value = true
  loadError.value = ''
  try {
    const data = await mentorAPI.projectModelGrants(props.projectId, props.studentId)
    if (request === revision) rows.value = data
  } catch (error) {
    if (request === revision) loadError.value = accessError(error)
  } finally {
    if (request === revision) loading.value = false
  }
}

function choose(row: ProjectModelGrant | null) {
  if (saving.value) return
  target.value = row
  comment.value = ''
  issue.value = ''
}

async function save() {
  const row = target.value
  if (!row || !props.editable || saving.value || loading.value || loadError.value) return
  const action = row.revoked_at ? 'grant' : 'revoke'
  if (action === 'revoke' && !comment.value.trim()) {
    issue.value = '请填写撤销原因。'
    return
  }
  const request = revision
  saving.value = true
  emit('busy', true)
  issue.value = ''
  try {
    await mentorAPI.changeModelGrant(props.projectId, props.studentId, row.school_model_id, action, comment.value.trim())
    if (request !== revision) return
    target.value = null
    toast.success(action === 'grant' ? '模型授权已恢复' : '模型授权已撤销')
    await load()
  } catch (error) {
    if (request === revision) {
      issue.value = accessError(error)
      if (error instanceof APIError && [403, 404].includes(error.status)) {
        loadError.value = issue.value
        target.value = null
      }
    }
  } finally {
    saving.value = false
    emit('busy', false)
  }
}

watch(() => [props.projectId, props.studentId], () => {
  rows.value = []
  choose(null)
  void load()
}, { immediate: true })
onBeforeUnmount(() => { revision += 1 })
</script>

<template>
  <section class="project-grants" :aria-labelledby="headingId">
    <h3 :id="headingId">项目模型授权</h3>
    <LoadingRegion :initial-loading="loading && !rows.length" :refreshing="loading && Boolean(rows.length)" label="正在读取项目模型授权" :rows="2">
      <div v-if="loadError">
        <p class="error" role="alert">{{ loadError }}</p>
        <button type="button" class="button secondary" :disabled="loading || saving" @click="load">重新读取授权</button>
      </div>
      <template v-else>
        <ul v-if="rows.length" class="grant-list">
          <li v-for="row in rows" :key="row.id">
            <div class="grant-row">
              <div>
                <strong>{{ row.display_name || row.model_id }}</strong>
                <p v-if="row.revoked_at" class="muted">已撤销</p>
                <p v-else-if="!row.effective" class="muted">授权当前未生效</p>
              </div>
              <button v-if="editable && target?.id !== row.id" type="button" class="button ghost" :disabled="loading || saving" @click="choose(row)">
                {{ row.revoked_at ? '恢复授权' : '撤销授权' }}
              </button>
            </div>
            <form v-if="editable && target?.id === row.id" class="grant-confirm" @submit.prevent="save">
              <p class="muted">变更适用于该学生在本项目的所有 Key。</p>
              <label>{{ row.revoked_at ? '恢复原因（选填）' : '撤销原因' }}
                <textarea v-model="comment" rows="2" maxlength="1000" :required="!row.revoked_at" :disabled="saving"></textarea>
              </label>
              <p v-if="issue" class="error" role="alert">{{ issue }}</p>
              <div class="actions">
                <button type="button" class="button ghost" :disabled="saving" @click="choose(null)">取消</button>
                <button type="submit" class="button" :class="row.revoked_at ? 'primary' : 'danger'" :disabled="saving">
                  {{ saving ? '正在保存…' : row.revoked_at ? '确认恢复授权' : '确认撤销授权' }}
                </button>
              </div>
            </form>
          </li>
        </ul>
        <p v-else class="muted">暂无模型授权记录。</p>
      </template>
    </LoadingRegion>
  </section>
</template>

<style scoped>
.project-grants { min-width: 0; margin-block: 14px; }
.project-grants h3 { margin: 0 0 6px; font-size: 15px; }
.grant-list { margin: 0; padding: 0; list-style: none; }
.grant-list li { padding-block: 9px; border-bottom: 1px solid var(--line); }
.grant-row { display: flex; align-items: center; flex-wrap: wrap; justify-content: space-between; gap: 8px 16px; overflow-wrap: anywhere; }
.grant-row p { margin: 3px 0 0; }
.grant-confirm { margin: 8px 0; }
.grant-confirm .actions { margin-top: 8px; }
</style>
