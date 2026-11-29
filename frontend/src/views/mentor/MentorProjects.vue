<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { mentorAPI } from '../../api/mentor'
import type { Application, Organization, Project, ProjectUsage } from '../../api/types'
import { APIError } from '../../api/client'
import { schoolMonth } from '../../utils/format'
import StatusBadge from '../../components/StatusBadge.vue'
import AppDialog from '../../components/AppDialog.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import CreditDonut, { type CreditSegment } from '../../components/CreditDonut.vue'
import { useLoadState } from '../../composables/useLoadState'
import { useToast } from '../../composables/useToast'

type MemberUsage = ProjectUsage['members'][number]

const orgs = ref<Organization[]>([])
const groups = ref<Array<{ org: Organization; projects: Project[] }>>([])
const applications = ref<Application[]>([])
const activeProject = ref<Project | null>(null)
const projectUsage = ref<ProjectUsage | null>(null)
const quotaKey = ref<{ id: string; name: string; quota: string; month: string } | null>(null)
const quota = ref('')
const month = ref(schoolMonth())
const error = ref('')
const usageError = ref('')
const quotaError = ref('')
const quotaSaving = ref(false)
const toast = useToast()
const loadState = useLoadState()
const usageLoadState = useLoadState()
let usageRequest = 0

async function load() {
  await loadState.run(async () => {
    try {
      orgs.value = await mentorAPI.organizations()
      groups.value = await Promise.all(orgs.value.map(async org => ({
        org,
        projects: await mentorAPI.projects(org.id),
      })))
      applications.value = await mentorAPI.applications()
      error.value = ''
    } catch (e) {
      error.value = msg(e)
    }
  })
}

async function apply(project: Project) {
  try {
    await mentorAPI.apply(project.id)
    toast.success('项目申请已提交')
    await load()
  } catch (e) {
    error.value = msg(e)
  }
}

async function showUsage(project: Project) {
  const request = ++usageRequest
  const selectedMonth = month.value
  if (activeProject.value?.id !== project.id || projectUsage.value?.month !== selectedMonth) projectUsage.value = null
  activeProject.value = project
  usageError.value = ''
  await usageLoadState.run(async () => {
    try {
      const result = await mentorAPI.usage(project.id, selectedMonth)
      if (request === usageRequest) projectUsage.value = result
    } catch (e) {
      if (request === usageRequest) usageError.value = msg(e)
    }
  })
}

function closeUsage() {
  activeProject.value = null
  usageRequest += 1
}

function openQuota(member: MemberUsage) {
  const key = firstAdjustableKey(member)
  if (!key || !projectUsage.value) return
  quotaKey.value = { id: key.id, name: member.user_name, quota: member.quota, month: projectUsage.value.month }
  quota.value = member.quota
  quotaError.value = ''
}

async function adjustQuota() {
  const target = quotaKey.value
  if (!target || quotaSaving.value) return
  quotaSaving.value = true
  quotaError.value = ''
  try {
    await mentorAPI.updateQuota(target.id, { monthly_credits: quota.value.trim(), expected_monthly_credits: target.quota, month: target.month })
    toast.success('学生月额度已调整')
    quotaKey.value = null
    if (activeProject.value) await showUsage(activeProject.value)
  } catch (e) {
    quotaError.value = msg(e)
  } finally {
    quotaSaving.value = false
  }
}

function firstAdjustableKey(member: MemberUsage) {
  if (!member.is_student || month.value !== schoolMonth() || projectUsage.value?.month !== month.value) return
  return member.keys.find(key => key.status === 'active' || key.status === 'approved')
}

function allocationSegments(usage: ProjectUsage): CreditSegment[] {
  return [
    ...usage.members.map(member => ({ name: member.user_name, value: Number(member.quota) })).filter(item => item.value > 0),
    { name: '可再分配', value: Number(usage.available), color: '#dfe3ec' },
  ]
}

function spendSegments(usage: ProjectUsage): CreditSegment[] {
  return [
    ...usage.members.map(member => ({ name: member.user_name, value: Number(member.credits), displayValue: member.credits })).filter(item => item.value > 0),
    ...(Number(usage.pending) > 0 ? [{ name: '在途及待核预留', value: Number(usage.pending), displayValue: usage.pending, color: '#c79b57' }] : []),
    { name: '可用额度', value: Number(usage.spendable), displayValue: usage.spendable, color: '#dfe3ec' },
  ]
}

function msg(e: unknown) {
  if (!(e instanceof APIError)) return '请求失败'
  return e.code === 'INVALID_STATE_TRANSITION' ? e.serverMessage : e.message
}

