ALTER TABLE student_model_applications
  DROP CONSTRAINT student_model_applications_check,
  DROP CONSTRAINT student_model_applications_check1,
  ADD COLUMN reviewed_role text,
  ADD CONSTRAINT student_model_review_identity CHECK (
    reviewed_role IS NULL OR (reviewed_by IS NOT NULL AND reviewed_role IN ('mentor','teacher'))
  ),
  ADD CONSTRAINT student_model_same_account_review CHECK (
    reviewed_by IS DISTINCT FROM student_id
    OR (reviewed_role IS NOT DISTINCT FROM 'mentor' AND mentor_id=student_id)
  );

CREATE OR REPLACE FUNCTION enforce_student_model_dual_identity_scope() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  -- Recheck the final approval state. This covers the case where reviewed_by
  -- and reviewed_role are written first, qualifications are removed, and only
  -- status/reviewed_at are updated afterwards.
  IF NEW.status='approved' AND NEW.reviewed_by=NEW.student_id THEN
    NULL;
  ELSIF NEW.status='pending_mentor' AND NEW.mentor_id=NEW.student_id AND NEW.reviewed_by IS NULL THEN
    NULL;
  ELSE
    RETURN NEW;
  END IF;
  IF NOT EXISTS (
    SELECT 1
    FROM projects p
    JOIN organizations o ON o.id=p.organization_id
    JOIN project_members pm ON pm.project_id=p.id
    JOIN users u ON u.id=pm.user_id
    JOIN student_profiles sp ON sp.user_id=u.id
    WHERE p.id=NEW.project_id
      AND u.id=NEW.student_id
      AND p.status='active'
      AND o.status='active'
      AND u.status='active'
      AND sp.status='active'
  ) THEN
    RAISE EXCEPTION 'dual identity review requires active student project membership'
      USING ERRCODE='23514', CONSTRAINT='student_model_dual_identity_scope';
  END IF;
  IF NOT EXISTS (
    SELECT 1 FROM active_project_mentors
    WHERE project_id=NEW.project_id AND user_id=NEW.student_id
  ) THEN
    RAISE EXCEPTION 'dual identity review requires active project mentor assignment'
      USING ERRCODE='23514', CONSTRAINT='student_model_dual_identity_scope';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER student_model_dual_identity_scope
  BEFORE INSERT OR UPDATE OF project_id, student_id, mentor_id, reviewed_by, reviewed_role, status, reviewed_at
  ON student_model_applications
  FOR EACH ROW EXECUTE FUNCTION enforce_student_model_dual_identity_scope();

ALTER TABLE project_access_audits
  ADD COLUMN actor_role text CHECK (actor_role IN ('student','mentor','teacher'));
