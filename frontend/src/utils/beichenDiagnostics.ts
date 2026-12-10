import type { BeichenDataset, BeichenHealthDimension, BeichenProbeResult, BeichenProbeRun, BeichenStudentRouteDiagnostic } from '../api/types'
import { keyGroupIssue, type SchoolCatalogRow, type TeacherBoundRoute, type TeacherOverview } from './beichenModels'

export type DiagnosticAction = 'read' | 'settings' | 'keys' | 'catalog' | 'channel' | 'sync' | 'probe' | 'rebind' | 'models'
type DiagnosticTime = { label: string; at: string }
type DiagnosticObservation = { id: string; note: string; time?: DiagnosticTime }
export type DiagnosticIssue = {
  id: string
  title: string
  summary?: string
  automatic?: boolean
  action?: DiagnosticAction
  credentialId?: string
  notes?: string[]
  observations?: DiagnosticObservation[]
  models?: string[]
  modelCount?: number
  modelsIncomplete?: boolean
  time?: DiagnosticTime
  modelKey?: string
  channels?: Set<string>
  keyLabel?: string
}

type DiagnosticModel = Pick<SchoolCatalogRow, 'model' | 'school' | 'catalogKey'> & {
  published: boolean
  modelGroup: 'available' | 'unavailable'
  priceMissing: boolean
  priceBlocker?: string
  bindingIssue?: { code: string; message: string }
  credentialIds: string[]
  legacyBoundIds: string[]
  boundRoutes: TeacherBoundRoute[]
  offerRoutes?: BeichenStudentRouteDiagnostic[]
}
type ProbeObservation = Pick<BeichenProbeResult, 'model' | 'status_code' | 'error_code' | 'last_passed_at'> & {
  protocol: string
  checked_at?: string | null
  local?: boolean
  retryAt?: string | null
}
type OfferEvidence = { route: BeichenStudentRouteDiagnostic; model: string }
type Channel = {
  id: string
  label: string
  issues: DiagnosticIssue[]
  shared: DiagnosticIssue[]
  lastSuccess?: DiagnosticTime
}
type DiagnosticOptions = {
  loginRequired: boolean
  loginAffectsAll: boolean
  billing: ReadonlyMap<string, BeichenDataset>
  groupDenials: ReadonlyMap<string, number | null>
  probeRun?: BeichenProbeRun
  probeResults?: BeichenProbeResult[]
  describeProbe: (observation: ProbeObservation) => string
  describeProtocol: (protocol: string) => string
}

const schoolChannels = ['CC1', 'G3', 'Gemini', 'GM1']
// The recent probes endpoint caps the combined results for all credentials.
const recentProbeResultLimit = 100
const priceReasonCodes = new Set([
  'price_missing', 'missing_price', 'price_expired', 'derived_price_requires_review', 'price_conditions_invalid',
  'missing_upstream_multiplier', 'missing_reasoning_effort_multiplier', 'unsupported_protocol_pricing',
  'billing_mode_non_token', 'effort_multiplier_invalid', 'missing_input', 'missing_output', 'price_invalid',
  'tier_range_invalid', 'tier_missing_input', 'tier_missing_output', 'tier_price_invalid',
])
const temporaryError = /超时|限流|网络请求失败|暂时不可用|连续一致|覆盖待核验|(?:HTTP )?(?:408|429|5\d\d)\b|\b(?:timeout|network_error|rate_limited|retry_after)\b/iu
export function isWebsiteLoginError(error?: string | null, sessionExpired = false) {
  if (!error) return false
  return /(?:官网|网站|网页|北辰渠道页|本机北辰会话).*(?:要求登录|重新登录|重新授权|完成登录验证|(?:授权|会话)(?:已)?(?:失效|过期))|官网目录会话续期失败/u.test(error) ||
    sessionExpired && /(?:官网|网站|网页).*会话续期失败/u.test(error)
}

export function diagnosticTime(label: string, ...values: Array<string | null | undefined>): DiagnosticTime | undefined {
  for (const value of values) {
    const at = value?.trim()
    if (at && Number.isFinite(Date.parse(at))) return { label, at }
  }
}

