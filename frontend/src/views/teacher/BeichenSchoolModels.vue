<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { teacherAPI } from '../../api/teacher'
import { APIError, apiErrorMessage } from '../../api/client'
import { schoolReferencePrice, schoolReferenceRates } from '../../api/modelAvailability'
import type { BeichenActivationBlockerCode, BeichenActivationDiagnostics, BeichenHealthDimension, BeichenModelUsage, BeichenProbeResult, BeichenProbeRun, BeichenUsageRange, BindingAdapter } from '../../api/types'
import type { BeichenCatalogKey, BeichenPreferredRoute, BeichenPriceConditions, BeichenRebindPlan, BeichenRebindRoute, BeichenStudentQuote, BeichenStudentRouteDiagnostic, BeichenWebsiteKeyInventory, BeichenWebsiteLocation, Model } from '../../api/types'
import { useVisibilityPolling } from '../../composables/useVisibilityPolling'
import { useToast } from '../../composables/useToast'
import {
  baseSchoolRates, formatObservedAt, formatPriceConditions, indexWebsiteKeyGroups, keyGroupIssue, keyGroupRate, lastKnownKeyGroup,
  lastKnownKeyGroupLabel, matchingSchoolBinding, mergeSchoolCatalogEntries, missingPriceDetailLabels, priceBelongsToWebsiteKeyGroup, priceDetailRows, schoolCatalog,
  priceConditionsCoverBase, schoolConditionalPrice, schoolPriceMultiplier, schoolPriceRoutes, schoolTokenPriceAt, schoolUsageCredits, schoolUsageModelLookup,
  schoolUsageTokens, teacherCatalogReference, teacherCatalogUsageKey,
  studentPriceAmount, studentPriceLabels, studentQuoteBaseBand, teacherRouteHasUsableQuote, teacherStudentQuotes, usageDispatchedCalls, usagePendingReviewCalls,
  verifiedWebsiteKeyBilling, websiteKeyEffectiveRate, type SchoolCatalogRow, type SchoolQuote,
  type StudentPrice, type TeacherBoundRoute, type TeacherCatalogModel, type TeacherOverview, type TeacherPriceModel,
} from '../../utils/beichenModels'
import { buildBeichenDiagnostics, diagnosticTime, isWebsiteLoginError, probeWillContinue, type DiagnosticAction, type DiagnosticIssue } from '../../utils/beichenDiagnostics'
import { bindingAdapterMeta } from '../../utils/bindingAdapters'
import { formatPriceAmount, formatPriceDetail, formatTokens, shiftDecimal } from '../../utils/credits'
import { buildCurrentGroupPriceRow, priceReferenceText } from '../../utils/groupPriceRows'
import { schoolDay, statusLabel } from '../../utils/format'
import AppDialog from '../../components/AppDialog.vue'
import BeichenGroupPrices from '../../components/BeichenGroupPrices.vue'
import BeichenPriceDrawer from '../../components/BeichenPriceDrawer.vue'
import BeichenModelUsageDrawer from '../../components/BeichenModelUsageDrawer.vue'
import BeichenDiagnosticEvidence from './BeichenDiagnosticEvidence.vue'
import BeichenKeyCapabilities from './BeichenKeyCapabilities.vue'
import BeichenWebsiteKeys from './BeichenWebsiteKeys.vue'

const props = defineProps<{ providerId: string; query?: string; commonIds?: Set<string>; retiredOnly?: boolean }>()
const emit = defineEmits<{ 'retired-change': [info: { total: number; matches: number }] }>()
type UsageState = { data?: BeichenModelUsage; loading?: boolean; error?: string }
type PriceState = NonNullable<TeacherCatalogModel['price_state']>
type BatchOutcome = { selector: string; model: string; status: 'enabled' | 'preview-skipped' | 'server-skipped' | 'failed'; reason: string }
type ProbeBudget = { date: string; used: number; limit: number; remaining: number; exhausted: boolean }
type ProbeRunWithBudget = BeichenProbeRun & { budget?: ProbeBudget }
type ModelGroup = 'available' | 'unavailable'
type ModelDialog = 'usage' | 'price' | 'tiers' | 'batch' | 'rebind'

const routeBlockerCodes = new Set(['no_ready_route', 'no_candidate', 'multi_school', 'multi_candidate', 'auth_failed', 'probe_failed'])
const priceBlockerCodes = new Set(['missing_price', 'price_missing', 'conditional_price'])
const activationBlockerLabels: Record<BeichenActivationBlockerCode, string> = {
  no_candidate: '没有可用的北辰候选线路，请检查渠道目录',
  multi_school: '该上游名称对应多个活跃校内模型，请指定校内模型 ID',
  multi_candidate: '候选线路不唯一，请确认并绑定线路',
  auth_failed: '原线路 Key 未通过认证，请显式重绑',
  price_missing: '缺少可用报价，请同步官网价或设置手动价',
  probe_failed: '协议探活失败，请检查 Key 和线路后重新探活',
}
const activationDiagnosticCounts = {
  rows: '目录行',
  available: '通过基础检查',
  catalog_current: '目录有效',
  alias_missing: '别名目标缺失',
  target_missing: '校内目标缺失',
  key_listed: 'Key 目录列出',
  group_allowed: '分组有权限',
  candidate_rows: '候选行',
  matching_school: '直接匹配',
  fallback_school: '回退匹配',
  schools: '可选校内目标',
  writes: '计划写入',
  routes: '计划线路',
} satisfies Partial<Record<keyof BeichenActivationDiagnostics, string>>

function activationMessage(code?: string, message?: string, details?: Partial<BeichenActivationDiagnostics>) {
  const reason = message?.trim() || (code && Object.hasOwn(activationBlockerLabels, code)
    ? activationBlockerLabels[code as BeichenActivationBlockerCode] : '')
  if (code === 'probe_failed') {
    const evidence = (details?.probe_failures ?? []).map(item => {
      const status = item.status_code ? 'HTTP ' + item.status_code : ''
      const upstream = item.failure_code || item.error_code || ''
      return [protocolLabel(item.protocol), status, upstream].filter(Boolean).join(' ')
    }).filter(Boolean)
    return [reason, code, ...(details?.probe_codes ?? []), ...evidence].filter(Boolean).join(' · ')
  }
  if (code !== 'no_candidate') return reason
  const counts = Object.entries(activationDiagnosticCounts).flatMap(([key, label]) => {
    const value = details?.[key as keyof typeof activationDiagnosticCounts]
    return Number.isSafeInteger(value) ? [label + ' ' + value] : []
  })
  return [reason, code, counts.join('、')].filter(Boolean).join(' · ')
}

function enableErrorMessage(cause: unknown, fallback: string) {
  if (cause instanceof APIError && cause.details && !Array.isArray(cause.details)) {
    const { code } = cause.details
    if (code && Object.hasOwn(activationBlockerLabels, code)) {
      return activationMessage(code, cause.serverMessage, cause.details)
    }
  }
  return apiErrorMessage(cause, fallback)
}

const batchOutcomeLabels = {
  enabled: '已启用', 'preview-skipped': '预览跳过', 'server-skipped': '服务端跳过', failed: '失败',
} satisfies Record<BatchOutcome['status'], string>
const batchSkipReasons: Record<string, string> = {
  already_active: '已启用',
  duplicate_school_model: '本批已处理同一个校内模型',
  not_found: '当前北辰目录中没有此型号',
  route_not_ready: '线路未就绪',
  no_price: '缺少可用报价',
  enable_failed: '启用失败，请稍后重试',
}

const overview = ref<TeacherOverview>()
const websiteKeyInventory = ref<BeichenWebsiteKeyInventory>()
const usageStates = ref<Partial<Record<BeichenUsageRange, UsageState>>>({})
const range = ref<BeichenUsageRange>('month')
const loading = ref(false)
const refreshingWebsiteKeys = ref(false)
const readingWebsiteKeys = ref(false)
const websiteKeyRefreshError = ref('')
const websiteKeyReadFailed = ref(false)
const overviewReadError = ref('')
const syncError = ref('')
const updating = ref('')
const syncing = ref(false)
const rescanKey = ref('')
const rescanning = ref(false)
const rescanError = ref('')
const rebindOpen = ref(false)
const rebindPlan = ref<BeichenRebindPlan>()
const rebinding = ref(false)
const rebindError = ref('')
const rebindActions = { add: '新增', update: '调整', enable: '启用', disable: '停用' } as const
const probeSubmitting = ref(false)
const probeOverride = ref<ProbeRunWithBudget>()
const probeResults = ref<BeichenProbeResult[]>([])
const probeReadError = ref('')
const probeSubmitError = ref('')
const error = ref('')
const toast = useToast()
const reasonId = useId()
const convertibleUnits = new Set(['每百万 Token 的积分', '积分/次', '积分/秒'])
const groups = [{ id: 'available', label: '可使用' }, { id: 'unavailable', label: '暂不可使用' }] as const
function adapterLabel(value: string) { return bindingAdapterMeta(value as BindingAdapter).label }
const selectedGroup = ref<ModelGroup>()
const availableModels = ref<Model[]>()
const groupControls = ref<HTMLElement>()
const keyDetails = ref<HTMLDetailsElement>()
const catalogDetails = ref<HTMLDetailsElement>()
const maintenanceDetails = ref<HTMLDetailsElement>()
const modelDiagnosticDetails = ref<HTMLDetailsElement>()
const modelDiagnosticKey = ref('')
const dialogOpeners: Partial<Record<ModelDialog, HTMLElement>> = {}
const priceRow = ref<SchoolCatalogRow>()
const conditionsModel = ref<string>()
const usageOpen = ref(false)
const initialModel = ref('')
const initialUsageKey = ref('')
const initialUsageLabel = ref('')
const initialUsageSharedUpstream = ref(false)
const websiteDirectory = computed(() => overview.value?.website_directory)
const lastCrawl = computed(() => websiteDirectory.value?.last_run)
const sourceLabels = { website: '官网', key: 'Key', both: '官网和 Key' } as const
const offerReasonLabels: Record<string, string> = {
  not_published: '未发布',
  group_blocked: 'Key 分组受限',
  credential_blocked: 'Key 或线路被上游拒绝',
  probe_auth_rejected: '探活被上游拒绝认证或分组权限',
  credential_unreadable: 'Key 无法读取',
  catalog_or_credential_unavailable: '目录或 Key 待核实',
  catalog_missing: 'Key 目录未列出该模型',
  catalog_unverified: '渠道目录待复核',
  probe_unprobed: '等待首次探活',
  probe_stale: '探活时间待核对',
  probe_degraded: '宽限中 · 探活短时异常',
  probe_failed: '线路探活失败',
  limited_price: '仅特定档位有价',
  price_expired: '报价已过期',
  price_missing: '缺少可结算报价',
  derived_price_requires_review: '历史反推价待核对',
  unsupported_protocol_pricing: '此协议暂不支持结算',
  missing_upstream_multiplier: '计费倍率待核实',
  missing_reasoning_effort_multiplier: '缺少推理强度倍率',
  missing_input: '缺少输入单价',
  missing_output: '缺少输出单价',
  tier_range_invalid: '报价档位范围有误',
  price_conditions_invalid: '报价条件无效',
  billing_mode_non_token: '当前报价无法按 Token 结算',
  route_unavailable: '线路状态待核实',
}
const studentRateLabels: Record<keyof BeichenStudentQuote['bands'][number]['rates'], string> = {
  input: '输入', output: '输出', cache_read: '缓存读取', cache_write: '缓存写入',
  cache_write_5m: '缓存写入（5 分钟）', cache_write_1h: '缓存写入（1 小时）', cache_write_12h: '缓存写入（12 小时）',
}
const studentRateFields = Object.keys(studentRateLabels) as Array<keyof typeof studentRateLabels>

function studentBandLabel(band: BeichenStudentQuote['bands'][number]) {
  const min = formatTokens(band.min_input_tokens)
  const range = band.max_input_tokens == null
    ? band.min_input_tokens === 0 ? '不限输入 Token' : `输入 Token ≥ ${min}`
    : `输入 Token ${min} 至不足 ${formatTokens(band.max_input_tokens)}`
  return band.reasoning_effort ? range + ' · 推理强度 ' + band.reasoning_effort : range
}
const protocolLabels: Record<string, string> = {
  openai_compatible: 'OpenAI Chat',
  openai_responses: 'OpenAI Responses',
  anthropic: 'Anthropic Messages',
  google_gemini_v1beta: 'Gemini 原生',
}
function protocolLabel(value: string) {
  return protocolLabels[value] ?? bindingAdapterMeta(value as BindingAdapter).label
}
function normalizeSignal(value: string) {
  return value.trim().toLowerCase().replace(/[_ /.:]/g, '-').replace(/-+/g, '-').replace(/^-|-$/g, '')
}
const rescanKeys = computed(() => (overview.value?.credentials ?? []).filter(key => key.status === 'active'))
const rescanKeyAvailable = computed(() => rescanKeys.value.some(key => key.credential_id === rescanKey.value))
const bindingGroupDenials = computed(() => {
  const groups = new Map<string, number | null>()
  for (const model of overview.value?.model_catalog ?? []) {
    for (const route of model.bound_routes ?? []) {
      if (route.key_enabled && route.credential_id && route.group_status === 'not_allowed') {
        groups.set(route.credential_id, route.group_id)
      }
    }
  }
  return groups
})
const billingByKey = computed(() => new Map((overview.value?.datasets ?? [])
  .filter(dataset => dataset.kind === 'billing').map(dataset => {
    const deniedGroup = bindingGroupDenials.value.get(dataset.credential_id)
    return [dataset.credential_id, deniedGroup === undefined ? dataset : {
      ...dataset, group_status: 'not_allowed' as const, group_id: deniedGroup ?? dataset.group_id,
    }]
  })))
const pricesByKey = computed(() => new Map((overview.value?.datasets ?? [])
  .filter(dataset => dataset.kind === 'prices').map(dataset => [dataset.credential_id, dataset])))
const websiteKeyGroups = computed(() => indexWebsiteKeyGroups(websiteKeyInventory.value))
function confirmedWebsiteKey(credentialId?: string | null) {
  return credentialId && websiteKeyGroups.value.current ? websiteKeyGroups.value.matched.get(credentialId) : undefined
}
const websiteKeysNeedRefresh = computed(() => {
  return !websiteKeyGroups.value.current || rescanKeys.value.some(key => !confirmedWebsiteKey(key.credential_id))
})
const websiteKeysRefreshHint = computed(() => {
  const status = websiteKeyInventory.value?.status
  if (websiteKeyReadFailed.value) return '官网 Key 清单状态未知。'
  if (status === 'session_expired') {
    return '北辰网页会话已过期。请在北辰网页登录重新授权，再刷新清单。'
  }
  if (status === 'stale') return '这里显示上次读取的清单。刷新后可重新核对学校 Key 的分组和倍率。'
  if (status === 'unavailable') return '本次未能取得最新清单，保留已读取的记录。'
  if (status !== 'current') return '请从北辰官网刷新 Key 清单，以确认学校 Key 的分组和倍率。'
  if (websiteKeysNeedRefresh.value) {
    return '有 Key 缺少匹配记录。刷新清单可重新核对分组和倍率。'
  }
  return '在北辰官网换组后，可在这里立即核对 Key 的分组和倍率。'
})
const billingRows = computed(() => rescanKeys.value.flatMap(key => {
  const billing = billingByKey.value.get(key.credential_id)
  const websiteKey = confirmedWebsiteKey(key.credential_id)
  const previousGroup = websiteKey?.group_id == null
    ? lastKnownKeyGroup(websiteKeyGroups.value.matched.get(key.credential_id), billing) : undefined
  if (!billing?.billing_state && !websiteKey && !previousGroup) return []
  const currentBilling = websiteKey ? verifiedWebsiteKeyBilling(websiteKey, billing) : undefined
  return [{ ...billing, websiteKey, previousGroup, currentBilling, credential_id: key.credential_id, label: key.label }]
}))
const keyCapabilities = computed(() => (overview.value?.key_capabilities ?? []).map(key => {
  const group = key.website_group
  const websiteKey = confirmedWebsiteKey(key.credential_id)
  const visibleGroup = websiteKey?.group_id != null && websiteKey.group_id === group?.id &&
    rateLabel(websiteKey.rate) === rateLabel(group.rate_multiplier) ? group : null
  if (bindingGroupDenials.value.has(key.credential_id)) {
    return { ...key, website_group: visibleGroup, group_status: 'not_allowed' as const,
      models: [], models_error: '分组无权限' }
  }
  return { ...key, website_group: visibleGroup }
}))
const rebindModelCount = computed(() => new Set(rebindPlan.value?.changes.map(row => row.model_id)).size)

function keyGroupDiagnosis(key?: BeichenCatalogKey) {
  if (!key) return undefined
  const websiteKey = confirmedWebsiteKey(key.credential_id)
  if (websiteKey ? websiteKey.group_id === key.group_id : !key.group_stale) return key.group_diagnosis
}

function groupStudentPriceStatus(known: StudentPrice | undefined, schoolMultiplier: string | null,
  canShowStudent: boolean, higherOnly: boolean | undefined, mode: TeacherPriceModel['mode'] | undefined,
  route?: BeichenPreferredRoute, groupMultiplier?: string | number | null): StudentPrice {
  if (known && !['normal', 'manual', 'only_higher'].includes(known.status)) return known
  if (!route) return { status: 'no_route', reason: '没有已就绪的发布线路' }
  if (!schoolMultiplier) return { status: 'multiplier_pending', reason: '当前线路的学校系数待同步' }
  if (higherOnly) return known ?? { status: 'only_higher', reason: '官网只提供较高输入 Token 档位的单价' }
  if (canShowStudent) return known ?? { status: mode === 'manual' ? 'manual' : 'normal', reason: '' }
  if (groupMultiplier == null) return { status: 'multiplier_pending', reason: '当前线路的生效倍率待核对' }
  return { status: 'missing_base_price', reason: '当前线路缺少可用的基础单价' }
}

