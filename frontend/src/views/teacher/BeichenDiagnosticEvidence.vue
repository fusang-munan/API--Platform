<script setup lang="ts">
import type { DiagnosticIssue } from '../../utils/beichenDiagnostics'

defineProps<{ issue: DiagnosticIssue; formatTime: (value: string) => string; showStatus?: boolean }>()
defineEmits<{ showModel: [key: string] }>()
</script>

<template>
  <div class="diagnostic-evidence">
    <strong>{{ issue.title }}</strong><small v-if="issue.keyLabel"> · {{ issue.keyLabel }}</small>
    <small v-if="showStatus && issue.automatic"> · 后台自动处理中</small>
    <p v-if="issue.channels?.size" class="beichen-note">影响渠道 {{ [...issue.channels].join('、') }}</p>
    <p v-if="issue.notes?.length === 1" class="beichen-note">{{ issue.notes[0] }}</p>
    <ul v-else-if="issue.notes?.length" class="beichen-note">
      <li v-for="note in issue.notes" :key="note">{{ note }}</li>
    </ul>
    <ul v-if="issue.observations?.length" class="beichen-note">
      <li v-for="observation in issue.observations" :key="observation.id">
        <span>{{ observation.note }}</span>
        <time v-if="observation.time" class="row-note" :datetime="observation.time.at">
          {{ observation.time.label }} {{ formatTime(observation.time.at) }}（北京时间）
        </time>
        <small v-else class="row-note">检查时间待核实</small>
      </li>
    </ul>
    <small v-if="issue.time" class="row-note">{{ issue.time.label }} {{ formatTime(issue.time.at) }}（北京时间）</small>
    <button v-if="issue.modelKey" type="button" class="button ghost" @click="$emit('showModel', issue.modelKey)">查看型号详情</button>
  </div>
</template>

<style scoped>
.diagnostic-evidence { min-width: 0; font-size: 13px; }
.diagnostic-evidence .row-note { display: block; margin-top: 2px; color: var(--ink-soft); }
.diagnostic-evidence ul { padding-inline-start: 18px; }
.diagnostic-evidence button { display: block; }
</style>
