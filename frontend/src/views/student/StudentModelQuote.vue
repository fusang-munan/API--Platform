<script setup lang="ts">
import { computed } from 'vue'
import type { BeichenStudentOffers } from '../../api/types'
import { bindingAdapterMeta } from '../../utils/bindingAdapters'

const props = defineProps<{ modelId: string; offers?: BeichenStudentOffers }>()
type Quote = BeichenStudentOffers['quotes'][number]
type Band = Quote['bands'][number]
type Rate = keyof Band['rates']

const rateLabels: Record<Rate, string> = {
  input: '输入',
  output: '输出',
  cache_read: '缓存读取',
  cache_write: '缓存写入',
  cache_write_5m: '缓存写入（5 分钟）',
  cache_write_1h: '缓存写入（1 小时）',
  cache_write_12h: '缓存写入（12 小时）',
}
const rateFields = Object.keys(rateLabels) as Rate[]
const effortLabels: Record<string, string> = {
  none: '关闭', minimal: '最低', low: '低', medium: '中', high: '高', xhigh: '极高', max: '最高',
}
const offers = computed(() => props.offers?.model_id === props.modelId && props.offers.scope === 'school_reference'
  ? props.offers : undefined)
const quotes = computed(() => (offers.value?.quotes ?? []).filter(quote =>
  quote.unit === 'credits_per_million_tokens' && quote.bands?.length,
))
const featured = computed(() => quotes.value.find(quote => quote.protocol === offers.value?.recommended_protocol)
  ?? quotes.value[0])
const featuredBand = computed(() => featured.value?.bands[0])

function bandLabel(band: Band) {
  const min = band.min_input_tokens
  const max = band.max_input_tokens
  const range = max == null ? (min > 0 ? `输入至少 ${min} Token` : '') :
    min > 0 ? `输入 ${min} 至不足 ${max} Token` : `输入少于 ${max} Token`
  const effort = band.reasoning_effort
  return [range, effort ? `推理强度 ${effortLabels[effort] ?? effort}` : ''].filter(Boolean).join(' · ')
}

function rateText(band: Band, field: Rate) {
  if (band.not_applicable?.includes(field)) return '不适用'
  const rate = band.rates?.[field]
  return typeof rate === 'string' && /^\d+(\.\d+)?$/.test(rate) ? rate : '未提供'
}

function quoteBands(quote: Quote) {
  const bands = quote.bands.map(band => ({ band, alternative: false }))
  return bands.concat((quote.follow_fallback?.bands ?? []).map(band => ({ band, alternative: true })))
}
</script>

<template>
  <section class="model-quote" aria-label="积分报价">
    <template v-if="featured && featuredBand">
      <p class="muted quote-caption">学校参考价 · {{ bindingAdapterMeta(featured.protocol).label }} · 积分 / 百万 Token</p>
      <p v-if="bandLabel(featuredBand)" class="muted">{{ bandLabel(featuredBand) }}</p>
      <dl class="featured-rates">
        <div><dt>输入</dt><dd>{{ rateText(featuredBand, 'input') }}</dd></div>
        <div><dt>输出</dt><dd>{{ rateText(featuredBand, 'output') }}</dd></div>
      </dl>
      <details>
        <summary>报价与计费明细</summary>
        <p class="muted">按调用时适用的协议、报价档位与实际用量扣分，以个人用量记录为准。</p>
        <section v-for="quote in quotes" :key="quote.protocol" class="quote-protocol">
          <h4>{{ bindingAdapterMeta(quote.protocol).label }}</h4>
          <div v-for="({ band, alternative }, index) in quoteBands(quote)" :key="index" class="quote-band">
            <p v-if="alternative" class="muted">
              使用{{ quote.follow_fallback?.when_usage_includes.map(field => rateLabels[field]).join('、') }}中的任一项时，整笔调用按此档计费。
            </p>
            <p v-if="bandLabel(band)" class="muted">{{ bandLabel(band) }}</p>
            <dl>
              <div v-for="field in rateFields.filter(field => !band.not_applicable?.includes(field))" :key="field">
                <dt>{{ rateLabels[field] }}</dt><dd>{{ rateText(band, field) }}</dd>
              </div>
            </dl>
          </div>
        </section>
      </details>
    </template>
    <p v-else class="muted">{{ offers && !offers.quotes?.length ? '暂无积分报价' : '未提供积分报价' }}</p>
  </section>
</template>

<style scoped>
.model-quote p, .model-quote dl { margin: 0; }
.quote-caption { font-size: .875rem; }
.featured-rates { display: flex; flex-wrap: wrap; gap: .25rem 1rem; }
.model-quote dl > div { display: flex; flex-wrap: wrap; column-gap: .5rem; align-items: baseline; }
.model-quote dt { color: var(--ink-soft); }
.model-quote dd { margin: 0; font-weight: 650; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.model-quote summary { width: fit-content; max-width: 100%; padding-block: .375rem; cursor: pointer; font-size: .875rem; }
.quote-protocol { margin-block: .625rem; }
.quote-protocol h4 { margin: 0 0 .25rem; }
.quote-band { padding-block: .375rem; border-top: 1px solid var(--line); }
.quote-band dl { display: flex; flex-wrap: wrap; gap: .125rem 1rem; }
</style>