function currentGroupPrices(locations: BeichenWebsiteLocation[], credentialId: string | undefined,
  key: BeichenCatalogKey | undefined, route: BeichenPreferredRoute | undefined, record: TeacherPriceModel | undefined,
  hasBindingSnapshot: boolean, recordIdentityVerified: boolean, evidence?: TeacherBoundRoute,
  conditional?: SchoolQuote['conditionalPrice']) {
  const billing = credentialId ? billingByKey.value.get(credentialId) : undefined
  const prices = credentialId ? pricesByKey.value.get(credentialId) : undefined
  const schoolMultiplier = schoolPriceMultiplier(overview.value, credentialId)
  const websiteKey = confirmedWebsiteKey(credentialId)
  const groupId = evidence?.group_id ?? websiteKey?.group_id ?? null
  const groupKey = websiteKey?.group_id === groupId ? websiteKey : undefined
  const previousGroup = credentialId && groupId == null
    ? lastKnownKeyGroup(websiteKeyGroups.value.matched.get(credentialId), billing, key?.group_id) : undefined

  const isDerived = record?.price_source === 'derived_from_usage' || (!record?.price_source && record?.price_status === 'derived')
  const legacyTerms = record?.price_conditions
  const terms = record?.price_conditions_exact ?? (legacyTerms && Object.fromEntries(
    Object.entries(legacyTerms).filter(([field, value]) => !field.endsWith('_price') || value !== 0)))
  const priceObservedAt = record?.price_observed_at ?? prices?.last_success
  const fromSnapshot = record?.quote_effective_multiplier
  const canUseRecord = websiteKey ? priceBelongsToWebsiteKeyGroup(websiteKey, priceObservedAt, evidence?.group_id ?? billing?.group_id ?? key?.group_id)
    : !keyGroupIssue(billing) && (!previousGroup || evidence?.binding_ready && fromSnapshot != null)
  // 历史反推价只作小字参考，不再作为主价。
  const derived = canUseRecord && isDerived && record?.price_status === 'derived' && terms
    ? { price_conditions_exact: terms, observed_at: record.price_observed_at } : null

  const rateUnavailable = Boolean(billing?.last_error || keyGroupIssue(billing) ||
    billing?.billing_state === 'stale' || billing?.billing_state === 'unverified' || key?.group_stale)
  const synchronizedRate = billing?.billing_state === 'current'
    ? billing.effective_multiplier_text ?? billing.effective_multiplier : null
  const legacyRate = synchronizedRate ?? route?.effective_multiplier_text ?? route?.effective_multiplier
  const legacyPriceCurrent = (record?.price_status === 'confirmed' || record?.price_status === 'conditional' || derived) &&
    (!prices?.last_error || prices.official_price_missing)
  const groupMultiplier = canUseRecord && fromSnapshot != null ? fromSnapshot
    : websiteKey ? groupKey && websiteKeyEffectiveRate(groupKey, billing)
    : canUseRecord && !rateUnavailable && legacyPriceCurrent ? legacyRate : null
  const groupName = groupKey?.group_name ?? (billing?.group_id === groupId ? billing?.group_name : undefined)
  const baseRate = groupKey?.rate
  const rateForPrices = groupMultiplier == null ? null : baseRate ?? groupMultiplier
  const accountRate = groupMultiplier != null && keyGroupRate(String(rateForPrices)) !== keyGroupRate(String(groupMultiplier))
    ? groupMultiplier : null
  const effectiveRateText = groupMultiplier == null ? '' : keyGroupRate(String(groupMultiplier))

  const groupPlatforms = new Set((websiteDirectory.value?.groups ?? [])
    .filter(item => item.group_id === groupId && !item.retained && !item.incomplete)
    .map(item => item.platform.trim().toLowerCase()).filter(Boolean))
  const platform = groupPlatforms.size === 1 ? [...groupPlatforms][0] : undefined
  const current = groupId == null ? null : buildCurrentGroupPriceRow(locations, groupId, {
    keyGroup: { id: groupId, name: groupName, platform, rate: rateForPrices, account_rate: accountRate },
    schoolMultiplier,
  })
  const knownPrice = evidence?.student_price
  const currentRoutePrice = evidence?.binding_ready && (knownPrice
    ? ['normal', 'manual', 'only_higher'].includes(knownPrice.status)
    : evidence.price_covered && ['confirmed', 'manual', 'conditional'].includes(evidence.price_state))
  const billingMode = String(terms?.billing_mode ?? '').trim().toLowerCase()
  const tokenBilling = !billingMode || billingMode === 'token'
  // A pre-bound_routes response can still prove the same Key and upstream model
  // through the selected preferred route plus the exact observed record.
  const legacyPrice = tokenBilling && !hasBindingSnapshot && recordIdentityVerified && Boolean(route) &&
    record?.price_covered !== false
  const legacyRecordPrice = legacyPrice && (!isDerived || record?.mode === 'manual') && record?.school_rates != null
  // With no usable directory base, the saved quote must belong to a ready route and the current Key version.
  const verifiedLegacyTerms = !current?.base_missing || route?.state === 'ready' && canUseRecord && Boolean(priceObservedAt)
  const legacyQuotedPrice = legacyPrice && legacyPriceCurrent && !isDerived && terms != null && groupMultiplier != null &&
    verifiedLegacyTerms && priceConditionsCoverBase(terms, record?.price_conditions)
  const trustedRates = currentRoutePrice || legacyRecordPrice
  const actualRates = trustedRates && tokenBilling && (!isDerived || record?.mode === 'manual') ? baseSchoolRates(record) : null
  // A verified fixed snapshot can include a shared base absent from this group's directory.
  const snapshotBase = current?.base_missing && currentRoutePrice && recordIdentityVerified && canUseRecord &&
    record?.mode === 'follow' && record.price_status === 'confirmed' && record.price_conditions_exact && fromSnapshot != null
    ? schoolConditionalPrice(record.price_conditions_exact, fromSnapshot, schoolMultiplier, priceObservedAt) : undefined
  const conditionPrice = evidence?.price_state === 'conditional' && currentRoutePrice && !actualRates ? conditional : snapshotBase
  const baseBand = conditionPrice ? schoolTokenPriceAt(conditionPrice, 0n) : null
  const baseRows = new Map(baseBand?.rows.map(field => [field.key, field]))
  const groupStudentMultiplier = studentPriceAmount(groupMultiplier == null ? null : String(groupMultiplier), schoolMultiplier)
  const legacyRows = new Map(legacyQuotedPrice && groupStudentMultiplier != null
    ? priceDetailRows(terms, groupStudentMultiplier).map(field => [field.key, field.credits])
    : [])
  const activePrices = actualRates ? {
    input: studentPriceAmount(actualRates.input, schoolMultiplier),
    output: studentPriceAmount(actualRates.output, schoolMultiplier),
    cache5m: studentPriceAmount(actualRates.cache_write, schoolMultiplier),
    cache1h: record?.mode === 'manual' ? studentPriceAmount(actualRates.cache_write, schoolMultiplier)
      : canUseRecord && groupStudentMultiplier != null ? priceDetailRows(terms, groupStudentMultiplier)
        .find(field => field.key === 'cache_write_1h')?.credits ?? null : null,
    cache_read: studentPriceAmount(actualRates.cache_read, schoolMultiplier),
  } : {
    input: baseRows.get('input')?.student ?? legacyRows.get('input') ?? null,
    output: baseRows.get('output')?.student ?? legacyRows.get('output') ?? null,
    cache5m: baseRows.get('cache_write_5m')?.student ?? legacyRows.get('cache_write_5m') ?? null,
    cache1h: baseRows.get('cache_write_1h')?.student ?? legacyRows.get('cache_write_1h') ?? null,
    cache_read: baseRows.get('cache_read')?.student ?? legacyRows.get('cache_read') ?? null,
  }
  const catalogStudent = current && !conditionPrice ? { ...current.student } : null
  const hasStudentValues = Object.values(activePrices).some(amount => amount != null)
  const studentStatus = groupStudentPriceStatus(knownPrice, schoolMultiplier, hasStudentValues,
    conditionPrice?.onlyHigher, record?.mode, route, groupMultiplier)
  if (current) {
    current.student = activePrices
    current.student_source = hasStudentValues || conditionPrice ? record?.mode === 'manual' ? 'manual' : 'website' : null
    current.student_status = studentStatus
  }
  if (current && conditionPrice) {
    current.official = {
      input: baseRows.get('input')?.yuan ?? null,
      output: baseRows.get('output')?.yuan ?? null,
      cache5m: baseRows.get('cache_write_5m')?.yuan ?? null,
      cache1h: baseRows.get('cache_write_1h')?.yuan ?? null,
      cache_read: baseRows.get('cache_read')?.yuan ?? null,
    }
    current.base_missing = !baseBand
    current.base_note = null
    current.price_conditions_exact = record?.price_conditions_exact ?? null
    current.observed_at = conditionPrice?.observedAt ?? null
  }
  const higherBands = conditionPrice?.intervals.filter(tier => tier.minTokens !== '0') ?? []
  const tierNote = conditionPrice?.onlyHigher
    ? `仅高档 · ${BigInt(higherBands[0]?.minTokens ?? '0').toLocaleString('zh-CN')} Token 起`
    : higherBands.length === 1 && higherBands[0].maxTokens == null && baseBand
      ? `基础档 · 达 ${BigInt(higherBands[0].minTokens).toLocaleString('zh-CN')} Token 按高档`
      : conditionPrice?.intervals.length ? (baseBand ? '基础档 · 按输入 Token 分档' : '按输入 Token 分档') : ''
  const catalogParts = catalogStudent ? [
    ['输入', catalogStudent.input], ['输出', catalogStudent.output], ['缓存写 5m', catalogStudent.cache5m],
    ['缓存写 1h', catalogStudent.cache1h], ['缓存读', catalogStudent.cache_read],
  ].flatMap(([label, value]) => value == null ? [] : [`${label} ${formatPriceAmount(value)}`]) : []
  const catalogNote = catalogParts.length ? '官网目录参考学生价（积分 / 1M）：' + catalogParts.join(' · ') : ''
  const website = current?.price_conditions_exact
    ? { price_conditions_exact: current.price_conditions_exact, observed_at: current.observed_at }
    : null
  const observedAt = current?.observed_at ?? derived?.observed_at ?? null
  const reference = derived?.price_conditions_exact ? priceReferenceText(derived.price_conditions_exact) : null
  const derivedNote = current?.base_missing && reference
    ? `历史流水参考：${reference}（每 1M Token，未作为主价）`
    : ''
  return {
    current, website, observedAt, activePrices, tierNote, catalogNote, studentStatus,
    unmatched: Boolean(credentialId && groupId == null),
    currentTitle: current ? `当前 Key 分组 ${current.group_id} · ${effectiveRateText ? '生效 ' + effectiveRateText : '倍率待核实'}` : '',
    baseNote: current?.base_note ?? '',
    derivedNote,
    observedLabel: formatObservedAt(observedAt),
    officialPriceMissing: prices?.official_price_missing,
  }
}

function boundPriceLabel(route: TeacherBoundRoute) {
  switch (route.price_state) {
    case 'manual': return '手动价'
    case 'confirmed': return '固定价'
    case 'conditional': return '条件价'
    case 'derived': return '反推价待核对'
    case 'missing': return '缺报价'
    default: return '报价待核实'
  }
}

function boundGroupIssue(route: TeacherBoundRoute, keys: BeichenCatalogKey[]) {
  if (!route.key_enabled) return ''
  if (route.group_status === 'not_allowed') return '分组无权限'
  if (route.group_status === 'not_found') return 'Key 分组不存在'
  if (route.group_status === 'pending') return '分组待核对'
  const diagnosis = keyGroupDiagnosis(keys.find(key => key.credential_id === route.credential_id &&
    (!key.upstream_model || key.upstream_model.toLowerCase() === route.upstream_model.toLowerCase())))
  if (diagnosis === 'model_outside_key_group') return '分组不匹配'
  if (diagnosis === 'group_rate_mismatch' || diagnosis === 'price_outside_key_group' && !route.price_covered) return '分组计费规则待核对'
  return ''
}

const probeLabels = {
  passed: '探活通过', unprobed: '待探活', confirmed: '探活确认失败',
  temporary: '探活短时异常', billing: '渠道计费待核对', unconfirmed: '探活待确认',
  grace: '可用 · 最近一次失败，宽限中',
} as const

function probeFailureState(probe: TeacherBoundRoute['probe']): Exclude<keyof typeof probeLabels, 'passed' | 'unprobed'> {
  const status = probe?.status_code ?? 0
  if (status === 402 || probe?.error_code === 'payment_required') return 'billing'
  if (status === 401 || status === 403 || status === 404) return 'confirmed'
  if (status === 408 || status === 429 || status >= 500 && status < 600 ||
    probe?.error_code === 'timeout' || probe?.error_code === 'network_error') return 'temporary'
  return 'unconfirmed'
}

function probeObservedFailure(probe: TeacherBoundRoute['probe']) {
  const status = probe?.status_code ?? 0
  return Boolean(probe?.error_code) || status < 200 || status >= 300
}

function probeFailureReason(probe?: { status_code: number; error_code?: string | null } | null) {
  const status = probe?.status_code ?? 0
  if (status === 402 || probe?.error_code === 'payment_required') return '渠道计费待核对（HTTP 402）'
  if (status === 401) return '上游认证失败（HTTP 401）'
  if (status === 403) return '上游拒绝或分组无权限（HTTP 403）'
  if (status === 404) return '上游未提供该端点（HTTP 404）'
  if (status === 408) return '上游请求超时（HTTP 408）'
  if (status === 429) return '上游暂时限流（HTTP 429）'
  if (status >= 500 && status < 600) return `上游服务暂时不可用（HTTP ${status}）`
  if (probe?.error_code === 'timeout') return '上游请求超时'
  if (probe?.error_code === 'network_error') return '网络请求失败'
  return status ? `最近一次探活未通过（HTTP ${status}）` : '最近一次探活未通过'
}

function probeGraceActive(route: TeacherBoundRoute) {
  return route.probe_state === 'passed' && Boolean(route.probe) && probeObservedFailure(route.probe) &&
    Boolean(route.probe?.last_passed_at)
}

function boundRouteProbeLabel(route: TeacherBoundRoute) {
  if (route.probe_state === 'failed') return probeLabels[probeFailureState(route.probe)]
  if (route.probe_state === 'passed') return route.probe_grace || probeGraceActive(route) ? probeLabels.grace : probeLabels.passed
  return probeLabels.unprobed
}

function remainingRouteAvailability(routes: TeacherBoundRoute[], previousRecommendation?: string | null) {
  const passed = routes.filter(route => route.probe_state === 'passed')
  const unprobed = routes.filter(route => route.probe_state === 'unprobed')
  const candidates = passed.length ? passed : unprobed
  const recommended = candidates.find(route => route.protocol === previousRecommendation) ??
    candidates.sort((left, right) => left.priority - right.priority || left.protocol.localeCompare(right.protocol))[0]
  const temporary = routes.filter(route => route.probe_state === 'failed' && probeFailureState(route.probe) === 'temporary')
  const grace = passed.some(route => route.probe_grace || probeGraceActive(route))
  const evidence = { recommendedProtocol: recommended?.protocol }
  if (passed.length) return { ...evidence, probeState: 'passed' as const, availability: 'available',
    availabilityReason: grace ? '已验证通过，最近一次真实失败仍在三日宽限内。' : '', actionHint: '可使用推荐协议接入。' }
  if (!routes.length) return { ...evidence, probeState: 'unprobed' as const, availability: 'unverified',
    availabilityReason: '绑定 Key 的分组已变化，请刷新模型并复核目录。', actionHint: '请用当前 Key 重扫目录并探活。' }
  if (unprobed.length) return { ...evidence, probeState: 'unprobed' as const, availability: 'unverified',
    availabilityReason: '已有绑定线路，当前还没有通过探活的协议。', actionHint: '发起探活以确认已发布协议。' }
  return { ...evidence, probeState: 'failed' as const, availability: 'maintenance',
    availabilityReason: temporary.length ? '最近一次探活短时异常，线路可用性待确认。'
        : routes.some(route => probeFailureState(route.probe) === 'billing') ? '渠道计费待核对（HTTP 402）。'
          : '当前线路最近一次探活未通过。', actionHint: '请核对剩余线路并重新探活。' }
}

function routeHasSettlementPrice(route: TeacherBoundRoute) {
  if (!route.binding_ready) return false
  const status = route.student_price?.status
  if (status) return ['normal', 'manual', 'only_higher'].includes(status)
  return route.price_covered && ['confirmed', 'manual', 'conditional'].includes(route.price_state)
}

function catalogRowCredentialIds(entry: TeacherCatalogModel) {
  const ids = new Set<string>()
  const hasBindings = Boolean(entry.bound_routes?.length)
  const routes = hasBindings ? entry.bound_routes! : entry.preferred_routes ?? []
  for (const route of routes) {
    if (route.credential_id?.trim()) ids.add(route.credential_id.trim())
  }
  // Per-school bindings are authoritative when present. Credential IDs on
  // legacy rows have no binding split, so retain them for compatibility.
  if (!hasBindings) {
    const credentialIds = (entry.credential_ids ?? []).filter(id => id.trim())
    const overlapsPreferred = credentialIds.some(id => ids.has(id.trim()))
    if (!ids.size || !overlapsPreferred) {
      for (const id of credentialIds) ids.add(id.trim())
    }
  }
  return ids
}

function usageBindingSignatures(entry: TeacherCatalogModel, credentialIds = catalogRowCredentialIds(entry)) {
  const signatures = new Set<string>()
  const routes = entry.bound_routes?.length ? entry.bound_routes : entry.preferred_routes ?? []
  const add = (credentialId?: string | null, upstream?: string | null) => {
    const key = credentialId?.trim().toLowerCase()
    const model = (upstream ?? entry.model).trim().toLowerCase()
    if (key && model) signatures.add(key + '|' + model)
  }
  for (const route of routes) add(route.credential_id, route.upstream_model)
  for (const key of entry.catalog_keys ?? []) {
    if (key.state === 'listed' && !key.stale && credentialIds.has(key.credential_id)) {
      add(key.credential_id, key.upstream_model)
    }
  }
  return signatures
}

function currentOfferRoute(route: BeichenStudentRouteDiagnostic, bindings: TeacherBoundRoute[]): BeichenStudentRouteDiagnostic {
  const website = websiteKeyGroups.value.matched.get(route.credential_id)
  if (!website?.last_seen || (website.enabled !== false && (website.group_id == null || website.group_id === route.group_id))) return route
  const checkedAt = bindings.filter(binding => binding.credential_id === route.credential_id && binding.protocol === route.protocol)
    .map(binding => binding.group_checked_at ?? '').sort().at(-1) || route.evidence_since
  if (!(Date.parse(website.last_seen) > Date.parse(checkedAt))) return route
  // The concurrently read inventory can already reflect a change that the overview has yet to see.
  return { ...route, stable: false, dispatch_eligible: false, probe_state: 'unprobed',
    reason_codes: [website.enabled === false ? 'group_blocked' : 'catalog_unverified'] }
}

const mainListing = computed(() => availableModels.value && new Map(availableModels.value
  .filter(model => model.addable === true && model.student_offers)
  .map(model => [(model.school_model_id || model.model_id).toLowerCase(), model])))

function actualUpstreamPrice(record: TeacherPriceModel | undefined, route: TeacherBoundRoute | undefined,
  band?: BeichenStudentQuote['bands'][number]) {
  if (!record || !route?.binding_ready || !route.price_covered || record.price_covered === false ||
    record.price_status === 'derived' || record.price_source === 'derived_from_usage') return
  const terms = record.price_conditions_exact
  const conditional = terms && (terms.intervals?.length || Object.keys(terms.reasoning_effort_multipliers ?? {}).length ||
    terms.cache_write_1h_price != null || terms.cache_write_12h_price != null || !record.upstream_rates)
  if (conditional || route.price_state === 'conditional') {
    if (!terms || record.quote_effective_multiplier == null) return
    const price = schoolConditionalPrice(terms, record.quote_effective_multiplier, null, record.price_observed_at, record.price_conditions)
    const minimum = band?.min_input_tokens ?? 0
    const chosen = price && Number.isSafeInteger(minimum) ? schoolTokenPriceAt(price, BigInt(minimum)) : null
    if (!chosen?.rows.every(row => row.key !== 'input' && row.key !== 'output' || row.settlement != null)) return
    return { rows: chosen.rows.map(row => ({ label: row.label, amount: shiftDecimal(row.settlement, -2) })),
      at: price?.observedAt, band: chosen.label }
  }
  const rates = record.upstream_rates
  if (record.price_status !== 'confirmed' || rates?.input == null || rates.output == null) return
  const fixedAmount = (value: string | number | null | undefined) =>
    typeof value === 'string' && /^\d+(\.\d+)?$/.test(value) || typeof value === 'number' && Number.isSafeInteger(value) && value > 0
      ? shiftDecimal(value, -6) : '—'
  const input = fixedAmount(rates.input)
  const output = fixedAmount(rates.output)
  if (input === '—' || output === '—') return
  return {
    at: record.price_observed_at,
    band: '',
    rows: [
      { label: '输入', amount: input }, { label: '输出', amount: output },
      { label: '缓存写入（5 分钟）', amount: fixedAmount(rates.cache_write) },
      { label: '缓存写入（1 小时）', amount: '—' },
      { label: '缓存命中', amount: fixedAmount(rates.cache_read) },
    ],
  }
}

