<script setup lang="ts">
import { CircleAlert, CircleCheck, CircleDashed, CircleOff } from 'lucide-vue-next'
import { computed } from 'vue'
import { statusLabel } from '../utils/format'

const props = defineProps<{ status: string; label?: string }>()
const icon = computed(() => {
  if (['active', 'approved', 'ready'].includes(props.status)) return CircleCheck
  if (['rejected', 'inactive', 'withdrawn'].includes(props.status)) return CircleOff
  if (['pending_mentor', 'pending_teacher', 'pending', 'pending_configuration', 'pending_review'].includes(props.status)) return CircleDashed
  return CircleAlert
})
</script>
<template><span class="status-badge" :class="status"><component :is="icon" :size="13"/>{{label ?? statusLabel(status)}}</span></template>
