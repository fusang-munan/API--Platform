<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { APIError, apiErrorMessage } from '../../api/client'
import { canApplyForModel, hasCallPrice, schoolReferencePrice, schoolReferenceRates } from '../../api/modelAvailability'
import { studentAPI, type StudentApplicationProject, type StudentModelApplication, type StudentModelCandidate } from '../../api/student'
import type { Organization } from '../../api/types'
import AppDialog from '../../components/AppDialog.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import { bindingAdapterMeta } from '../../utils/bindingAdapters'
import { formatTokens } from '../../utils/credits'
import { studentProjectBlockNote, studentProjectLabel } from '../../utils/studentModels'

const pageSize = 12
const catalog = shallowRef<StudentModelCandidate[]>([])
const organizations = ref<Organization[]>([])
const catalogReady = ref(false)
const catalogLoading = ref(false)
const catalogError = ref('')
const query = ref('')
const group = ref<'all' | 'allowed'>('all')
const page = ref(1)
const catalogHeading = ref<HTMLElement>()
let catalogRead: AbortController | undefined

const allowed = computed(() => catalog.value.filter(model => model.allowed_projects?.length))
const grantsIncomplete = computed(() => catalog.value.some(model => !Array.isArray(model.allowed_projects)))
const matches = computed(() => {
  const search = query.value.trim().toLowerCase()
  const rows = group.value === 'all' ? catalog.value : allowed.value
  return rows.filter(model => [model.model_id, model.display_name, model.description]
    .some(text => text?.toLowerCase().includes(search)))
})
const pages = computed(() => Math.max(1, Math.ceil(matches.value.length / pageSize)))
const shown = computed(() => matches.value.slice((page.value - 1) * pageSize, page.value * pageSize).map(model => {
  const price = schoolReferencePrice(model.model_id, model.raw_entry?.student_offers)
  return { model, price: price && { ...price, rates: schoolReferenceRates(price.quote, price.band) } }
}))

watch([query, group], () => { page.value = 1 })
watch(pages, count => { page.value = Math.min(page.value, count) })

function refreshCatalog() {
  catalogRead?.abort()
  const read = new AbortController()
  catalogRead = read
  catalogLoading.value = true
  catalogError.value = ''
  void studentAPI.organizations(read.signal).then(rows => {
    if (!read.signal.aborted) organizations.value = rows
  }).catch(() => { /* The directory still identifies projects by organization ID. */ })
  void studentAPI.modelCatalog('', 1, 1, read.signal).then(response => {
    if (read.signal.aborted) return
    if (!Array.isArray(response.directory?.models)) {
      catalogError.value = '目录响应缺少完整的模型列表，请刷新后重试。'
      return
    }
    catalog.value = response.directory.models
    catalogReady.value = true
  }).catch(() => {
    if (!read.signal.aborted) catalogError.value = '模型目录读取失败，请刷新后重试。'
  }).finally(() => {
    if (!read.signal.aborted) catalogLoading.value = false
  })
}

const application = shallowRef<{ model: StudentModelCandidate }>()
const projectGroups = ref<{ organization: Organization; projects: StudentApplicationProject[] }[]>([])
const projectID = ref('')
const mentorID = ref('')
const note = ref('')
const projectLoading = ref(false)
const projectError = ref('')
const submitError = ref('')
const submitting = ref(false)
const submitted = shallowRef<StudentModelApplication>()
const successNotice = ref<HTMLElement>()
let projectRead: AbortController | undefined
let returnFocus: HTMLElement | undefined

const selectedProject = computed(() => projectGroups.value.flatMap(item => item.projects)
  .find(project => project.id === projectID.value))
const grantedProjectIDs = computed(() => new Set(application.value?.model.allowed_projects?.map(project => project.id)))
const hasProjectOptions = computed(() => projectGroups.value.some(item =>
  item.projects.some(project => !projectOptionNote(project)),
))
const canApplyForCurrentModel = computed(() => {
  const modelID = application.value?.model.school_model_id
  const current = modelID && catalog.value.find(model => model.school_model_id === modelID)
  return Boolean(current && canApplyForModel(current))
})
const canSubmit = computed(() => {
  const project = selectedProject.value
  return Boolean(canApplyForCurrentModel.value && project && !projectOptionNote(project) &&
    project.mentors?.some(mentor => mentor.id === mentorID.value))
})