function latest(times: Array<DiagnosticTime | undefined>) {
  return times.reduce<DiagnosticTime | undefined>((current, next) =>
    next && (!current || Date.parse(next.at) > Date.parse(current.at)) ? next : current, undefined)
}

function uniqueText(...items: Array<string | null | undefined>) {
  return [...new Set(items.flatMap(item => item?.trim() ? [item.trim()] : []))]
}

function modelNameKey(name: string) {
  return name.trim().toLowerCase()
}

function modelNames(names: string[]) {
  return [...new Map(names.map(name => [modelNameKey(name), name])).values()]
}

function waitingForSync(state: string | null | undefined, errors: string[]) {
  return errors.length ? errors.every(error => temporaryError.test(error))
    : state === 'pending' || state === 'stale' || state === 'unverified'
}

function knownHealth(state?: string): state is BeichenHealthDimension['state'] {
  return state === 'available' || state === 'pending' || state === 'unavailable'
}

function bindingProblem(route: TeacherBoundRoute, fallback?: { code: string; message: string }) {
  if (!route.published) return
  if (route.group_status === 'not_allowed') return { message: '绑定 Key 分组无权限', automatic: false }
  if (route.group_status === 'not_found') return { message: '绑定 Key 分组不存在', automatic: false }
  if (route.binding_ready) return
  if (route.key_enabled === false) return { message: '绑定 Key 未启用或不可读取', automatic: false }
  if (route.catalog_state === 'group_blocked') return { message: '绑定 Key 的分组阻止该线路', automatic: false }
  if (['catalog_missing', 'website_only'].includes(route.catalog_state)) {
    return { message: '绑定 Key 的目录缺少该型号', automatic: false }
  }
  if (route.group_status === 'pending' || ['catalog_stale', 'catalog_unverified'].includes(route.catalog_state)) {
    return { message: '等待后台核实绑定 Key 的分组或目录', automatic: true }
  }
  return { message: fallback?.code === 'no_ready_binding' ? fallback.message : '已发布绑定未就绪，请检查该线路配置', automatic: false }
}

function matchingOfferBinding(bindings: TeacherBoundRoute[], offer: BeichenStudentRouteDiagnostic) {
  const matches = bindings.filter(binding => binding.published && binding.credential_id === offer.credential_id &&
    binding.protocol === offer.protocol && binding.group_id === offer.group_id)
  if (matches.length <= 1) return matches[0]
  const samePriority = matches.filter(binding => binding.priority === offer.priority)
  if (samePriority.length === 1) return samePriority[0]
}

export function probeWillContinue(run?: BeichenProbeRun) {
  return run?.state === 'queued' || run?.state === 'running' ||
    run?.state === 'failed' && Number.isFinite(Date.parse(run.next_attempt ?? '')) &&
    ['retry_after', 'budget_exhausted', 'sweep_limit_reached', 'incomplete'].includes(run.error_code ?? '')
}

function probePassed(observation: ProbeObservation) {
  return !observation.local && !observation.error_code && observation.status_code >= 200 && observation.status_code < 300
}

function temporaryProbeFailure(observation: ProbeObservation) {
  const status = observation.status_code
  return !observation.local && !['GROUP_NOT_ALLOWED', 'credential_unreadable'].includes(observation.error_code ?? '') &&
    ([408, 429].includes(status) || status >= 500 && status < 600 ||
      status === 402 && Date.parse(observation.retryAt ?? '') > Date.now() ||
      status === 0 && ['network_error', 'timeout', 'rate_limited', 'upstream_error'].includes(observation.error_code ?? ''))
}

