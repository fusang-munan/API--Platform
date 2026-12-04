export const accessPageSize = 50

export function accessPageQuery(before = '') {
  return new URLSearchParams({ limit: String(accessPageSize), ...(before ? { before } : {}) })
}

export type ReviewReassignment = { mentor_id: string; comment: string }
