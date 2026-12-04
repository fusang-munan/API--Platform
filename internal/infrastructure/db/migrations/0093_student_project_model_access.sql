ALTER TABLE api_keys ADD COLUMN review_mentor_id uuid REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE project_members ADD COLUMN teacher_quota_ceiling_milli bigint
  CHECK (teacher_quota_ceiling_milli BETWEEN 0 AND 1000000000000);
UPDATE project_members SET teacher_quota_ceiling_milli=monthly_credit_quota_milli
WHERE teacher_quota_assigned;
ALTER TABLE quota_adjustment_audits
  ADD COLUMN old_teacher_ceiling_milli bigint,
  ADD COLUMN new_teacher_ceiling_milli bigint;

CREATE TABLE student_model_applications (
  id uuid PRIMARY KEY,
  student_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
  model_id uuid NOT NULL REFERENCES models(id) ON DELETE RESTRICT,
  mentor_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  status text NOT NULL CHECK (status IN ('pending_mentor','approved','rejected','withdrawn')),
  request_note text,
  decision_note text,
  reviewed_by uuid REFERENCES users(id) ON DELETE RESTRICT,
  reviewed_at timestamptz,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  CHECK (student_id <> mentor_id),
  CHECK (reviewed_by IS NULL OR reviewed_by <> student_id),
  CHECK ((status IN ('approved','rejected')) = (reviewed_by IS NOT NULL AND reviewed_at IS NOT NULL))
);
CREATE UNIQUE INDEX student_model_applications_pending
  ON student_model_applications(student_id,project_id,model_id) WHERE status='pending_mentor';
CREATE INDEX student_model_applications_student ON student_model_applications(student_id,updated_at DESC,id DESC);
CREATE INDEX student_model_applications_mentor ON student_model_applications(mentor_id,updated_at DESC,id DESC);
CREATE INDEX student_model_applications_project ON student_model_applications(project_id,updated_at DESC,id DESC);

CREATE TABLE student_project_model_grants (
  id uuid PRIMARY KEY,
  student_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
  model_id uuid NOT NULL REFERENCES models(id) ON DELETE RESTRICT,
  granted_at timestamptz NOT NULL,
  revoked_at timestamptz,
  UNIQUE(student_id,project_id,model_id)
);

CREATE VIEW active_student_project_model_grants AS
SELECT g.id,g.student_id,g.project_id,g.model_id
FROM student_project_model_grants g
JOIN projects p ON p.id=g.project_id AND p.status='active'
JOIN organizations o ON o.id=p.organization_id AND o.status='active'
JOIN project_members pm ON pm.project_id=g.project_id AND pm.user_id=g.student_id
JOIN users u ON u.id=g.student_id AND u.status='active'
JOIN student_profiles sp ON sp.user_id=g.student_id AND sp.status='active'
JOIN models m ON m.id=g.model_id AND m.status='active' AND m.credit_multiplier_milli>0
WHERE g.revoked_at IS NULL;

CREATE TABLE project_access_audits (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
  student_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  actor_user_id uuid REFERENCES users(id) ON DELETE RESTRICT,
  model_id uuid REFERENCES models(id) ON DELETE RESTRICT,
  subject_type text NOT NULL CHECK (subject_type IN ('api_key','model_application','model_grant')),
  subject_id uuid,
  action text NOT NULL,
  from_status text,
  to_status text,
  previous_mentor_id uuid REFERENCES users(id) ON DELETE RESTRICT,
  mentor_id uuid REFERENCES users(id) ON DELETE RESTRICT,
  reason text,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX project_access_audits_project ON project_access_audits(project_id,id);

CREATE TABLE legacy_key_model_migration (
  legacy_link_id uuid PRIMARY KEY REFERENCES api_key_models(id) ON DELETE RESTRICT,
  api_key_id uuid NOT NULL,
  student_id uuid NOT NULL,
  project_id uuid NOT NULL,
  model_id uuid NOT NULL,
  disposition text NOT NULL CHECK (disposition IN (
    'backfilled','multiple_live_keys','inactive_key','ineligible_project_student','inactive_model'
  )),
  recorded_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX legacy_key_model_migration_project ON legacy_key_model_migration(project_id,legacy_link_id);

-- Freeze the legacy set before classifying it. A repeated set or an inactive
-- secondary Key must never gain access through a union of old permissions.
LOCK TABLE api_key_models IN SHARE ROW EXCLUSIVE MODE;
WITH key_counts AS (
  SELECT owner_user_id,project_id,count(*) AS live_count
  FROM api_keys WHERE status IN ('pending_mentor','pending_teacher','approved','active','inactive')
  GROUP BY owner_user_id,project_id
)
INSERT INTO legacy_key_model_migration(legacy_link_id,api_key_id,student_id,project_id,model_id,disposition)
SELECT l.id,k.id,k.owner_user_id,k.project_id,l.model_id,
  CASE
    WHEN counts.live_count>1 THEN 'multiple_live_keys'
    WHEN k.status<>'active' OR k.key_hash IS NULL THEN 'inactive_key'
    WHEN p.status<>'active' OR o.status<>'active' OR u.status<>'active'
      OR sp.status IS DISTINCT FROM 'active' OR pm.user_id IS NULL OR om.user_id IS NULL
      THEN 'ineligible_project_student'
    WHEN m.status<>'active' OR COALESCE(m.credit_multiplier_milli,0)<=0 THEN 'inactive_model'
    ELSE 'backfilled'
  END
FROM api_key_models l
JOIN api_keys k ON k.id=l.api_key_id
JOIN projects p ON p.id=k.project_id
JOIN organizations o ON o.id=p.organization_id
JOIN users u ON u.id=k.owner_user_id
JOIN models m ON m.id=l.model_id
LEFT JOIN key_counts counts ON counts.owner_user_id=k.owner_user_id AND counts.project_id=k.project_id
LEFT JOIN student_profiles sp ON sp.user_id=u.id
LEFT JOIN project_members pm ON pm.project_id=k.project_id AND pm.user_id=u.id
LEFT JOIN organization_members om ON om.organization_id=p.organization_id AND om.user_id=u.id;

INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at)
SELECT legacy_link_id,student_id,project_id,model_id,recorded_at
FROM legacy_key_model_migration WHERE disposition='backfilled';

INSERT INTO project_access_audits(project_id,student_id,model_id,subject_type,subject_id,action,to_status,reason,created_at)
SELECT project_id,student_id,model_id,'model_grant',legacy_link_id,'legacy_backfilled','active',
  'single_active_key',recorded_at
FROM legacy_key_model_migration WHERE disposition='backfilled';

CREATE FUNCTION reject_legacy_key_model_write() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'api_key_models is read-only after project model authorization cutover'
    USING ERRCODE='55000';
END;
$$;
CREATE TRIGGER api_key_models_read_only
  BEFORE INSERT OR UPDATE OR DELETE ON api_key_models
  FOR EACH ROW EXECUTE FUNCTION reject_legacy_key_model_write();
CREATE TRIGGER api_key_models_no_truncate
  BEFORE TRUNCATE ON api_key_models
  FOR EACH STATEMENT EXECUTE FUNCTION reject_legacy_key_model_write();
