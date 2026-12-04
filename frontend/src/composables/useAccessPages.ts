import { onBeforeUnmount, ref, shallowRef } from 'vue'
import { accessPageSize } from '../api/projectAccess'
import { accessError } from '../utils/projectAccess'

export function useAccessPages<T extends { id: string }>(read: (before: string) => Promise<T[]>, paged = () => true) {
  const rows = shallowRef<T[]>([])
  const cursor = ref('')
  const loading = ref(false)
  const error = ref('')
  let revision = 0

  async function load(reset = true) {
    if (!reset && (loading.value || !cursor.value)) return
    const request = ++revision
    if (reset) {
      rows.value = []
      cursor.value = ''
    }
    error.value = ''
    loading.value = true
    try {
      const page = await read(cursor.value)
      if (request !== revision) return
      const oldIds = new Set(rows.value.map(row => row.id))
      rows.value = [...rows.value, ...page.filter(row => !oldIds.has(row.id))]
      cursor.value = paged() && page.length === accessPageSize ? page.at(-1)?.id ?? '' : ''
    } catch (issue) {
      if (request === revision) error.value = accessError(issue)
    } finally {
      if (request === revision) loading.value = false
    }
  }

  onBeforeUnmount(() => { revision += 1 })
  return { rows, cursor, loading, error, load }
}