function projectOptionNote(project: StudentApplicationProject) {
  if (project.apply_blocked_reason === 'STUDENT_PROJECT_ACCESS_INACTIVE') return '先完成该项目的 Key 审批'
  return grantedProjectIDs.value.has(project.id) ? '已允许' : studentProjectBlockNote(project)
}

async function loadProjects() {
  projectRead?.abort()
  const read = new AbortController()
  projectRead = read
  projectGroups.value = []
  projectID.value = ''
  mentorID.value = ''
  projectError.value = ''
  projectLoading.value = true
  try {
    const orgs = await studentAPI.organizations(read.signal)
    if (read.signal.aborted) return
    organizations.value = orgs
    const results = await Promise.allSettled(orgs.map(async organization => ({
      organization,
      projects: await studentAPI.projects(organization.id, read.signal, 'model'),
    })))
    if (read.signal.aborted) return
    for (const result of results) {
      if (result.status === 'fulfilled' && result.value.projects.length) projectGroups.value.push(result.value)
    }
    const failed = results.filter(result => result.status === 'rejected').length
    if (failed) projectError.value = `有 ${failed} 个组织的项目读取失败。`
  } catch {
    if (!read.signal.aborted) projectError.value = '组织列表读取失败。'
  } finally {
    if (!read.signal.aborted) projectLoading.value = false
  }
}

function openApplication(model: StudentModelCandidate, event: MouseEvent) {
  if (!canApplyForModel(model) || !(event.currentTarget instanceof HTMLElement)) return
  const trigger = event.currentTarget
  application.value = { model }
  returnFocus = trigger
  note.value = ''
  submitError.value = ''
  submitted.value = undefined
  void loadProjects()
}

function closeApplication() {
  projectRead?.abort()
  application.value = undefined
}

function restoreFocus(event: Event) {
  event.preventDefault()
  const target = returnFocus?.isConnected ? returnFocus : catalogHeading.value
  target?.focus()
}

async function submitApplication() {
  const current = application.value
  const schoolModelID = current?.model.school_model_id
  if (!schoolModelID || !canSubmit.value || submitting.value) return
  submitting.value = true
  submitError.value = ''
  try {
    const result = await studentAPI.submitModelApplication({
      school_model_id: schoolModelID,
      project_id: projectID.value,
      mentor_id: mentorID.value,
      ...(note.value.trim() ? { note: note.value.trim() } : {}),
    })
    if (application.value === current) {
      submitted.value = result
      await nextTick()
      successNotice.value?.focus()
    }
  } catch (caught) {
    if (application.value !== current) return
    if (caught instanceof APIError && caught.code === 'INVALID_STATE_TRANSITION') {
      const details = caught.details
      submitError.value = details && 'reason' in details && details.reason === 'STUDENT_PROJECT_ACCESS_INACTIVE'
        ? '你尚未取得该项目的学生成员资格，请先完成该项目的 Key 申请审批。'
        : '该项目已有模型授权或待审核的申请，请查看模型申请记录。'
    } else {
      submitError.value = apiErrorMessage(caught, '模型申请提交失败，请重试。')
    }
  } finally {
    submitting.value = false
  }
}

onMounted(() => {
  refreshCatalog()
  window.addEventListener('nebula:refresh', refreshCatalog)
})
onBeforeUnmount(() => {
  closeApplication()
  catalogRead?.abort()
  window.removeEventListener('nebula:refresh', refreshCatalog)
})
</script>

