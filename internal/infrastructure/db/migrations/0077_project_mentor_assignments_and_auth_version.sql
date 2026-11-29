ALTER TABLE users ADD COLUMN auth_version bigint NOT NULL DEFAULT 0 CHECK (auth_version >= 0);

CREATE TABLE project_mentor_assignments (
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (project_id, user_id)
);
CREATE INDEX project_mentor_assignments_user_id ON project_mentor_assignments(user_id);

-- An approved application must belong to the current membership. A later
-- student enrollment must not revive an assignment removed in the old system.
-- Direct assignments had no audit row. The old writers created membership
-- either for a mentor or while approving a student's Key. Use the timing of
-- recorded Key approvals to preserve direct assignments that preceded a Key.
INSERT INTO project_mentor_assignments (project_id,user_id,created_at)
SELECT pm.project_id,pm.user_id,pm.created_at
FROM project_members pm
JOIN mentor_profiles mp ON mp.user_id=pm.user_id
JOIN projects p ON p.id=pm.project_id
JOIN organization_members om ON om.organization_id=p.organization_id AND om.user_id=pm.user_id
WHERE EXISTS (
  SELECT 1 FROM mentor_project_applications a
  WHERE a.project_id=pm.project_id AND a.mentor_id=pm.user_id
    AND a.status='approved' AND a.reviewed_at>=pm.created_at
) OR (
  pm.created_at>=mp.created_at
  AND (
    (pm.monthly_credit_quota_milli=0 AND NOT pm.teacher_quota_assigned
      AND NOT EXISTS (
        SELECT 1 FROM project_member_month_credit_buckets b
        WHERE b.project_id=pm.project_id AND b.user_id=pm.user_id
      ))
    OR EXISTS (
      SELECT 1 FROM api_keys k JOIN api_key_audits a ON a.api_key_id=k.id
      WHERE k.project_id=pm.project_id AND k.owner_user_id=pm.user_id
        AND a.action IN ('mentor_approved','teacher_approved') AND a.created_at>pm.created_at
    )
  )
  AND NOT EXISTS (
    SELECT 1
    FROM api_keys k
    LEFT JOIN api_key_audits a ON a.api_key_id=k.id AND a.action IN ('mentor_approved','teacher_approved')
    WHERE k.project_id=pm.project_id AND k.owner_user_id=pm.user_id
      AND (a.created_at<=pm.created_at OR (a.id IS NULL AND (
        k.status IN ('approved','active','inactive','revoked') OR k.claimed_at IS NOT NULL
      )))
  )
);

CREATE VIEW active_project_mentors AS
SELECT a.project_id,a.user_id,a.created_at
FROM project_mentor_assignments a
JOIN projects p ON p.id=a.project_id
JOIN organization_members om ON om.organization_id=p.organization_id AND om.user_id=a.user_id
JOIN mentor_profiles mp ON mp.user_id=a.user_id AND mp.status='active'
JOIN users u ON u.id=a.user_id AND u.status='active' AND u.role IN ('student','mentor');
