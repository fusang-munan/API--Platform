import type { BeichenDataset, BeichenHealthDimension, BeichenProbeRun, BeichenStudentRouteDiagnostic } from '../api/types'
import { keyGroupIssue, type SchoolCatalogRow, type TeacherBoundRoute, type TeacherOverview } from './beichenModels'

export type DiagnosticAction = 'read' | 'settings' | 'keys' | 'catalog' | 'channel' | 'sync' | 'probe' | 'rebind' | 'models'
type DiagnosticTime = { label: string; at: string }
export type DiagnosticIssue = {
  id: string
  title: string
  summary?: string
  automatic?: boolean
  action?: DiagnosticAction
  credentialId?: string
  notes?: string[]
  models?: string[]
  modelCount?: number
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
  legacyBoundIds: string[]
  boundRoutes: TeacherBoundRoute[]
  offerRoutes?: BeichenStudentRouteDiagnostic[]
}
type Channel = {
  id: string
  label: string
  issues: DiagnosticIssue[]
  shared: DiagnosticIssue[]
  lastSuccess?: DiagnosticTime
}

const schoolChannels = ['CC1', 'G3', 'Gemini', 'GM1']
const temporaryError = /超时|限流|网络请求失败|暂时不可用|连续一致|覆盖待核验|(?:HTTP )?(?:408|429|5\d\d)\b|\b(?:timeout|network_error|rate_limited|retry_after)\b/iu
export const websiteLoginError = /(?:官网|网站|网页|北辰渠道页|本机北辰会话).*(?:要求登录|重新登录|重新授权|完成登录验证|(?:授权|会话)(?:已)?(?:失效|过期))/u

export function diagnosticTime(label: string, value?: string | null): DiagnosticTime | undefined {
  return value && Number.isFinite(Date.parse(value)) ? { label, at: value } : undefined
}

function latest(times: Array<DiagnosticTime | undefined>) {
  return times.reduce<DiagnosticTime | undefined>((current, next) =>
    next && (!current || Date.parse(next.at) > Date.parse(current.at)) ? next : current, undefined)
}

function uniqueText(...items: Array<string | null | undefined>) {
  return [...new Set(items.flatMap(item => item?.trim() ? [item.trim()] : []))]
}

function modelNames(names: string[]) {
  return [...new Map(names.map(name => [name.trim().toLowerCase(), name])).values()]
}

function waitingForSync(state: string | undefined, errors: string[]) {
  return errors.length ? errors.every(error => temporaryError.test(error))
    : state === 'pending' || state === 'stale' || state === 'unverified'
}

function knownHealth(state?: string): state is BeichenHealthDimension['state'] {
  return state === 'available' || state === 'pending' || state === 'unavailable'
}

function bindingNeedsReview(route: TeacherBoundRoute, code: string) {
  if (!route.published) return false
  if (code === 'group_not_allowed') return route.group_status === 'not_allowed'
  if (code === 'partial_group_check') return ['not_allowed', 'not_found', 'pending'].includes(route.group_status ?? '')
  if (code === 'catalog_stale') {
    return !route.binding_ready && (['catalog_stale', 'catalog_unverified'].includes(route.catalog_state) || route.group_status === 'pending')
  }
  return !route.binding_ready
}

export function probeWillContinue(run?: BeichenProbeRun) {
  return run?.state === 'queued' || run?.state === 'running' || Boolean(run?.state === 'failed' && run.next_attempt &&
    ['retry_after', 'budget_exhausted', 'sweep_limit_reached'].includes(run.error_code ?? ''))
}

