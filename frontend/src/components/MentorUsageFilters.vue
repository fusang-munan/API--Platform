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
}>()
const emit = defineEmits<{ error: [message: string] }>()
const projects = ref<Project[]>([])
const usage = ref<ProjectUsage | null>(null)
const loading = ref(false)
let usageRequest = 0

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
  try {
    const organizations = await mentorAPI.organizations()
    const results = await Promise.allSettled((Array.isArray(organizations) ? organizations.filter(Boolean) : [])
      .map(organization => mentorAPI.projects(organization.id)))
    projects.value = results.flatMap(result => result.status === 'fulfilled' && Array.isArray(result.value) ? result.value : [])
      .filter(project => project?.is_responsible && typeof project.name === 'string')
      .sort((left, right) => left.name.localeCompare(right.name))
    if (results.some(result => result.status === 'rejected')) emit('error', '部分项目筛选项加载失败，请刷新页面重试')
  } catch (caught) {
    emit('error', caught instanceof APIError ? caught.message : '加载项目筛选项失败')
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
  if (!projectId) return
  try {
    const result = await mentorAPI.usage(projectId)
    if (request === usageRequest) usage.value = result
  } catch (caught) {
    if (request === usageRequest) emit('error', caught instanceof APIError ? caught.message : '加载项目筛选范围失败')
  } finally {
    if (request === usageRequest) loading.value = false
  }
}, { immediate: true })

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