const catalog = computed(() => {
  const data = overview.value
  if (!data) return []
  const changedGroups = new Set<string>()
  const rawCatalog = data.model_catalog?.map(entry => {
    const routes = entry.bound_routes
    if (!routes?.length) return entry
    const changedKeys = new Set<string>()
    const boundRoutes = routes.map(route => {
      const website = confirmedWebsiteKey(route.credential_id)
      if (!route.key_enabled || !route.credential_id || website?.group_id == null || website.group_id === route.group_id) return route
      if (route.group_checked_at && website.last_seen && Date.parse(website.last_seen) <= Date.parse(route.group_checked_at)) return route
      changedKeys.add(route.credential_id)
      return { ...route, group_id: website.group_id, group_status: 'pending', binding_ready: false,
        catalog_state: 'catalog_stale', price_covered: false, price_state: 'unverified', probe_state: 'unprobed', probe: null,
        student_price: { status: 'no_route' as const, reason: '该线路的 Key 分组已变更，目录待复核' } }
    })
    if (!changedKeys.size) return entry
    changedGroups.add(teacherCatalogReference(entry).toLowerCase())
    const catalogKeys = entry.catalog_keys?.map(key => changedKeys.has(key.credential_id) ? { ...key, stale: true } : key)
    return { ...entry, bound_routes: boundRoutes, catalog_keys: catalogKeys }
  })
  const modelCatalog = rawCatalog && mergeSchoolCatalogEntries(rawCatalog)
  const entries = new Map((modelCatalog ?? []).map(row => [teacherCatalogReference(row).toLowerCase(), row]))
  const usageUpstreamGroups = new Map<string, Set<string>>()
  for (const entry of modelCatalog ?? []) {
    if (entry.retired) continue
    const identity = teacherCatalogUsageKey(entry) ?? teacherCatalogReference(entry)
    const credentialIds = catalogRowCredentialIds(entry)
    for (const signature of usageBindingSignatures(entry, credentialIds)) {
      const models = usageUpstreamGroups.get(signature)
      if (models) models.add(identity)
      else usageUpstreamGroups.set(signature, new Set([identity]))
    }
  }
  const observedPrices = new Map((data.models ?? []).map(record => [
    record.credential_id + ':' + record.model.toLowerCase(), record,
  ]))
  return schoolCatalog({ ...data, model_catalog: modelCatalog }, props.providerId, websiteKeyGroups.value).map(row => {
    const catalogKey = (row.catalogKey ?? row.model).toLowerCase()
    const entry = entries.get(catalogKey) ?? { model: row.model, school_model: row.school }
    const rowCredentialIds = catalogRowCredentialIds(entry)
    const scopedCredentialIds = entry.credential_ids == null
      ? undefined : entry.credential_ids.filter(id => rowCredentialIds.has(id))
    const filteredCatalogKeys = (entry.catalog_keys ?? [])
      .filter(key => rowCredentialIds.size === 0
        ? scopedCredentialIds === undefined
        : rowCredentialIds.has(key.credential_id))
    const usageSharedUpstream = [...usageBindingSignatures(entry, rowCredentialIds)]
      .some(signature => (usageUpstreamGroups.get(signature)?.size ?? 0) > 1)
    const retired = entry.retired === true
    const source = entry.source
    const websiteOnly = entry.catalog_state === 'website_only'
    const listed = !retired && (entry.catalog_state ? entry.catalog_state === 'key_listed' : scopedCredentialIds?.length !== 0)
    const activation = entry.activation
    const preferred = (entry.preferred_routes ?? []).filter(route => route.provider_id === props.providerId && route.credential_id &&
      route.school_model.toLowerCase() === row.school.toLowerCase())
    const changedGroup = changedGroups.has(catalogKey)
    const boundRoutes = entry.bound_routes ?? []
    const readyRoutes = boundRoutes.filter(route => route.binding_ready)
    const bindingIssue = retired ? undefined : entry.binding_issue
    const primaryGroupDenial = bindingIssue?.code === 'group_not_allowed'
    const pricedRoutes = readyRoutes.filter(routeHasSettlementPrice)
    const recomputeAvailability = changedGroup || Boolean(entry.upstreamEntries?.length && readyRoutes.length)
    const routeProbe = recomputeAvailability ? remainingRouteAvailability(readyRoutes, entry.route_availability?.recommended_protocol) : undefined
    const remaining = recomputeAvailability ? (readyRoutes.length && !pricedRoutes.length
      ? { ...routeProbe!, recommendedProtocol: undefined, availability: 'unavailable',
        availabilityReason: '没有可结算的线路报价。历史反推价只作参考，请同步正式价或设置手动价。',
        actionHint: '请同步价格或设置手动价。' }
      : remainingRouteAvailability(pricedRoutes, entry.route_availability?.recommended_protocol)) : undefined
    const legacyBoundIds = preferred.filter(route => route.state === 'ready').map(route => route.credential_id!)
    const boundIds = new Set(entry.bound_routes
      ? boundRoutes.filter(route => route.key_enabled && route.credential_id).map(route => route.credential_id!)
      : legacyBoundIds)
    const catalogKeys = filteredCatalogKeys
    const locations = entry.website_locations ?? []
    const catalogPending = !primaryGroupDenial && (entry.bound_catalog_pending || changedGroup)
    const keyCoverage = changedGroup ? new Set(boundRoutes.filter(route =>
      route.key_enabled && route.credential_id && route.catalog_state === 'key_listed').map(route => route.credential_id)).size
      : entry.covered_bound_key_count ?? boundIds.size
    const readyCount = changedGroup ? new Set(readyRoutes.map(route => route.credential_id + ':' + route.upstream_model + ':' + route.protocol)).size
      : entry.ready_count ?? row.readyCount
    const routeCount = entry.route_count ?? row.routeCount
    const priceStates = new Set(readyRoutes.map(route => route.price_state))
    const priceState = changedGroup ? (priceStates.size > 1 ? 'mixed' : priceStates.values().next().value ?? 'unverified')
      : entry.price_state ?? oldPriceState(row)
    const reportedMissingPrice = !changedGroup && entry.price_state === 'missing'
    const priceBlocker = changedGroup ? undefined : entry.price_blocker?.message?.trim()
    const hasBindingSnapshot = Boolean(entry.bound_routes?.length)
    const legacyManualPrice = !hasBindingSnapshot && row.quotes.some(quote => quote.mode === 'manual' && quote.priceReady)
    const legacyQuotePrice = !hasBindingSnapshot && row.quotes.some(quote =>
      quote.priceReady && quote.status !== 'derived' &&
      (quote.mode === 'manual' || quote.status === 'confirmed' || quote.status === 'conditional'))
    const legacyEntryPrice = !hasBindingSnapshot && entry.price_covered === true &&
      entry.price_state !== 'derived' && entry.price_state !== 'missing'
    const priceCovered = !retired && !websiteOnly && (hasBindingSnapshot
      ? pricedRoutes.length > 0
      : legacyManualPrice || legacyQuotePrice || legacyEntryPrice)
    const routeBlocked = routeCount === 0 || entry.blockers?.some(blocker => routeBlockerCodes.has(blocker.code)) === true
    const blockerMessages = (entry.blockers ?? [])
      .filter(blocker => !routeBlocked || !priceBlockerCodes.has(blocker.code))
      .map(blocker => blocker.code === 'probe_failed'
        ? activationMessage(blocker.code, blocker.message)
        : blocker.message?.trim()).filter(Boolean)
    const authBlockerMessage = entry.blockers?.find(blocker => blocker.code === 'auth_failed')?.message
    const hasKnownGroup = (id?: string | null) => confirmedWebsiteKey(id)?.group_id != null
    const priceOptions = schoolPriceRoutes(entry, props.providerId, row.school)
      .sort((left, right) => Number(right.state === 'ready') - Number(left.state === 'ready') ||
        Number(right.school_model === row.school) - Number(left.school_model === row.school) ||
        (!entry.bound_routes ? Number(hasKnownGroup(right.credential_id)) - Number(hasKnownGroup(left.credential_id)) : 0) ||
        left.priority - right.priority)
      .map(route => ({ route, binding: matchingSchoolBinding(boundRoutes, route) }))
    const primaryOption = priceOptions[0]
    const primaryEvidence = primaryOption?.binding
    const boundPriceOptions = priceOptions.filter(option =>
      option.binding?.binding_ready && option.route.adapter === primaryOption?.route.adapter)
    const priceOption = boundPriceOptions.find(({ binding }) => binding?.student_price
      ? ['normal', 'manual'].includes(binding.student_price.status) : binding?.price_covered)
      ?? boundPriceOptions.find(({ binding }) => binding?.student_price?.status === 'only_higher') ?? primaryOption
    const priceRoute = priceOption?.route
    const priceEvidence = priceOption?.binding
    const listedKeys = catalogKeys.filter(key => key.state === 'listed' && !key.stale)
    const published = entry.published ?? (row.status === 'active' || activation === 'active' || boundRoutes.some(route => route.published))
    const offerRoutes = entry.student_offer_routes?.map(route => currentOfferRoute(route, boundRoutes))
    const diagnosticOffers = published && !retired && !websiteOnly ? teacherStudentQuotes(entry, offerRoutes ?? []) : []
    const listedModel = mainListing.value?.get(catalogKey) ?? mainListing.value?.get(row.school.toLowerCase())
    const canonicalOffers = listedModel?.student_offers
    const canonicalPrice = listedModel && schoolReferencePrice(listedModel.model_id, canonicalOffers)
    const canonicalRoute = canonicalPrice?.quote && offerRoutes?.find(route =>
      route.route_ref === canonicalPrice.quote.route_ref && route.protocol === canonicalPrice.quote.protocol)
    const currentDiagnostic = diagnosticOffers.find(({ route, quote }) => teacherRouteHasUsableQuote(route, quote))
    // Browser evidence can be newer than the overview and default-list reads.
    // A canonical quote remains usable only when its own route still passes.
    const canonicalEvidenceCurrent = canonicalRoute
      ? teacherRouteHasUsableQuote(canonicalRoute, canonicalPrice?.quote)
      : offerRoutes === undefined ? !changedGroup : false
    const canonical = canonicalPrice && canonicalEvidenceCurrent ? canonicalPrice : undefined
    // Old list responses may omit addable. Their route diagnostics still
    // allow a conservative fallback while independently checking Key changes.
    const legacyPrice = !mainListing.value ? currentDiagnostic : undefined
    const changedCanonical = listedModel && canonicalPrice && !canonical ? currentDiagnostic : undefined
    const referencePrice = canonical ?? changedCanonical ?? legacyPrice ??
      (!mainListing.value ? diagnosticOffers[0] : undefined)
    const referenceQuote = referencePrice?.quote
    const referenceBand = canonical?.band ?? (referenceQuote && (studentQuoteBaseBand(referenceQuote) ?? referenceQuote.bands[0]))
    const referenceRates = referenceQuote && referenceBand && schoolReferenceRates(referenceQuote, referenceBand)
    const available = Boolean(canonical || changedCanonical || legacyPrice)
    const quoteRoute = offerRoutes?.find(route => route.route_ref === referenceQuote?.route_ref && route.dispatch_eligible)
    const quoteBindings = quoteRoute ? boundRoutes.filter(route => route.credential_id === quoteRoute.credential_id &&
      route.protocol === quoteRoute.protocol && route.group_id === quoteRoute.group_id && route.published) : []
    const upstreamBinding = referenceQuote ? (quoteBindings.length === 1 ? quoteBindings[0] : undefined) : priceEvidence
    const upstreamRecord = upstreamBinding && observedPrices.get(upstreamBinding.credential_id + ':' + upstreamBinding.upstream_model.toLowerCase())
    const upstreamPrice = actualUpstreamPrice(upstreamRecord, upstreamBinding, referenceBand)
    const credentialId = priceRoute?.credential_id ??
      (!published ? (listedKeys.find(key => confirmedWebsiteKey(key.credential_id)?.group_id != null) ?? listedKeys[0])?.credential_id : undefined)
    const priceKey = catalogKeys.find(key => key.credential_id === credentialId &&
      (!priceRoute?.upstream_model || !key.upstream_model || key.upstream_model.toLowerCase() === priceRoute.upstream_model.toLowerCase()))
    const upstreamModel = (priceRoute?.upstream_model ?? priceKey?.upstream_model ?? row.model).toLowerCase()
    const record = credentialId ? observedPrices.get(credentialId + ':' + upstreamModel) : undefined
    const recordIdentityVerified = Boolean(record && credentialId && upstreamModel &&
      record.credential_id === credentialId && record.model.toLowerCase() === upstreamModel)
    const conditional = row.quotes.find(quote => quote.credentialId === credentialId &&
      quote.upstreamModel === upstreamModel)?.conditionalPrice
    const upstreamEntry = entry.upstreamEntries?.find(item => item.model.toLowerCase() === upstreamModel)
    const priceLocations = upstreamEntry ? upstreamEntry.website_locations ?? [] : locations
    const groupPrices = currentGroupPrices(priceLocations, credentialId ?? undefined, priceKey, priceRoute, record,
      entry.bound_routes != null, recordIdentityVerified, priceEvidence, conditional)
    if (!priceEvidence?.binding_ready && !changedGroup && entry.student_price?.status === 'no_route') {
      groupPrices.studentStatus = entry.student_price
      if (groupPrices.current) groupPrices.current.student_status = entry.student_price
    }
    const websiteTerms = groupPrices.website?.price_conditions_exact
    const detailQuotes = row.quotes.filter(quote =>
      (quote.credentialId == null || rowCredentialIds.has(quote.credentialId)) &&
      (entry.upstreamEntries || hasPriceConditions(quote) || needsPriceDetails(quote.conditions) ||
        (!quote.conditions && quote.status === 'confirmed' && quote.actual)))
    const detailWebsite = websiteTerms && needsPriceDetails(websiteTerms) && !detailQuotes.some(quote => quote.conditions === websiteTerms)
      ? formatPriceConditions(websiteTerms, null, true).standard : null
    const boundCatalogKeys = catalogKeys.filter(key => boundIds.has(key.credential_id) &&
      (!key.upstream_model || !entry.bound_routes || boundRoutes.some(route => route.credential_id === key.credential_id &&
        route.upstream_model.toLowerCase() === key.upstream_model?.toLowerCase())))
    const routeGroupIssues = new Map(boundRoutes.map(route => [route, boundGroupIssue(route, boundCatalogKeys)]))
    const statuses = boundRoutes.filter(route => route.key_enabled)
      .map(route => ({ state: route.group_status, id: route.group_id }))
    if (!entry.bound_routes) {
      for (const id of boundIds) {
        const billing = billingByKey.value.get(id)
        statuses.push({ state: billing?.group_status, id: billing?.group_id ?? null })
      }
    }
    const deniedGroups = [...new Set(statuses.filter(group => group.state === 'not_allowed')
      .map(group => group.id == null ? '分组无权限' : '分组无权限 · 分组 ' + group.id))]
    const missingGroup = statuses.some(group => group.state === 'not_found')
    const groupDiagnoses = new Set(boundCatalogKeys.map(keyGroupDiagnosis))
    const groupMismatch = missingGroup || groupDiagnoses.has('model_outside_key_group')
    const groupRateMismatch = groupDiagnoses.has('group_rate_mismatch') ||
      (groupDiagnoses.has('price_outside_key_group') && !priceCovered)
    const partialGroupCheck = readyCount > 0 && (bindingIssue?.code === 'partial_group_check' ||
      readyRoutes.some(route => !routeGroupIssues.get(route)) &&
      boundRoutes.some(route => route.published && routeGroupIssues.get(route)))
    const availability = remaining?.availability ?? entry.route_availability?.availability
    const probeState = remaining?.probeState ?? entry.probe_state
    const probeFailures = boundRoutes.filter(route => route.probe_state === 'failed').map(route => probeFailureState(route.probe))
    let failedProbeState: ReturnType<typeof probeFailureState> | undefined
    if (probeFailures.includes('temporary')) failedProbeState = 'temporary'
    else if (probeFailures.includes('billing')) failedProbeState = 'billing'
    else if (probeFailures.length && probeFailures.every(state => state === 'confirmed')) failedProbeState = 'confirmed'
    const probeDisplay = probeState === 'failed'
      ? (availability === 'degraded' ? 'temporary' : failedProbeState ?? 'unconfirmed')
      : probeState === 'passed' && boundRoutes.some(route => route.probe_grace || probeGraceActive(route)) ? 'grace' : probeState
    const probeGraceRoute = boundRoutes.find(route => route.probe_grace || probeGraceActive(route))
    const probeTimes = boundRoutes.flatMap(route => route.probe ? [route.probe.checked_at] : [])
    if (!changedGroup && entry.last_probe_at) probeTimes.push(entry.last_probe_at)
    const lastProbeAt = probeTimes.sort((left, right) => Date.parse(right) - Date.parse(left))[0]
    const availabilityState = remaining ? undefined : entry.route_availability?.availability_state
    const routeState = routeProbe?.availability ?? entry.route_availability?.availability
    const reportedPriceUnavailable = availability === 'price_unavailable' || availabilityState === 'price_unavailable'
    const unavailable = availability === 'unavailable' || availabilityState === 'unavailable'
    const anomaly = !retired && !websiteOnly && (!partialGroupCheck &&
      Boolean(bindingIssue || groupMismatch || groupRateMismatch || deniedGroups.length || catalogPending) ||
      published && (unavailable || reportedPriceUnavailable || availability === 'maintenance' || availability === 'degraded'))
    const active = !retired && !anomaly && published && row.status !== 'pending_configuration' && readyCount > 0
    const availableProtocols = remaining ? readyRoutes.map(route => route.protocol) : entry.route_availability?.protocols ?? []
    const protocolNames = remaining || availableProtocols.length ? availableProtocols : entry.protocols ?? []
    const derivedOnly = !priceCovered && priceState === 'derived'
    const priceMissing = !retired && !websiteOnly && !priceCovered && (reportedPriceUnavailable || reportedMissingPrice || derivedOnly ||
      readyRoutes.length > 0 && !pricedRoutes.length ||
      priceState !== 'unverified' && priceState !== 'conditional' &&
      (priceState === 'missing' || priceState === 'derived' || Boolean(priceBlocker)) &&
      (entry.price_covered === false || Boolean(priceBlocker) || !websiteTerms ||
        missingPriceDetailLabels(websiteTerms).some(label => !label.startsWith('缓存'))))
    const priceUnavailable = published && (reportedPriceUnavailable || priceMissing &&
      (routeState !== 'maintenance' || !primaryGroupDenial))
    return {
      ...row, retired, active, published, activation, canDisable: row.canDisable,
      modelGroup: available ? 'available' as const : 'unavailable' as const,
      offerRoutes, referenceOffers: diagnosticOffers, referenceQuote, referenceBand, referenceRates, upstreamPrice,
      quoteRoute, offerReason: entry.student_offers?.reason_code,
      catalogMissing: entry.catalog_state === 'catalog_missing' || entry.catalog_state === 'website_only',
      studentPriceDiagnosis: priceEvidence?.student_price ?? (changedGroup ? undefined : entry.student_price),
      enableSelector: entry.school_model_id?.trim() || row.model,
      boundRoutes, legacyBoundIds, credentialIds: [...rowCredentialIds], boundKeyCount: entry.bound_key_count ?? boundIds.size,
      keyCoverage, catalogPending,
      historicalChannels: entry.historical_channels ?? [],
      routeCount, readyCount, priceState, priceCovered, priceMissing, routeBlocked,
      blockers: [...new Set(blockerMessages)], priceBlocker, authBlockerMessage,
      listed, websiteOnly, source, locations, groupPrices, detailQuotes, detailWebsite, usageSharedUpstream,
      currentPriceRoute: primaryEvidence?.binding_ready ? primaryEvidence : undefined,
      backupPriceRoute: priceEvidence?.binding_ready && priceEvidence !== primaryEvidence ? priceEvidence : undefined,
      catalogKeys, groupMismatch, deniedGroups, missingGroup, groupRateMismatch, partialGroupCheck, routeGroupIssues,
      upstreams: [...new Set((entry.upstreamEntries ?? [entry]).map(item => item.model))],
      protocolLabels: [...new Set(protocolNames)].map(protocolLabel),
      probeDisplay, failedProbeState, probeGraceRoute, lastProbeAt,
      recommendedProtocol: priceUnavailable ? undefined : remaining ? remaining.recommendedProtocol : entry.route_availability?.recommended_protocol,
      availability, unavailable, priceUnavailable,
      routeState,
      availabilityReason: primaryGroupDenial ? undefined : remaining?.availabilityReason ??
        (derivedOnly ? '历史反推价只作参考，当前没有可结算价。' : entry.route_availability?.availability_reason),
      actionHint: priceUnavailable && availability === 'available' ? '请同步价格或设置手动价。' : remaining?.actionHint ?? entry.action_hint,
      protocolMissing: !primaryGroupDenial && !catalogPending && (routeCount === 0 || entry.protocols?.length === 0 && !availableProtocols.length),
      bindingIssue, primaryGroupDenial,
    }
  })
})
type CatalogRow = (typeof catalog.value)[number]
const conditionsRow = computed(() => {
  const key = conditionsModel.value?.trim().toLowerCase()
  return key ? catalog.value.find(row => (row.catalogKey ?? row.model).trim().toLowerCase() === key) : undefined
})
const currentModels = computed(() => catalog.value.filter(row => !row.retired && !row.websiteOnly))
const modelDiagnosticRow = computed(() => currentModels.value.find(row => (row.catalogKey ?? row.model) === modelDiagnosticKey.value))
const listedModels = computed(() => currentModels.value.filter(row => row.listed))
const keyDiscoveredCount = computed(() => new Set(listedModels.value.flatMap(row => {
  const current = row.catalogKeys.filter(key => key.state === 'listed' && !key.stale)
  return current.length ? current.map(key => (key.upstream_model ?? row.model).toLowerCase()) : [row.model.toLowerCase()]
})).size)
const websiteOnlyModels = computed(() => catalog.value.filter(row => row.websiteOnly && !row.retired))
const probeRun = computed<ProbeRunWithBudget | undefined>(() => probeOverride.value ?? overview.value?.probe_run as ProbeRunWithBudget | undefined)
const probeBudget = computed(() => probeRun.value?.budget)
const probeInProgress = computed(() => probeRun.value?.state === 'queued' || probeRun.value?.state === 'running')
const probeRunLabel = computed(() => {
  const run = probeRun.value
  switch (run?.state) {
    case 'queued': return '探活已排队'
    case 'running': return '探活进行中'
    case 'completed': return '最近一轮探活已完成'
    case 'failed': {
      const messages: Record<string, string> = {
        no_token_protocols: '当前目录没有可进行 1 Token 探活的模型协议',
        budget_exhausted: '本轮探活未完成，今日额度已用尽',
        sweep_limit_reached: '本轮达到探活次数上限，剩余线路等待下一轮',
        retry_after: '部分线路正在等待上游允许重试',
        incomplete: '本轮探活结果待补写，后台将继续处理',
      }
      const message = messages[run.error_code ?? ''] ?? '探活未完成，可重新提交'
      const code = run.error_code ? `（${run.error_code}）` : ''
      const next = run.next_attempt ? ` · 下次尝试 ${syncTime(run.next_attempt)}（北京时间）` : ''
      return message + code + next
    }
    default: return ''
  }
})
const catalogById = computed(() => new Map(catalog.value.map(row => [(row.catalogKey ?? row.model).toLowerCase(), row])))
const credentialLabels = computed(() => {
  const labels = new Map((overview.value?.credentials ?? []).map(key => [key.credential_id, key.label]))
  for (const row of catalog.value) {
    for (const route of row.boundRoutes) {
      if (route.credential_id && route.credential_label) labels.set(route.credential_id, route.credential_label)
    }
  }
  return labels
})
function credentialLabel(id: string) {
  return credentialLabels.value.get(id) ?? '渠道名称待核实'
}
const modelFilter = computed(() => normalizeSignal(props.query ?? ''))
function matchesSearch(row: CatalogRow) {
  return !modelFilter.value || [row.model, row.school, row.catalogKey ?? '', ...row.upstreams,
    ...row.locations.map(location => location.name), ...row.boundRoutes.map(route => route.upstream_model),
    ...row.catalogKeys.map(key => key.upstream_model ?? '')]
    .some(name => normalizeSignal(name).includes(modelFilter.value))
}
const historicalModels = computed(() => catalog.value.filter(row => row.retired))
const retiredRows = computed(() => historicalModels.value.filter(matchesSearch))
watch([historicalModels, retiredRows], ([all, matching]) => {
  emit('retired-change', { total: all.length, matches: matching.length })
}, { immediate: true })
const scopedModels = computed(() => {
  const common = props.commonIds
  return common ? currentModels.value.filter(row =>
    [row.school, row.model, ...row.upstreams].some(name => common.has(name.toLowerCase()))) : currentModels.value
})
const groupCounts = computed(() => {
  const available = scopedModels.value.filter(row => row.modelGroup === 'available').length
  return { available, unavailable: scopedModels.value.length - available }
})
const activeGroup = computed(() => selectedGroup.value ?? 'available')
const rows = computed(() => props.retiredOnly ? [] : scopedModels.value.filter(row =>
  row.modelGroup === activeGroup.value && matchesSearch(row)))
