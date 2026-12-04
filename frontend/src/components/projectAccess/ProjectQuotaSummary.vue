<script setup lang="ts">
import type { ProjectMonthlyBalance } from '../../api/types'
import { formatCredits } from '../../utils/credits'

defineProps<{ balance: ProjectMonthlyBalance; showSpendable?: boolean }>()
</script>

<template>
  <dl class="project-quota-summary" :aria-label="`${balance.month} 项目额度汇总（积分）`">
    <div><dt>项目月预算</dt><dd>{{ formatCredits(balance.quota) }}</dd></div>
    <div><dt>已分配</dt><dd>{{ formatCredits(balance.allocated) }}</dd></div>
    <div><dt>可再分配</dt><dd>{{ formatCredits(balance.available) }}</dd></div>
    <div><dt>已扣</dt><dd>{{ formatCredits(balance.charged, 12) }}</dd></div>
    <div><dt>在途预留</dt><dd>{{ formatCredits(balance.in_flight_credits, 12) }}</dd></div>
    <div>
      <dt>待核承诺</dt>
      <dd>{{ formatCredits(balance.pending_review_credits, 12) }}<small v-if="balance.pending_review_calls"> · {{ balance.pending_review_calls }} 笔</small></dd>
    </div>
    <div v-if="showSpendable"><dt>项目可用</dt><dd>{{ formatCredits(balance.spendable, 12) }}</dd></div>
  </dl>
</template>

<style scoped>
.project-quota-summary {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px 16px;
  padding-block: 12px;
  margin-block: 12px;
  border-block: 1px solid var(--line);
}
.project-quota-summary dt { color: var(--ink-soft); font-size: 12px; }
.project-quota-summary dd {
  margin: 4px 0 0;
  font-size: 16px;
  font-weight: 650;
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}
.project-quota-summary small { color: var(--ink-soft); font-size: 12px; font-weight: 500; }
@media (max-width: 560px) {
  .project-quota-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
