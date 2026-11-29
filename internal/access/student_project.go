package access

// StudentProjectScope joins project membership with its organization and
// the student's current account and identity.
const StudentProjectScope = `
FROM projects p
JOIN organizations o ON o.id=p.organization_id
JOIN project_members pm ON pm.project_id=p.id
JOIN users u ON u.id=pm.user_id
JOIN student_profiles sp ON sp.user_id=u.id`

const ActiveStudentProject = `
p.status='active' AND o.status='active' AND u.status='active' AND sp.status='active'`