const batchSelectors = computed(() => Array.from(new Map(rows.value.filter(row => row.listed)
  .map(row => [row.enableSelector.toLowerCase(), row.enableSelector])).values()))
const monthlyUsage = computed<UsageState>(() => usageStates.value.month ?? {})
const drawerUsage = computed<UsageState>(() => usageStates.value[range.value] ?? {})
const monthlyStats = computed(() => {
  const totals = monthlyUsage.value.data?.totals
  return [
    { label: '已扣积分', value: shiftDecimal(totals?.credits, 0) },
    { label: '已知 Token', value: schoolUsageTokens(totals), note: totals?.completeness === 'partial' ? '部分调用明细未回报' : '' },
  ]
})

const batchSelection = ref<string[]>()
const batchBusy = ref(false)
const batchProgress = ref<{ completed: number; total: number }>()
const batchResults = ref<BatchOutcome[]>([])
const busy = computed(() => loading.value || refreshingWebsiteKeys.value || readingWebsiteKeys.value || syncing.value || rescanning.value || rebinding.value ||
  Boolean(updating.value) || batchBusy.value)
const batchDisabledReason = computed(() => {
  if (busy.value) return '正在处理北辰模型，请稍候。'
  if (!overview.value) return '模型目录尚未读取，请刷新模型。'
  if (!rows.value.length) return '当前筛选没有匹配模型。'
  if (!batchSelectors.value.length) return '当前筛选中的模型均未列入 Key 清单。'
  const plan = planBatch(batchSelectors.value)
  if (plan.some(item => !item.reason)) return ''
  if (plan.length && plan.every(item => item.reason === '已启用')) return '当前筛选中的模型均已启用。'
  const reasons = new Set(plan.map(item => item.reason))
  const reason = reasons.size === 1 ? plan[0].reason : '请查看各行的启用条件或调整筛选。'
  return '当前筛选没有可启用的型号。' + reason
})
const batchPlan = computed(() => planBatch(batchSelection.value ?? []))
const batchEligible = computed(() => batchPlan.value.filter(item => !item.reason))
const batchSkipped = computed(() => batchPlan.value.filter(item => item.reason))
const batchCounts = computed(() => ({
  enabled: batchResults.value.filter(row => row.status === 'enabled').length,
  previewSkipped: batchResults.value.filter(row => row.status === 'preview-skipped').length,
  serverSkipped: batchResults.value.filter(row => row.status === 'server-skipped').length,
  failed: batchResults.value.filter(row => row.status === 'failed').length,
}))
const healthDimensions = [['credential', '凭据'], ['catalog', '目录'], ['pricing', '报价'], ['probe', '探活']] as const
const healthLabels: Record<BeichenHealthDimension['state'], string> = { available: '正常', unavailable: '异常', pending: '待确认' }
const keyHealth = computed(() => (overview.value?.credentials ?? []).filter(key => !key.status || key.status === 'active'))
const lastSync = computed(() => overview.value?.website_sync?.price_last_seen ??
  (overview.value?.datasets ?? []).filter(row => row.kind === 'prices' && row.last_success).map(row => row.last_success!).sort().at(-1))
const loginAffectsAll = computed(() => Boolean(overview.value?.web_login_required || websiteKeyInventory.value?.status === 'session_expired'))
const loginNeeded = computed(() => loginAffectsAll.value || isWebsiteLoginError(websiteKeyInventory.value?.last_error) ||
  overview.value?.datasets?.some(row => isWebsiteLoginError(row.last_error) || isWebsiteLoginError(row.refresh_error)))
const diagnosticActions: Record<DiagnosticAction, string> = {
  read: '重试读取', keys: '查看官网 Key 清单', channel: '查看该渠道的同步选项', catalog: '查看官网目录',
  sync: '查看同步选项', probe: '查看探活选项', rebind: '查看绑定维护', models: '查看暂不可使用的型号',
  settings: '前往供应商设置',
}
const channelStatus = {
  manual: { label: '需要处理', tone: 'danger' },
  automatic: { label: '后台自动处理中', tone: 'pending' },
  healthy: { label: '正常', tone: 'active' },
} as const
const diagnosticGroups = [
  { key: 'manual', label: '需要你处理' },
  { key: 'automatic', label: '后台自动处理中' },
] as const
const diagnostics = computed(() => {
  const view = buildBeichenDiagnostics(overview.value, currentModels.value, {
    loginRequired: Boolean(loginNeeded.value), loginAffectsAll: loginAffectsAll.value,
    billing: billingByKey.value, groupDenials: bindingGroupDenials.value, probeRun: probeRun.value, probeResults: probeResults.value,
    describeProtocol: protocolLabel,
    describeProbe: observation => [observation.model, protocolLabel(observation.protocol),
      observation.local ? '本地未派发' : probeFailureReason(observation), observation.error_code].filter(Boolean).join(' · '),
  })
  const inventory = websiteKeyInventory.value
  const login = view.global.find(issue => issue.id === 'login')
  const inventoryErrors = [...new Set([websiteKeyRefreshError.value, inventory?.last_error].filter((note): note is string => Boolean(note)))]
  const relatedErrors = login ? inventoryErrors.filter(error => isWebsiteLoginError(error, loginAffectsAll.value)) : []
  if (login && relatedErrors.length) login.notes = [...new Set([...(login.notes ?? []), ...relatedErrors])]
  if (overviewReadError.value) {
    view.global.unshift({ id: 'overview', title: '模型状态未知', notes: [overviewReadError.value], action: 'read' })
  }
  if (websiteKeyReadFailed.value || websiteKeyRefreshError.value && !relatedErrors.includes(websiteKeyRefreshError.value) ||
    inventory && inventory.status !== 'session_expired' && websiteKeysNeedRefresh.value) {
    const title = websiteKeyReadFailed.value ? '官网 Key 清单状态未知' : websiteKeyRefreshError.value ? '官网 Key 清单刷新失败'
      : inventory?.status === 'current' ? '官网 Key 匹配待核对' : '官网 Key 清单待刷新'
    const notes = inventoryErrors.filter(note => !relatedErrors.includes(note))
    view.global.push({ id: 'website-keys', title, notes, action: 'keys', time: diagnosticTime('清单最近读取', inventory?.last_seen) })
  }
  if (probeReadError.value) {
    view.global.push({ id: 'probe-read', title: probeReadError.value, action: 'read' })
  }
  if (probeSubmitError.value) {
    view.global.push({ id: 'probe-submit', title: probeSubmitError.value, action: 'probe' })
  }
  const run = probeRun.value
  if (run?.state === 'failed') {
    const automatic = probeWillContinue(run)
    view.global.push({ id: 'probe-run', title: probeRunLabel.value, automatic, action: automatic ? undefined : 'probe',
      time: diagnosticTime('最近探活尝试', run.finished_at) })
  } else if (run && !['idle', 'queued', 'running', 'completed'].includes(run.state)) {
    view.global.push({ id: 'probe-run', title: '探活任务状态待核对' + (run.state ? '（' + run.state + '）' : ''), action: 'probe' })
  }
  return view
})
const diagnosticOverview = computed(() => {
  const { channels, global } = diagnostics.value
  const manual = channels.filter(channel => channel.status === 'manual').length
  const automatic = channels.filter(channel => channel.status === 'automatic').length
  const globalManual = global.filter(issue => !issue.automatic).length
  const globalAutomatic = global.length - globalManual
  const full: string[] = []
  const compact: string[] = []
  if (manual) {
    full.push(manual + ' 个渠道需要处理')
    compact.push(manual + ' 待办')
  }
  if (automatic) {
    full.push(automatic + ' 个渠道自动重试中')
    compact.push(automatic + ' 重试')
  }
  if (globalManual) full.push(globalManual + ' 项全局问题待处理')
  if (globalAutomatic) full.push(globalAutomatic + ' 项全局任务处理中')
  if (global.length) compact.push(global.length + ' 全局')
  const empty = channels.length ? '正常' : overview.value?.credentials ? '暂无启用渠道' : '暂无渠道诊断记录'
  return {
    full: full.join(' · ') || empty,
    compact: compact.join(' · ') || empty,
  }
})
function diagnosticLinks(issues: DiagnosticIssue[]) {
  const actions = new Map<string, DiagnosticIssue & { action: DiagnosticAction }>()
  for (const issue of issues) {
    if (issue.action) {
      const key = issue.action === 'channel' ? 'channel-' + issue.credentialId : issue.action
      if (!actions.has(key)) actions.set(key, { ...issue, action: issue.action })
    }
  }
  return [...actions.values()]
}
function showDiagnosticModel(key: string) {
  const row = catalogById.value.get(key.toLowerCase())
  if (row) openModelDiagnostics(row)
}

function focusGroup() {
  groupControls.value?.querySelector<HTMLElement>('button[aria-pressed="true"]')?.focus()
}

async function openDiagnosticTarget(action: Exclude<DiagnosticAction, 'settings'>, credentialId?: string) {
  if (action === 'read') {
    await refreshOverview()
    return
  }
  if (action === 'models') {
    selectedGroup.value = 'unavailable'
    await nextTick()
    focusGroup()
    return
  }
  const details = action === 'keys' ? keyDetails.value
    : action === 'catalog' || action === 'channel' ? catalogDetails.value : maintenanceDetails.value
  if (!details) return
  if (action === 'channel' && credentialId) rescanKey.value = credentialId
  details.open = true
  const target = details.querySelector<HTMLElement>('[data-diagnostic-target="' + action + '"]')
  const focusTarget = target && !target.matches(':disabled') ? target : details.querySelector('summary')
  focusTarget?.focus()
}

function rememberOpener(dialog: ModelDialog, event: Event) {
  if (event.currentTarget instanceof HTMLElement) dialogOpeners[dialog] = event.currentTarget
}

function restoreDialogFocus(dialog: ModelDialog, event: Event) {
  const opener = dialogOpeners[dialog]
  if (!opener) return
  delete dialogOpeners[dialog]
  event.preventDefault()
  if (opener.isConnected && !opener.matches(':disabled')) opener.focus()
  else focusGroup()
}

let overviewRequest = 0
let websiteKeysRefreshRequest = 0
let probeReadRequest = 0
let activeProbeRead: number | undefined
let initialized = false
let disposed = false
async function load(refreshedInventory?: BeichenWebsiteKeyInventory, refreshProbeEvidence = true) {
  const request = ++overviewRequest
  const providerId = props.providerId
  const probeRequestAtStart = probeReadRequest
  loading.value = true
  try {
    const [result, keyInventory, modelList] = await Promise.allSettled([
      teacherAPI.beichenOverview(providerId, schoolDay()),
      refreshedInventory ?? teacherAPI.beichenWebsiteKeys?.(providerId),
      teacherAPI.models?.(),
    ])
    if (disposed || request !== overviewRequest) return
    applyWebsiteKeys(keyInventory)
    const modelRows = modelList.status === 'fulfilled' ? modelList.value : undefined
    availableModels.value = modelRows && (modelRows.length === 0 || modelRows.some(row => row.addable !== undefined)) ? modelRows : undefined
    if (result.status === 'rejected') throw result.reason
    overviewReadError.value = ''
    overview.value = result.value
    if (probeReadRequest === probeRequestAtStart && !probeInProgress.value) probeOverride.value = undefined
    const run = result.value.probe_run
    if (refreshProbeEvidence && !props.retiredOnly && run && (run.state !== 'idle' || probeResults.value.length || probeReadError.value)) {
      void readProbes(probeInProgress.value)
    }
    if (priceRow.value && catalogById.value.get((priceRow.value.catalogKey ?? priceRow.value.model).toLowerCase())?.retired) priceRow.value = undefined
    if (conditionsModel.value) {
      const key = conditionsModel.value.trim().toLowerCase()
      const row = catalog.value.find(item => (item.catalogKey ?? item.model).trim().toLowerCase() === key)
      if (!row || row.retired) conditionsModel.value = undefined
    }
  } catch (e) {
    if (!disposed && request === overviewRequest) {
      overview.value = undefined
      if (e instanceof APIError && [401, 403].includes(e.status)) {
        websiteKeyInventory.value = undefined
        availableModels.value = undefined
        probeReadRequest++
        probeResults.value = []
        probeOverride.value = undefined
        probeReadError.value = ''
        probeSubmitError.value = ''
        probeSubmitting.value = false
      } else {
        const fallback = (availableModels.value ?? []).filter(model => {
          // An explicit unknown quote owner must never fall back to the
          // primary supplier, or a backup price could move to the wrong page.
          if (model.quote_provider_id === 'unknown') return false
          return (model.quote_provider_id || model.provider_id) === providerId && model.addable && model.student_offers
        })
        if (fallback.length) {
          overview.value = { datasets: [], comparison: [], models: [], model_catalog: fallback.map(model => ({
            model: model.model_id, school_model: model.model_id, school_model_id: model.school_model_id,
            school_status: model.status, published: true, catalog_state: 'key_listed', student_offers: model.student_offers,
          })) }
        }
      }
      overviewReadError.value = apiErrorMessage(e, '读取北辰模型失败，请重新读取')
    }
  } finally {
    if (!disposed && request === overviewRequest) loading.value = false
  }
}

function applyWebsiteKeys(result: PromiseSettledResult<BeichenWebsiteKeyInventory | undefined>) {
  websiteKeyReadFailed.value = result.status === 'rejected'
  if (result.status === 'fulfilled' && result.value) {
    websiteKeyInventory.value = result.value
  } else if (result.status === 'rejected' && result.reason instanceof APIError && [401, 403].includes(result.reason.status)) {
    websiteKeyInventory.value = undefined
  } else if (websiteKeyInventory.value) {
    websiteKeyInventory.value = { ...websiteKeyInventory.value, status: 'unavailable' }
  }
}

async function retryWebsiteKeyRead() {
  if (busy.value) return
  const request = ++websiteKeysRefreshRequest
  const providerId = props.providerId
  readingWebsiteKeys.value = true
  const [result] = await Promise.allSettled([teacherAPI.beichenWebsiteKeys(providerId)])
  if (disposed || request !== websiteKeysRefreshRequest || providerId !== props.providerId) return
  applyWebsiteKeys(result)
  readingWebsiteKeys.value = false
}

async function loadUsage(period: BeichenUsageRange) {
  const providerId = props.providerId
  usageStates.value[period] = { loading: true }
  const request = usageStates.value[period]
  const isCurrent = () => !disposed && props.providerId === providerId && usageStates.value[period] === request
  try {
    const data = await teacherAPI.modelUsage(period, providerId)
    if (isCurrent()) usageStates.value[period] = { data }
  } catch (e) {
    if (isCurrent()) usageStates.value[period] = { error: apiErrorMessage(e, '读取用量失败，请重试') }
  }
}

function oldPriceState(row: SchoolCatalogRow): PriceState {
  const states = new Set<PriceState>(row.quotes.map(quote => {
    if (quote.mode === 'manual') return 'manual'
    if (quote.status === 'derived') return 'derived'
    if (hasPriceConditions(quote)) return 'conditional'
    return quote.status === 'confirmed' || quote.priceReady ? 'confirmed' : 'missing'
  }))
  return states.size > 1 ? 'mixed' : states.values().next().value ?? 'missing'
}

function publicationLabel(row: CatalogRow) {
  if (row.published) return '已启用'
  if (row.activation === 'ready') return '可启用'
  if (row.status === 'not_configured') return '未配置'
  return statusLabel(row.status ?? undefined) || '未发布'
}

const availabilityLabels: Record<string, string> = {
  available: '曾有可尝试线路', degraded: '短时降级', maintenance: '维护中', unverified: '待核实', unavailable: '不可用', not_published: '未发布', website_only: '仅官网可见',
}
function routeAvailability(row: CatalogRow) {
  if (row.websiteOnly) return 'website_only'
  if (row.catalogPending && !row.readyCount) return 'unverified'
  if (row.availability) return row.availability
  if (row.bindingIssue) return 'maintenance'
  return row.published || row.routeCount > 0 ? 'unverified' : 'not_published'
}
function rowAvailability(row: CatalogRow) {
  if (row.websiteOnly) return 'website_only'
  if (!row.published) return 'not_published'
  return row.unavailable || row.priceUnavailable ? 'unavailable' : routeAvailability(row)
}
function availabilityLabel(row: CatalogRow) {
  const state = rowAvailability(row)
  if (state === 'maintenance' && !row.bindingIssue && (row.probeDisplay === 'temporary' || row.probeDisplay === 'billing')) {
    return probeLabels[row.probeDisplay]
  }
  return state === 'available' && row.partialGroupCheck ? '部分线路待核' : availabilityLabels[state] ?? '状态待同步'
}
function availabilityTone(row: CatalogRow) {
  const state = rowAvailability(row)
  if (state === 'degraded' || state === 'maintenance' && !row.bindingIssue &&
    (row.probeDisplay === 'temporary' || row.probeDisplay === 'billing')) return 'pending'
  return state === 'available' ? 'active' : state === 'maintenance' || state === 'unavailable' ? 'danger' : 'pending'
}

function modelGroupReason(row: CatalogRow) {
  if (!row.published) return '未发布'
  if (row.referenceQuote?.price_status === 'limited') return offerReasonLabels.limited_price
  if (row.primaryGroupDenial) return 'Key 分组无权限'
  if (row.catalogMissing && !row.readyCount) return offerReasonLabels.catalog_missing
  const pricing = row.studentPriceDiagnosis
  const multiplierReason = pricing?.status === 'multiplier_pending'
    ? pricing.reason || offerReasonLabels.missing_upstream_multiplier : undefined
  if (row.offerRoutes) {
    const codes = new Set(row.offerRoutes.flatMap(route => route.reason_codes ?? []))
    const reason = Object.keys(offerReasonLabels).find(code => codes.has(code) &&
      !['catalog_or_credential_unavailable', 'probe_degraded', 'route_unavailable'].includes(code))
    if (reason === 'probe_failed' && row.failedProbeState) return probeLabels[row.failedProbeState]
    if (reason === 'price_missing' && (multiplierReason || row.priceBlocker)) return multiplierReason || row.priceBlocker
    if (reason) return offerReasonLabels[reason]
    if (row.offerRoutes.some(route => route.reason_codes == null)) return '线路诊断证据待核实'
  }
  if (row.catalogPending && !row.readyCount) return offerReasonLabels.catalog_unverified
  if (row.probeDisplay === 'unprobed' && row.readyCount > 0) return offerReasonLabels.probe_unprobed
  if (pricing?.status === 'only_higher') return offerReasonLabels.limited_price
  if (multiplierReason) return multiplierReason
  if (row.priceBlocker) return row.priceBlocker
  if (row.priceMissing) return missingPriceLabel(row)
  if (row.bindingIssue) return row.bindingIssue.message
  if (row.offerReason && row.offerReason !== 'route_unavailable' && offerReasonLabels[row.offerReason]) {
    return offerReasonLabels[row.offerReason]
  }
  if (row.routeState === 'degraded') return offerReasonLabels.probe_degraded
  if (row.routeState === 'maintenance' && (row.probeDisplay === 'temporary' || row.probeDisplay === 'billing')) {
    return probeLabels[row.probeDisplay]
  }
  if (row.routeState === 'maintenance') return row.availabilityReason || '线路维护中'
  if (row.blockers.length) return row.blockers[0]
  if (row.offerRoutes?.some(route => route.reason_codes?.includes('catalog_or_credential_unavailable'))) {
    return offerReasonLabels.catalog_or_credential_unavailable
  }
  return offerReasonLabels.route_unavailable
}