<template>
  <section class="page student-models">
    <section ref="catalogHeading" class="panel catalog-panel" aria-label="模型目录" tabindex="-1">
      <div class="catalog-controls">
        <div class="catalog-groups" role="group" aria-label="模型分组">
          <button class="button" type="button" :class="group === 'all' ? 'secondary' : 'ghost'"
            :aria-pressed="group === 'all'" @click="group = 'all'">所有</button>
          <button class="button" type="button" :class="group === 'allowed' ? 'secondary' : 'ghost'"
            :aria-pressed="group === 'allowed'" @click="group = 'allowed'">已允许</button>
        </div>
        <div class="catalog-actions">
          <RouterLink :to="{ name: 'student-api-keys', query: { tab: 'models' } }">我的模型申请</RouterLink>
          <button class="button ghost" type="button" :disabled="catalogLoading" @click="refreshCatalog">刷新</button>
        </div>
        <label class="catalog-search">
          <span class="sr-only">搜索模型名称或 ID</span>
          <input v-model="query" type="search" placeholder="搜索模型名称或 ID" maxlength="128">
        </label>
      </div>
      <p class="muted catalog-guide">选择模型、项目与该项目的项目导师即可申请，密钥另行申请。</p>
      <p v-if="catalogError" class="error banner" role="alert">
        {{ catalogError }}<template v-if="catalogReady"> 当前显示上次读取的目录。</template>
      </p>
      <LoadingRegion :initial-loading="catalogLoading && !catalogReady" :refreshing="catalogLoading && catalogReady" label="正在读取模型目录">
        <template v-if="catalogReady">
          <p v-if="group === 'allowed' && grantsIncomplete" class="error banner" role="alert">部分模型的允许项目信息未返回，请刷新目录。</p>
          <p v-if="!matches.length" class="muted" role="status">
            {{ query.trim() ? '没有匹配的模型。' : group === 'allowed' ?
              (grantsIncomplete ? '已返回的授权记录中没有模型。' : '你还没有已允许的模型。') : '学校目录暂无模型。' }}
          </p>
          <ul v-else class="catalog-list">
            <li v-for="{ model, price } in shown" :key="model.school_model_id || model.model_id" class="catalog-row" :data-model="model.model_id">
              <article class="catalog-model">
                <header>
                  <h2>{{ model.display_name || model.model_id }}</h2>
                  <code v-if="model.display_name && model.display_name !== model.model_id">{{ model.model_id }}</code>
                </header>
                <section class="model-quote" aria-label="积分报价">
                  <template v-if="price">
                    <p class="muted quote-caption">学校参考价 · {{ bindingAdapterMeta(price.quote.protocol).label }} · 积分 / 百万 Token</p>
                    <p v-if="price.band.max_input_tokens != null" class="muted">输入少于 {{ formatTokens(price.band.max_input_tokens) }} Token</p>
                    <dl class="featured-rates">
                      <div><dt>输入</dt><dd>{{ price.rates.input }}</dd></div>
                      <div><dt>输出</dt><dd>{{ price.rates.output }}</dd></div>
                      <div><dt>缓存命中</dt><dd>{{ price.rates.cacheHit }}</dd></div>
                    </dl>
                    <p v-if="price.rates.cacheHitFollowsUpstream" class="muted quote-caption">使用缓存读取时整笔按跟随价计费。</p>
                  </template>
                  <p v-else-if="hasCallPrice(model.raw_entry?.credits_per_call)" class="muted">{{ model.raw_entry.credits_per_call }} 积分 / 次</p>
                  <p v-else class="muted">可结算报价待核对</p>
                </section>
                <section class="catalog-projects" aria-label="允许项目">
                  <h3>允许项目</h3>
                  <ul v-if="model.allowed_projects?.length" class="project-names">
                    <li v-for="project in model.allowed_projects" :key="project.id">
                      {{ studentProjectLabel(project, organizations) }}
                    </li>
                  </ul>
                  <p v-else class="muted">{{ model.allowed_projects ? '尚无' : '授权信息未返回' }}</p>
                </section>
                <div class="catalog-model-action">
                  <button v-if="canApplyForModel(model)" type="button" class="button secondary"
                    :aria-label="`申请模型 ${model.display_name || model.model_id}`" @click="openApplication(model, $event)">申请模型</button>
                  <span v-else-if="!model.school_model_id" class="muted">校内模型编号未返回，无法提交申请。</span>
                </div>
              </article>
            </li>
          </ul>
          <nav v-if="pages > 1" class="catalog-pagination" aria-label="模型目录分页">
            <button class="button ghost" type="button" :disabled="page === 1" @click="page--">上一页</button>
            <span role="status">第 {{ page }} / {{ pages }} 页</span>
            <button class="button ghost" type="button" :disabled="page === pages" @click="page++">下一页</button>
          </nav>
        </template>
      </LoadingRegion>
    </section>

    <AppDialog :open="Boolean(application)" title="申请模型" description="选择使用模型的项目和负责审核的项目导师" content-class="student-dialog"
      @update:open="open => { if (!open) closeApplication() }" @close-auto-focus="restoreFocus">
      <template v-if="application">
        <p class="apply-model-name">{{ application.model.display_name || application.model.model_id }}</p>
        <template v-if="submitted">
          <p ref="successNotice" role="status" tabindex="-1">已提交给 {{ submitted.mentor.name }}{{ submitted.mentor.is_self ? '（本人，项目导师身份）' : '' }} 审核。</p>
          <RouterLink class="button primary" :to="{ name: 'student-api-keys', query: { tab: 'models' } }">查看模型申请</RouterLink>
        </template>
        <template v-else>
          <p v-if="projectLoading" class="muted" role="status">正在读取项目与项目导师…</p>
          <div v-if="projectError" class="error banner" role="alert">
            {{ projectError }} <button type="button" class="button ghost" @click="loadProjects">重读项目</button>
          </div>
          <p v-if="!projectLoading && !projectError && !hasProjectOptions" class="muted" role="status">当前没有可为该模型提交申请的项目。</p>
          <form @submit.prevent="submitApplication">
            <fieldset class="model-form" :disabled="submitting">
              <label>项目
                <select v-model="projectID" :disabled="projectLoading || !hasProjectOptions" required @change="mentorID = ''; submitError = ''">
                  <option value="" disabled>请选择项目</option>
                  <optgroup v-for="{ organization, projects } in projectGroups" :key="organization.id" :label="organization.name">
                    <option v-for="project in projects" :key="project.id" :value="project.id" :disabled="Boolean(projectOptionNote(project))">
                      {{ project.name }} · {{ organization.name }}{{ projectOptionNote(project) ? `（${projectOptionNote(project)}）` : '' }}
                    </option>
                  </optgroup>
                </select>
              </label>
              <label>本项目的审核项目导师
                <select v-model="mentorID" :disabled="!selectedProject" required>
                  <option value="" disabled>请选择项目导师</option>
                  <option v-for="mentor in selectedProject?.mentors" :key="mentor.id" :value="mentor.id">{{ mentor.name }}{{ mentor.is_self ? '（本人，项目导师身份）' : '' }}</option>
                </select>
              </label>
              <label>申请说明（选填）
                <textarea v-model="note" rows="3" maxlength="1000" />
              </label>
              <p v-if="submitError" class="error banner" role="alert">{{ submitError }}</p>
              <button class="button primary" type="submit" :disabled="!canSubmit || submitting">
                {{ submitting ? '提交中…' : '提交模型申请' }}
              </button>
            </fieldset>
          </form>
        </template>
      </template>
    </AppDialog>
  </section>