onMounted(load)
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div>
        <p class="eyebrow">MENTOR</p>
        <h1>项目管理</h1>
      </div>
      <button class="button secondary" @click="load">刷新</button>
    </div>
    <p v-if="error" class="error banner">{{ error }}</p>
    <LoadingRegion
      :initial-loading="loadState.initialLoading.value"
      :refreshing="loadState.refreshing.value"
      variant="split"
      label="正在加载项目和申请"
    >
      <section v-for="group in groups" :key="group.org.id" class="panel" style="margin-bottom:20px">
        <h2>{{ group.org.name }}</h2>
        <div class="grid two">
          <article v-for="project in group.projects" :key="project.id" class="panel">
            <div class="row">
              <strong>{{ project.name }}</strong>
              <StatusBadge :status="project.status" />
            </div>
            <p v-if="project.monthly_credit_quota != null">月额度 {{ project.monthly_credit_quota }}</p>
            <button v-if="project.is_responsible" class="button ghost" @click="showUsage(project)">查看额度与用量</button>
            <button
              v-else
              class="button primary"
              :disabled="project.status !== 'active' || project.application_status === 'pending'"
              @click="apply(project)"
            >
              {{ project.application_status === 'pending' ? '审核中' : '申请负责' }}
            </button>
          </article>
        </div>
      </section>
      <section class="panel">
        <h2>申请历史</h2>
        <article v-for="item in applications" :key="item.id" class="list-row">
          <strong>{{ item.project.name }}</strong>
          <StatusBadge :status="item.status" />
        </article>
      </section>
    </LoadingRegion>
  </section>

  <AppDialog
    :open="Boolean(activeProject)"
    :title="`${activeProject?.name || ''} · 额度与用量`"
    description="按北京时间查账。历史月份仅供查看。"
    wide
    @update:open="open => !open && closeUsage()"
  >
    <div class="row">
      <label>月份<input v-model="month" type="month" @change="activeProject && showUsage(activeProject)"></label>
    </div>
    <p v-if="usageError" class="error" role="alert">{{ usageError }}</p>
    <LoadingRegion
      :initial-loading="usageLoadState.initialLoading.value"
      :refreshing="usageLoadState.refreshing.value"
      variant="list"
      label="正在加载项目用量"
    >
      <template v-if="projectUsage">
        <div class="usage-summary usage-dialog-summary">
          <div class="usage-stat">项目月额度<strong>{{ projectUsage.quota }}</strong></div>
          <div class="usage-stat">已发给学生<strong>{{ projectUsage.allocated }}</strong></div>
          <div class="usage-stat">可再分配<strong>{{ projectUsage.available }}</strong></div>
          <div class="usage-stat">本月实际消耗<strong>{{ projectUsage.charged }}</strong></div>
          <div class="usage-stat">可用额度<strong>{{ projectUsage.spendable }}</strong><small>在途 {{ projectUsage.in_flight_credits }} · 待核预留 {{ projectUsage.pending_review_credits }}</small></div>
        </div>
        <div class="grid two">
          <section class="usage-chart-card">
            <h2>学生额度</h2>
            <CreditDonut
              :segments="allocationSegments(projectUsage)"
              :total="Number(projectUsage.quota)"
              :label="`${activeProject?.name || ''} 学生额度`"
            />
          </section>
          <section class="usage-chart-card">
            <h2>实际开销</h2>
            <CreditDonut
              :segments="spendSegments(projectUsage)"
              :total="Number(projectUsage.quota)"
              :label="`${activeProject?.name || ''} 实际开销`"
            />
          </section>
        </div>
        <section class="member-usage-section">
          <div class="member-usage-heading">
            <h2>成员用量</h2>
          </div>
          <div class="member-usage-cards">
            <article
              v-for="member in projectUsage.members"
              :key="member.user_id"
              class="member-usage-card member-usage-card--compact"
            >
              <header class="member-card-identity">
                <span class="member-avatar" aria-hidden="true">{{ member.user_name.slice(0, 1).toUpperCase() }}</span>
                <div>
                  <h3>{{ member.user_name }}</h3>
                  <p>月额度 {{ member.quota }} · 已用 {{ member.credits }} · 剩余 {{ member.available }}<template v-if="member.pending_review"> · 待核 {{ member.pending_review_calls }} 笔</template></p>
                </div>
                <button
                  v-if="firstAdjustableKey(member)"
                  class="button ghost"
                  @click="openQuota(member)"
                >
                  调整月额度
                </button>
              </header>
              <div v-if="member.keys.length" class="member-key-stack">
                <article v-for="key in member.keys" :key="key.id" class="member-key-row">
                  <div class="member-key-label">
                    <strong>{{ key.name }}</strong>
                    <StatusBadge :status="key.status" />
                    <small>已用 {{ key.used }} credits<template v-if="key.pending_review"> · 有调用待核账</template></small>
                  </div>
                </article>
              </div>
            </article>
          </div>
        </section>
      </template>
    </LoadingRegion>
  </AppDialog>

  <AppDialog
    :open="Boolean(quotaKey)"
    :title="`调整 ${quotaKey?.name || ''} 月额度`"
    description="提交时会核对账月和当前额度。出现冲突时请重新读取用量。"
    @update:open="open => !open && !quotaSaving && (quotaKey = null)"
  >
    <label>新月额度（{{ quotaKey?.month }}）<input v-model="quota" inputmode="decimal" :disabled="quotaSaving"></label>
    <p v-if="quotaError" class="error" role="alert">{{ quotaError }}</p>
    <button class="button primary" :disabled="quotaSaving" @click="adjustQuota">确认调额</button>
  </AppDialog>
</template>
