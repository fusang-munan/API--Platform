<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import { beichenSchoolChannels, teacherAPI } from '../../api/teacher'
import type { BeichenSchoolChannel } from '../../api/teacher'
import type { BeichenModelAlias, BeichenModelAliasUpdate, BeichenOverview, BeichenRebindPlan, BindingAdapter, Provider, ProviderCredential } from '../../api/types'
import { APIError, get, post } from '../../api/client'
import StatusBadge from '../../components/StatusBadge.vue'
import AppDialog from '../../components/AppDialog.vue'
import LoadingRegion from '../../components/LoadingRegion.vue'
import { useLoadState } from '../../composables/useLoadState'
import { useToast } from '../../composables/useToast'
import BeichenReconcile from './BeichenReconcile.vue'
import BeichenLoginPanel from './BeichenLoginPanel.vue'
import { isBeichenProvider } from '../../utils/beichenModels'
import { bindingAdapterMeta } from '../../utils/bindingAdapters'
import { schoolDay } from '../../utils/format'

type KeyDraft = {
  id?: string
  label: string
  key: string
  status: 'active' | 'inactive'
  configured: boolean
}

type ChannelSyncState = 'inactive' | 'pending' | 'syncing' | 'ready' | 'failed'
type ChannelKey = {
  credential_id: string
  label: string
  status: ProviderCredential['status']
  sync: Record<'catalog' | 'prices' | 'billing' | 'usage', ChannelSyncState>
  identity?: ChannelSyncState
  school_channel?: string
}
type ChannelSwitch = {
  credentials: ChannelKey[]
  counts: { enabled_keys: number; enabled_models: number; maintenance_models: number; stale_routes: number }
  models: Array<{
    model: string
    ready_count: number
    losing_route_count: number
    loses_last_route: boolean
    routes: Array<{ adapter: BindingAdapter; upstream_model: string; credential_label: string | null; credential_id: string | null; ready: boolean; stale: boolean }>
  }>
  preview: (BeichenRebindPlan & {
    blockers: Array<{ school_model: string; adapter: BindingAdapter; code: string; message: string }>
  }) | null
}
type HealthAction = 'sync' | 'probe' | 'replace'
type ChannelCreation = 'independent' | 'replacement'

const rows = ref<Provider[]>([])
const route = useRoute()
const selectedProviderId = ref('')
const selectedProvider = computed(() => rows.value.find(provider => provider.id === selectedProviderId.value))
const beichenProvider = computed(() => {
  const provider = selectedProvider.value
  return provider && isBeichenProvider(provider.base_url) ? provider : undefined
})
const settingsOpen = ref(route?.query.settings === '1')
const settingsToggle = ref<HTMLButtonElement>()
const settingsHeading = ref<HTMLElement>()
const overview = shallowRef<BeichenOverview>()
const overviewLoading = ref(false)
const overviewError = ref('')
const providerLoadError = ref('')
let overviewRequest = 0
let dialogTrigger: HTMLElement | null = null
const aliasProvider = ref<Provider>()
const aliases = ref<BeichenModelAlias[]>([])
const aliasDraft = reactive<BeichenModelAlias>({ credential_id: null, upstream_model: '', school_model: '' })
const editingAlias = ref(false)
const readingAliases = ref(false)
const savingAlias = ref(false)
const aliasError = ref('')
let aliasRequest = 0
const channelProvider = ref<Provider>()
const channel = ref<ChannelSwitch>()
const channelFrom = ref('')
const channelTo = ref('')
const channelError = ref('')
const channelNotice = ref('')
const channelBusy = ref(false)
const channelReading = ref(false)
const channelCreation = ref<ChannelCreation>()
const newChannel = reactive({ label: '', key: '', schoolChannel: '' as BeichenSchoolChannel | '' })
let channelReadVersion = 0
let channelPoll: number | undefined
const healthDimensions = [['credential', '凭据'], ['catalog', '目录'], ['pricing', '报价'], ['probe', '探活']] as const
const healthActions: Record<typeof healthDimensions[number][0], HealthAction> = {
  credential: 'replace', catalog: 'sync', pricing: 'sync', probe: 'probe',
}
const healthActionLabels: Record<HealthAction, string> = { replace: '更换 Key', sync: '重新同步', probe: '重新探活' }
const syncDimensions = [['catalog', '目录'], ['prices', '报价'], ['billing', '倍率'], ['usage', '用量']] as const
const syncLabels: Record<ChannelSyncState, string> = {
  inactive: '已停用', pending: '等待同步', syncing: '同步中', ready: '已同步', failed: '同步失败',
}
const query = ref('')
const status = ref('')
const drawer = ref(false)
const editing = ref<Provider | null>(null)
const activeKeyIndex = ref(0)
const revealKey = ref(false)
const saving = ref(false)
const deleting = ref('')
const resetting = ref('')
const error = ref('')
const toast = useToast()
const loadState = useLoadState()
const form = reactive({ name: '', base_url: '', status: 'active' as 'active' | 'inactive' })
const keyRows = ref<KeyDraft[]>([])
const deletedCredentialIds = ref<string[]>([])
let loadVersion = 0

const filtered = computed(() => rows.value.filter(p => !isBeichenProvider(p.base_url) &&
  (!query.value || `${p.name} ${p.base_url}`.toLowerCase().includes(query.value.toLowerCase()))
  && (!status.value || p.status === status.value),
))

const activeKey = computed(() => keyRows.value[activeKeyIndex.value] ?? null)
const originalChannel = computed(() => channel.value?.credentials.find(key => key.credential_id === channelFrom.value))
const replacementChannel = computed(() => channel.value?.credentials.find(key => key.credential_id === channelTo.value))
const retirementImpact = computed(() => channel.value?.models.filter(model => model.losing_route_count > 0) ?? [])
const channelHealth = computed(() => (overview.value?.credentials ?? [])
  .filter(key => key.status === 'active' && key.health))