</template>

<style scoped>
.catalog-actions, .catalog-controls, .catalog-groups, .catalog-pagination { display: flex; flex-wrap: wrap; align-items: center; gap: .5rem; }
.catalog-controls { justify-content: space-between; }
.catalog-actions a { color: var(--primary-strong); font-size: .875rem; text-decoration: underline; text-underline-offset: .2em; }
.catalog-search { flex: 1 1 15rem; max-width: 24rem; margin: 0; }
.catalog-guide { margin: .75rem 0 0; }
.catalog-list { padding: 0; margin: .625rem 0 0; list-style: none; }
.catalog-row { padding: 1rem 0; border-top: 1px solid var(--line); }
.catalog-model {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.15fr) minmax(0, 1fr) auto;
  align-items: start;
  gap: .75rem 1rem;
  overflow-wrap: anywhere;
}
.catalog-model h2, .catalog-projects h3 { margin: 0 0 .125rem; font-size: 1rem; }
.catalog-model code, .project-names, .catalog-projects p { font-size: .875rem; }
.catalog-projects h3 { font-size: .875rem; }
.catalog-projects p, .project-names { margin: 0; }
.project-names { padding-left: 1.125rem; }
.catalog-model-action { justify-self: end; }
.model-quote p, .model-quote dl { margin: 0; }
.quote-caption { font-size: .875rem; }
.featured-rates, .featured-rates div { display: flex; flex-wrap: wrap; gap: .25rem 1rem; }
.featured-rates div { gap: .25rem; }
.featured-rates dt { color: var(--ink-soft); }
.featured-rates dd { margin: 0; font-weight: 650; font-variant-numeric: tabular-nums; }
.catalog-pagination { align-items: center; justify-content: center; padding-top: .5rem; }
.model-form { display: grid; gap: .75rem; margin: 0; padding: 0; border: 0; min-width: 0; }
.model-form label, .model-form p { margin: 0; }
.model-form select { width: 100%; min-width: 0; }
.apply-model-name { font-weight: 650; overflow-wrap: anywhere; }
@media (max-width: 1180px) {
  .catalog-model { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 590px) {
  .catalog-search { flex-basis: 100%; max-width: none; }
  .catalog-model { grid-template-columns: minmax(0, 1fr); }
  .catalog-model-action { justify-self: start; }
}
</style>
