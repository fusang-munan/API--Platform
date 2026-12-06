<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { mentorAPI } from '../api/mentor'
import type { Project, ProjectUsage } from '../api/types'
import { APIError } from '../api/client'

export type MentorResourceFilter = {
  project_id: string
  user_id: string
  api_key_id: string
  model_id: string
  status: string
}

const props = defineProps<{
  filter: MentorResourceFilter
  statusOptions: Array<{ value: string; label: string }>
  reloadKey?: number
}>()
const emit = defineEmits<{ error: [message: string] }>()
const projects = ref<Project[]>([])
const usage = ref<ProjectUsage | null>(null)
const loading = ref(false)
const projectError = ref('')
const usageError = ref('')
let usageRequest = 0

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value)
}

function projectOptions(value: unknown): { projects: Project[]; invalid: number } {
  if (!Array.isArray(value)) return { projects: [], invalid: 1 }
  const projects: Project[] = []
  let invalid = 0
  for (const item of value) {
    if (!isRecord(item) || typeof item.id !== 'string' || !item.id || typeof item.name !== 'string' || !item.name) {
      invalid += 1
      continue
    }
    if (item.is_responsible === true) projects.push(item as unknown as Project)
  }
  return { projects, invalid }
}

function usageOptions(value: unknown): { usage: ProjectUsage; invalid: number } {
  if (!isRecord(value) || !Array.isArray(value.members)) throw new Error('项目筛选范围数据格式异常')
  let invalid = 0
  const members = value.members.flatMap(member => {
    if (!isRecord(member) || typeof member.user_id !== 'string' || !member.user_id ||
      typeof member.user_name !== 'string' || !member.user_name) {
      invalid += 1
      return []
    }
    if (!Array.isArray(member.keys)) invalid += 1
    const keys = (Array.isArray(member.keys) ? member.keys : []).flatMap(key => {
      if (!isRecord(key) || typeof key.id !== 'string' || !key.id || typeof key.name !== 'string' || !key.name) {
        invalid += 1
        return []
      }
      if (!Array.isArray(key.models)) invalid += 1
      const models = (Array.isArray(key.models) ? key.models : []).flatMap(model => {
        if (!isRecord(model) || typeof model.id !== 'string' || !model.id || typeof model.name !== 'string' || !model.name) {
          invalid += 1
          return []
        }
        return [model]
      })
      return [{ ...key, models }]
    })
    return [{ ...member, keys }]
  })
  return { usage: { ...value, members } as unknown as ProjectUsage, invalid }
}

function optionWarning(scope: string, invalid: number) {
  return invalid > 0 ? `${scope}数据格式异常，已跳过 ${invalid} 个无法识别的选项` : ''
}
function publishOptionError() {
  emit('error', [projectError.value, usageError.value].filter(Boolean).join('；'))
}

const members = computed(() => Array.isArray(usage.value?.members) ? usage.value.members.filter(Boolean) : [])
const keys = computed(() => members.value
  .filter(member => !props.filter.user_id || member.user_id === props.filter.user_id)
  .flatMap(member => (Array.isArray(member.keys) ? member.keys.filter(Boolean) : [])
    .map(key => ({ ...key, user_name: member.user_name }))))
const models = computed(() => {
  const unique = new Map<string, string>()
  for (const key of keys.value) {
    if (props.filter.api_key_id && key.id !== props.filter.api_key_id) continue
    for (const model of Array.isArray(key.models) ? key.models : []) {
      if (typeof model?.id === 'string' && typeof model.name === 'string') unique.set(model.id, model.name)
    }
  }
  return [...unique].map(([id, name]) => ({ id, name })).sort((left, right) => left.name.localeCompare(right.name))
})

async function loadProjects() {
  projectError.value = ''
  publishOptionError()
  try {
    const organizations: unknown = await mentorAPI.organizations()
    if (!Array.isArray(organizations)) throw new Error('项目筛选项数据格式异常，请刷新页面重试')
    const organizationIDs = organizations.flatMap(organization =>
      isRecord(organization) && typeof organization.id === 'string' && organization.id ? [organization.id] : [])
    let invalid = organizations.length - organizationIDs.length
    const results = await Promise.allSettled(organizationIDs.map(id => mentorAPI.projects(id)))
    const available: Project[] = []
    for (const result of results) {
      if (result.status === 'rejected') {
        invalid += 1
        continue
      }
      const parsed = projectOptions(result.value)
      available.push(...parsed.projects)
      invalid += parsed.invalid
    }
    const sorted = available.sort((left, right) => left.name.localeCompare(right.name))
    if (!projects.value.length || !invalid) projects.value = sorted
    projectError.value = optionWarning('项目筛选项', invalid)
    publishOptionError()
  } catch (caught) {
    projectError.value = caught instanceof APIError ? caught.message : caught instanceof Error ? caught.message : '加载项目筛选项失败'
    publishOptionError()
  }
}

watch(() => props.filter.project_id, async (projectId, previousProjectId) => {
  const request = ++usageRequest
  if (previousProjectId !== undefined && projectId !== previousProjectId) {
    props.filter.user_id = ''
    props.filter.api_key_id = ''
    props.filter.model_id = ''
  }
  usage.value = null
  loading.value = Boolean(projectId)
  usageError.value = ''
  publishOptionError()
  if (!projectId) return
  try {
    const result: unknown = await mentorAPI.usage(projectId)
    if (request !== usageRequest) return
    const parsed = usageOptions(result)
    usage.value = parsed.usage
    usageError.value = optionWarning('项目成员、Key 或模型筛选项', parsed.invalid)
    publishOptionError()
  } catch (caught) {
    if (request === usageRequest) {
      usageError.value = caught instanceof APIError ? caught.message : caught instanceof Error ? caught.message : '加载项目筛选范围失败'
      publishOptionError()
    }
  } finally {
    if (request === usageRequest) loading.value = false
  }
}, { immediate: true })

watch(() => props.reloadKey, () => { void loadProjects() })

function changeMember() {
  props.filter.api_key_id = ''
  props.filter.model_id = ''
}
function changeKey() { props.filter.model_id = '' }
onMounted(loadProjects)
</script>

<template>
  <div class="cascade-filter-grid">
    <label>项目<select v-model="filter.project_id"><option value="">全部负责项目</option><option v-for="project in projects" :key="project.id" :value="project.id">{{ project.name }}</option></select></label>
    <label>成员<select v-model="filter.user_id" :disabled="!filter.project_id || loading" @change="changeMember"><option value="">{{ filter.project_id ? '全部成员' : '请先选择项目' }}</option><option v-for="member in members" :key="member.user_id" :value="member.user_id">{{ member.user_name }}</option></select></label>
    <label>API Key<select v-model="filter.api_key_id" :disabled="!filter.project_id || loading" @change="changeKey"><option value="">{{ filter.project_id ? '全部 Key' : '请先选择项目' }}</option><option v-for="key in keys" :key="key.id" :value="key.id">{{ key.name }} · {{ key.user_name }}</option></select></label>
    <label>模型<select v-model="filter.model_id" :disabled="!filter.project_id || loading"><option value="">{{ filter.project_id ? '全部模型' : '请先选择项目' }}</option><option v-for="model in models" :key="model.id" :value="model.id">{{ model.name }}</option></select></label>
    <label>结果<select v-model="filter.status"><option value="">全部结果</option><option v-for="option in statusOptions" :key="option.value" :value="option.value">{{ option.label }}</option></select></label>
  </div>
</template>
