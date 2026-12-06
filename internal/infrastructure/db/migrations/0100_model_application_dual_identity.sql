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

ALTER TABLE project_access_audits
  ADD COLUMN actor_role text CHECK (actor_role IN ('student','mentor','teacher'));