function openModelDiagnostics(row: CatalogRow) {
  modelDiagnosticKey.value = row.catalogKey ?? row.model
  const details = modelDiagnosticDetails.value
  if (!details) return
  const parent = details.closest('details.model-diagnostics')
  if (parent instanceof HTMLDetailsElement) parent.open = true
  details.open = true
  void nextTick(() => details.querySelector('summary')?.focus())
}

function keyCoverageLabel(key: BeichenCatalogKey) {
  const channel = key.school_channel || key.label
  const label = channel + (key.replacement ? ' 新 Key' : ' Key')
  const websiteKey = confirmedWebsiteKey(key.credential_id)
  const previousGroup = websiteKey?.group_id == null
    ? lastKnownKeyGroup(websiteKeyGroups.value.matched.get(key.credential_id), billingByKey.value.get(key.credential_id), key.group_id)
    : undefined
  const group = websiteKey?.group_id != null ? ' · 分组 ' + websiteKey.group_id
    : previousGroup ? ' · ' + lastKnownKeyGroupLabel + ' ' + previousGroup.id : ''
  const details = (key.label === channel ? '' : ' · ' + key.label) + group
  const matchLabels = { exact: '', normalized: '名称归一后匹配', alias: '按教师别名匹配' } as const
  switch (key.state) {
    case 'listed':
      return label + (key.stale ? ' 上次目录有' : ' 目录有') + ' · ' + key.upstream_model
        + (key.match && matchLabels[key.match] ? ' · ' + matchLabels[key.match] : '') + details
    case 'missing': return label + details + ' · 该 Key 目录未列出'
    case 'failed': return label + ' 目录读取失败' + details
    case 'pending': return label + ' 目录待同步' + details
    case 'ambiguous': return label + ' · 多个近似型号'
  }
}

function rateLabel(value?: string | number | null) {
  const rate = shiftDecimal(value, 0)
  return rate === '—' ? '未知' : rate + '×'
}

function websiteLocationLabel(location: BeichenWebsiteLocation) {
  const groups = location.groups.map(group => [group.name, group.id != null ? '分组 ' + group.id : ''].filter(Boolean).join(' '))
  return [location.channel || (location.channel_id != null ? '渠道 ' + location.channel_id : ''),
    location.platform, groups.length ? groups.join('、') : '分组待核', location.name,
    location.has_price ? '官网有报价' : '官网无报价',
    location.stale ? '缓存目录' : ''].filter(Boolean).join(' · ')
}

function canEnableReason(row: CatalogRow) {
  if (row.retired) return '型号已作废'
  if (row.activation === 'blocked' && row.routeBlocked && row.blockers.length) return row.blockers.join('；')
  if (row.published && row.activation !== 'ready') {
    return row.priceMissing ? row.priceBlocker || '当前线路缺少可结算报价' : row.bindingIssue?.message || '已启用'
  }
  if (!row.listed) return '当前没有渠道 Key 列出此模型'
  if (row.catalogPending) return '绑定 Key 的目录待复核'
  if (row.activation === 'ready') return ''
  if (row.activation == null && row.canEnable == null) return '启用条件待同步，请先刷新模型'
  if (row.routeBlocked) return row.blockers.join('；') || '线路未就绪，请刷新模型或检查渠道配置'
  if (row.priceBlocker) return row.priceBlocker
  if (row.blockers.length) return row.blockers.join('；')
  if (!row.priceCovered) {
    if (row.priceState === 'conditional') return '条件价待核实，可先手动定价'
    if (row.groupPrices.website) return '报价尚未生效，请同步价格'
    return '官网未报价，请先手动定价'
  }
  if (row.activation === 'blocked' || !row.canEnable || !row.routeCount) return '线路未就绪，请刷新模型或检查渠道配置'
  return ''
}

function planBatch(selectors: string[]) {
  const visible = new Set(rows.value.map(row => row.enableSelector.toLowerCase()))
  return selectors.flatMap(selector => {
    const key = selector.toLowerCase()
    const matches = catalog.value.filter(row => row.enableSelector.toLowerCase() === key && !row.retired)
    const row = matches[0]
    if (!row || !visible.has(key) && !row.active) return []
    const ambiguous = row.model.toLowerCase() === key && catalog.value.some(other =>
      other !== row && !other.retired && other.model.toLowerCase() === key)
    if (ambiguous) {
      return visible.has(key) ? [{ selector, model: row.model, upstream: row.model, reason: '有多个同名校内型号，请逐行启用' }] : []
    }
    const model = row.school === row.model ? row.model : row.school + '（' + row.model + '）'
    const reason = row.active && !row.priceMissing ? '已启用' : canEnableReason(row)
    return [{ selector, model, reason, upstream: row.model }]
  })
}

async function refreshOverview() {
  if (busy.value) return
  error.value = ''
  await load()
}

async function retryOverviewFromError() {
  await refreshOverview()
  if (overview.value) {
    await nextTick()
    focusGroup()
  }
}

async function refreshWebsiteKeys() {
  if (busy.value) return
  const request = ++websiteKeysRefreshRequest
  const providerId = props.providerId
  const isCurrent = () => !disposed && request === websiteKeysRefreshRequest && props.providerId === providerId
  refreshingWebsiteKeys.value = true
  websiteKeyRefreshError.value = ''
  if (websiteKeyInventory.value?.status === 'current') {
    websiteKeyInventory.value = { ...websiteKeyInventory.value, status: 'stale' }
  }
  try {
    const inventory = await teacherAPI.refreshBeichenWebsiteKeys(providerId)
    if (isCurrent()) await load(inventory)
  } catch (e) {
    if (isCurrent()) {
      if (e instanceof APIError && [401, 403].includes(e.status)) websiteKeyInventory.value = undefined
      websiteKeyRefreshError.value = apiErrorMessage(e, '刷新官网 Key 失败，请稍后重试')
    }
  } finally {
    if (isCurrent()) refreshingWebsiteKeys.value = false
  }
}

async function syncNorthData() {
  if (busy.value) return
  const providerId = props.providerId
  const current = () => !disposed && props.providerId === providerId
  syncing.value = true
  syncError.value = ''
  try {
    await teacherAPI.syncBeichen(providerId)
  } catch (e) {
    if (current()) syncError.value = apiErrorMessage(e, '同步北辰数据失败，请稍后重试')
  } finally {
    if (current()) {
      await load()
      if (current()) syncing.value = false
    }
  }
}

async function rescanCatalog() {
  if (busy.value || !rescanKeyAvailable.value) return
  const credentialId = rescanKey.value
  const providerId = props.providerId
  const current = () => !disposed && props.providerId === providerId
  rescanning.value = true
  rescanError.value = ''
  try {
    await teacherAPI.syncBeichen(providerId, credentialId)
    if (current()) toast.success('所选渠道已同步')
  } catch (e) {
    if (current()) rescanError.value = apiErrorMessage(e, '所选渠道重扫失败，请稍后重试')
  } finally {
    if (current()) {
      await load()
      if (current()) rescanning.value = false
    }
  }
}

async function previewRebind() {
  if (busy.value) return
  const providerId = props.providerId
  const current = () => !disposed && props.providerId === providerId
  rebindOpen.value = true
  rebinding.value = true
  rebindPlan.value = undefined
  rebindError.value = ''
  try {
    const result = await teacherAPI.previewBeichenRebind(providerId)
    if (current()) rebindPlan.value = result
  } catch (e) {
    if (current()) rebindError.value = apiErrorMessage(e, '生成绑定预览失败，请重试')
  } finally {
    if (current()) rebinding.value = false
  }
}

async function confirmRebind() {
  const plan = rebindPlan.value
  if (busy.value || !plan?.changes.length) return
  const providerId = props.providerId
  const current = () => !disposed && props.providerId === providerId
  rebinding.value = true
  try {
    const result = await teacherAPI.applyBeichenRebind(providerId, plan.preview_token)
    if (!current()) return
    rebindOpen.value = false
    toast.success(`已重建 ${result.changes.length} 条北辰线路`)
    await load()
  } catch (e) {
    if (current()) {
      rebindPlan.value = undefined
      rebindError.value = apiErrorMessage(e, '应用绑定失败，请重新预览')
    }
  } finally {
    if (current()) rebinding.value = false
  }
}

function routeDescription(route: BeichenRebindRoute) {
  const channel = route.credential_label ?? route.credential_id ?? '自动选 Key'
  return `${channel} · ${route.upstream_model} · 优先级 ${route.priority} · ${route.status === 'active' ? '启用' : '停用'}`
}

async function requestProbes() {
  if (busy.value || probeSubmitting.value || probeInProgress.value) return
  const providerId = props.providerId
  const request = ++probeReadRequest
  const current = () => !disposed && request === probeReadRequest && props.providerId === providerId
  probeSubmitting.value = true
  probeSubmitError.value = ''
  try {
    const needsSync = !listedModels.value.length || overview.value?.credentials?.some(key =>
      key.status === 'active' && key.health && key.health.catalog.state !== 'available') ||
      overview.value?.datasets?.some(item => item.kind === 'billing' && (item.last_error || item.refresh_error))
    if (needsSync) {
      // 部分同步失败也可能已恢复 Key 目录，仍由探活接口核实可派发线路。
      await syncNorthData()
      if (!current() || probeInProgress.value) return
    }
    const run = await teacherAPI.requestBeichenProbes(providerId)
    if (!current()) return
    probeOverride.value = run
  } catch (e) {
    if (current()) probeSubmitError.value = apiErrorMessage(e, '提交探活失败，请稍后重试')
    return
  } finally {
    if (current()) probeSubmitting.value = false
  }
  if (!probeInProgress.value) await load()
}

async function pollProbes() {
  if (props.retiredOnly || !probeInProgress.value) return
  await readProbes(true)
}

async function readProbes(followRun: boolean) {
  if (activeProbeRead === probeReadRequest || probeSubmitting.value) return
  const request = ++probeReadRequest
  activeProbeRead = request
  const providerId = props.providerId
  const current = () => !disposed && request === probeReadRequest && props.providerId === providerId
  try {
    const view = await teacherAPI.beichenProbes(providerId)
    if (!current() || !view) return
    if (view.results == null) {
      probeReadError.value = '探活结果缺少证据，请重新读取模型'
    } else {
      probeResults.value = view.results.filter(result => result.provider_id === providerId)
      probeReadError.value = ''
    }
    const run = view.run
    if (run) probeOverride.value = run
    if (followRun && run && !probeInProgress.value) {
      await load(undefined, false)
      if (current() && overview.value?.probe_run) probeOverride.value = undefined
    }
  } catch (e) {
    if (!current()) return
    if (e instanceof APIError && [401, 403].includes(e.status)) probeResults.value = []
    probeReadError.value = apiErrorMessage(e, followRun ? '读取探活进度失败，稍后会自动重试' : '读取探活结果失败，请重新读取模型')
  } finally {
    if (activeProbeRead === request) activeProbeRead = undefined
  }
}

async function changeStatus(row: CatalogRow, enable: boolean) {
  if (busy.value || catalogById.value.get((row.catalogKey ?? row.model).toLowerCase())?.retired ||
    enable && (row.active || canEnableReason(row))) return
  if (!enable && !window.confirm(`禁用 ${row.model} 后，学生将无法发起新的调用，确定继续？`)) return
  updating.value = row.catalogKey ?? row.model
  error.value = ''
  try {
    if (enable) {
      await teacherAPI.enableBeichenModel(props.providerId, row.model, row.school)
    } else {
      await teacherAPI.updateModel({ model_id: row.school, status: 'inactive' })
    }
    await load()
    toast.success(enable ? '模型已启用' : '模型已禁用')
  } catch (e) {
    error.value = enable ? enableErrorMessage(e, '模型状态更新失败') : apiErrorMessage(e, '模型状态更新失败')
  } finally {
    updating.value = ''
  }
}

function previewBatch() {
  if (batchDisabledReason.value) return
  batchSelection.value = batchSelectors.value
  batchProgress.value = undefined
  batchResults.value = []
}
async function enableBatch(retry = false) {
  const selection = batchSelection.value
  if (!selection || busy.value || (retry ? !batchCounts.value.failed : !batchEligible.value.length || batchProgress.value)) return
  const providerId = props.providerId
  const isCurrent = () => !disposed && props.providerId === providerId && batchSelection.value === selection
  batchBusy.value = true
  try {
    const failures = batchResults.value.filter(item => item.status === 'failed').map(item => item.selector)
    if (retry && !planBatch(failures).some(item => !item.reason)) await load()
    if (!isCurrent() || !overview.value) return
    const plan = retry ? planBatch(failures) : batchPlan.value
    const models = plan.filter(item => !item.reason)
    const results = new Map(batchResults.value.map(item => [item.selector, item]))
    if (retry) {
      const planned = new Set(plan.map(item => item.selector))
      for (const selector of failures) {
        const failed = results.get(selector)!
        if (!planned.has(selector)) results.set(selector, { ...failed, status: 'preview-skipped', reason: '型号已作废或已不在当前筛选范围内' })
      }
    }
    for (const item of plan) {
      const { selector, model, reason } = item
      if (!reason) results.delete(selector)
      else results.set(selector, { selector, model, reason, status: 'preview-skipped' })
    }
    batchResults.value = Array.from(results.values())
    batchProgress.value = { completed: 0, total: models.length }
    for (let offset = 0; offset < models.length; offset += 200) {
      const chunk = models.slice(offset, offset + 200)
      let outcomes: BatchOutcome[]
      try {
        const upstreams: Record<string, string> = Object.fromEntries(chunk.filter(item => item.selector !== item.upstream)
          .map(item => [item.selector, item.upstream]))
        const selectors = chunk.map(item => item.selector)
        const result = Object.keys(upstreams).length
          ? await teacherAPI.enableBeichenModelsBatch(providerId, selectors, upstreams)
          : await teacherAPI.enableBeichenModelsBatch(providerId, selectors)
        const enabled = new Set((result.enabled ?? []).map(item => item.model.toLowerCase()))
        const skipped = new Map((result.skipped ?? []).map(item => [item.model.toLowerCase(), item]))
        outcomes = chunk.map(({ selector, model }) => {
          const key = selector.toLowerCase()
          if (enabled.has(key)) return { selector, model, status: 'enabled', reason: '已启用' }
          const item = skipped.get(key)
          if (!item) return { selector, model, status: 'failed', reason: '服务器未返回结果，请刷新后重试' }
          const status = item.reason === 'enable_failed' ? 'failed' : 'server-skipped'
          const reason = activationMessage(item.code, item.message, item.details) || batchSkipReasons[item.reason] || '服务端跳过了该型号'
          return { selector, model, status, reason }
        })
      } catch (cause) {
        const reason = enableErrorMessage(cause, '启用失败，请稍后重试')
        outcomes = chunk.map(({ selector, model }) => ({ selector, model, status: 'failed', reason }))
      }
      if (!isCurrent()) return
      for (const outcome of outcomes) results.set(outcome.selector, outcome)
      batchResults.value = Array.from(results.values())
      batchProgress.value.completed += chunk.length
    }
    const counts = batchCounts.value
    const message = `已启用 ${counts.enabled} 个，预览跳过 ${counts.previewSkipped} 个，服务端跳过 ${counts.serverSkipped} 个，失败 ${counts.failed} 个`
    if (counts.failed) toast.error(message)
    else toast.success(message)
    if (models.length) await load()
  } finally {
    if (isCurrent()) batchBusy.value = false
  }
}

function openUsage(row?: CatalogRow) {
  initialModel.value = row?.model ?? ''
  initialUsageKey.value = row?.usageKey ?? row?.school ?? ''
  initialUsageLabel.value = row?.model ?? ''
  initialUsageSharedUpstream.value = row?.usageSharedUpstream === true
  range.value = 'month'
  usageOpen.value = true
}
function changeUsageRange(period: BeichenUsageRange) {
  if (range.value === period) return
  range.value = period
  if (!usageStates.value[period]) void loadUsage(period)
}
async function priceSaved() {
  toast.success('价格已保存，后续调用采用新计价方式')
  await load()
}
function syncTime(value?: string | null) {
  if (!value || !Number.isFinite(new Date(value).getTime())) return '尚未同步'
  return new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }).format(new Date(value))
}
function hasPriceConditions(quote: SchoolQuote) {
  return Boolean(quote.conditionalPrice) || quote.status === 'conditional' || /上下文分档|推理强度/u.test((quote.standard ?? '') + (quote.actual ?? ''))
}

function needsPriceDetails(terms?: BeichenPriceConditions | null) {
  return Boolean(terms && (terms.billing_mode && terms.billing_mode !== 'token' || terms.intervals?.length ||
    Object.keys(terms.reasoning_effort_multipliers ?? {}).length || terms.cache_write_12h_price != null ||
    terms.image_input_price != null || terms.image_output_price != null))
}

function hasAdditionalTokenConditions(terms?: BeichenPriceConditions | null) {
  return Boolean(terms?.cache_write_12h_price != null || terms?.intervals?.some(tier => tier.cache_write_12h_price != null) ||
    Object.keys(terms?.reasoning_effort_multipliers ?? {}).length)
}

function withYuan(text: string, factor?: string) {
  return text.split('\n').map(line => {
    const [unit, ...amounts] = line.split(' · ')
    if (!convertibleUnits.has(unit)) return line
    return [unit, ...amounts.map(amount => amount.replace(/ (\d+(?:\.\d+)?)$/, (_match, credits: string) => {
      const value = factor ? studentPriceAmount(credits, factor) : credits
      return value == null ? '' : ` ${formatPriceDetail(value)} 积分（${formatPriceDetail(shiftDecimal(value, -2))} 元）`
    }))].join(' · ')
  }).join('\n')
}

function missingPriceLabel(row: CatalogRow) {
  const terms = row.groupPrices.website?.price_conditions_exact ?? row.detailQuotes[0]?.conditions
  const labels = missingPriceDetailLabels(terms)
  const derived = row.priceState === 'derived' && !row.priceCovered ? '历史反推价待核对' : ''
  const detail = row.priceBlocker || (row.groupPrices.officialPriceMissing ? '官方价表缺失' : labels.join('、'))
  const reasons = [derived, detail].filter((value, index, values) => value && values.indexOf(value) === index)
  return reasons.length ? '缺价 · ' + reasons.join(' · ') : '缺价'
}

function usageLookup(row: CatalogRow) {
  return schoolUsageModelLookup(monthlyUsage.value.data?.models, row.usageKey ?? row.school, row.model, {
    upstreamShared: row.usageSharedUpstream,
  })
}
function modelUsage(row: CatalogRow) {
  const lookup = usageLookup(row)
  return lookup.ambiguous ? undefined : lookup.model
}
function modelCredits(row: CatalogRow) {
  if (monthlyUsage.value.loading) return '读取中…'
  if (monthlyUsage.value.error) return '用量读取失败'
  if (!monthlyUsage.value.data) return '用量待读取'
  if (usageLookup(row).ambiguous) return '待确认'
  const usage = modelUsage(row)
  if (!usage || usageDispatchedCalls(usage) === 0 && !usagePendingReviewCalls(usage)) return '本月无校内调用'
  return schoolUsageCredits(usage, true)
}

watch(() => props.providerId, () => {
  overview.value = undefined
  overviewReadError.value = ''
  selectedGroup.value = undefined
  error.value = ''
  syncError.value = ''
  syncing.value = false
  websiteKeyInventory.value = undefined
  websiteKeysRefreshRequest++
  refreshingWebsiteKeys.value = false
  readingWebsiteKeys.value = false
  websiteKeyRefreshError.value = ''
  websiteKeyReadFailed.value = false
  probeReadRequest++
  probeOverride.value = undefined
  probeResults.value = []
  probeReadError.value = ''
  probeSubmitError.value = ''
  probeSubmitting.value = false
  rescanKey.value = ''
  rescanning.value = false
  rescanError.value = ''
  rebindOpen.value = false
  rebindPlan.value = undefined
  rebinding.value = false
  rebindError.value = ''
  usageStates.value = {}
  priceRow.value = undefined
  conditionsModel.value = undefined
  usageOpen.value = false
  initialUsageSharedUpstream.value = false
  batchSelection.value = undefined
  batchProgress.value = undefined
  batchResults.value = []
  batchBusy.value = false
  initialized = true
  void Promise.all([load(), loadUsage('month')])
})
watch(() => props.retiredOnly, retired => {
  if (!retired) return
  priceRow.value = undefined
  conditionsModel.value = undefined
  if (!batchBusy.value) batchSelection.value = undefined
  if (!rebinding.value) rebindOpen.value = false
})
useVisibilityPolling(async () => {
  if (busy.value) return
  if (!initialized) {
    initialized = true
    await Promise.all([load(), loadUsage('month')])
  } else await load()
}, 60_000)
useVisibilityPolling(pollProbes, 5_000)
onBeforeUnmount(() => { disposed = true; overviewRequest++ })
</script>

