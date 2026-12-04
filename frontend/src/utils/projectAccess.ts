import { APIError } from '../api/client'
import type { KeyReview, ModelReview, ProjectMemberUsage, ProjectMonthlyBalance } from '../api/types'
import { formatCredits } from './credits'
import { calculateCredits } from './format'

export type AccessReview = KeyReview | ModelReview
export const selfReviewReason = '不能审核自己的申请或管理自己的授权'
export const selfQuotaReason = '不能调整自己的项目额度'

export function applicantId(row: AccessReview) {
  return row.type === 'model' ? row.student_id : row.applicant?.id
}

export function applicantName(row: AccessReview) {
  return row.type === 'model' ? row.student_name : row.applicant?.name
}

export function reviewName(row: AccessReview) {
  return row.type === 'model' ? row.display_name || row.model_id : row.name
}

export function isPendingReview(row: AccessReview) {
  return row.status === 'pending_mentor' || row.status === 'pending_teacher'
}

export function reviewStatus(row: AccessReview) {
  return row.type === 'key' && row.progress.current === 'withdrawn' ? 'withdrawn' : row.status
}

export function modelReviewReason(row: ModelReview) {
  switch (row.approval_blocked_reason) {
    case 'PROJECT_INACTIVE': return '项目或所属组织已停用。'
    case 'STUDENT_PROJECT_ACCESS_INACTIVE': return '学生当前没有有效的项目成员资格。'
    case 'MODEL_NOT_READY': return '校内模型尚未发布或已停用。'
    default: return row.approval_blocked_reason ?? ''
  }
}

export function accessError(error: unknown) {
  if (!(error instanceof APIError)) return '请求失败，请稍后重试。'
  if (error.code === 'PROJECT_QUOTA_ALLOCATION_EXCEEDED') return error.message
  if ([403, 404, 409].includes(error.status) && /[\u3400-\u9fff]/.test(error.serverMessage)) {
    return error.serverMessage
  }
  return error.message
}

export function parseQuota(value: string) {
  const trimmed = value.trim()
  return /^\d+(?:\.\d{1,3})?$/.test(trimmed) ? trimmed.replace(/^0+(?=\d)/, '') : null
}

export function greaterCredits(left: string, right: string) {
  return calculateCredits(left, right, 'subtract') !== '0.000'
}

export function roundUpQuota(value: string) {
  const [whole, fraction = ''] = value.split('.')
  const milli = BigInt(whole + fraction.slice(0, 3).padEnd(3, '0')) + (/[1-9]/.test(fraction.slice(3)) ? 1n : 0n)
  const digits = milli.toString().padStart(4, '0')
  return `${digits.slice(0, -3)}.${digits.slice(-3)}`
}

export function memberQuotaMinimum(member?: ProjectMemberUsage) {
  return roundUpQuota(calculateCredits(member?.credits ?? '0', member?.pending ?? '0', 'add'))
}

export function memberCommitment(quota: string, minimum: string) {
  return greaterCredits(minimum, quota) ? minimum : quota
}

export function projectAllocationIssue(target: string, allocated: string, minimum: string, available: string) {
  if (greaterCredits(minimum, target)) {
    return `额度须覆盖已扣、在途及待核预留，至少需 ${formatCredits(minimum)} 积分。`
  }
  if (greaterCredits(calculateCredits(target, memberCommitment(allocated, minimum), 'subtract'), available)) {
    return `增加的额度超过项目可再分配的 ${formatCredits(available)} 积分。`
  }
  return ''
}

export function mentorQuotaIssue(value: string, balance: ProjectMonthlyBalance, member?: ProjectMemberUsage) {
  const target = parseQuota(value)
  if (target === null) return '请输入非负积分，最多三位小数。'
  const ceiling = member?.teacher_quota_ceiling
  if (ceiling != null && greaterCredits(target, ceiling)) return `教师设定的上限为 ${formatCredits(ceiling)} 积分。`
  if (greaterCredits(target, balance.quota)) return `项目月预算为 ${formatCredits(balance.quota)} 积分。`
  return projectAllocationIssue(target, member?.quota ?? '0', memberQuotaMinimum(member), balance.available)
}
