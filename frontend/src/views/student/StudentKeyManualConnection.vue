<script setup lang="ts">
import { computed } from 'vue'
import type { Model } from '../../api/types'
import { usableStudentProtocols } from '../../utils/studentModels'

const props = defineProps<{ models: Model[]; modelsKnown: boolean }>()
const origin = new URL(import.meta.env.VITE_API_BASE_URL || '/', window.location.origin).origin
const instructions = [
  { protocol: 'openai_compatible', title: 'OpenAI Chat', path: '/v1/chat/completions', suffix: '/chat/completions' },
  { protocol: 'anthropic', title: 'Anthropic', path: '/v1/messages', suffix: '/messages' },
]
const columns = computed(() => instructions.map(item => ({
  ...item,
  models: props.models.filter(model => usableStudentProtocols(model).includes(item.protocol)),
})))
</script>

<template>
  <div class="manual-connection" aria-label="手工连接">
    <section v-for="column in columns" :key="column.protocol" :aria-label="column.title">
      <h3>{{ column.title }}</h3>
      <dl>
        <div><dt>完整请求地址</dt><dd><code>{{ origin + column.path }}</code></dd></div>
        <div>
          <dt>基础地址（Base URL）</dt>
          <dd>客户端追加 <code>{{ column.suffix }}</code> 时，填 <code>{{ origin }}/v1</code>。</dd>
          <dd>客户端追加 <code>{{ column.path }}</code> 时，填 <code>{{ origin }}</code>。</dd>
        </div>
        <div>
          <dt>认证请求头</dt>
          <dd v-if="column.protocol === 'anthropic'"><code>x-api-key: &lt;你的 Key&gt;</code>，也可使用下面的 Bearer 方式。</dd>
          <dd><code>Authorization: Bearer &lt;你的 Key&gt;</code></dd>
          <dd v-if="column.protocol === 'anthropic'"><code>anthropic-version: 2023-06-01</code></dd>
        </div>
        <div>
          <dt>模型 ID（model）</dt>
          <dd v-if="column.models.length">
            <ul><li v-for="model in column.models" :key="model.model_id"><code>{{ model.model_id }}</code></li></ul>
          </dd>
          <dd v-else class="muted">{{ modelsKnown ? '这把密钥当前没有此协议的可用模型。' : '此协议的可用模型尚未读取。' }}</dd>
        </div>
      </dl>
    </section>
  </div>
</template>

<style scoped>
.manual-connection { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 1rem; margin-top: 1rem; }
.manual-connection section { min-width: 0; padding-top: .75rem; border-top: 1px solid var(--line); overflow-wrap: anywhere; }
.manual-connection h3 { margin: 0 0 .625rem; font-size: 1rem; }
.manual-connection dl, .manual-connection dd, .manual-connection ul { margin: 0; }
.manual-connection dl { display: block; }
.manual-connection dl > div + div { margin-top: .75rem; }
.manual-connection dt { margin-bottom: .25rem; color: var(--ink); font-weight: 650; }
.manual-connection ul { padding-left: 1.125rem; }
@media (max-width: 600px) {
  .manual-connection { grid-template-columns: minmax(0, 1fr); }
}
</style>
