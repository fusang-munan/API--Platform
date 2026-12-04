import type { StudentAllowedProject, StudentApplicationProject, StudentKey } from '../api/student'
import type { Model, Organization } from '../api/types'

export function studentProjectLabel(project: StudentAllowedProject, organizations: Organization[]) {
  const organization = organizations.find(item => item.id === project.organization_id)
  return `${project.name} · ${organization?.name ?? `组织编号 ${project.organization_id}`}`
}

export function studentProjectBlockNote(project: StudentApplicationProject) {
  if (project.apply_blocked_reason === 'PROJECT_INACTIVE' || project.status !== 'active') return '项目已停用'
  if (project.apply_blocked_reason === 'PROJECT_HAS_NO_MENTOR' || project.has_mentor === false) return '暂无有效导师'
  if (project.can_apply !== true || !project.has_mentor || !project.mentors?.length) return '申请信息未确认'
  return ''
}

export function usableStudentProtocols(model: Model): string[] {
  if (model.status !== 'active' || !model.route_ready) return []
  if (!model.student_offers) return model.available_protocols ?? []
  if (model.student_offers.status !== 'stable' || model.student_offers.model_id !== model.model_id) return []
  return (model.student_offers.quotes ?? []).filter(quote => quote.price_status === 'quoted').map(quote => quote.protocol)
}

export function usableStudentKeyModels(key: Pick<StudentKey, 'status' | 'access_active' | 'models'>) {
  if (key.status !== 'active' || key.access_active !== true) return []
  return (key.models ?? []).filter(model => usableStudentProtocols(model).length)
}
