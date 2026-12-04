<script setup lang="ts">
import { computed } from 'vue'
import type { BeichenCredentialSummary, BeichenWebsiteKey, BeichenWebsiteKeyInventory } from '../../api/types'

const props = defineProps<{
  inventory?: BeichenWebsiteKeyInventory
  credentials?: BeichenCredentialSummary[] | null
  needsRefresh: boolean
  hint: string
  busy: boolean
  refreshing: boolean
  readFailed: boolean
  refreshError: string
}>()
const emit = defineEmits<{ refresh: []; retry: [] }>()

const states: Record<BeichenWebsiteKey['status'], string> = {
  active: '已启用',
  inactive: '已停用',
  disabled: '已停用',
  expired: 'Key 已过期',
  quota_exhausted: '额度用尽',
  unknown: '待核实',
}
const matchIssueLabels: Record<string, string> = {
  insufficient_key_evidence: '凭据证据不足',
  multiple_school_credentials: '多个校内凭据匹配同一把官网 Key',
  tied_website_candidates: '存在多个同等可信的官网 Key',
}
const matchIssues = computed(() => Object.entries(props.inventory?.match_issues ?? {})
  .filter(([, count]) => count > 0)
  .map(([code, count]) => ({ code, label: matchIssueLabels[code] ?? '匹配待核实', count })))
const dateTime = new Intl.DateTimeFormat('zh-CN', {
  dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Shanghai',
})

function membership(key: BeichenWebsiteKey) {
  if (key.match_status === 'ambiguous') return '匹配不唯一'
  if (key.match_status === 'unmatched') {
    return key.status === 'active' ? '未匹配校内 Key（官网仍启用）' : '未匹配校内 Key'
  }
  return props.credentials?.find(credential => credential.credential_id === key.credential_id)?.label ?? '已匹配'
}
</script>

<template>
  <section class="website-keys" aria-label="官网 Key 清单" :aria-busy="refreshing">
    <div class="beichen-section-head">
      <strong v-if="needsRefresh" class="key-warning">官网 Key 清单待刷新</strong>
      <button type="button" class="button secondary" :disabled="busy" @click="emit('refresh')">
        {{ refreshing ? '刷新中…' : '刷新官网 Key' }}
      </button>
    </div>
    <p v-if="readFailed" class="error" role="alert">
      读取学校已保存的官网 Key 清单失败。
      <button type="button" class="button ghost" :disabled="busy" @click="emit('retry')">重新读取</button>
    </p>
    <p v-if="!readFailed" class="beichen-note" role="status">{{ hint }}</p>
    <slot />
    <p v-if="refreshError" class="error" role="alert">{{ refreshError }}</p>
    <p v-if="inventory?.last_seen" class="beichen-note">
      最近成功读取 {{ dateTime.format(new Date(inventory.last_seen)) }}（北京时间）
    </p>
    <p v-if="inventory?.last_error" class="beichen-note">{{ inventory.last_error }}</p>
    <p v-if="inventory?.failed_page" class="beichen-note">失败页码 · 第 {{ inventory.failed_page }} 页</p>
    <ul v-if="matchIssues.length" aria-label="官网 Key 匹配问题">
      <li v-for="issue in matchIssues" :key="issue.code">{{ issue.label }} · {{ issue.count }} 项</li>
    </ul>
    <p v-if="inventory?.status === 'current' && inventory.keys.length === 0" class="muted">
      此北辰账号的 API 密钥列表为空。
    </p>
    <div v-if="inventory?.keys.length" class="key-table" tabindex="0" role="region" aria-label="官网 Key 清单表">
      <table aria-label="北辰官网 Key 与学校渠道">
        <thead>
          <tr><th scope="col">Key</th><th scope="col">分组</th><th scope="col">分组倍率</th><th scope="col">官网状态</th><th scope="col">学校渠道</th></tr>
        </thead>
        <tbody>
          <tr v-for="key in inventory.keys" :key="key.id">
            <th scope="row">
              {{ key.name || `Key #${key.id}` }}
              <span v-if="key.key_prefix" class="muted"> {{ key.key_prefix }}…</span>
            </th>
            <td>{{ key.group_name ?? (key.group_id == null ? '待核实' : `#${key.group_id}`) }}</td>
            <td>{{ key.rate == null ? '待核实' : `${key.rate}x` }}</td>
            <td>{{ states[key.status] }}</td>
            <td>{{ membership(key) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

<style scoped>
.website-keys { min-width: 0; }
.website-keys .beichen-section-head { gap: 8px; flex-wrap: wrap; }
.key-warning { font-size: 13px; }
.key-table { min-width: 0; overflow-x: auto; margin-top: 12px; }
table { width: 100%; min-width: 34rem; border-collapse: collapse; text-align: left; }
th, td { padding: 8px; border-bottom: 1px solid var(--line); overflow-wrap: anywhere; }
</style>
