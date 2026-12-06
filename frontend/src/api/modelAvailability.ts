import type { BeichenStudentOffers, BeichenStudentQuote } from './types'
import type { StudentModelCandidate } from './student'
import { formatPriceDetail } from '../utils/credits'

type Band = BeichenStudentQuote['bands'][number]

export function studentBaseBand(quote: BeichenStudentQuote) {
  return quote.bands?.find(band => band.min_input_tokens === 0 &&
    (!band.reasoning_effort || band.reasoning_effort === 'medium') &&
    isRate(band.rates?.input) && isRate(band.rates?.output))
}

export function schoolReferencePrice(modelID: string, offers?: BeichenStudentOffers) {
  if (offers?.model_id !== modelID || offers.scope !== 'school_reference' || offers.status !== 'stable') return
  const prices = (offers.quotes ?? []).flatMap(quote => {
    if (quote.unit !== 'credits_per_million_tokens' || quote.price_status !== 'quoted') return []
    const band = studentBaseBand(quote)
    return band ? [{ quote, band }] : []
  })
  return prices.find(({ quote }) => quote.protocol === offers.recommended_protocol) ?? prices[0]
}

export function hasCallPrice(rate: unknown): rate is string {
  return isRate(rate) && /[1-9]/.test(rate)
}

export function currentCatalogModel(model: StudentModelCandidate) {
  if (model.addable === false || model.raw_entry?.addable === false) return false
  if (model.raw_entry?.student_offers) return Boolean(schoolReferencePrice(model.model_id, model.raw_entry.student_offers))
  return model.raw_entry?.addable === true && hasCallPrice(model.raw_entry.credits_per_call)
}

export function canApplyForModel(model: StudentModelCandidate) {
  return Boolean(model.school_model_id && currentCatalogModel(model))
}

function isRate(rate: unknown): rate is string {
  return typeof rate === 'string' && /^\d+(\.\d+)?$/.test(rate)
}

export function schoolReferenceRates(quote: BeichenStudentQuote, band: Band) {
  const applicable = !band.not_applicable?.includes('cache_read')
  const fallback = applicable && quote.follow_fallback?.when_usage_includes.includes('cache_read')
    ? quote.follow_fallback.bands.find(item => item.min_input_tokens === band.min_input_tokens &&
      (!item.reasoning_effort || item.reasoning_effort === 'medium')) : undefined
  const cacheHit = band.rates.cache_read ?? fallback?.rates.cache_read
  return {
    input: formatPriceDetail(band.rates.input, '未提供'),
    output: formatPriceDetail(band.rates.output, '未提供'),
    cacheHit: applicable ? formatPriceDetail(cacheHit, '未提供') : '不适用',
    cacheHitFollowsUpstream: band.rates.cache_read == null && isRate(fallback?.rates.cache_read),
  }
}