function probeDiagnostics(id: string, health: BeichenHealthDimension | undefined, modelCount: number | undefined,
  routes: TeacherBoundRoute[], offers: OfferEvidence[], options: DiagnosticOptions) {
  const observations = new Map<string, ProbeObservation>()
  const identity = (model: string, protocol: string) => modelNameKey(model) + ':' + protocol
  let lastSuccess: DiagnosticTime | undefined
  function remember(observation: ProbeObservation) {
    if (!observation.local) {
      lastSuccess = latest([lastSuccess, diagnosticTime('探活最近通过', observation.last_passed_at),
        diagnosticTime('探活最近通过', probePassed(observation) ? observation.checked_at : undefined)])
    }
    const key = identity(observation.model, observation.protocol)
    const old = observations.get(key)
    const checkedAt = Date.parse(observation.checked_at ?? '')
    const oldCheckedAt = Date.parse(old?.checked_at ?? '')
    if (!old || Number.isFinite(checkedAt) && (!Number.isFinite(oldCheckedAt) || checkedAt >= oldCheckedAt)) {
      observations.set(key, observation)
    }
  }
  for (const route of routes) {
    if (route.probe || route.probe_state === 'failed') {
      remember({ ...route.probe, model: route.upstream_model, protocol: route.protocol,
        status_code: route.probe?.status_code ?? 0, error_code: route.probe?.error_code ?? null })
    }
  }
  for (const result of options.probeResults ?? []) {
    if (result.credential_id === id && !result.detail?.deferred && (result.status_code || result.error_code)) {
      remember({ ...result, local: result.detail?.local, retryAt: result.detail?.retry_at })
    }
  }
  for (const failure of options.probeRun?.local_failures ?? []) {
    if (failure.credential_id === id) remember({
      model: failure.model, protocol: failure.protocol, local: true, checked_at: failure.detected_at,
      status_code: 0, error_code: failure.error_code,
    })
  }
  const observed = [...observations.values()]
  const retrying = probeWillContinue(options.probeRun)
  const noProtocol = health?.message?.includes('没有可限制为 1 个输出 Token 的协议')
  // A failed probe can itself make a route ineligible. Only independent
  // credential, group or catalog blocks prevent a temporary probe retry.
  const blocked = new Set(offers.filter(({ route }) => !route.dispatch_eligible &&
    route.reason_codes?.some(code => ['credential_blocked', 'credential_unreadable', 'group_blocked', 'catalog_unverified'].includes(code)))
    .map(({ route, model }) => identity(model, route.protocol)))
  const failures = observed.filter(observation => !probePassed(observation)).map(observation => ({
    id: identity(observation.model, observation.protocol), model: observation.model, automatic: retrying && !noProtocol &&
      !blocked.has(identity(observation.model, observation.protocol)) && temporaryProbeFailure(observation),
    note: options.describeProbe(observation),
    time: diagnosticTime(observation.local ? '最近本地检查' : '最近探活尝试', observation.checked_at),
  }))
  const reported = new Set(observations.keys())
  for (const { route, model } of offers) {
    if (!route.reason_codes?.some(code => ['probe_failed', 'probe_stale', 'probe_degraded'].includes(code))) continue
    const key = identity(model, route.protocol)
    if (reported.has(key)) continue
    reported.add(key)
    failures.push({ id: key, model, automatic: retrying && !noProtocol && route.probe_state === 'stale',
      note: model + ' · ' + options.describeProtocol(route.protocol) + ' · 探活待复核',
      time: diagnosticTime('最近探活尝试', route.probe_checked_at) })
  }
  const healthUnresolved = knownHealth(health?.state) && health?.state !== 'available'
  const coverage = health?.message?.match(/^(\d+)\/(\d+) 个模型至少有一个协议通过/u)
  const affectedNames = new Set(failures.map(failure => modelNameKey(failure.model)))
  const passingNames = new Set(observed.filter(probePassed).map(observation => modelNameKey(observation.model)))
  const withoutKnownPass = [...affectedNames].filter(model => !passingNames.has(model)).length
  const incompleteCoverage = coverage
    ? passingNames.size < Number(coverage[1]) || withoutKnownPass < Number(coverage[2]) - Number(coverage[1])
    : modelCount == null || affectedNames.size < modelCount
  const recentResultsTruncated = (options.probeResults?.length ?? 0) >= recentProbeResultLimit &&
    (modelCount == null || affectedNames.size < modelCount)
  const modelsIncomplete = healthUnresolved && incompleteCoverage || recentResultsTruncated
  const issues: DiagnosticIssue[] = []
  for (const automatic of [false, true]) {
    const items = failures.filter(failure => failure.automatic === automatic)
    const waitingOnly = !failures.length && healthUnresolved && automatic === Boolean(retrying && !noProtocol && health?.state === 'pending')
    if (!items.length && !waitingOnly) continue
    const affected = modelNames(items.map(item => item.model))
    issues.push({
      id: automatic ? 'probe-waiting' : 'probe',
      title: noProtocol ? '当前型号无可探活协议' : automatic ? '探活等待后台处理' : '探活结果待复核',
      automatic, action: automatic || noProtocol ? undefined : options.probeRun ? 'probe' : 'models',
      notes: uniqueText(health?.state !== 'available' ? health?.message : undefined),
      observations: items.map(({ id, note, time }) => ({ id, note, time })),
      models: affected.length ? affected : undefined, modelsIncomplete,
    })
  }
  return { issues, lastSuccess }
}