export function summarizeDiagnosticChannel(channel: Channel) {
  const all = [...channel.issues, ...channel.shared]
  const manual = channel.issues.filter(issue => !issue.automatic)
  const automatic = channel.issues.filter(issue => issue.automatic)
  const first = all.find(issue => !issue.automatic) ?? all[0]
  const named = modelNames(all.flatMap(issue => issue.models ?? []))
  const count = all.reduce((known, issue) => Math.max(known, issue.modelCount ?? 0), named.length)
  const incomplete = all.some(issue => !issue.models || (issue.modelCount ?? 0) > issue.models.length)
  const exact = !incomplete || all.length === 1 && first?.modelCount != null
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
  options: {
    loginRequired: boolean
    loginAffectsAll: boolean
    billing: ReadonlyMap<string, BeichenDataset>
    groupDenials: ReadonlyMap<string, number | null>
    probeRun?: BeichenProbeRun
    describeProbe: (route: TeacherBoundRoute) => string
  },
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
  const login: DiagnosticIssue | undefined = options.loginRequired ? {
    id: 'login', title: '官网网页登录需要重新授权', action: 'settings', channels: new Set(),
  } : undefined
  if (login) global.push(login)

  const directory = data?.website_directory
  const crawl = directory?.last_run
  const directoryErrors = uniqueText(directory?.last_error, crawl?.key_model_error, crawl?.account_rate_error,
    ...(crawl?.failures ?? []).map(failure => failure.reason))
  const directoryState = directory?.state
  const directoryPending = directoryState === 'stale' || directoryState === 'unverified'
  let sharedDirectory: DiagnosticIssue | undefined
  if (directoryState && directoryState !== 'fresh' || directoryErrors.length) {
    const loginErrors = login ? directoryErrors.filter(error => websiteLoginError.test(error)) : []
    const otherErrors = directoryErrors.filter(error => !loginErrors.includes(error))
    if (login && (loginErrors.length && !otherErrors.length || directoryPending && !directoryErrors.length && options.loginAffectsAll)) {
      login.notes = loginErrors
      login.time = diagnosticTime('官网目录最近成功', directory?.last_success)
      sharedDirectory = login
    } else {
      const issue: DiagnosticIssue = {
        id: 'directory', title: '官网目录待复核', channels: new Set(), action: 'catalog',
        automatic: (directoryPending || directoryState === 'fresh') && waitingForSync(directoryState, otherErrors),
        notes: directoryState && directoryState !== 'fresh' && !directoryPending
          ? uniqueText('官网目录状态待确认（' + directoryState + '）', ...otherErrors) : otherErrors,
        time: diagnosticTime('官网目录最近成功', directory?.last_success),
      }
      if (login && loginErrors.length) login.notes = loginErrors
      global.push(issue)
      if (directoryPending) sharedDirectory = issue
    }
  }

  const retryingProbes = probeWillContinue(options.probeRun)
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
      .map(route => ({ route, model: row.model })) ?? [])
    const reasonCodes = new Set(offers.flatMap(({ route }) => route.reason_codes))
    const catalogTime = diagnosticTime('目录最近成功', catalog?.last_success ?? key.catalog_last_success)
    const priceTime = diagnosticTime('报价最近成功', pricing?.last_success ?? key.prices_last_success)
    const billingTime = diagnosticTime('分组最近成功', billing?.last_success ?? key.billing_last_success)
    channel.lastSuccess = latest([channel.lastSuccess, catalogTime, priceTime, billingTime, ...routes.map(route =>
      diagnosticTime('探活最近通过', route.probe?.last_passed_at ??
        (route.probe_state === 'passed' && !route.probe_grace && !route.probe?.error_code &&
          (route.probe?.status_code ?? 0) >= 200 && (route.probe?.status_code ?? 0) < 300 ? route.probe?.checked_at : undefined)))])

    const add = (issue: DiagnosticIssue) => {
      channel.issues.push({ ...issue, id: issue.id + '-' + id, credentialId: id,
        keyLabel: key.label !== channel.label ? key.label : undefined })
    }
    const syncAction = key.status === 'active' ? 'channel' : 'settings'
    // The shared login only absorbs errors that explicitly refer to the website session.
    const localErrors = (...errors: Array<string | null | undefined>) => uniqueText(...errors).filter(error => {
      if (!login || !websiteLoginError.test(error)) return true
      login.notes = uniqueText(...(login.notes ?? []), error)
      share(login, channel, keyModels, keyCount)
      return false
    })
    const catalogErrors = localErrors(catalog?.last_error, catalog?.refresh_error)
    const priceErrors = localErrors(pricing?.refresh_error, pricing?.last_error)
    const billingErrors = localErrors(billing?.last_error)
    if (login && options.loginAffectsAll) share(login, channel)

    if (key.status && key.status !== 'active' || health && [health.credential, health.catalog, health.pricing, health.probe]
      .some(dimension => !knownHealth(dimension?.state))) {
      add({ id: 'health', title: '渠道状态待核对', action: 'read', models: keyModels, modelCount: keyCount,
        notes: uniqueText(key.status && key.status !== 'active' ? '渠道状态未识别（' + key.status + '）' : undefined,
          ...[health?.credential, health?.catalog, health?.pricing, health?.probe]
          .filter(dimension => dimension && !knownHealth(dimension.state)).map(dimension => dimension?.message)) })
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
      const hasDifferences = onlyWebsite.length > 0 || onlyKey.length > 0
      const waitingForDirectory = compared.state === 'stale' ||
        compared.state === 'unverified' && (catalogState === 'available' || directoryState === 'unverified')
      if (sharedDirectory && !groupIssue && !catalogHealthIssue && !catalogErrors.length && waitingForDirectory) {
        share(sharedDirectory, channel, keyModels, keyCount)
      } else if (compared.state !== 'compared' && !groupIssue && !catalogHealthIssue && !catalogErrors.length) {
        add({ id: 'comparison', title: '官网与渠道目录待复核', automatic: compared.state === 'stale' || compared.state === 'unverified',
          notes: uniqueText(compared.state === 'stale' || compared.state === 'unverified' ? undefined : '目录比对状态待确认（' + compared.state + '）'),
          action: 'catalog', models: keyModels, modelCount: keyCount, time: diagnosticTime('官网分组观察时间', compared.checked_at) })
      }
      if (hasDifferences) {
        add({ id: 'differences', title: compared.state === 'compared' ? '官网与渠道型号有差异' : '上次目录比对的型号差异',
          action: 'catalog', models: modelNames([...onlyWebsite, ...onlyKey]),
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

    const probe = health?.probe
    const failedRoutes = routes.filter(route => route.probe_state === 'failed')
    const pendingOffers = offers.filter(({ route }) => route.reason_codes.some(code => code === 'probe_stale' || code === 'probe_degraded'))
    const localFailures = options.probeRun?.local_failures?.filter(failure => failure.credential_id === id) ?? []
    const noProtocol = probe?.message?.includes('没有可限制为 1 个输出 Token 的协议')
    if (failedRoutes.length || pendingOffers.length || localFailures.length || !groupBlocked && probe && probe.state !== 'available' && knownHealth(probe.state)) {
      const automatic = retryingProbes && !noProtocol && !localFailures.length && failedRoutes.every(({ probe: observation }) =>
        !observation || [408, 429].includes(observation.status_code) || observation.status_code >= 500 ||
        ['network_error', 'timeout'].includes(observation.error_code ?? ''))
      const affected = modelNames([...failedRoutes.map(route => route.upstream_model), ...pendingOffers.map(offer => offer.model),
        ...localFailures.map(failure => failure.model)])
      add({ id: 'probe', title: noProtocol ? '当前型号无可探活协议' : '探活结果待复核', automatic,
        action: noProtocol || automatic && !failedRoutes.length ? undefined : options.probeRun ? 'probe' : 'models',
        notes: uniqueText(probe?.state !== 'available' ? probe?.message : undefined, ...failedRoutes.map(options.describeProbe),
          ...pendingOffers.filter(offer => !failedRoutes.some(route => route.upstream_model === offer.model))
            .map(({ model }) => model + ' · 探活待复核'), ...localFailures.map(failure => failure.model + ' · ' + failure.protocol + ' · ' + failure.error_code)),
        models: affected.length ? affected : undefined,
        time: latest([...failedRoutes.map(route => diagnosticTime('最近探活尝试', route.probe?.checked_at)),
          ...pendingOffers.map(({ route }) => diagnosticTime('最近探活尝试', route.probe_checked_at)),
          ...localFailures.map(failure => diagnosticTime('最近本地检查', failure.detected_at))]) })
    }
    if (!health && !channel.issues.some(issue => issue.credentialId === id) && !channel.shared.length) {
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
        global.push({ ...issue, automatic: false, models: [row.model],
          notes: uniqueText(...(issue.notes ?? []), '该型号的渠道待核实') })
      }
      for (const [id, owner] of owners) {
        const channel = channelFor(id, owner.label)
        const automatic = issue.automatic && credentials.get(id)?.status === 'active'
        channel.issues.push({ ...issue, id: issue.id + '-' + id, models: owner.models,
          automatic, action: automatic ? undefined : issue.action })
      }
      owners.clear()
    }
    if (row.bindingIssue) {
      for (const route of row.boundRoutes) {
        if (route.credential_id && bindingNeedsReview(route, row.bindingIssue.code)) {
          addOwner(route.credential_id, route.upstream_model, route.credential_label)
        }
      }
      if (!row.boundRoutes.length) {
        for (const id of row.legacyBoundIds) addOwner(id, row.model)
        for (const route of row.offerRoutes ?? []) {
          if (route.reason_codes.some(code => ['route_unavailable', 'group_blocked', 'catalog_unverified', 'credential_blocked'].includes(code))) {
            addOwner(route.credential_id, row.model)
          }
        }
      }
      addModelIssue({ id: 'binding-' + modelKey, title: row.school + ' · 绑定待核对', summary: '已发布线路的绑定待核对',
        automatic: row.bindingIssue.code === 'catalog_stale', action: 'rebind', modelKey,
        notes: uniqueText(row.bindingIssue.message) })
    }
    const offerPrices = row.offerRoutes?.filter(route => route.reason_codes.some(code =>
      ['price_missing', 'price_expired', 'derived_price_requires_review'].includes(code)))
    if (offerPrices?.length || !row.offerRoutes && row.modelGroup === 'unavailable' && row.priceMissing) {
      for (const route of offerPrices ?? []) {
        const bound = row.boundRoutes.find(bound => bound.credential_id === route.credential_id && bound.protocol === route.protocol)
        addOwner(route.credential_id, bound?.upstream_model ?? row.model, bound?.credential_label)
      }
      if (!row.offerRoutes) {
        for (const route of row.boundRoutes) {
          if (route.credential_id && route.published && !route.price_covered) {
            addOwner(route.credential_id, route.upstream_model, route.credential_label)
          }
        }
        if (!row.boundRoutes.length) {
          for (const id of row.legacyBoundIds) addOwner(id, row.model)
        }
      }
      const onlyExpired = offerPrices?.length && offerPrices.every(route => route.reason_codes.includes('price_expired') &&
        !route.reason_codes.some(code => code === 'price_missing' || code === 'derived_price_requires_review'))
      addModelIssue({ id: 'published-price-' + modelKey, title: row.school + ' · 报价待核对', summary: '已发布型号的报价待核对',
        automatic: Boolean(onlyExpired && !login), action: 'models', modelKey, notes: uniqueText(row.priceBlocker) })
    }
  }

  return { global, channels: [...channels.values()].map(summarizeDiagnosticChannel) }
}