<template>
  <section v-if="retiredOnly" class="beichen-stack beichen-models" aria-label="已作废型号" :aria-busy="loading">
    <p v-if="overviewReadError" class="error" role="alert">{{ overviewReadError }} <button class="button ghost" type="button" @click="refreshOverview">重试</button></p>
    <p v-else-if="loading && !overview" role="status">正在读取已作废型号…</p>
    <div v-if="retiredRows.length" class="model-list">
      <table class="model-table">
        <caption class="sr-only">已作废型号与历史用量</caption>
        <thead><tr><th scope="col">型号</th><th scope="col">原渠道</th><th scope="col">本月已扣积分</th><th scope="col">历史用量</th></tr></thead>
        <tbody>
          <tr v-for="row in retiredRows" :key="row.catalogKey ?? row.model" :data-retired-model="row.model">
            <th scope="row" class="model-name">{{ row.model }}</th>
            <td data-label="原渠道">{{ row.historicalChannels.join('、') || '—' }}</td>
            <td data-label="本月已扣积分">{{ modelCredits(row) }}</td>
            <td data-label="历史用量"><button type="button" class="usage-link" :aria-label="'查看 ' + row.model + ' 的历史用量'"
              @click="rememberOpener('usage', $event); openUsage(row)">查看历史用量</button></td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-else-if="overview" class="muted">{{ modelFilter ? '没有匹配的已作废型号' : '暂无已作废型号' }}</p>
    <div v-if="monthlyUsage.error" class="error usage-feedback" role="alert">
      <span>{{ monthlyUsage.error }}</span>
      <button type="button" class="button ghost" @click="loadUsage('month')">重试用量</button>
    </div>
  </section>
  <section v-else class="beichen-stack beichen-models" aria-label="北辰模型目录" :aria-busy="loading || refreshingWebsiteKeys || readingWebsiteKeys">
    <div class="model-toolbar">
      <div ref="groupControls" class="model-filters" role="group" aria-label="北辰模型可用性">
        <button v-for="group in groups" :key="group.id" type="button" :data-model-group="group.id"
          :aria-pressed="activeGroup === group.id" @click="selectedGroup = group.id">
          {{ group.label }} <span class="model-count">{{ overview ? formatTokens(groupCounts[group.id]) : '—' }}</span>
        </button>
      </div>
      <div class="model-toolbar-actions">
        <button type="button" class="button secondary" :disabled="busy || probeSubmitting || probeInProgress"
          title="探测当前渠道的模型协议，会消耗上游用量" @click="requestProbes">
          {{ probeSubmitting ? (syncing ? '同步中…' : '提交中…') : '刷新探测' }}
        </button>
        <button v-if="overviewReadError" type="button" class="button secondary" :disabled="busy"
          @click="retryOverviewFromError">重新读取模型</button>
        <button v-else-if="overview && activeGroup === 'unavailable' && rows.length" type="button" class="button primary" :disabled="Boolean(batchDisabledReason)"
          :aria-describedby="batchDisabledReason && rows.length && !busy ? reasonId + '-batch' : undefined"
          @click="rememberOpener('batch', $event); previewBatch()">一键启用</button>
      </div>
      <p v-if="activeGroup === 'unavailable' && batchDisabledReason && rows.length && !busy"
        :id="reasonId + '-batch'" class="beichen-note batch-disabled-note">{{ batchDisabledReason }}</p>
      <p v-if="modelFilter && overview" class="beichen-note search-count" role="status">搜索匹配 {{ formatTokens(rows.length) }} 个型号</p>
    </div>
    <p v-if="syncError" class="error" role="alert">{{ syncError }}</p>
    <p v-if="probeSubmitError || probeReadError" class="error" role="alert">{{ probeSubmitError || probeReadError }}</p>
    <p v-if="probeRunLabel && !probeSubmitting" class="beichen-note" role="status" data-testid="probe-run-status">{{ probeRunLabel }}</p>
    <p v-if="overviewReadError" class="error" role="alert">{{ overviewReadError }}</p>
    <p v-if="error && !batchSelection" class="error" role="alert">{{ error }}</p>
    <details v-if="overview || websiteKeyInventory || websiteKeyReadFailed || overviewReadError" class="beichen-card model-diagnostics">
      <summary :aria-label="'诊断信息 ' + diagnosticOverview.full">
        <span class="diagnostic-heading-full">诊断信息</span><span class="diagnostic-heading-compact">诊断</span>
        <span class="diagnostic-overview" aria-live="polite">
          <span class="diagnostic-overview-full">{{ diagnosticOverview.full }}</span>
          <span class="diagnostic-overview-compact">{{ diagnosticOverview.compact }}</span>
        </span>
      </summary>
      <div class="diagnostic-content">
        <ul v-if="diagnostics.global.length" class="diagnostic-global" aria-label="全局诊断">
          <li v-for="issue in diagnostics.global" :key="issue.id">
            <BeichenDiagnosticEvidence :issue="issue" :format-time="syncTime" show-status @show-model="showDiagnosticModel" />
            <RouterLink v-if="issue.action === 'settings'"
              :to="{ name: 'teacher-providers', query: { provider_id: providerId, settings: '1' } }" class="button ghost">
              {{ issue.id === 'login' ? '前往供应商设置恢复网页登录' : diagnosticActions.settings }}
            </RouterLink>
            <button v-else-if="issue.action" type="button" class="button ghost" @click="openDiagnosticTarget(issue.action, issue.credentialId)">
              {{ diagnosticActions[issue.action] }}
            </button>
          </li>
        </ul>
        <section v-for="channel in diagnostics.channels" :key="channel.id" :aria-label="channel.label + ' 渠道诊断'" class="diagnostic-channel">
          <header class="diagnostic-channel-summary">
            <h3>{{ channel.label }}</h3>
            <span class="status-pill" :class="channelStatus[channel.status].tone">{{ channelStatus[channel.status].label }}</span>
            <span class="beichen-note">{{ channel.impact }}</span>
            <span class="diagnostic-reason">{{ channel.reason }}</span>
            <small class="row-note">
              <template v-if="channel.lastSuccess">{{ channel.lastSuccess.label }} {{ syncTime(channel.lastSuccess.at) }}（北京时间）</template>
              <template v-else>暂无成功记录</template>
            </small>
            <div class="diagnostic-actions">
              <template v-for="link in diagnosticLinks(channel.issues)" :key="link.action + (link.credentialId ?? '')">
                <RouterLink v-if="link.action === 'settings'"
                  :to="{ name: 'teacher-providers', query: { provider_id: providerId, settings: '1' } }" class="button ghost">
                  {{ diagnosticActions.settings }}
                </RouterLink>
                <button v-else type="button" class="button ghost" @click="openDiagnosticTarget(link.action, link.credentialId)">
                  {{ diagnosticActions[link.action] }}<template v-if="link.action === 'channel' && link.keyLabel"> · {{ link.keyLabel }}</template>
                </button>
              </template>
            </div>
          </header>
          <template v-for="group in diagnosticGroups" :key="group.key">
            <component :is="group.key === 'automatic' ? 'details' : 'div'" v-if="channel[group.key].length" class="diagnostic-group">
              <summary v-if="group.key === 'automatic'">{{ group.label }}（{{ channel.automatic.length }}）</summary>
              <h4 v-else>{{ group.label }}</h4>
              <ul class="diagnostic-items">
                <li v-for="issue in channel[group.key]" :key="issue.id">
                  <BeichenDiagnosticEvidence :issue="issue" :format-time="syncTime" @show-model="showDiagnosticModel" />
                </li>
              </ul>
            </component>
          </template>
        </section>
        <details v-if="overview" ref="maintenanceDetails" class="diagnostic-detail">
          <summary>读取与维护</summary>
          <ul class="diagnostic-tools">
            <li>
              <p class="beichen-note">读取学校已保存的模型目录和官网 Key 清单。</p>
              <button type="button" class="button ghost" :disabled="busy" @click="refreshOverview">重新读取模型</button>
            </li>
            <li>
              <p class="beichen-note">重新采集北辰 Key、目录、报价等资料。</p>
              <button type="button" data-diagnostic-target="sync" class="button secondary" :disabled="busy"
                @click="syncNorthData">{{ syncing ? '同步中…' : '同步北辰数据' }}</button>
            </li>
            <li v-if="probeRun">
              <div>
                <p class="beichen-note">检查当前渠道 Key 目录中的模型协议，会消耗上游用量。</p>
                <ul v-if="probeRun.local_failures?.length" class="beichen-note" data-testid="probe-local-failures">
                  <li v-for="failure in probeRun.local_failures" :key="failure.credential_id + failure.model + failure.protocol">
                    {{ credentialLabel(failure.credential_id) }} · {{ failure.model }} · {{ protocolLabel(failure.protocol) }}
                    · Key 无法读取（本地，未派发） · {{ syncTime(failure.detected_at) }}（北京时间）
                  </li>
                </ul>
                <p v-if="probeBudget" class="beichen-note" data-testid="probe-budget" role="status">
                  今日探活 {{ probeBudget.used }}/{{ probeBudget.limit }} 次 · 剩余 {{ probeBudget.remaining }} 次<template v-if="probeBudget.exhausted"> · 已达上限，等待北京时间零点恢复</template>
                </p>
              </div>
              <button type="button" data-diagnostic-target="probe" class="button secondary"
                :disabled="busy || probeSubmitting || probeInProgress" @click="requestProbes">
                {{ probeSubmitting ? '提交中…' : '立即探活' }}
              </button>
            </li>
            <li>
              <p class="beichen-note">先查看线路变更，确认后才更新绑定。</p>
              <button type="button" data-diagnostic-target="rebind" class="button secondary" :disabled="busy"
                @click="rememberOpener('rebind', $event); previewRebind()">重建绑定</button>
            </li>
          </ul>
        </details>
        <details ref="keyDetails" class="diagnostic-detail" :aria-busy="readingWebsiteKeys">
          <summary>官网 Key 清单</summary>
          <BeichenWebsiteKeys :inventory="websiteKeyInventory" :credentials="overview?.credentials" :needs-refresh="websiteKeysNeedRefresh"
            :hint="websiteKeysRefreshHint" :busy="busy" :refreshing="refreshingWebsiteKeys"
            :read-failed="websiteKeyReadFailed" :refresh-error="websiteKeyRefreshError"
            @refresh="refreshWebsiteKeys" @retry="retryWebsiteKeyRead" />
        </details>
        <details v-if="overview" ref="catalogDetails" class="diagnostic-detail">
          <summary>官网目录与差异</summary>
          <section class="beichen-stack website-catalog" aria-label="官网目录">
            <template v-if="rescanKeys.length">
              <form class="actions" @submit.prevent="rescanCatalog()">
                <label class="sr-only" :for="reasonId + '-rescan-key'">选择要同步的渠道 Key</label>
                <select :id="reasonId + '-rescan-key'" v-model="rescanKey" :disabled="busy" data-diagnostic-target="channel"
                  :aria-describedby="reasonId + '-rescan-help'">
                  <option value="">选择渠道 Key</option>
                  <option v-for="key in rescanKeys" :key="key.credential_id" :value="key.credential_id">{{ key.label }}</option>
                </select>
                <button type="submit" class="button secondary" :disabled="busy || !rescanKeyAvailable">{{ rescanning ? '同步中…' : '同步所选渠道' }}</button>
              </form>
              <p :id="reasonId + '-rescan-help'" class="beichen-note">核对所选渠道的 Key、分组、报价和目录。</p>
            </template>
            <p v-if="rescanError" class="error" role="alert">{{ rescanError }}</p>
            <p v-if="websiteDirectory?.state === 'stale'" class="beichen-note">
              {{ websiteDirectory.last_success ? '保留上次官网目录（待更新）' : '官网目录部分待更新' }}
            </p>
            <p v-else-if="websiteDirectory?.state === 'unverified'" class="beichen-note">官网完整目录待同步</p>
            <p v-else-if="websiteDirectory && websiteDirectory.state !== 'fresh'" class="beichen-note">官网目录状态待核实</p>
            <p v-if="websiteDirectory?.last_success" class="beichen-note">最近完整读取 {{ syncTime(websiteDirectory.last_success) }}（北京时间）</p>
            <p class="beichen-note">官网报价单位为{{ websiteDirectory?.price_unit ?? '元（北辰余额单位）' }}。</p>
            <details v-if="overview.catalog_differences != null" class="beichen-note catalog-differences">
              <summary>目录差异</summary>
              <p>按当前渠道和已核实的官网分组查看。</p>
              <p v-if="!overview.catalog_differences.length">当前没有启用的渠道 Key。</p>
              <section v-for="channel in overview.catalog_differences" :key="channel.credential_id">
                <h4>{{ channel.label }}<template v-if="channel.group_id != null"> · 分组 {{ channel.group_id }}</template></h4>
                <p v-if="channel.state !== 'compared' && channel.state !== 'stale'">待核对。目录比对证据尚不完整。</p>
                <template v-else>
                  <p v-if="channel.state === 'stale'">官网目录待更新，以下为保留的分组清单。</p>
                  <p>核对时间 {{ syncTime(channel.checked_at) }}（北京时间）</p>
                  <p v-if="channel.website_only == null || channel.key_only == null">目录差异清单缺少证据，待核实。</p>
                  <p v-else-if="!channel.website_only.length && !channel.key_only.length">网页和 Key 目录一致。</p>
                  <div v-if="channel.website_only?.length || channel.key_only?.length" class="catalog-difference-groups">
                    <div>
                      <h5>网页有 Key 无（{{ channel.website_only?.length ?? '待核实' }}）</h5>
                      <p v-if="channel.website_only?.length">确认这把 Key 是否归属该分组，或更换为能访问这些模型的 Key。</p>
                      <ul v-if="channel.website_only?.length"><li v-for="model in channel.website_only" :key="model">{{ model }}</li></ul>
                    </div>
                    <div>
                      <h5>Key 有 网页无（{{ channel.key_only?.length ?? '待核实' }}）</h5>
                      <p v-if="channel.key_only?.length">核对分组映射，并在官网补齐分组或模型配置后同步。</p>
                      <ul v-if="channel.key_only?.length"><li v-for="model in channel.key_only" :key="model">{{ model }}</li></ul>
                    </div>
                  </div>
                </template>
              </section>
            </details>
            <template v-if="lastCrawl">
              <p class="beichen-note">
                上次抓取 {{ syncTime(lastCrawl.started_at) }}（北京时间），读到 {{ lastCrawl.model_count }} 个模型、{{ lastCrawl.platform_count }} 个平台、{{ lastCrawl.group_count }} 个分组，耗时 {{ lastCrawl.duration_ms }} 毫秒
                <template v-if="lastCrawl.model_count !== lastCrawl.expected_model_count">。响应中能辨认出 {{ lastCrawl.expected_model_count }} 个不同型号。</template>
              </p>
              <ul v-if="lastCrawl.failures?.length" class="beichen-note" aria-label="抓取失败项">
                <li v-for="failure in lastCrawl.failures" :key="failure.path">
                  {{ [failure.channel || (failure.channel_id ? `渠道 ${failure.channel_id}` : ''), failure.platform].filter(Boolean).join(' / ') || '官网响应' }} · {{ failure.reason }}
                  <small v-if="!failure.platform && failure.path?.startsWith('data[')">（{{ failure.path }}）</small>
                </li>
              </ul>
              <p v-if="lastCrawl.key_model_error" class="beichen-note" role="status">{{ lastCrawl.key_model_error }}</p>
              <p v-if="lastCrawl.account_rate_error" class="beichen-note" role="status">{{ lastCrawl.account_rate_error }}</p>
              <details v-if="lastCrawl.key_model_comparisons?.length" class="beichen-note">
                <summary>Key 实际型号核对</summary>
                <div v-for="comparison in lastCrawl.key_model_comparisons" :key="comparison.channel">
                  <p>
                    <strong>{{ comparison.channel }}</strong>
                    <template v-if="comparison.group_id != null"> · 分组 {{ comparison.group_id }}</template>
                    <template v-if="comparison.state === 'checked'">
                      · 匹配 {{ comparison.matched?.length ?? '待核实' }} · 仅 Key {{ comparison.only_key?.length ?? '待核实' }} · 仅官网 {{ comparison.only_channel?.length ?? '待核实' }}
                    </template>
                    <template v-else> · {{ comparison.error ?? '目录待核实' }}</template>
                  </p>
                  <ul v-if="comparison.state === 'checked'">
                    <li v-for="match in comparison.matched" :key="match.key_model">
                      {{ match.key_model }}<template v-if="match.key_model !== match.channel_model"> → {{ match.channel_model }}</template>
                      <template v-if="!match.price_complete">（报价待核对）</template>
                    </li>
                    <li v-if="comparison.only_key?.length">仅 Key · {{ comparison.only_key.join('、') }}</li>
                    <li v-if="comparison.only_channel?.length">仅官网 · {{ comparison.only_channel.join('、') }}</li>
                  </ul>
                </div>
              </details>
            </template>
            <details v-if="websiteOnlyModels.length" class="beichen-note">
              <summary>仅官网可见的参考型号（{{ formatTokens(websiteOnlyModels.length) }}）</summary>
              <ul><li v-for="row in websiteOnlyModels" :key="row.catalogKey ?? row.model">{{ row.model }}</li></ul>
            </details>
          </section>
        </details>
        <details v-if="currentModels.length" ref="modelDiagnosticDetails" class="diagnostic-detail">
          <summary>型号线路与报价诊断</summary>
          <label>选择型号
            <select v-model="modelDiagnosticKey">
              <option value="">请选择型号</option>
              <option v-for="model in currentModels" :key="model.catalogKey ?? model.model" :value="model.catalogKey ?? model.model">{{ model.school }}</option>
            </select>
          </label>
          <template v-for="row in modelDiagnosticRow ? [modelDiagnosticRow] : []" :key="row.catalogKey ?? row.model">
            <section class="beichen-stack" :data-diagnostic-model="row.catalogKey ?? row.model">
                  <h4>线路与目录</h4>
                  <div class="model-state-summary">
                    <span>Key 覆盖 {{ row.boundKeyCount ? row.keyCoverage + '/' + row.boundKeyCount : '—' }}</span> ·
                    <span>已发布线路 {{ row.readyCount }}</span>
                    <span v-if="row.catalogPending" class="status-pill pending">目录待复核</span>
                  </div>
                  <div v-if="!row.offerRoutes" class="model-capability" data-testid="model-capability">
                    <dl class="model-statuses">
                      <div>
                        <dt>发布</dt>
                        <dd><strong :class="{ 'published-state': row.published }" data-testid="model-publication">{{ publicationLabel(row) }}</strong></dd>
                      </div>
                      <div v-if="rowAvailability(row) === 'unavailable' && ['maintenance', 'degraded'].includes(row.routeState ?? '')">
                        <dt>线路</dt>
                        <dd><span class="status-pill danger" data-testid="model-maintenance">维护中</span></dd>
                      </div>
                      <div>
                        <dt>{{ rowAvailability(row) === 'unavailable' ? '调用' : '线路' }}</dt>
                        <dd><span class="status-pill" :class="availabilityTone(row)" data-testid="model-availability">{{ availabilityLabel(row) }}</span></dd>
                      </div>
                      <div v-if="row.priceMissing">
                        <dt>报价</dt>
                        <dd><span class="status-pill pending" data-testid="price-missing">{{ missingPriceLabel(row) }}</span></dd>
                      </div>
                    </dl>
                    <div class="model-capability-notes">
                      <span v-if="row.groupMismatch && !row.partialGroupCheck" class="status-pill pending" data-testid="group-mismatch"
                        :title="row.missingGroup ? 'Key 分组不存在' : undefined">分组不匹配</span>
                      <span v-for="denied in row.partialGroupCheck ? [] : row.deniedGroups" :key="denied" class="status-pill danger" data-testid="group-denied">{{ denied }}</span>
                      <span v-if="row.groupRateMismatch && !row.partialGroupCheck" class="status-pill pending">分组计费规则待核对</span>
                      <span v-if="!row.websiteOnly && row.protocolMissing" class="status-pill pending" data-testid="protocol-missing">缺协议</span>
                      <span v-if="row.bindingIssue && !row.primaryGroupDenial && !row.partialGroupCheck" class="status-pill danger" data-testid="binding-invalid">绑定待核对</span>
                      <span v-if="!row.websiteOnly" class="chip recommend" data-testid="recommended-protocol">{{ row.recommendedProtocol
                        ? '推荐 ' + protocolLabel(row.recommendedProtocol)
                        : '推荐协议待核实' }}</span>
                    </div>
                  </div>
                  <small v-if="row.source" class="row-note" data-testid="catalog-source">来源 {{ sourceLabels[row.source] }}</small>
                  <ul v-if="row.offerRoutes?.length" aria-label="稳定可用性证据">
                    <li v-for="route in row.offerRoutes" :key="route.binding_id">
                      {{ protocolLabel(route.protocol) }} · {{ credentialLabel(route.credential_id) }} · 优先级 {{ route.priority }}
                      <template v-if="route.group_id != null"> · 分组 {{ route.group_id }}</template>
                      · {{ route.stable && route.reason_codes?.length === 0 ? '稳定'
                        : route.reason_codes?.map(code => offerReasonLabels[code] ?? '状态待核实（' + code + '）').join('、') || '待核实' }}
                      <template v-if="route.probe_checked_at"> · 上次探活 {{ syncTime(route.probe_checked_at) }}（北京时间）</template>
                    </li>
                  </ul>
                  <ul v-if="row.boundRoutes.length" aria-label="实际绑定线路">
                    <li v-for="(route, routeIndex) in row.boundRoutes" :key="routeIndex">
                      {{ route.school_model }} · {{ route.upstream_model }} · {{ route.credential_label || 'Key 待核实' }} · {{ protocolLabel(route.protocol) }} · 优先级 {{ route.priority }}
                      <template v-if="route.group_id != null"> · 分组 {{ route.group_id }}</template>
                      · {{ route.group_status === 'not_allowed' ? '分组无权限' : route.group_status === 'not_found' ? 'Key 分组不存在'
                        : route.catalog_state === 'key_listed' ? '目录有' : route.catalog_state === 'catalog_stale' || route.catalog_state === 'catalog_unverified' ? '目录待复核' : '目录未列出' }}
                      <template v-if="row.routeGroupIssues.get(route) && !['not_allowed', 'not_found'].includes(route.group_status ?? '')">
                        · {{ row.routeGroupIssues.get(route) }}
                      </template>
                      · {{ boundPriceLabel(route) }} · {{ route.price_covered ? '报价已覆盖' : '报价未覆盖' }}
                      · {{ route.binding_ready ? '已发布' : route.published ? '线路待核对' : '未发布' }}
                      · {{ boundRouteProbeLabel(route) }}
                      <small v-if="(route.probe_grace || probeGraceActive(route)) && route.probe" class="row-note" data-testid="route-probe-grace">
                        最近一次失败 {{ syncTime(route.probe.checked_at) }}（北京时间） · {{ probeFailureReason(route.probe) }}
                      </small>
                      <small v-if="route.student_price" class="row-note" :data-status="route.student_price.status">
                        学生价 {{ studentPriceLabels[route.student_price.status] }} · {{ route.student_price.reason }}
                      </small>
                    </li>
                  </ul>
                  <ul>
                    <li v-for="(location, sourceIndex) in row.locations" :key="sourceIndex">
                      {{ websiteLocationLabel(location) }} · {{ syncTime(location.observed_at) }}
                    </li>
                    <li v-for="(key, index) in row.catalogKeys" :key="key.credential_id + ':' + (key.upstream_model ?? index)"
                      :data-testid="key.state !== 'listed' ? 'key-catalog-gap' : undefined">{{ keyCoverageLabel(key) }}</li>
                  </ul>
                  <template v-if="!row.offerRoutes">
                    <small v-if="!row.websiteOnly && row.availabilityReason" class="row-note" data-testid="availability-reason">{{ row.availabilityReason }}</small>
                    <small v-if="!row.websiteOnly && row.actionHint" class="row-note" data-testid="action-hint">下一步：{{ row.actionHint }}</small>
                    <small v-if="row.bindingIssue && !row.partialGroupCheck && (!row.primaryGroupDenial || !row.deniedGroups.length)" class="row-note binding-issue">{{ row.bindingIssue.message }}</small>
                    <small v-if="row.published && row.authBlockerMessage" class="row-note binding-issue">{{ row.authBlockerMessage }}</small>
                    <small v-if="row.protocolLabels.length" class="row-note">{{ row.protocolLabels.join(' · ') }}</small>
                  </template>
                  <div v-if="!row.websiteOnly && (row.probeDisplay || row.lastProbeAt)" class="model-probe">
                    <span v-if="row.probeDisplay" class="status-pill"
                      :class="row.probeDisplay === 'passed' || row.probeDisplay === 'grace' ? 'active' : row.probeDisplay === 'confirmed' ? 'danger' : 'pending'">{{ probeLabels[row.probeDisplay] }}</span>
                    <small v-if="row.lastProbeAt">上次探活 {{ syncTime(row.lastProbeAt) }}（北京时间）</small>
                    <small v-if="row.probeGraceRoute?.probe" data-testid="probe-grace-note">
                      最近一次失败 {{ syncTime(row.probeGraceRoute.probe.checked_at) }}（北京时间） · {{ probeFailureReason(row.probeGraceRoute.probe) }}
                    </small>
                  </div>
                  <h4>渠道定价记录</h4>
                  <div class="model-price-content">
                    <p v-if="row.priceMissing && row.priceBlocker" class="beichen-note">{{ row.priceBlocker }}</p>
                    <span v-if="row.mode !== 'follow'" class="status-pill manual model-price-mode">
                      {{ row.mode === 'manual' ? '手动价生效' : '部分 Key 使用手动价' }} · 官网报价供参考
                    </span>
                    <small v-if="row.currentPriceRoute" class="row-note" data-testid="selected-route-price">
                      首选线路 {{ row.currentPriceRoute.credential_label }} · {{ protocolLabel(row.currentPriceRoute.protocol) }} · {{ boundPriceLabel(row.currentPriceRoute) }}
                    </small>
                    <small v-if="row.backupPriceRoute" class="row-note" data-testid="backup-route-price">
                      备用报价 {{ row.backupPriceRoute.credential_label }} · {{ protocolLabel(row.backupPriceRoute.protocol) }} · {{ boundPriceLabel(row.backupPriceRoute) }}
                    </small>
                    <BeichenGroupPrices v-if="row.groupPrices.current" class="current-group-prices"
                      :row="row.groupPrices.current" :title="row.groupPrices.currentTitle"
                      :note="row.groupPrices.baseNote"
                      :derived-note="[row.groupPrices.derivedNote, row.groupPrices.catalogNote].filter(Boolean).join('；')">
                      <template #actions>
                        <small v-if="row.groupPrices.observedAt && row.groupPrices.observedLabel" class="group-price-note">
                          采集时间 <time :datetime="row.groupPrices.observedAt">{{ row.groupPrices.observedLabel }}（北京时间）</time>
                        </small>
                      </template>
                    </BeichenGroupPrices>
                    <small v-else-if="row.groupPrices.activePrices.input != null || row.groupPrices.activePrices.output != null" class="row-note">
                      学生实价（积分 / 1M） · 输入 {{ formatPriceAmount(row.groupPrices.activePrices.input) }} · 输出 {{ formatPriceAmount(row.groupPrices.activePrices.output) }}
                    </small>
                    <small v-else class="row-note" data-testid="student-price-status" :data-status="row.groupPrices.studentStatus.status">
                      {{ studentPriceLabels[row.groupPrices.studentStatus.status] }} · {{ row.groupPrices.studentStatus.reason }}
                    </small>
                    <small v-if="row.groupPrices.tierNote" class="row-note" data-testid="price-tier-note">{{ row.groupPrices.tierNote }}</small>
                    <p v-if="row.groupPrices.unmatched"
                      class="group-missing-note" data-testid="current-group-missing">当前 Key 分组未匹配</p>
                  </div>
            </section>
          </template>
        </details>
        <details v-if="overview" class="diagnostic-detail">
          <summary>技术资料</summary>
          <div class="beichen-stack technical-details">
            <p class="beichen-note" data-testid="catalog-summary">
              Key 实际发现 {{ formatTokens(keyDiscoveredCount) }} 个 · 启用 Key {{ formatTokens(rescanKeys.length) }} 把 ·
              报价覆盖 {{ listedModels.filter(row => row.priceCovered).length }} / {{ listedModels.length }} · 最近采价 {{ syncTime(lastSync) }}
            </p>
            <section v-if="keyHealth.length" class="key-health" aria-label="Key 健康">
              <h3>渠道健康详情</h3>
              <div v-for="key in keyHealth" :key="key.credential_id" class="key-health-row">
                <strong>{{ key.label }} · {{ key.health ? key.health.available_dimensions + '/4 项正常' : '状态未知' }}</strong>
                <dl v-if="key.health">
                  <div v-for="[dimension, label] in healthDimensions" :key="dimension" :data-state="key.health[dimension]?.state">
                    <dt>{{ label }} · {{ healthLabels[key.health[dimension]?.state] ?? '待确认' }}</dt>
                    <dd>{{ key.health[dimension]?.message }}</dd>
                  </div>
                </dl>
              </div>
            </section>
            <section v-if="billingRows.length" class="beichen-card" aria-label="北辰 Key 计费倍率">
              <h3>Key 分组与倍率</h3>
              <p v-for="billing in billingRows" :key="billing.credential_id" :role="billing.alert ? 'alert' : undefined" class="beichen-note">
                <strong>{{ billing.label }}</strong>
                <template v-if="billing.websiteKey?.group_id != null">
                  · 分组 {{ billing.websiteKey.group_id }}<template v-if="billing.websiteKey.group_name"> · {{ billing.websiteKey.group_name }}</template>
                  · 分组倍率 {{ keyGroupRate(billing.websiteKey.rate ?? undefined) || '待同步' }}
                  <template v-if="billing.currentBilling">
                    · 生效倍率 {{ rateLabel(billing.currentBilling.effective_multiplier_text ?? billing.currentBilling.effective_multiplier) }}
                    <template v-if="billing.currentBilling.peak_enabled"> · 高峰系数 {{ rateLabel(billing.currentBilling.peak_rate) }}</template>
                  </template>
                </template>
                <template v-else>
                  · 当前 Key 分组未匹配
                  <template v-if="billing.previousGroup">
                    · {{ lastKnownKeyGroupLabel }} {{ billing.previousGroup.id }}<template v-if="billing.previousGroup.name"> · {{ billing.previousGroup.name }}</template>
                    <template v-if="billing.previousGroup.rate != null"> · 分组倍率 {{ keyGroupRate(billing.previousGroup.rate) }}</template>
                  </template>
                  <template v-if="billing.effective_multiplier_text || billing.effective_multiplier != null">
                    · 上次生效倍率 {{ rateLabel(billing.effective_multiplier_text ?? billing.effective_multiplier) }}
                  </template>
                </template>
                <strong v-if="billing.billing_state === 'stale'">
                  · {{ billing.websiteKey?.group_id != null ? '生效倍率待重新核实' : '倍率已陈旧，保留上次记录' }}
                </strong>
                <span v-else-if="billing.billing_state === 'unverified'"> · 计费倍率待核实</span>
                · 上次成功 {{ syncTime(billing.last_success) }}
                <strong v-if="billing.alert"> · 计费信息连续读取失败 {{ billing.failure_count === 6 ? '至少 6' : billing.failure_count }} 次</strong>
                <span v-if="(!billing.websiteKey || billing.websiteKey.group_id === billing.group_id) &&
                  (keyGroupIssue(billing) || billing.last_error || billing.group_id == null)">
                  · {{ keyGroupIssue(billing) || billing.last_error || '分组待同步' }}
                </span>
              </p>
            </section>
            <BeichenKeyCapabilities v-if="keyCapabilities.length" :key="providerId"
              :provider-id="providerId" :capabilities="keyCapabilities" :disabled="busy" @refresh="refreshOverview" />
          </div>
        </details>
      </div>
    </details>
    <section class="monthly-usage" aria-label="本月用量汇总" :aria-busy="monthlyUsage.loading">
      <div class="beichen-section-head">
        <h2>本月用量</h2>
        <button type="button" class="button ghost" @click="rememberOpener('usage', $event); openUsage()">查看全部明细</button>
      </div>
      <dl class="monthly-stats">
        <div v-for="stat in monthlyStats" :key="stat.label">
          <dt>{{ stat.label }}</dt>
          <dd>
            <span>{{ monthlyUsage.loading ? '…' : stat.value }}</span>
            <small v-if="stat.note" class="row-note">{{ stat.note }}</small>
          </dd>
        </div>
      </dl>
      <div v-if="monthlyUsage.error" class="error usage-feedback" role="alert">
        <span>{{ monthlyUsage.error }}</span>
        <button type="button" class="button ghost" @click="loadUsage('month')">重试用量</button>
      </div>
    </section>
    <div v-if="loading && !overview" class="model-skeleton" role="status"><span class="sr-only">正在读取模型…</span><i v-for="index in 3" :key="index" aria-hidden="true" /></div>
    <div v-if="rows.length" class="model-list" data-layout="responsive-cards">
      <table class="model-table">
        <caption class="sr-only">北辰模型覆盖、价格与本月用量</caption>
        <colgroup><col class="model-col"><col class="state-col"><col class="price-col"><col class="usage-col"></colgroup>
        <thead>
          <tr><th scope="col">模型</th><th scope="col">状态</th><th scope="col">价格</th><th scope="col">本月用量</th></tr>
        </thead>
        <tbody>
          <tr v-for="(row, index) in rows" :key="row.catalogKey ?? row.model" :data-model="row.model"
            :data-catalog-key="row.catalogKey" :class="{ 'binding-issue-row': row.modelGroup === 'unavailable' && row.bindingIssue && !row.partialGroupCheck }">
            <th scope="row" class="model-name">{{ row.school || row.model }}</th>
            <td data-label="状态" class="model-state">
              <strong class="status-pill" :class="row.modelGroup === 'available' ? 'active' : 'pending'" data-testid="model-group">
                {{ row.modelGroup === 'available' ? '可使用' : '暂不可使用' }}
              </strong>
              <small v-if="row.modelGroup === 'unavailable'" class="row-note" data-testid="model-group-reason">{{ modelGroupReason(row) }}</small>
              <small v-else-if="row.quoteRoute?.probe_grace || row.referenceQuote?.probe_grace" class="row-note"
                data-testid="model-group-probe-grace">{{ offerReasonLabels.probe_degraded }}</small>
            </td>
            <td data-label="价格" class="model-price">
              <div v-if="row.referenceQuote && row.referenceBand && row.referenceRates" class="student-reference" data-testid="student-reference">
                <span>{{ row.referenceQuote.price_status === 'limited' ? '特定档位学生价' : '学生价' }} · 积分 / 百万 Token</span>
                <strong>输入 {{ row.referenceRates.input }} · 输出 {{ row.referenceRates.output }} · 缓存命中 {{ row.referenceRates.cacheHit }}</strong>
                <small class="row-note">
                  {{ protocolLabel(row.referenceQuote.protocol) }}
                  <template v-if="row.quoteRoute"> · {{ credentialLabel(row.quoteRoute.credential_id) }}</template>
                  <template v-if="row.referenceQuote.source === 'manual'"> · 手动价</template>
                  <template v-if="row.referenceBand.max_input_tokens != null || row.referenceQuote.price_status === 'limited'"> · {{ studentBandLabel(row.referenceBand) }}</template>
                </small>
                <small v-if="row.referenceRates.cacheHitFollowsUpstream" class="row-note">使用缓存读取时整笔按跟随价计费。</small>
              </div>
              <div class="model-actions">
                <button v-if="row.listed" type="button" class="button ghost" :disabled="busy" :aria-label="'定价 ' + row.model"
                  @click="rememberOpener('price', $event); priceRow = row">{{ row.mode !== 'follow' ? '调整价格' : '手动定价' }}</button>
                <button v-if="!row.active && !row.websiteOnly && (!row.published || row.activation === 'ready')" type="button" class="button secondary" :disabled="busy || Boolean(canEnableReason(row))"
                  :aria-describedby="canEnableReason(row) ? reasonId + '-' + index : undefined" :aria-label="'启用 ' + row.model"
                  @click="changeStatus(row, true)">{{ updating === (row.catalogKey ?? row.model) ? '启用中…' : '启用' }}</button>
                <button v-else-if="row.canDisable" type="button" class="button ghost" :disabled="busy"
                  :aria-label="'禁用 ' + row.model" @click="changeStatus(row, false)">禁用</button>
                <small v-if="!row.active && !row.published && canEnableReason(row)" :id="reasonId + '-' + index" class="row-note enable-reason">{{ canEnableReason(row) }}</small>
              </div>
              <button v-if="row.referenceOffers.length || row.detailQuotes.length || row.detailWebsite" type="button" class="price-link"
                @click="rememberOpener('tiers', $event); conditionsModel = row.catalogKey ?? row.model">查看档位</button>
              <details class="catalog-evidence model-row-details">
                <summary :aria-label="'查看 ' + row.school + ' 上游实际价格'">上游实际价格</summary>
                <template v-if="row.upstreamPrice">
                  <p class="row-note">元 / 百万 Token<template v-if="row.upstreamPrice.band"> · {{ row.upstreamPrice.band }}</template></p>
                  <dl class="model-statuses">
                    <div v-for="price in row.upstreamPrice.rows" :key="price.label"><dt>{{ price.label }}</dt><dd>{{ price.amount }}</dd></div>
                  </dl>
                  <small v-if="row.upstreamPrice.at" class="row-note">采价 {{ syncTime(row.upstreamPrice.at) }}（北京时间）</small>
                </template>
                <p v-else class="row-note">实际价格待核对<template v-if="row.modelGroup === 'unavailable'"> · {{ modelGroupReason(row) }}</template></p>
              </details>
              <button type="button" class="price-link" @click="openModelDiagnostics(row)">型号诊断</button>
            </td>
            <td data-label="本月用量" class="model-usage">
              <button type="button" class="usage-link" :aria-label="'查看 ' + row.model + ' 用量'"
                @click="rememberOpener('usage', $event); openUsage(row)">{{ modelCredits(row) }}</button>
              <small v-if="modelUsage(row) && (usageDispatchedCalls(modelUsage(row)) ?? 0) !== 0" class="row-note">Token {{ schoolUsageTokens(modelUsage(row)) }}</small>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-else-if="!loading && overview" class="beichen-empty">
      <strong>{{ modelFilter ? '当前分组没有匹配型号' : '当前分组暂无型号' }}</strong>
    </div>
  </section>

  <BeichenPriceDrawer :open="Boolean(priceRow)" :provider-id="providerId" :row="priceRow"
    @update:open="open => { if (!open) priceRow = undefined }" @saved="priceSaved" @close-auto-focus="restoreDialogFocus('price', $event)" />
  <BeichenModelUsageDrawer v-model:open="usageOpen" :range="range" :usage="drawerUsage.data" :loading="drawerUsage.loading"
    :error="drawerUsage.error" :initial-model="initialModel" :initial-model-key="initialUsageKey"
    :initial-model-label="initialUsageLabel" :initial-model-shared-upstream="initialUsageSharedUpstream"
    @update:range="changeUsageRange" @retry="loadUsage(range)" @close-auto-focus="restoreDialogFocus('usage', $event)" />
  <AppDialog :open="rebindOpen" title="预览北辰绑定重建" description="按当前渠道目录和模型别名更新线路。逐条确认变化后再执行。" wide
    @update:open="open => { if (!open && !rebinding) rebindOpen = false }" @close-auto-focus="restoreDialogFocus('rebind', $event)">
    <section class="beichen-stack" :aria-busy="rebinding">
      <p v-if="rebinding && !rebindPlan" role="status">正在读取绑定预览…</p>
      <p v-if="rebindError" class="error" role="alert">{{ rebindError }}</p>
      <template v-if="rebindPlan">
        <ul v-if="rebindPlan.skipped?.length" aria-label="跳过的线路">
          <li v-for="row in rebindPlan.skipped" :key="row.school_model + '/' + row.adapter + '/' + row.code">
            {{ row.school_model }} · {{ protocolLabel(row.adapter) }} · {{ row.message }}
          </li>
        </ul>
        <p v-if="!rebindPlan.changes.length && !rebindPlan.skipped?.length" role="status">当前绑定与目录一致。</p>
        <template v-else>
          <p role="status">将影响 {{ rebindModelCount }} 个校内模型、{{ rebindPlan.changes.length }} 条北辰线路。</p>
          <ul class="rebind-changes">
            <li v-for="row in rebindPlan.changes" :key="row.model_id + '/' + row.adapter">
              <strong>{{ row.school_model }} · {{ adapterLabel(row.adapter) }} · {{ rebindActions[row.action] }}</strong>
              <span v-if="row.before">当前 {{ routeDescription(row.before) }}</span>
              <span>重建后 {{ routeDescription(row.after) }}</span>
            </li>
          </ul>
        </template>
      </template>
      <div class="actions">
        <button type="button" class="button ghost" :disabled="rebinding" @click="rebindOpen = false">关闭预览</button>
        <button v-if="rebindError" type="button" class="button secondary" :disabled="busy" @click="previewRebind">重新预览</button>
        <button v-if="rebindPlan?.changes.length" type="button" class="button primary" :disabled="busy" @click="confirmRebind">
          {{ rebinding ? '重建中…' : '确认重建' }}
        </button>
      </div>
    </section>
  </AppDialog>
  <AppDialog :open="Boolean(batchSelection)" title="一键启用当前筛选模型" description="确认当前筛选结果中的可启用模型，其他模型将跳过。"
    @update:open="open => { if (!open && !batchBusy) batchSelection = undefined }" @close-auto-focus="restoreDialogFocus('batch', $event)">
    <section class="batch-preview beichen-stack" :aria-busy="batchBusy">
      <template v-if="!batchProgress">
        <p class="batch-count" role="status">将启用 {{ batchEligible.length }} 个 · 跳过 {{ batchSkipped.length }} 个</p>
        <div class="batch-list">
          <h3>将启用</h3>
          <ul v-if="batchEligible.length"><li v-for="item in batchEligible" :key="item.selector">{{ item.model }}</li></ul>
          <p v-else class="beichen-note">当前没有可启用的模型。</p>
          <h3 v-if="batchSkipped.length">预览跳过原因</h3>
          <ul v-if="batchSkipped.length">
            <li v-for="item in batchSkipped" :key="item.selector"><strong>{{ item.model }}</strong><span>{{ item.reason }}</span></li>
          </ul>
        </div>
      </template>
      <template v-else>
        <div v-if="batchBusy && batchProgress.total" class="batch-progress">
          <p role="status">已处理 {{ batchProgress.completed }}/{{ batchProgress.total }} 个</p>
          <progress aria-label="批量启用进度" :value="batchProgress.completed" :max="batchProgress.total" />
        </div>
        <div role="status">
          <p class="batch-count">已启用 {{ batchCounts.enabled }} 个 · 跳过 {{ batchCounts.previewSkipped + batchCounts.serverSkipped }} 个 · 失败 {{ batchCounts.failed }} 个</p>
          <p v-if="batchCounts.previewSkipped || batchCounts.serverSkipped" class="beichen-note">
            预览跳过 {{ batchCounts.previewSkipped }} 个 · 服务端跳过 {{ batchCounts.serverSkipped }} 个
          </p>
        </div>
        <ul v-if="batchResults.length" class="batch-list">
          <li v-for="item in batchResults" :key="item.selector" :data-batch-status="item.status">
            <strong>{{ item.model }}</strong>
            <span>{{ item.status === 'enabled' ? item.reason : batchOutcomeLabels[item.status] + ' · ' + item.reason }}</span>
          </li>
        </ul>
      </template>
      <p v-if="error" class="error" role="alert">{{ error }}</p>
      <div class="actions batch-actions">
        <button type="button" class="button ghost" :disabled="batchBusy" @click="batchSelection = undefined">{{ batchProgress ? '完成' : '取消' }}</button>
        <button v-if="!batchProgress" type="button" class="button primary" :disabled="busy || !batchEligible.length"
          @click="enableBatch()">确认启用 {{ batchEligible.length }} 个</button>
        <button v-else-if="batchCounts.failed" type="button" class="button primary" :disabled="busy"
          @click="enableBatch(true)">重试失败项</button>
      </div>
    </section>
  </AppDialog>
  <AppDialog :open="Boolean(conditionsRow)" :title="(conditionsRow?.model ?? '模型') + ' · 计价档位'" description="查看计价条件、结算价及学生价。"
    wide @update:open="open => { if (!open) conditionsModel = undefined }" @close-auto-focus="restoreDialogFocus('tiers', $event)">
    <div class="beichen-stack tier-dialog">
      <section v-for="offer in conditionsRow?.referenceOffers ?? []" :key="offer.quote.route_ref" class="condition-quote">
        <h3>{{ protocolLabel(offer.quote.protocol) }} · {{ credentialLabel(offer.route.credential_id) }} · {{ offer.quote.source === 'manual' ? '手动价' : '跟随价' }}</h3>
        <p v-if="offer.quote.price_status === 'limited'" class="beichen-note">仅适用下列档位。</p>
        <section v-for="(band, bandIndex) in offer.quote.bands" :key="bandIndex" class="condition-tier">
          <h4>{{ studentBandLabel(band) }}</h4>
          <dl class="student-band-rates">
            <div v-for="field in studentRateFields" :key="field">
              <dt>{{ studentRateLabels[field] }}</dt>
              <dd>{{ band.not_applicable?.includes(field) ? '不适用' : formatPriceDetail(band.rates[field]) }}</dd>
            </div>
          </dl>
        </section>
        <p class="beichen-note">学生价单位为积分 / 百万 Token。</p>
        <details v-if="offer.quote.follow_fallback" class="catalog-evidence">
          <summary>缓存条件下的跟随价</summary>
          <p class="beichen-note">调用使用 {{ offer.quote.follow_fallback.when_usage_includes.map(field => studentRateLabels[field]).join('、') }} 时，整笔使用以下费率。</p>
          <section v-for="(band, bandIndex) in offer.quote.follow_fallback.bands" :key="bandIndex" class="condition-tier">
            <h4>{{ studentBandLabel(band) }}</h4>
            <dl class="student-band-rates">
              <div v-for="field in studentRateFields" :key="field">
                <dt>{{ studentRateLabels[field] }}</dt>
                <dd>{{ band.not_applicable?.includes(field) ? '不适用' : formatPriceDetail(band.rates[field]) }}</dd>
              </div>
            </dl>
          </section>
        </details>
      </section>
      <p v-if="conditionsRow && (conditionsRow.routeBlocked || conditionsRow.bindingIssue)" class="beichen-note" data-testid="tier-route-reason">
        {{ conditionsRow.bindingIssue?.message ?? (conditionsRow.blockers.join('；') || '线路未就绪，请刷新模型或检查渠道配置') }}
      </p>
      <p v-if="conditionsRow?.priceBlocker" class="beichen-note price-blocker-note" data-testid="price-blocker-message">
        {{ conditionsRow.priceBlocker }}
      </p>
      <div v-if="conditionsRow?.detailWebsite">
        <strong>官网目录参考价</strong>
        <p class="price-detail">{{ withYuan(conditionsRow.detailWebsite) }}</p>
      </div>
      <details v-if="conditionsRow?.detailQuotes.length" class="catalog-evidence" :open="!conditionsRow.referenceOffers.length">
        <summary>官网价与结算依据</summary>
        <section v-for="quote in conditionsRow.detailQuotes" :key="quote.key" class="condition-quote">
        <h3>{{ [conditionsRow?.upstreams.length && conditionsRow.upstreams.length > 1 ? quote.upstreamModel : '', quote.routeLabel, quote.multiplierLabel].filter(Boolean).join(' · ') }}</h3>
          <template v-if="quote.conditionalPrice">
            <section v-for="band in [quote.conditionalPrice.base, ...quote.conditionalPrice.intervals].filter(band => band != null)"
              :key="band.label" class="condition-tier" data-testid="conditional-tier">
              <h4>{{ band.label }}</h4>
              <p v-if="band.effortMultiplier" class="beichen-note" data-testid="tier-effort-multiplier">
                默认推理强度 {{ band.effortLabel }} · × {{ band.effortMultiplier }}
              </p>
              <div class="condition-tier-table-wrap" tabindex="0" role="region" :aria-label="band.label + '计价详情'">
                <table class="beichen-table condition-tier-table">
                  <caption class="sr-only">{{ band.label }}每百万 Token 单价</caption>
                  <thead><tr><th scope="col">分项</th><th scope="col">官网价（元 / 1M）</th>
                    <th scope="col">结算价（积分 / 1M）</th><th scope="col">学生价（积分 / 1M）</th></tr></thead>
                  <tbody>
                    <tr v-for="item in band.rows" :key="item.key">
                      <th scope="row">{{ item.label }}</th>
                      <td class="numeric-cell">{{ formatPriceDetail(item.yuan) }}</td>
                      <td class="numeric-cell">{{ formatPriceDetail(item.settlement) }}</td>
                      <td class="numeric-cell" :data-student-price="item.key">{{ formatPriceDetail(item.student) }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </section>
            <details v-if="hasAdditionalTokenConditions(quote.conditions)">
              <summary>其他计价条件</summary>
              <p v-if="quote.standard" class="price-detail">{{ withYuan(quote.standard) }}</p>
            </details>
          </template>
          <dl v-else class="condition-prices">
            <div><dt>{{ quote.status === 'derived' ? '反推基础价' : '官网价' }}</dt><dd class="price-detail">{{ quote.standard ? withYuan(quote.standard) : '尚未取得报价明细' }}</dd></div>
            <div><dt>结算价</dt><dd class="price-detail">{{ quote.actual ? withYuan(quote.actual) : '尚无可用单价' }}</dd></div>
            <div><dt>学生价</dt><dd class="price-detail">{{ quote.actual && quote.schoolMultiplier ? withYuan(quote.actual, quote.schoolMultiplier) : '尚无可用单价' }}</dd></div>
          </dl>
          <p v-for="note in quote.notes" :key="note" class="beichen-note">{{ note }}</p>
        </section>
      </details>
    </div>
  </AppDialog>
</template>

<style scoped>
.website-catalog .actions { flex-wrap: wrap; }
.website-catalog h3, .website-catalog p, .website-catalog ul, .rebind-changes { margin: 0; }
.website-catalog summary { margin: 8px 0; cursor: pointer; }
.website-catalog ul, .rebind-changes { overflow-wrap: anywhere; }
.catalog-differences section { margin-top: 10px; padding: 10px 0; border-top: 1px solid var(--line); overflow-wrap: anywhere; }
.catalog-differences h4, .catalog-differences h5 { margin: 0; font-size: inherit; }
.catalog-difference-groups { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 14rem), 1fr)); gap: 12px; margin-top: 8px; }
.rebind-changes { padding: 0; list-style: none; }
.rebind-changes li { display: grid; gap: 4px; padding: 8px 0; border-bottom: 1px solid var(--line); }
.beichen-models, .model-list { min-width: 0; max-width: 100%; }
.beichen-models { grid-template-columns: minmax(0, 1fr); overflow-wrap: anywhere; }
.monthly-usage { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 8px 20px; }
.monthly-usage .beichen-section-head { gap: 10px; }
.monthly-usage h2 { margin: 0; font-size: 14px; }
.monthly-stats { display: flex; flex-wrap: wrap; gap: 8px 16px; margin: 0; }
.monthly-stats > div { display: flex; align-items: baseline; gap: 4px 8px; flex-wrap: wrap; min-width: 0; }
.monthly-stats dt { font-size: 12px; color: var(--ink-soft); }
.monthly-stats dd { margin: 0; font-size: 14px; font-weight: 700; font-variant-numeric: tabular-nums; }
.monthly-stats dd small { display: inline; margin-inline-start: 6px; font-weight: 400; }
.model-toolbar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 14px; }
.model-toolbar-actions { display: flex; flex-wrap: wrap; gap: 8px; }
.batch-disabled-note, .search-count { flex-basis: 100%; }
.model-diagnostics { padding-block: 8px; container-type: inline-size; }
.model-diagnostics > summary { cursor: pointer; font-weight: 700; padding-block: 4px; }
.diagnostic-overview { color: var(--ink-soft); font-size: 13px; font-weight: 500; margin-inline-start: 8px; }
.diagnostic-heading-compact, .diagnostic-overview-compact { display: none; }
@container (max-width: 640px) {
  .model-diagnostics > summary { white-space: nowrap; }
  .diagnostic-heading-full, .diagnostic-overview-full { display: none; }
  .diagnostic-heading-compact, .diagnostic-overview-compact { display: inline; }
  .diagnostic-overview { margin-inline-start: 4px; font-size: 12px; }
}
.diagnostic-content { display: grid; gap: 10px; margin-top: 8px; }
.diagnostic-content, .diagnostic-content .beichen-stack { grid-template-columns: minmax(0, 1fr); }
.diagnostic-global, .diagnostic-items, .diagnostic-tools { display: grid; margin: 0; padding: 0; list-style: none; }
.diagnostic-global > li, .diagnostic-tools > li {
  display: flex; justify-content: space-between; align-items: center; gap: 8px 16px; flex-wrap: wrap;
  padding: 8px 0;
}
.diagnostic-tools > li { border-bottom: 1px solid var(--line); }
.diagnostic-global > li + li { border-top: 1px solid var(--line); }
.diagnostic-channel { min-width: 0; border-top: 1px solid var(--line); padding-top: 8px; }
.diagnostic-channel-summary, .diagnostic-actions { display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px 10px; }
.diagnostic-channel-summary > h3, .diagnostic-group > h4 { margin: 0; font-size: 13px; }
.diagnostic-reason { flex: 1 1 auto; font-size: 13px; }
.diagnostic-actions:empty { display: none; }
.diagnostic-group { margin-top: 6px; padding-inline-start: 10px; }
.diagnostic-group > summary { font-size: 13px; cursor: pointer; padding-block: 4px; }
.diagnostic-items { gap: 6px; margin-block: 4px 8px; }
.diagnostic-detail { min-width: 0; border-top: 1px solid var(--line); }
.diagnostic-detail > summary { cursor: pointer; padding: 9px 0; font-size: 13px; font-weight: 650; }
.diagnostic-detail[open] > summary { margin-bottom: 4px; }
.diagnostic-detail .website-catalog form { justify-content: flex-start; }
.website-catalog form select { min-width: 0; max-width: 100%; }
@container (max-width: 360px) {
  .diagnostic-detail .website-catalog form { display: grid; grid-template-columns: minmax(0, 1fr); justify-items: start; }
  .website-catalog form select { width: 100%; }
}
.technical-details { gap: 10px; }
.model-list { container-type: inline-size; min-width: 0; overflow-x: hidden; }
.model-table { width: 100%; table-layout: fixed; border-collapse: separate; border-spacing: 0; font-size: 13px; min-width: 0; overflow-x: hidden; }
.model-table > tbody { min-width: 0; overflow-x: hidden; }
.model-col { width: 21%; } .state-col { width: 19%; } .price-col { width: 47%; } .usage-col { width: 13%; }
.model-table > thead > tr > th { color: var(--ink-soft); font-size: 11px; }
.model-table > :is(thead, tbody) > tr > :is(th, td) {
  min-width: 0; padding: 12px 10px; border-bottom: 1px solid var(--line); vertical-align: top; text-align: left;
}
.model-state { font-size: 12px; line-height: 1.75; }
.model-state-summary span { white-space: nowrap; }
.model-price, .model-price-content { min-width: 0; overflow: hidden; }
.model-price-content { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; }
.model-price-mode { justify-self: start; }
.student-reference { display: grid; gap: 2px; font-variant-numeric: tabular-nums; }
.student-reference > span { font-size: 12px; color: var(--ink-soft); }
.student-reference .row-note { margin-top: 1px; }
.group-price-note, .group-missing-note { color: var(--ink-soft); font-size: 12px; }
.group-missing-note { margin: 0; }
.catalog-evidence { margin-top: 4px; font-size: 12px; color: var(--ink-soft); }
.catalog-evidence summary { width: fit-content; cursor: pointer; color: var(--primary-strong); padding: 4px 0; }
.catalog-evidence ul { margin: 4px 0; padding-inline-start: 18px; overflow-wrap: anywhere; }
.model-row-details h4 { margin: 10px 0 4px; color: var(--ink); font-size: 12px; }
.model-row-details .price-link { margin-top: 8px; }
.model-state, .model-capability, .model-statuses, .model-capability-notes { min-width: 0; }
.model-capability { display: grid; gap: 8px; margin-top: 8px; }
.model-statuses { display: grid; grid-template-columns: minmax(0, 1fr); gap: 5px; margin: 0; }
.model-statuses > div { display: grid; grid-template-columns: 2.5em minmax(0, 1fr); align-items: baseline; gap: 4px; min-width: 0; }
.model-statuses dt { font-size: 11px; color: var(--ink-soft); }
.model-statuses dd { min-width: 0; margin: 0; overflow-wrap: anywhere; }
.model-capability-notes { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 6px; }
.model-capability .chip { padding: 2px 8px; border-radius: 999px; font-size: 11px; background: #f1f4f9; color: var(--ink-soft); }
.model-capability .chip.recommend { background: #f3efff; color: #5b3ea8; }
.model-capability .status-pill { max-width: 100%; min-width: 0; white-space: normal; overflow-wrap: anywhere; }
.price-blocker-note { color: #835615; }
.published-state { color: #16765e; }
.binding-issue { color: var(--danger, #b42318); }
.binding-issue-row { background: color-mix(in srgb, var(--danger, #b42318) 5%, transparent); }
.model-probe { display: flex; gap: 3px 8px; align-items: center; flex-wrap: wrap; margin-top: 6px; }
.model-probe small { color: var(--ink-soft); }
.beichen-models .button { min-width: 0; max-width: 100%; white-space: normal; }
.model-actions { display: flex; gap: 6px; flex-wrap: wrap; }
.model-actions .button { padding: 7px 10px; }
.model-actions .row-note { flex-basis: 100%; }
.row-note { display: block; color: var(--ink-soft); font-size: 11px; line-height: 1.5; margin-top: 6px; overflow-wrap: anywhere; }
.enable-reason { color: #835615; }
.price-link, .usage-link { padding: 0; border: 0; background: transparent; text-align: left; color: var(--primary-strong); font-weight: 700; font-size: 12px; overflow-wrap: anywhere; }
.price-link { justify-self: start; }
.price-link:hover, .usage-link:hover { text-decoration: underline; text-underline-offset: 3px; }
.model-filters { display: flex; gap: 7px; align-items: center; flex-wrap: wrap; }
.model-filters button {
  border: 1px solid var(--line); background: #fff; color: var(--ink-soft);
  border-radius: 8px; font-size: 13px; min-height: 40px; padding: 6px 12px;
}
.model-filters button[aria-pressed="true"] { background: var(--primary-soft); border-color: var(--primary); color: var(--primary-strong); }
.model-count { margin-inline-start: 4px; font-weight: 700; font-variant-numeric: tabular-nums; }
.key-health { color: var(--ink-soft); font-size: 12px; }
.key-health h3 { margin: 0 0 10px; color: var(--ink); font-size: 14px; }
.key-health-row + .key-health-row { margin-top: 10px; }
.key-health dl { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 145px), 1fr)); gap: 10px; margin: 8px 0 0; }
.key-health dt { font-weight: 700; }
.key-health [data-state="unavailable"] dt { color: var(--danger, #b42318); }
.key-health dd { margin: 2px 0 0; }
.usage-feedback { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.model-skeleton { display: grid; gap: 12px; }
.model-skeleton i { height: 105px; background: #edf0f7; border-radius: 12px; }
.batch-preview { min-width: 0; font-size: 13px; }
.batch-count { margin: 0; font-size: 17px; font-weight: 700; font-variant-numeric: tabular-nums; }
.batch-progress p { margin: 0 0 5px; }
.batch-progress progress { width: 100%; accent-color: var(--primary); }
.batch-actions { flex-wrap: wrap; }
.batch-list { max-height: 40vh; overflow-y: auto; padding: 0; margin: 0; overflow-wrap: anywhere; }
.batch-list h3 { margin: 16px 0 8px; font-size: 13px; }
.batch-list h3:first-child { margin-top: 0; }
.batch-list ul { list-style: none; padding: 0; margin: 0; }
.batch-list li { display: grid; gap: 4px; padding: 8px 0; border-bottom: 1px solid var(--line); }
.batch-list li span { font-size: 12px; color: var(--ink-soft); }
.batch-list [data-batch-status="failed"] span { color: var(--danger, #b53b55); }
.condition-quote h3 { font-size: 14px; margin-top: 0; }
.condition-tier h4 { font-size: 13px; margin: 12px 0 4px; }
.condition-tier-table th, .condition-tier-table .numeric-cell { white-space: normal; overflow-wrap: anywhere; }
.student-band-rates { display: flex; gap: 8px 16px; flex-wrap: wrap; margin: 0 0 8px; font-size: 12px; }
.student-band-rates dt { color: var(--ink-soft); }
.student-band-rates dd { margin: 2px 0 0; font-variant-numeric: tabular-nums; }
.condition-prices { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 24px; margin: 0; }
.condition-prices dt { font-weight: 700; font-size: 13px; margin-bottom: 8px; }
.price-detail { white-space: pre-line; overflow-wrap: anywhere; color: var(--ink-soft); font-variant-numeric: tabular-nums; font-size: 13px; margin: 0; line-height: 1.7; }
button:focus-visible, summary:focus-visible, [tabindex="0"]:focus-visible { outline: 2px solid var(--primary); outline-offset: 2px; }
@container (max-width: 48rem) {
  .model-table { display: block; }
  .model-table > colgroup, .model-table > thead { display: none; }
  .model-table > tbody { display: grid; gap: 16px; }
  .model-table > tbody > tr { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px 10px; padding: 16px 0; border: 1px solid var(--line); border-radius: 14px; }
  .model-table > tbody > tr > :is(th, td) { display: block; width: auto; padding: 0 14px; border: 0; }
  .model-name, .model-state, .model-price { grid-column: 1 / -1; }
  .model-table td[data-label]::before { content: attr(data-label); display: block; margin-bottom: 6px; font-size: 11px; color: var(--ink-soft); }
  .model-actions .row-note { margin-top: 0; }
}
@container (max-width: 29rem) {
  .model-table > tbody > tr { grid-template-columns: minmax(0, 1fr); }
}
@media (max-width: 600px) {
  .condition-prices { grid-template-columns: minmax(0, 1fr); gap: 16px; }
}
</style>