export function summarizeDiagnosticChannel(channel: Channel) {
  const all = [...channel.issues, ...channel.shared]
  const manual = channel.issues.filter(issue => !issue.automatic)
  const automatic = channel.issues.filter(issue => issue.automatic)
  const first = all.find(issue => !issue.automatic) ?? all[0]
  const named = modelNames(all.flatMap(issue => issue.models ?? []))
  const count = all.reduce((known, issue) => Math.max(known, issue.modelCount ?? 0), named.length)
  const incomplete = all.some(issue => issue.modelsIncomplete || !issue.models || (issue.modelCount ?? 0) > issue.models.length)
  const exact = !incomplete || all.length === 1 && !first?.modelsIncomplete && first?.modelCount != null
  return {
    ...channel, manual, automatic,
    status: first ? first.automatic ? 'automatic' : 'manual' : 'healthy',
    reason: first?.summary ?? first?.title ?? '各项检查通过',
    impact: exact ? '影响 ' + count + ' 个型号' : count ? '至少影响 ' + count + ' 个型号' : '影响型号数待核实',
  } as const
}

export function buildBeichenDiagnostics(
  data: TeacherOverview | undefined,
  models: DiagnosticModel[],
  options: DiagnosticOptions,
) {
  const global: DiagnosticIssue[] = []
  const channels = new Map<string, Channel>()
  const credentials = new Map(data?.credentials?.map(key => [key.credential_id, key]))
  const differences = new Map(data?.catalog_differences?.map(diff => [diff.credential_id, diff]))
  const channelNames = new Map<string, string>()
  for (const entry of data?.model_catalog ?? []) {
    for (const key of entry.catalog_keys ?? []) {
      if (key.school_channel) channelNames.set(key.credential_id, key.school_channel)
    }
  }
  const records = (data?.models ?? []).filter(row => row.catalog_source == null || ['key', 'both'].includes(row.catalog_source))
  const activeKeys = [...credentials.values()].filter(key => key.status !== 'inactive')

  function channelFor(id: string, routeLabel?: string) {
    const label = credentials.get(id)?.label || routeLabel || differences.get(id)?.label || '渠道待核实'
    const school = channelNames.get(id) ?? schoolChannels.find(name => name.toLowerCase() === label.trim().toLowerCase())
    const channelId = school ?? id
    const existing = channels.get(channelId)
    if (existing) return existing
    const channel: Channel = { id: channelId, label: school ?? label, issues: [], shared: [] }
    channels.set(channelId, channel)
    return channel
  }

  function share(issue: DiagnosticIssue, channel: Channel, models?: string[], modelCount?: number) {
    issue.channels?.add(channel.label)
    const previous = channel.shared.find(item => item.id === issue.id)
    if (!previous) {
      channel.shared.push({ id: issue.id, title: issue.id === 'login' ? '受官网登录影响' : '受官网目录影响',
        automatic: issue.automatic, models, modelCount })
    } else if (models || modelCount != null) {
      if (models) previous.models = modelNames([...(previous.models ?? []), ...models])
      previous.modelCount = Math.max(previous.modelCount ?? 0, modelCount ?? 0, previous.models?.length ?? 0)
    }
  }

  const datasets = new Map(data?.datasets?.map(dataset => [dataset.credential_id + ':' + dataset.kind, dataset]))
  const directory = data?.website_directory
  const crawl = directory?.last_run
  const directoryErrors = uniqueText(directory?.last_error, crawl?.key_model_error, crawl?.account_rate_error,
    ...(crawl?.failures ?? []).map(failure => failure.reason))
  const loginErrors = directoryErrors.filter(error => isWebsiteLoginError(error, options.loginAffectsAll))
  const login: DiagnosticIssue | undefined = options.loginRequired || loginErrors.length ? {
    id: 'login', title: '官网网页登录需要重新授权', action: 'settings', channels: new Set(), notes: loginErrors,
  } : undefined
  if (login) global.push(login)
  const directoryState = directory?.state?.trim()
  const directoryPending = directoryState === 'stale' || directoryState === 'unverified'
  const directoryUnknown = directory && directoryState !== 'fresh' && !directoryPending
  const directoryTime = diagnosticTime('官网目录最近成功', directory?.last_success)
  let sharedDirectory: DiagnosticIssue | undefined
  if (directory && directoryState !== 'fresh' || directoryErrors.length) {
    const otherErrors = directoryErrors.filter(error => !loginErrors.includes(error))
    const stateNote = directoryUnknown ? '官网目录状态待确认' + (directoryState ? '（' + directoryState + '）' : '') : undefined
    if (login && loginErrors.length) login.time = directoryTime
    if (login && (loginErrors.length && !otherErrors.length || directoryPending && !directoryErrors.length && options.loginAffectsAll)) {
      login.notes = uniqueText(...loginErrors, stateNote)
      login.time = directoryTime
      sharedDirectory = login
    } else {
      const automatic = (directoryPending || directoryState === 'fresh') && waitingForSync(directoryState, otherErrors)
      const issue: DiagnosticIssue = {
        id: 'directory', title: '官网目录待复核', channels: new Set(), automatic,
        action: automatic && !otherErrors.length ? undefined : 'catalog',
        notes: uniqueText(stateNote, ...otherErrors, automatic && !otherErrors.length ? '等待后台同步官网目录' : undefined),
        time: directoryTime,
      }
      global.push(issue)
      if (directoryPending) sharedDirectory = issue
    }
  }

  for (const key of activeKeys) {
    const id = key.credential_id
    const channel = channelFor(id)
    const keyRecords = records.filter(row => row.credential_id === id)
    const names = modelNames(keyRecords.map(row => row.model))
    const keyModels = names.length ? names : undefined
    const keyCount = key.model_count || names.length || undefined
    const health = key.health
    const catalog = datasets.get(id + ':catalog')
    const pricing = datasets.get(id + ':prices')
    const billing = options.billing.get(id)
    const compared = differences.get(id)
    const routes = models.flatMap(row => row.boundRoutes.filter(route => route.credential_id === id && route.key_enabled))
    const offers = models.flatMap(row => row.offerRoutes?.filter(route => route.credential_id === id)
      .map(route => ({ route, model: matchingOfferBinding(row.boundRoutes, route)?.upstream_model ?? row.model })) ?? [])
    const reasonCodes = new Set(offers.flatMap(({ route }) => route.reason_codes ?? []))
    const catalogTime = diagnosticTime('目录最近成功', catalog?.last_success, key.catalog_last_success)
    const priceTime = diagnosticTime('报价最近成功', pricing?.last_success, key.prices_last_success)
    const billingTime = diagnosticTime('分组最近成功', billing?.last_success, key.billing_last_success)
    const probes = probeDiagnostics(id, health?.probe, keyCount, routes, offers, options)
    channel.lastSuccess = latest([channel.lastSuccess, catalogTime, priceTime, billingTime, probes.lastSuccess])

    const add = (issue: DiagnosticIssue) => {
      channel.issues.push({ ...issue, id: issue.id + '-' + id, credentialId: id,
        keyLabel: key.label !== channel.label ? key.label : undefined })
    }
    const syncAction = key.status === 'active' ? 'channel' : 'settings'
    // The shared login only absorbs errors that explicitly refer to the website session.
    const localErrors = (...errors: Array<string | null | undefined>) => uniqueText(...errors).filter(error => {
      if (!login || !isWebsiteLoginError(error, options.loginAffectsAll || loginErrors.length > 0)) return true
      login.notes = uniqueText(...(login.notes ?? []), error)
      share(login, channel, keyModels, keyCount)
      return false
    })
    const catalogErrors = localErrors(catalog?.last_error, catalog?.refresh_error)
    const priceErrors = localErrors(pricing?.refresh_error, pricing?.last_error)
    const billingErrors = localErrors(billing?.last_error)
    if (login && (options.loginAffectsAll || loginErrors.length > 0)) share(login, channel)

    if (health === null) add({ id: 'health', title: '渠道健康状态待核实', action: 'read', models: keyModels, modelCount: keyCount })
    else if (key.status && key.status !== 'active' || health && [health.credential, health.catalog, health.pricing, health.probe]
      .some(dimension => !knownHealth(dimension?.state))) {
      add({ id: 'health', title: '渠道状态待核对', action: 'read', models: keyModels, modelCount: keyCount,
        notes: uniqueText(key.status && key.status !== 'active' ? '渠道状态未识别（' + key.status + '）' : undefined,
          ...[health?.credential, health?.catalog, health?.pricing, health?.probe]
          .filter(dimension => dimension && !knownHealth(dimension.state)).map(dimension => dimension?.message)) })
    }
    const unknownRoutes = offers.filter(({ route }) => route.reason_codes == null)
    if (unknownRoutes.length) {
      add({ id: 'route-evidence', title: '线路诊断证据待核实', action: 'models', models: modelNames(unknownRoutes.map(offer => offer.model)),
        notes: uniqueText(...unknownRoutes.map(offer => offer.model + ' · ' + options.describeProtocol(offer.route.protocol))) })
    }
    if (health?.credential && knownHealth(health.credential.state) && health.credential.state !== 'available' ||
      reasonCodes.has('credential_unreadable') || reasonCodes.has('credential_blocked')) {
      add({ id: 'credential', title: '渠道凭据异常', action: 'settings', models: keyModels, modelCount: keyCount,
        notes: uniqueText(health?.credential?.state !== 'available' ? health?.credential?.message : '请检查渠道 Key 和上游授权') })
    }

    const groupBlocked = billing?.group_status === 'not_found' || billing?.group_status === 'not_allowed' ||
      reasonCodes.has('group_blocked') || options.groupDenials.has(id)
    const groupIssue = keyGroupIssue(billing) || (groupBlocked ? '分组权限待核对' : '')
    const billingUnknown = billing?.billing_state && !['current', 'stale', 'unverified'].includes(billing.billing_state) ||
      billing?.group_status && !['assigned', 'pending', 'not_found', 'not_allowed'].includes(billing.group_status)
    const billingPending = billing?.billing_state === 'stale' || billing?.billing_state === 'unverified' || billing?.group_status === 'pending'
    if (groupBlocked || billingUnknown || billingErrors.length || !billing?.last_error && billingPending) {
      const automatic = !groupBlocked && !billingUnknown && !billing?.alert &&
        waitingForSync(billing?.group_status === 'pending' ? 'pending' : billing?.billing_state, billingErrors)
      add({ id: 'billing', title: '分组或倍率待核对', action: groupBlocked ? 'settings' : automatic && !billingErrors.length ? undefined : syncAction,
        automatic, notes: uniqueText(groupIssue, ...billingErrors), models: keyModels, modelCount: keyCount, time: billingTime })
    }

    const catalogState = health?.catalog?.state
    const catalogHealthIssue = catalogState === 'pending' || catalogState === 'unavailable'
    if (catalogErrors.length || !catalog?.last_error && !groupBlocked && (catalogHealthIssue || reasonCodes.has('catalog_unverified'))) {
      const automatic = waitingForSync(catalogState ?? 'pending', catalogErrors)
      add({ id: 'catalog', title: '渠道目录待复核', action: automatic && !catalogErrors.length ? undefined : syncAction,
        automatic, notes: uniqueText(...catalogErrors, catalogHealthIssue && !catalog?.last_error ? health?.catalog?.message : undefined),
        models: keyModels, modelCount: keyCount, time: catalogTime })
    }
    if (compared) {
      const onlyWebsite = compared.website_only ?? []
      const onlyKey = compared.key_only ?? []
      const incompleteDifference = compared.website_only == null || compared.key_only == null
      const hasDifferences = onlyWebsite.length > 0 || onlyKey.length > 0
      const waitingForDirectory = compared.state === 'stale' ||
        compared.state === 'unverified' && (catalogState === 'available' || directoryState === 'unverified')
      if (sharedDirectory && !groupIssue && !catalogHealthIssue && !catalogErrors.length && waitingForDirectory) {
        share(sharedDirectory, channel, keyModels, keyCount)
      } else if ((compared.state !== 'compared' || incompleteDifference) && !groupIssue && !catalogHealthIssue && !catalogErrors.length) {
        const automatic = compared.state === 'stale' || compared.state === 'unverified'
        const state = compared.state?.trim()
        add({ id: 'comparison', title: '官网与渠道目录待复核', automatic,
          notes: [automatic ? '等待目录资料齐全后自动核对' : incompleteDifference ? '目录差异清单缺少证据，待核实'
            : '目录比对状态待确认' + (state ? '（' + state + '）' : '')],
          action: automatic ? undefined : 'catalog', models: keyModels, modelCount: keyCount,
          time: diagnosticTime('官网分组观察时间', compared.checked_at) })
      }
      if (hasDifferences) {
        add({ id: 'differences', title: compared.state === 'compared' ? '官网与渠道型号有差异' : '上次目录比对的型号差异',
          action: 'catalog', models: modelNames([...onlyWebsite, ...onlyKey]), modelsIncomplete: incompleteDifference,
          notes: [...onlyWebsite.map(model => '仅官网 · ' + model), ...onlyKey.map(model => '仅渠道 Key · ' + model)],
          time: diagnosticTime('官网分组观察时间', compared.checked_at) })
      }
    }

    const priceState = health?.pricing?.state
    const completePriceRecords = keyRecords.length > 0 && keyRecords.every(row => typeof row.price_covered === 'boolean')
    const covered = key.priced_model_count ?? (completePriceRecords ? keyRecords.filter(row => row.price_covered).length : undefined)
    const total = key.model_count ?? (completePriceRecords ? keyRecords.length : undefined)
    const partial = covered != null && total != null && covered > 0 && covered < total
    const missing = modelNames(keyRecords.filter(row => row.price_covered === false).map(row => row.model))
    const priceHealthIssue = priceState === 'pending' || priceState === 'unavailable'
    if (priceErrors.length || pricing?.official_price_missing || partial || !groupBlocked && !pricing?.last_error && !pricing?.refresh_error && priceHealthIssue) {
      const automatic = !pricing?.official_price_missing && !groupBlocked &&
        waitingForSync(priceState, priceErrors) && (priceErrors.length > 0 || !partial)
      const missingCount = covered != null && total != null && total > covered ? total - covered : undefined
      const coverage = partial ? covered + '/' + total + ' 个模型有可计算报价，' + missingCount + ' 个待核' : undefined
      add({ id: 'pricing', title: pricing?.refresh_error && priceErrors.includes(pricing.refresh_error.trim()) ? '报价续期失败'
        : partial ? '部分型号报价待核对' : '报价待核对',
        action: automatic && !priceErrors.length ? undefined : 'sync', automatic,
        notes: uniqueText(...priceErrors, coverage ?? health?.pricing?.message, ...missing), models: missing.length ? missing : undefined,
        modelCount: missingCount, time: priceTime })
    }

    for (const issue of probes.issues) {
      if (!groupBlocked || issue.models?.length) add(issue)
    }
    if (health === undefined && !channel.issues.some(issue => issue.credentialId === id) && !channel.shared.length) {
      add({ id: 'health', title: '渠道健康状态未知', action: 'read', models: keyModels, modelCount: keyCount })
    }
  }

  for (const row of models) {
    if (!row.published) continue
    const modelKey = row.catalogKey ?? row.model
    type Owner = { label?: string; models: string[] }
    const owners = new Map<string, Owner>()
    function addOwner(id: string, model: string, label?: string) {
      const owner = owners.get(id)
      if (owner) owner.models.push(model)
      else owners.set(id, { label, models: [model] })
    }
    function addModelIssue(issue: DiagnosticIssue) {
      if (!owners.size) {
        global.push({ ...issue, automatic: false, modelKey, models: [row.model],
          notes: uniqueText(...(issue.notes ?? []), '该型号的渠道待核实') })
      }
      for (const [id, owner] of owners) {
        const channel = channelFor(id, owner.label)
        const automatic = issue.automatic && credentials.get(id)?.status === 'active'
        channel.issues.push({ ...issue, id: issue.id + '-' + id, models: owner.models, automatic,
          modelKey: automatic && issue.action === 'rebind' ? undefined : modelKey,
          action: automatic ? undefined : issue.action })
      }
      owners.clear()
    }
    const bindingFallback = {
      title: row.school + ' · 绑定待核对', summary: '已发布线路的绑定待核对', action: 'rebind',
    } as const
    const faultyBindings = row.boundRoutes.flatMap((route, index) => {
      const problem = bindingProblem(route, row.bindingIssue)
      return problem ? [{ route, problem, index }] : []
    })
    for (const { route, problem, index } of faultyBindings) {
      if (route.credential_id) addOwner(route.credential_id, route.upstream_model, route.credential_label)
      addModelIssue({ ...bindingFallback, id: 'binding-' + modelKey + '-' + index, automatic: problem.automatic,
        notes: [options.describeProtocol(route.protocol) + ' · ' + route.upstream_model + ' · ' + problem.message] })
    }
    if (!faultyBindings.length && row.bindingIssue) {
      if (!row.boundRoutes.length) {
        for (const id of row.legacyBoundIds) addOwner(id, row.model)
        for (const route of row.offerRoutes ?? []) {
          if (route.credential_id && route.reason_codes?.some(code =>
            ['route_unavailable', 'group_blocked', 'catalog_unverified', 'credential_blocked'].includes(code))) {
            addOwner(route.credential_id, row.model)
          }
        }
      }
      addModelIssue({ ...bindingFallback, id: 'binding-' + modelKey, notes: uniqueText(row.bindingIssue.message) })
    }

    const priceFallback = {
      title: row.school + ' · 报价待核对', summary: '已发布型号的报价待核对', action: 'models',
    } as const
    const offerPrices = (row.offerRoutes ?? []).flatMap((route, index) => {
      const blockers = route.reason_codes?.filter(code => priceReasonCodes.has(code)) ?? []
      return blockers.length ? [{ route, blockers, index }] : []
    })
    for (const { route, blockers, index } of offerPrices) {
      const bound = matchingOfferBinding(row.boundRoutes, route)
      if (route.credential_id) addOwner(route.credential_id, bound?.upstream_model ?? row.model, bound?.credential_label)
      addModelIssue({ ...priceFallback, id: 'published-price-' + modelKey + '-' + index,
        automatic: !login && blockers.every(code => code === 'price_expired'),
        notes: uniqueText(row.priceBlocker, options.describeProtocol(route.protocol) + ' · ' + blockers.join('、')) })
    }
    if (!offerPrices.length && row.modelGroup === 'unavailable' && (row.priceMissing || row.priceBlocker)) {
      for (const route of row.boundRoutes) {
        if (route.credential_id && route.published && route.price_covered === false) {
          addOwner(route.credential_id, route.upstream_model, route.credential_label)
        }
      }
      if (!row.boundRoutes.length) {
        for (const id of row.legacyBoundIds) addOwner(id, row.model)
        const candidates = new Set([...row.credentialIds, ...(row.offerRoutes ?? []).map(route => route.credential_id)
          .filter(id => credentials.has(id))])
        if (!owners.size && candidates.size === 1) {
          for (const id of candidates) addOwner(id, row.model)
        }
      }
      addModelIssue({ ...priceFallback, id: 'published-price-' + modelKey,
        notes: uniqueText(row.priceBlocker ?? '当前型号缺少可结算报价') })
    }
  }

  return { global, channels: [...channels.values()].map(summarizeDiagnosticChannel) }
}