const healthyKeys = computed(() => channelHealth.value.filter(key => key.health?.available_dimensions === healthDimensions.length).length)
const workspaceUrl = computed(() => {
  const raw = overview.value?.maintenance_workspace?.launch_url
  if (typeof raw !== 'string' || !/^https:\/\/[^/@]+(?:\/|$)/i.test(raw)) return null
  // 只接受原始的主机和路径，拒绝参数、片段及浏览器会自动修正的分隔符。
  if (/[?#\\\s\u0000-\u001f\u007f]/u.test(raw)) return null
  try {
    const target = new URL(raw)
    // 同一主机即使端口不同，也可能收到学校的会话 Cookie。
    return target.hostname === window.location.hostname ? null : target.href
  } catch {
    return null
  }
})

function activeKeyCount(provider: Provider) {
  return (provider.credentials ?? []).filter(item => item.status === 'active').length
}

function modelManagement(providerId: string) {
  return { name: 'teacher-models', query: { provider_id: providerId } }
}

function rememberDialogTrigger(event: MouseEvent) {
  dialogTrigger = event.currentTarget as HTMLElement
}

function restoreDialogFocus(event: Event) {
  const target = dialogTrigger?.isConnected ? dialogTrigger : settingsToggle.value
  dialogTrigger = null
  if (!target) return
  event.preventDefault()
  target.focus()
}

function catalogSyncTime(provider: Provider) {
  return beijingTime(provider.last_catalog_sync?.synced_at)
}

function beijingTime(value?: string | null) {
  const date = value ? new Date(value) : null
  return date && Number.isFinite(date.getTime())
    ? new Intl.DateTimeFormat('zh-CN', {
      timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
    }).format(date)
    : '—'
}

function emptyKeyRow(): KeyDraft {
  return { label: '', key: '', status: 'active', configured: false }
}

function keyTabLabel(row: KeyDraft, index: number) {
  const label = row.label.trim()
  return label || `Key ${index + 1}`
}

function keyRowsFromProvider(credentials: ProviderCredential[] = []): KeyDraft[] {
  if (!credentials.length) return [emptyKeyRow()]
  return credentials.map(item => ({
    id: item.id,
    label: item.label,
    key: '',
    status: item.status,
    configured: item.credential_configured,
  }))
}

async function refreshProviderOverview(providerId = beichenProvider.value?.id) {
  if (!providerId || providerId !== beichenProvider.value?.id) return
  const request = ++overviewRequest
  overviewLoading.value = true
  overviewError.value = ''
  try {
    const result = await teacherAPI.beichenOverview(providerId, schoolDay())
    if (request === overviewRequest) overview.value = result
  } catch (e) {
    if (request === overviewRequest) {
      overview.value = undefined
      overviewError.value = msg(e)
    }
  } finally {
    if (request === overviewRequest) overviewLoading.value = false
  }
}

function channelPath(providerID: string) {
  return `/api/v1/teacher/providers/${encodeURIComponent(providerID)}/beichen`
}

function closeChannelSwitch() {
  window.clearTimeout(channelPoll)
  channelReadVersion++
  channelProvider.value = undefined
  channel.value = undefined
  channelFrom.value = ''
  channelTo.value = ''
  channelReading.value = false
  showChannelCreation()
  channelError.value = ''
  channelNotice.value = ''
}

function openChannelSwitch(provider: Provider, event: MouseEvent) {
  rememberDialogTrigger(event)
  closeChannelSwitch()
  channelProvider.value = provider
  void readChannelSwitch(true)
}

async function readChannelSwitch(chooseChannels = false): Promise<ChannelSwitch | undefined> {
  const provider = channelProvider.value
  if (!provider) return
  window.clearTimeout(channelPoll)
  const version = ++channelReadVersion
  const query = new URLSearchParams()
  if (channelFrom.value) query.set('from_credential_id', channelFrom.value)
  if (channelTo.value) query.set('to_credential_id', channelTo.value)
  channelReading.value = true
  try {
    const view = await get<ChannelSwitch>(`${channelPath(provider.id)}/channel-switch?${query}`)
    if (version !== channelReadVersion) return
    const newPreview = view.preview && view.preview.preview_token !== channel.value?.preview?.preview_token
    channel.value = view
    if (newPreview) void refreshProviderOverview(provider.id)
    if (chooseChannels) {
      const staleKeys = new Set(view.models.flatMap(model => model.routes.flatMap(route =>
        route.stale && route.credential_id ? [route.credential_id] : [])))
      const active = view.credentials.filter(key => key.status === 'active')
      if (staleKeys.size === 1) {
        channelFrom.value = Array.from(staleKeys)[0]
        const original = view.credentials.find(key => key.credential_id === channelFrom.value)
        const candidates = active.filter(key => key.credential_id !== channelFrom.value)
        const matches = candidates.filter(key => original?.label.startsWith(key.label + ' (archived ') ||
          (original?.school_channel && original.school_channel === key.school_channel))
        channelTo.value = matches.length === 1 ? matches[0].credential_id : candidates.length === 1 ? candidates[0].credential_id : ''
      } else if (active.length === 1 && staleKeys.size === 0) {
        channelFrom.value = active[0].credential_id
      }
      if (channelFrom.value) return await readChannelSwitch()
    }
    const sync = replacementChannel.value?.sync
    const identityPending = replacementChannel.value?.identity === 'pending' &&
      view.preview?.blockers.some(blocker => blocker.code === 'unverified_identity')
    if (identityPending || (sync && !view.preview && [sync.catalog, sync.billing, sync.usage].some(state => state === 'pending' || state === 'syncing'))) {
      channelPoll = window.setTimeout(() => { void readChannelSwitch() }, 5000)
    }
    return view
  } catch (e) {
    if (version === channelReadVersion) channelError.value = msg(e)
  } finally {
    if (version === channelReadVersion) channelReading.value = false
  }
}

function selectChannel(side: 'from' | 'to') {
  if (channelFrom.value === channelTo.value) {
    if (side === 'from') channelTo.value = ''
    else channelFrom.value = ''
  }
  channelNotice.value = ''
  channelError.value = ''
  if (channel.value) channel.value.preview = null
  void readChannelSwitch()
}

async function runChannelAction(action: (providerID: string) => Promise<void>) {
  const provider = channelProvider.value
  if (!provider || channelBusy.value || channelReading.value) return
  window.clearTimeout(channelPoll)
  channelBusy.value = true
  channelError.value = ''
  channelNotice.value = ''
  try {
    await action(provider.id)
  } catch (e) {
    channelError.value = msg(e)
  } finally {
    await readChannelSwitch()
    void refreshProviderOverview(provider.id)
    channelBusy.value = false
  }
}

function showChannelCreation(mode?: ChannelCreation) {
  channelCreation.value = mode
  newChannel.label = ''
  newChannel.key = ''
  newChannel.schoolChannel = ''
}

async function addChannel() {
  const mode = channelCreation.value
  const label = newChannel.label.trim()
  const key = newChannel.key.trim()
  const schoolChannel = newChannel.schoolChannel
  const predecessor = channelFrom.value
  if (!label || !key || !mode || (mode === 'independent' && !schoolChannel) || (mode === 'replacement' && !predecessor)) return
  await runChannelAction(async providerID => {
    const input = { label, credential: key, status: 'active' as const }
    const saved = schoolChannel && mode === 'independent'
      ? await teacherAPI.createProviderCredential(providerID, { ...input, channel: schoolChannel })
      : await teacherAPI.createProviderCredential(providerID, { ...input, replaces_credential_id: predecessor })
    updateChannelRow(saved)
    if (mode === 'independent') channelFrom.value = ''
    channelTo.value = saved.id
    showChannelCreation()
    channelNotice.value = mode === 'independent'
      ? '学校渠道已登记，后台将同步目录、报价、倍率和用量。'
      : '接替 Key 已保存，后台将同步目录、报价、倍率和用量。'
  })
}

function updateChannelRow(credential: ProviderCredential) {
  const provider = rows.value.find(row => row.id === credential.provider_id)
  if (provider) provider.credentials = [...(provider.credentials ?? []).filter(key => key.id !== credential.id), credential]
}

async function syncChannel(key = channelTo.value) {
  await runChannelAction(async providerID => {
    await post<{ synced: boolean }>(`${channelPath(providerID)}/sync`, key ? { credential_id: key } : undefined)
    channelNotice.value = '同步完成。可查看最新报价、协议与重绑预览。'
  })
}

async function previewChannel() {
  channelError.value = ''
  await readChannelSwitch()
}

async function confirmChannel() {
  const preview = channel.value?.preview
  if (!preview?.changes.length) return
  await runChannelAction(async providerID => {
    const result = await post<BeichenRebindPlan>(`${channelPath(providerID)}/channel-switch`, {
      from_credential_id: channelFrom.value, to_credential_id: channelTo.value, preview_token: preview.preview_token,
    })
    channelNotice.value = `已更新 ${result.changes.length} 条线路。`
  })
}

async function setOriginalChannelStatus() {
  const key = originalChannel.value
  if (!key) return
  await runChannelAction(async providerID => {
    const disabling = key.status === 'active'
    if (disabling) {
      const current = await readChannelSwitch()
      if (!current) return
      const lost = current.models.filter(model => model.loses_last_route).map(model => model.model)
      const partlyLost = current.models.filter(model => model.losing_route_count > 0 && !model.loses_last_route).map(model => model.model)
      const warning = lost.length ? `停用后将失去最后一条可用线路并进入维护的模型\n${lost.join('、')}\n\n` : ''
      const partial = partlyLost.length ? `停用后将少一条或多条北辰线路的模型\n${partlyLost.join('、')}\n\n` : ''
      if (!window.confirm(`${warning}${partial}停用「${key.label}」？`)) return
    }
    const updated = await teacherAPI.updateProviderCredential(providerID, key.credential_id, { status: disabling ? 'inactive' : 'active' })
    updateChannelRow(updated)
    channelNotice.value = disabling ? '原 Key 已停用。' : '原 Key 已启用，等待同步。'
  })
}

async function probeChannels() {
  await runChannelAction(async providerID => {
    await teacherAPI.requestBeichenProbes(providerID)
    channelNotice.value = '探活请求已提交，可稍后刷新查看健康状态。'
  })
}

function runHealthAction(key: string, action: HealthAction) {
  if (action === 'probe') return probeChannels()
  if (action === 'sync') return syncChannel(key)
  channelFrom.value = key
  showChannelCreation('replacement')
  selectChannel('from')
}

function resetAliasDraft() {
  aliasDraft.credential_id = aliasProvider.value?.credentials?.find(key => key.status === 'active')?.id ?? null
  aliasDraft.upstream_model = ''
  aliasDraft.school_model = ''
  editingAlias.value = false
}

async function loadAliases(providerId: string) {
  const request = ++aliasRequest
  readingAliases.value = true
  aliasError.value = ''
  try {
    const result = await teacherAPI.beichenAliases(providerId)
    if (request === aliasRequest) aliases.value = result
  } catch (e) {
    if (request === aliasRequest) aliasError.value = msg(e)
  } finally {
    if (request === aliasRequest) readingAliases.value = false
  }
}

function openAliases(provider: Provider, event: MouseEvent) {
  rememberDialogTrigger(event)
  aliasProvider.value = provider
  aliases.value = []
  resetAliasDraft()
  void loadAliases(provider.id)
}

function closeAliases() {
  if (savingAlias.value) return
  aliasProvider.value = undefined
  aliasRequest++
}

function editAlias(row: BeichenModelAlias) {
  Object.assign(aliasDraft, row)
  editingAlias.value = true
}

function aliasChannel(id: string | null) {
  if (id == null) return '所有渠道的默认别名'
  return aliasProvider.value?.credentials?.find(key => key.id === id)?.label ?? id
}

async function writeAlias(body: BeichenModelAliasUpdate) {
  const provider = aliasProvider.value
  if (!provider || savingAlias.value || readingAliases.value) return
  savingAlias.value = true
  aliasError.value = ''
  try {
    await teacherAPI.putBeichenAlias(provider.id, body)
    resetAliasDraft()
    toast.success(body.school_model == null ? '已移除模型别名' : '已保存模型别名')
    await loadAliases(provider.id)
  } catch (e) {
    aliasError.value = msg(e)
  } finally {
    savingAlias.value = false
  }
}

function saveAlias() {
  const upstream = aliasDraft.upstream_model.trim()
  const school = aliasDraft.school_model.trim()
  if (upstream && school) void writeAlias({ ...aliasDraft, upstream_model: upstream, school_model: school })
}

function removeAlias(row: BeichenModelAlias) {
  if (window.confirm(`移除「${aliasChannel(row.credential_id)}」的 ${row.upstream_model} 别名？`)) {
    void writeAlias({ ...row, school_model: null })
  }
}

async function load() {
  const version = ++loadVersion
  providerLoadError.value = ''
  await loadState.run(async () => {
    try {
      const providers = await teacherAPI.providers()
      if (version !== loadVersion) return
      rows.value = providers
      if (!selectedProvider.value) {
        const beichen = providers.filter(provider => isBeichenProvider(provider.base_url))
        const preferred = providers.find(provider => provider.id === route?.query.provider_id)
        selectedProviderId.value = (preferred ?? beichen.find(provider => provider.status === 'active') ??
          beichen[0] ?? providers[0])?.id ?? ''
      }
    } catch (e) {
      if (version === loadVersion) providerLoadError.value = msg(e)
    }
  })
}

function open(event: MouseEvent, p?: Provider) {
  rememberDialogTrigger(event)
  editing.value = p ?? null
  error.value = ''
  deletedCredentialIds.value = []
  Object.assign(form, { name: p?.name ?? '', base_url: p?.base_url ?? '', status: p?.status ?? 'active' })
  keyRows.value = p ? keyRowsFromProvider(p.credentials) : [emptyKeyRow()]
  activeKeyIndex.value = 0
  revealKey.value = false
  drawer.value = true
}

function selectKey(index: number) {
  activeKeyIndex.value = index
  revealKey.value = false
}

function addKeyRow() {
  keyRows.value.push(emptyKeyRow())
  activeKeyIndex.value = keyRows.value.length - 1
  revealKey.value = false
}

function removeActiveKey() {
  if (keyRows.value.length <= 1) {
    toast.error('至少保留一个 Key')
    return
  }
  const row = keyRows.value[activeKeyIndex.value]
  if (row?.id && !confirm(`删除 Key「${row.label.trim() || '未命名'}」？将移除其上游目录与路由。`)) return
  if (row?.id) deletedCredentialIds.value.push(row.id)
  keyRows.value.splice(activeKeyIndex.value, 1)
  activeKeyIndex.value = Math.min(activeKeyIndex.value, keyRows.value.length - 1)
  revealKey.value = false
}

function validateKeyRows() {
  const labels = new Set<string>()
  for (const row of keyRows.value) {
    if (!row.label.trim()) {
      toast.error('每个 Key 都需要名称')
      return false
    }
    const label = row.label.trim().toLowerCase()
    if (labels.has(label)) {
      toast.error('Key 名称不能重复')
      return false
    }
    labels.add(label)
    if (!row.id && !row.key.trim()) {
      toast.error('新 Key 必须填写密钥')
      return false
    }
  }
  if (keyRows.value.filter(row => row.status === 'active').length === 0) {
    toast.error('至少启用一个 Key')
    return false
  }
  return true
}

async function save() {
  if (isBeichenProvider(form.base_url)) return
  if (!validateKeyRows()) return
  const payload = {
    name: form.name, base_url: form.base_url, status: form.status,
    credentials: [
      ...deletedCredentialIds.value.map(id => ({ id, remove: true as const })),
      ...keyRows.value.flatMap(row => {
        const previous = editing.value?.credentials?.find(key => key.id === row.id)
        const label = row.label.trim()
        const credential = row.key.trim() || undefined
        if (previous && previous.label === label && previous.status === row.status && !credential) return []
        return [{ id: row.id, label, credential, status: row.status }]
      }),
    ],
  }
  saving.value = true
  error.value = ''
  try {
    if (editing.value) {
      await teacherAPI.updateProvider(editing.value.id, payload)
      deletedCredentialIds.value = []
      toast.success('供应商与 Key 已保存')
    } else {
      const result = await teacherAPI.createProvider(payload)
      toast.success(result.last_catalog_sync
        ? `供应商已创建，已同步 ${result.last_catalog_sync.synced} 个上游模型`
        : '供应商已创建')
    }
    drawer.value = false
    await load()
  } catch (e) {
    error.value = msg(e)
  } finally {
    saving.value = false
  }
}

async function resetCatalog(p: Provider) {
  if (p.status !== 'active') {
    toast.error('请先启用供应商')
    return
  }
  if (activeKeyCount(p) === 0) {
    toast.error('请先添加并启用至少一个 Key')
    return
  }
  if (!confirm('将按 Key 重新读取目录，并重置仍在目录中的模型倍率及常用标记。消失的线路会停用，历史授权和账单会保留。是否继续？')) return
  resetting.value = p.id
  try {
    const result = await teacherAPI.resetProviderCatalog(p.id)
    toast.success(`已重置，同步 ${result.synced} 个上游模型（${result.provider_name}）`)
    await load()
  } catch (e) {
    error.value = msg(e)
  } finally {
    resetting.value = ''
  }
}

async function toggle(p: Provider) {
  if (p.status === 'active' && !confirm('停用供应商将影响其模型路由，是否继续？')) return
  try {
    await teacherAPI.updateProvider(p.id, { status: p.status === 'active' ? 'inactive' : 'active' })
    toast.success(p.status === 'active' ? '供应商已停用' : '供应商已启用')
    await load()
  } catch (e) {
    error.value = msg(e)
  }
}

async function remove(p: Provider) {
  const north = isBeichenProvider(p.base_url)
  const prompt = north
    ? `停用「${p.name}」及其全部 Key？历史账单仍可查询。`
    : `删除「${p.name}」？将同时移除 Key、上游目录及该供应商下的模型路由。`
  if (!confirm(prompt)) return
  deleting.value = p.id
  try {
    await teacherAPI.deleteProvider(p.id)
    toast.success(north ? '供应商及其 Key 已停用' : '供应商已删除')
    await load()
  } catch (e) {
    error.value = msg(e)
  } finally {
    deleting.value = ''
  }
}

function msg(e: unknown) { return e instanceof APIError ? e.message : '请求失败' }

watch(() => route?.query, query => {
  if (route?.name !== 'teacher-providers') return
  const target = rows.value.find(provider => provider.id === query?.provider_id)
  if (target) selectedProviderId.value = target.id
  settingsOpen.value = query?.settings === '1'
})
watch(settingsHeading, heading => {
  if (route?.query.settings === '1') heading?.focus()
}, { flush: 'post' })
watch([() => beichenProvider.value?.id, settingsOpen], ([id, open], [previousId]) => {
  if (id !== previousId) {
    overviewRequest++
    overview.value = undefined
    overviewLoading.value = false
    overviewError.value = ''
  }
  if (open && id) void refreshProviderOverview(id)
})
onMounted(load)
onBeforeUnmount(() => { loadVersion++; overviewRequest++; closeChannelSwitch() })
</script>

<template>
  <section class="page">
    <LoadingRegion :initial-loading="loadState.initialLoading.value" :refreshing="loadState.refreshing.value"
      variant="list" label="正在加载供应商" :rows="2">
      <div v-if="providerLoadError" class="error banner provider-load-error" role="alert">
        <span>读取供应商失败。{{ providerLoadError }}</span>
        <button type="button" class="button secondary" @click="load">重试供应商</button>
      </div>
      <div class="provider-toolbar">
        <div class="provider-picker">
          <label for="teacher-provider">供应商</label>
          <select id="teacher-provider" v-model="selectedProviderId" :disabled="!rows.length">
            <option v-if="!rows.length" value="">暂无供应商</option>
            <option v-for="p in rows" :key="p.id" :value="p.id">
              {{ p.name }}{{ p.status === 'inactive' ? '（已停用）' : '' }}
            </option>
          </select>
        </div>
        <button ref="settingsToggle" type="button" class="button secondary"
          :aria-expanded="settingsOpen" aria-controls="provider-settings" @click="settingsOpen = !settingsOpen">供应商设置</button>
      </div>

      <section v-show="settingsOpen" id="provider-settings" class="panel provider-settings" aria-labelledby="provider-settings-title">
        <template v-if="settingsOpen">
          <div class="provider-settings-head">
            <h2 id="provider-settings-title" ref="settingsHeading" tabindex="-1">供应商设置</h2>
            <button type="button" class="button secondary" @click="open($event)">添加供应商</button>
          </div>
          <p v-if="error && !drawer" class="error" role="alert">{{ error }}</p>

          <section v-if="beichenProvider" :key="beichenProvider.id" aria-label="北辰供应商设置">
            <div class="provider-settings-head">
              <h3>{{ beichenProvider.name }}</h3>
              <StatusBadge :status="beichenProvider.status" />
            </div>
            <p class="muted provider-settings-meta">
              Key 数 {{ beichenProvider.credentials?.length ?? '—' }} ·
              启用 Key {{ beichenProvider.credentials ? activeKeyCount(beichenProvider) : '—' }} ·
              最近目录同步 {{ catalogSyncTime(beichenProvider) }}<template v-if="beichenProvider.last_catalog_sync?.synced_at">（北京时间）</template>
            </p>
            <div class="actions provider-settings-actions">
              <BeichenLoginPanel :provider="beichenProvider" />
              <button type="button" class="button secondary" @click="openChannelSwitch(beichenProvider, $event)">渠道切换向导</button>
              <button type="button" class="button secondary" @click="openAliases(beichenProvider, $event)">模型别名</button>
              <RouterLink class="button ghost" :to="modelManagement(beichenProvider.id)">查看模型</RouterLink>
            </div>
            <section v-if="overview?.maintenance_workspace" class="workspace-entry" aria-label="校方北辰工作区">
              <a v-if="workspaceUrl" class="button secondary" :href="workspaceUrl" target="_blank"
                rel="noopener noreferrer" referrerpolicy="no-referrer">打开校方北辰工作区</a>
              <p v-else class="muted">校方尚未配置远程应用地址</p>
            </section>
            <p v-if="overviewLoading" class="muted" role="status">正在读取供应商设置状态…</p>
            <p v-else-if="overviewError" class="error" role="alert">
              读取供应商设置状态失败。{{ overviewError }}
              <button type="button" class="button ghost" @click="refreshProviderOverview()">重试设置状态</button>
            </p>
          </section>

          <section v-else-if="rows.length" aria-label="普通供应商设置">
            <div class="grid two">
              <label>搜索<input v-model="query" placeholder="名称或 Base URL"></label>
              <label>状态<select v-model="status"><option value="">全部状态</option><option value="active">启用</option><option value="inactive">停用</option></select></label>
            </div>
            <article v-for="p in filtered" :key="p.id" class="list-row provider-row">
              <div class="provider-row-head">
                <div>
                  <strong>{{ p.name }}</strong>
                  <p class="muted">{{ p.base_url }} · {{ activeKeyCount(p) }} 个启用 Key / {{ (p.credentials ?? []).length }} 个 Key</p>
                  <div v-if="p.credentials?.length" class="chip-list">
                    <span v-for="key in p.credentials" :key="key.id" class="chip">
                      {{ key.label }} · {{ key.status === 'active' ? '启用' : '停用' }}
                    </span>
                  </div>
                </div>
                <div class="actions">
                  <StatusBadge :status="p.status" />
                  <button type="button" class="button secondary" :disabled="resetting === p.id" @click="resetCatalog(p)">{{ resetting === p.id ? '重置中…' : '配置重置' }}</button>
                  <button type="button" class="button ghost" @click="open($event, p)">编辑</button>
                  <button type="button" class="button danger" :disabled="deleting === p.id" @click="remove(p)">{{ deleting === p.id ? '删除中…' : '删除' }}</button>
                  <button type="button" class="button" :class="p.status === 'active' ? 'danger' : 'secondary'" @click="toggle(p)">{{ p.status === 'active' ? '停用' : '启用' }}</button>
                </div>
              </div>
            </article>
            <p v-if="!filtered.length" class="muted" role="status">没有符合筛选条件的供应商。</p>
          </section>
        </template>
      </section>

      <BeichenReconcile v-if="beichenProvider" :key="beichenProvider.id" :provider-id="beichenProvider.id"
        :website-sync="overview?.website_sync" :website-sync-loading="overviewLoading"
        @refresh-overview="refreshProviderOverview()" />
      <p v-else-if="selectedProvider" class="beichen-empty" role="status">当前供应商没有北辰对账，可在「供应商设置」维护配置。</p>
      <p v-else-if="!providerLoadError" class="beichen-empty" role="status">还没有供应商。可在「供应商设置」添加。</p>
    </LoadingRegion>

    <AppDialog :open="Boolean(channelProvider)" title="渠道切换向导" description="登记学校渠道，或为已有线路准备接替 Key。" wide
      @update:open="open => { if (!open && !channelBusy) closeChannelSwitch() }" @close-auto-focus="restoreDialogFocus">
      <section v-if="channelProvider" class="switch-panel" :aria-busy="channelBusy || channelReading">
        <p v-if="channelError" class="error" role="alert">{{ channelError }}</p>
        <p v-if="channelNotice" role="status">{{ channelNotice }}</p>
        <p v-if="channelReading && !channel" role="status">正在读取渠道状态…</p>
        <div v-if="channel" class="chip-list" aria-label="渠道状态统计">
          <span class="chip">启用 Key {{ channel.counts.enabled_keys }} 把</span>
          <span class="chip">已启用模型 {{ channel.counts.enabled_models }} 个</span>
          <span class="chip">维护中 {{ channel.counts.maintenance_models }} 个</span>
          <span class="chip">失效绑定 {{ channel.counts.stale_routes }} 条</span>
        </div>
        <div class="grid two">
          <label>原渠道<select v-model="channelFrom" :disabled="channelBusy || !channel" @change="selectChannel('from')">
            <option value="">请选择原 Key</option>
            <option v-for="key in channel?.credentials ?? []" :key="key.credential_id" :value="key.credential_id">
              {{ key.label }}{{ key.status === 'inactive' ? '（已停用）' : '' }}
            </option>
          </select></label>
          <label>接替渠道<select v-model="channelTo" :disabled="channelBusy || !channel" @change="selectChannel('to')">
            <option value="">请选择接替 Key</option>
            <option v-for="key in (channel?.credentials ?? []).filter(item => item.status === 'active' && item.credential_id !== channelFrom)"
              :key="key.credential_id" :value="key.credential_id">{{ key.label }}</option>
          </select></label>
        </div>
        <div class="actions">
          <button type="button" class="button secondary" :disabled="channelBusy || channelReading || !channel"
            @click="showChannelCreation(channelCreation === 'independent' ? undefined : 'independent')">
            {{ channelCreation === 'independent' ? '收起独立渠道表单' : '新建独立学校渠道' }}
          </button>
          <button type="button" class="button secondary" :disabled="channelBusy || channelReading || !channel || !channelFrom"
            @click="showChannelCreation(channelCreation === 'replacement' ? undefined : 'replacement')">
            {{ channelCreation === 'replacement' ? '收起接替 Key 表单' : '添加接替 Key' }}
          </button>
          <button type="button" class="button secondary" :disabled="channelBusy || channelReading || !channelTo" @click="syncChannel()">一键同步</button>
          <button type="button" class="button secondary" :disabled="channelBusy || channelReading || !channelFrom || !channelTo" @click="previewChannel">预览重绑</button>
        </div>
        <p v-if="channel?.credentials.length && !channelFrom && channelCreation !== 'independent'" class="muted">接替已有线路时，请先选择原 Key。</p>
        <form v-if="channelCreation" class="key-panel" :aria-label="channelCreation === 'independent' ? '新建独立学校渠道' : '添加接替 Key'" @submit.prevent="addChannel">
          <template v-if="channelCreation === 'independent'">
            <label>学校渠道<select v-model="newChannel.schoolChannel" required :disabled="channelBusy">
              <option value="">请选择学校渠道</option>
              <option v-for="name in beichenSchoolChannels" :key="name" :value="name">{{ name }}</option>
            </select></label>
            <p class="muted">保存后登记为学校渠道。通过该渠道发出的调用按学校系数 1.10 计算积分。</p>
          </template>
          <label>新渠道名称<input v-model="newChannel.label" maxlength="128" required :disabled="channelBusy"></label>
          <label>新 Key<input v-model="newChannel.key" type="password" autocomplete="new-password" required :disabled="channelBusy"></label>
          <div class="actions"><button type="submit" class="button primary"
            :disabled="channelBusy || channelReading || (channelCreation === 'replacement' && !channelFrom)">保存并同步</button></div>
        </form>
        <div v-if="replacementChannel" class="chip-list" :aria-label="channelFrom ? '接替渠道同步进度' : '新渠道同步进度'">
          <span v-for="[kind, title] in syncDimensions" :key="kind" class="chip">{{ title }} · {{ syncLabels[replacementChannel.sync[kind]] }}</span>
          <span v-if="replacementChannel.identity" class="chip">官网账单归属 · {{ syncLabels[replacementChannel.identity] }}</span>
        </div>
        <p v-if="channelFrom && channelTo && channel && !channel.preview && !channelError" class="muted">
          等待接替渠道完成同步。目录可用后，这里会自动显示重绑预览。同步失败时可点「一键同步」重试。
        </p>
        <section v-if="channel?.preview" class="switch-section" aria-label="重绑预览">
          <h3>重绑预览</h3>
          <ul v-if="channel.preview.changes.length" class="switch-list">
            <li v-for="change in channel.preview.changes" :key="change.binding_id">
              <strong>{{ change.school_model }}</strong> · {{ bindingAdapterMeta(change.adapter as BindingAdapter).label }}
              <div>{{ change.before?.credential_label }} → {{ change.after.credential_label }} · {{ change.after.upstream_model }}</div>
            </li>
          </ul>
          <p v-else class="muted">当前没有可以迁移的线路。</p>
          <ul v-if="channel.preview.blockers.length" class="switch-list">
            <li v-for="item in channel.preview.blockers" :key="item.school_model + '/' + item.adapter">
              <strong>{{ item.school_model }}</strong> · {{ bindingAdapterMeta(item.adapter).label }}
              <div>{{ item.message }}</div>
            </li>
          </ul>
          <div class="actions">
            <button type="button" class="button primary" :disabled="channelBusy || channelReading || !channel.preview.changes.length" @click="confirmChannel">确认重绑</button>
            <RouterLink v-if="channel.preview.blockers.some(item => item.code === 'missing_price')" class="button secondary"
              :to="modelManagement(channelProvider.id)">查看模型定价</RouterLink>
            <button v-if="channel.preview.blockers.some(item => item.code === 'missing_protocol')" type="button" class="button secondary" :disabled="channelBusy || channelReading" @click="probeChannels">重新探活</button>
          </div>
        </section>
        <section v-if="channel?.models.length" class="switch-section" aria-label="受影响模型">
          <h3>受影响模型</h3>
          <ul class="switch-list">
            <li v-for="model in channel.models" :key="model.model">
              <strong>{{ model.model }}</strong> · {{ model.ready_count }} 条可用线路
              <strong v-if="model.ready_count === 0" class="danger-text"> · 维护中</strong>
              <span v-if="model.loses_last_route" class="danger-text"> · 停用原 Key 后将进入维护</span>
              <span v-else-if="model.losing_route_count" class="danger-text"> · 停用原 Key 会失去 {{ model.losing_route_count }} 条北辰线路</span>
              <div v-for="route in model.routes" :key="route.adapter">
                {{ route.credential_label ?? '自动选 Key' }} · {{ route.upstream_model }} · {{ bindingAdapterMeta(route.adapter).label }}
                <span v-if="route.stale" class="danger-text"> · 绑定失效</span>
                <span v-else-if="!route.ready"> · 未启用</span>
              </div>
              <small v-if="model.ready_count === 0">选择原 Key 和接替 Key，依次同步、核对报价与协议，然后确认重绑。</small>
            </li>
          </ul>
        </section>
        <div v-if="originalChannel" class="actions">
          <button type="button" class="button secondary" :disabled="channelBusy || channelReading" @click="setOriginalChannelStatus">
            {{ originalChannel.status === 'active' ? '停用原 Key' : '重新启用原 Key' }}
          </button>
          <span v-if="retirementImpact.length" class="danger-text">停用会影响 {{ retirementImpact.length }} 个模型</span>
        </div>
        <details v-if="channelHealth.length" class="switch-section">
          <summary>Key 健康 {{ healthyKeys }}/{{ channel?.counts.enabled_keys ?? channelHealth.length }} 把</summary>
          <section v-for="key in channelHealth" :key="key.credential_id">
            <h3>{{ key.label }} · {{ key.health?.available_dimensions }}/{{ healthDimensions.length }} 项可用</h3>
            <dl v-if="key.health" class="switch-health">
              <div v-for="[dimension, title] in healthDimensions" :key="dimension">
                <dt>{{ title }}</dt>
                <dd>{{ key.health[dimension].message }}</dd>
                <dd v-if="key.health[dimension].state !== 'available'">
                  <button type="button" class="button ghost" :disabled="channelBusy || channelReading"
                    @click="runHealthAction(key.credential_id, healthActions[dimension])">
                    {{ healthActionLabels[healthActions[dimension]] }}
                  </button>
                </dd>
              </div>
            </dl>
          </section>
        </details>
      </section>
    </AppDialog>
    <AppDialog :open="Boolean(aliasProvider)" title="北辰模型别名" description="把指定渠道的上游模型归到已有校内模型。" wide
      @update:open="open => { if (!open) closeAliases() }" @close-auto-focus="restoreDialogFocus">
      <section v-if="aliasProvider" class="alias-panel" :aria-busy="readingAliases || savingAlias">
        <p class="muted">保存后，对账按校内名称汇总。要更新调用线路，请在「模型管理」预览并确认重建绑定。</p>
        <ul v-if="aliases.length" class="alias-list" aria-label="模型别名">
          <li v-for="row in aliases" :key="(row.credential_id ?? '') + '/' + row.upstream_model">
            <div><small>{{ aliasChannel(row.credential_id) }}</small><div>{{ row.upstream_model }} → <strong>{{ row.school_model }}</strong></div></div>
            <div class="actions">
              <button type="button" class="button ghost" :disabled="savingAlias || readingAliases" @click="editAlias(row)">编辑</button>
              <button type="button" class="button ghost" :disabled="savingAlias || readingAliases" @click="removeAlias(row)">移除</button>
            </div>
          </li>
        </ul>
        <p v-else-if="!readingAliases && !aliasError" class="muted">还没有模型别名。</p>
        <p v-if="aliasError" class="error" role="alert">{{ aliasError }}</p>
        <form class="provider-form" @submit.prevent="saveAlias">
          <div class="grid two">
            <label>渠道<select v-model="aliasDraft.credential_id" :disabled="editingAlias || savingAlias || readingAliases">
              <option :value="null">所有渠道的默认别名</option>
              <option v-for="key in aliasProvider.credentials ?? []" :key="key.id" :value="key.id">{{ key.label }}</option>
            </select></label>
            <label>上游模型名称<input v-model="aliasDraft.upstream_model" required maxlength="256" :disabled="editingAlias || savingAlias || readingAliases"></label>
          </div>
          <label>校内模型编号<input v-model="aliasDraft.school_model" required maxlength="256" placeholder="填写模型管理中的模型编号" :disabled="savingAlias || readingAliases"></label>
          <div class="actions">
            <button v-if="editingAlias" type="button" class="button ghost" :disabled="savingAlias" @click="resetAliasDraft">取消编辑</button>
            <button type="submit" class="button primary" :disabled="savingAlias || readingAliases">{{ savingAlias ? '保存中…' : '保存别名' }}</button>
          </div>
        </form>
      </section>
    </AppDialog>
    <AppDialog :open="drawer" :title="editing ? '编辑供应商' : '创建供应商'" description="维护供应商地址、渠道凭据与启用状态。"
      @update:open="drawer = $event" @close-auto-focus="restoreDialogFocus">
      <form class="provider-form" @submit.prevent="save">
        <p v-if="error" class="error" role="alert">{{ error }}</p>
        <div class="grid two">
          <label>名称<input v-model="form.name" required></label>
          <label>状态<select v-model="form.status"><option value="active">启用</option><option value="inactive">停用</option></select></label>
        </div>
        <label>Base URL<input v-model="form.base_url" type="url" required></label>

        <p v-if="isBeichenProvider(form.base_url)" class="muted">北辰由学校后台统一管理。</p>
        <section v-else class="key-panel">
          <div class="key-panel-head">
            <strong>Key</strong>
            <button v-if="keyRows.length > 1" type="button" class="button ghost danger-text" @click="removeActiveKey">删除当前 Key</button>
          </div>

          <div class="key-tabs" role="tablist" aria-label="Key 切换">
            <button
              v-for="(row, index) in keyRows"
              :key="row.id ?? `new-${index}`"
              type="button"
              class="key-tab"
              :class="{ active: activeKeyIndex === index, inactive: row.status === 'inactive' }"
              role="tab"
              :aria-selected="activeKeyIndex === index"
              @click="selectKey(index)"
            >
              {{ keyTabLabel(row, index) }}
            </button>
            <button type="button" class="key-tab add" aria-label="添加 Key" @click="addKeyRow">+</button>
          </div>

          <div v-if="activeKey" class="key-editor">
            <label>Key 名称<input v-model="activeKey.label" required placeholder="例如 codex、claude"></label>
            <label>
              {{ activeKey.id && activeKey.configured ? '替换 Key（留空则不改）' : 'Key' }}
              <input
                v-model="activeKey.key"
                :type="revealKey ? 'text' : 'password'"
                :required="!activeKey.id"
                :placeholder="activeKey.id && activeKey.configured ? '已配置，留空保持不变' : 'sk-...'"
                autocomplete="off"
              >
            </label>
            <div class="key-editor-row">
              <label class="grow">状态<select v-model="activeKey.status"><option value="active">启用</option><option value="inactive">停用</option></select></label>
              <button type="button" class="button ghost" @pointerdown="revealKey = true" @pointerup="revealKey = false" @pointerleave="revealKey = false">按住显示</button>
            </div>
          </div>
        </section>

        <div class="actions"><button class="button primary" :disabled="saving || isBeichenProvider(form.base_url)">{{ saving ? '保存中…' : '保存' }}</button></div>
      </form>
    </AppDialog>
  </section>
</template>

<style scoped>
.provider-toolbar { display: flex; flex-wrap: wrap; align-items: end; gap: 10px 16px; margin-bottom: 16px; }
.provider-picker { flex: 0 1 24rem; min-width: 0; }
.provider-toolbar select { text-overflow: ellipsis; }
.provider-load-error, .provider-settings-head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; }
.provider-settings { display: grid; gap: 16px; margin-bottom: 16px; overflow-wrap: anywhere; }
.provider-settings-head h2, .provider-settings-head h3 { margin: 0; }
.provider-settings-head h3 { font-size: .95rem; }
.provider-settings-meta { margin: 6px 0 0; }
.provider-settings-actions { justify-content: flex-start; margin-top: 12px; }
.workspace-entry { margin-top: 12px; }
.provider-toolbar button:focus-visible, .provider-settings :is(button, a):focus-visible {
  outline: 2px solid var(--primary);
  outline-offset: 3px;
}
.provider-row { display: block; min-width: 0; }
.provider-row-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; min-width: 0; }
.provider-row-head > div:first-child { min-width: 0; overflow-wrap: anywhere; }
.provider-row-head > .actions { margin-top: 0; }
@media (max-width: 900px) {
  .provider-row-head { flex-direction: column; }
  .provider-row-head > .actions { width: 100%; }
}
@media (max-width: 480px) {
  .provider-picker { flex-basis: 100%; }
  .provider-settings { padding: 14px; }
}
.provider-form { display: grid; gap: 1rem; }
.switch-panel { display: grid; gap: 12px; overflow-wrap: anywhere; }
.switch-panel p, .switch-panel h3 { margin: 0; }
.switch-section { border-top: 1px solid var(--line); padding-top: 10px; }
.switch-section h3 { font-size: 14px; }
.switch-section summary { cursor: pointer; }
.switch-list { display: grid; gap: 8px; margin: 8px 0; padding-inline-start: 20px; }
.switch-health { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 140px), 1fr)); gap: 8px; margin: 8px 0; }
.switch-health dt { font-weight: 600; }
.switch-health dd { margin: 4px 0; }
.alias-panel { display: grid; gap: 1rem; }
.alias-panel p, .alias-list { margin: 0; }
.alias-list { padding: 0; list-style: none; }
.alias-list li { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; justify-content: space-between; padding: 8px 0; border-bottom: 1px solid var(--line); overflow-wrap: anywhere; }
.key-panel {
  display: grid;
  gap: 0.875rem;
  padding: 1rem;
  border: 1px solid var(--border-subtle, #dbe1ea);
  border-radius: 14px;
  background: var(--surface-muted, #f8fafc);
}
.key-panel-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 0.75rem;
}
.key-panel-head p { margin: 0.25rem 0 0; font-size: 0.875rem; }
.key-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem;
}
.key-tab {
  border: 1px solid var(--border-subtle, #dbe1ea);
  background: #fff;
  color: var(--text-muted, #64748b);
  border-radius: 999px;
  padding: 0.35rem 0.85rem;
  font: inherit;
  cursor: pointer;
  transition: border-color 0.15s ease, color 0.15s ease, background 0.15s ease;
}
.key-tab.active {
  border-color: var(--accent, #7248f4);
  color: var(--accent, #7248f4);
  background: color-mix(in srgb, var(--accent, #7248f4) 8%, #fff);
}
.key-tab.inactive:not(.active) { opacity: 0.72; }
.key-tab.add {
  min-width: 2rem;
  padding-inline: 0.65rem;
  font-weight: 600;
}
.key-editor {
  display: grid;
  gap: 0.875rem;
  padding-top: 0.25rem;
}
.key-editor-row {
  display: flex;
  align-items: flex-end;
  gap: 0.75rem;
}
.grow { flex: 1; }
.danger-text { color: #b42318; }
</style>
