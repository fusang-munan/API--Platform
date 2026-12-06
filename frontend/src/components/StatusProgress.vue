<script setup lang="ts">
import { computed } from 'vue'
import { Check } from 'lucide-vue-next'
import type { ProgressCurrent, ProgressStep } from '../api/types'
const props = defineProps<{ current: ProgressCurrent; completed: ProgressStep[] }>()
const showsTeacherReview = computed(() =>
  ['teacher_review', 'rejected_teacher'].includes(props.current) || props.completed.includes('teacher_review'),
)
const steps = computed<Array<{ key: ProgressStep; label: string }>>(() => [
  { key: 'submitted', label: '已提交' },
  showsTeacherReview.value ? { key: 'teacher_review', label: '导师审核' } : { key: 'mentor_review', label: '项目导师审核' },
  { key: 'claimed', label: '领取生效' },
])
const currentMap: Record<ProgressCurrent, ProgressStep> = {
  mentor_review: 'mentor_review', teacher_review: 'teacher_review', rejected_teacher: 'teacher_review',
  claim: 'claimed', active: 'claimed', rejected: 'mentor_review', inactive: 'claimed', withdrawn: 'mentor_review',
}
const isDone = (key: ProgressStep) => props.completed.includes(key)
const isCurrent = (key: ProgressStep) => currentMap[props.current] === key && !isDone(key)
</script>
<template>
  <ol class="status-progress" aria-label="密钥申请进度">
    <li v-for="step in steps" :key="step.key" :aria-current="currentMap[current] === step.key ? 'step' : undefined"
      :class="{ done: isDone(step.key), current: isCurrent(step.key), terminal: ['rejected', 'rejected_teacher', 'inactive', 'withdrawn'].includes(current) && isCurrent(step.key) }">
      <span class="progress-dot" aria-hidden="true"><Check v-if="isDone(step.key)" :size="13" /><i v-else /></span>
      <small>{{ step.label }}</small>
      <span v-if="isDone(step.key)" class="sr-only">已完成</span>
    </li>
  </ol>
</template>

<style scoped>
.status-progress li.terminal,
.status-progress li.terminal.current { color: #b53b55; }
.status-progress li.terminal .progress-dot,
.status-progress li.terminal.current .progress-dot { background: #c13d58; box-shadow: 0 0 0 4px rgba(193, 61, 88, .13); }
.status-progress li.terminal small { font-weight: 700; }
</style>
