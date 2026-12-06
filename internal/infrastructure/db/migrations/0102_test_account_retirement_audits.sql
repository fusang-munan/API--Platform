CREATE TABLE test_account_retirement_audits (
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  retired_at timestamptz NOT NULL,
  retired_by name NOT NULL DEFAULT current_user,
  source text NOT NULL CHECK (source IN ('explicit', '0101')),
  previous_user_status text NOT NULL,
  previous_student_status text,
  previous_mentor_status text,
  auth_version_after bigint NOT NULL,
  forced boolean NOT NULL DEFAULT false,
  forced_orphan_projects uuid[] NOT NULL DEFAULT '{}',
  restored_at timestamptz,
  restored_by name,
  PRIMARY KEY (user_id, auth_version_after)
);

-- Both operator entry points use the same transaction, lock order and audit.
CREATE FUNCTION retire_test_account(target_id uuid, retirement_source text, force_retirement boolean)
RETURNS TABLE(changed_auth_version bigint, affected_projects uuid[])
LANGUAGE plpgsql AS $$
DECLARE
  old_user_status text;
  old_student_status text;
  old_mentor_status text;
  account_email text;
  account_name text;
  account_role text;
  bootstrap_mentor boolean;
  orphan_projects uuid[];
  retired_time timestamptz;
  new_version bigint;
BEGIN
  SELECT status, email::text, name, role INTO old_user_status, account_email, account_name, account_role FROM users
  WHERE id=target_id AND role IN ('student', 'mentor') FOR NO KEY UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'test account target must be an existing student or mentor';
  END IF;

  SELECT status INTO old_student_status FROM student_profiles WHERE user_id=target_id FOR NO KEY UPDATE;
  SELECT status, granted_by IS NULL AND granted_at IS NOT NULL INTO old_mentor_status, bootstrap_mentor
    FROM mentor_profiles WHERE user_id=target_id FOR NO KEY UPDATE;
  -- Recheck the optional selector after locking the profiles. A teacher may
  -- have granted a regular mentor profile while 0101 was waiting for the user.
  IF retirement_source='0101' AND (
    account_role<>'student' OR old_student_status IS NULL OR NOT (
      (account_email='student@megaflow' AND account_name='Test Student' AND old_mentor_status IS NULL)
      OR (account_email='mentor@megaflow' AND account_name='Test Mentor' AND bootstrap_mentor IS TRUE)
    )
  ) THEN
    RETURN;
  END IF;
  IF old_user_status='disabled'
      AND old_student_status IS DISTINCT FROM 'active'
      AND old_mentor_status IS DISTINCT FROM 'active' THEN
    RETURN;
  END IF;
  -- A partially retired mentor profile must not be treated as the current
  -- last mentor. Pure student accounts have no mentor profile and continue.
  IF old_mentor_status IS NOT NULL AND old_mentor_status <> 'active' THEN
    RETURN;
  END IF;

  -- Serialize with project mentor assignment changes before deciding whether
  -- this account is the last active mentor on an enabled project.
  PERFORM 1 FROM projects p
    JOIN project_mentor_assignments a ON a.project_id=p.id
    JOIN organizations o ON o.id=p.organization_id
    WHERE a.user_id=target_id AND p.status='active' AND o.status='active'
    ORDER BY p.id FOR NO KEY UPDATE OF p;
  SELECT COALESCE(array_agg(p.id ORDER BY p.id), '{}'::uuid[]) INTO orphan_projects
  FROM projects p
  JOIN project_mentor_assignments a ON a.project_id=p.id
  JOIN organizations o ON o.id=p.organization_id
  WHERE a.user_id=target_id AND p.status='active' AND o.status='active'
    AND NOT EXISTS (
      SELECT 1 FROM active_project_mentors am
      WHERE am.project_id=p.id AND am.user_id<>target_id
    );
  IF cardinality(orphan_projects)>0 AND NOT force_retirement THEN
    RAISE EXCEPTION 'retirement would leave active projects without a mentor; assign a replacement or use --force';
  END IF;

  retired_time := clock_timestamp();
  UPDATE users SET status='disabled', auth_version=auth_version+1, updated_at=retired_time
    WHERE id=target_id RETURNING auth_version INTO new_version;
  UPDATE student_profiles SET status='disabled', updated_at=retired_time WHERE user_id=target_id AND status='active';
  UPDATE mentor_profiles SET status='disabled', updated_at=retired_time WHERE user_id=target_id AND status='active';
  INSERT INTO test_account_retirement_audits(
    user_id, retired_at, source, previous_user_status, previous_student_status, previous_mentor_status,
    auth_version_after, forced, forced_orphan_projects
  ) VALUES (
    target_id, retired_time, retirement_source, old_user_status, old_student_status, old_mentor_status,
    new_version, cardinality(orphan_projects)>0, orphan_projects
  );
  changed_auth_version := new_version;
  affected_projects := orphan_projects;
  RETURN NEXT;
END;
$$;

CREATE FUNCTION restore_test_account_retirement(target_id uuid, retired_version bigint) RETURNS boolean
LANGUAGE plpgsql AS $$
DECLARE
  saved test_account_retirement_audits%ROWTYPE;
  unchanged boolean;
  current_status text;
  last_update timestamptz;
  restore_time timestamptz;
BEGIN
  SELECT * INTO saved FROM test_account_retirement_audits
    WHERE user_id=target_id AND auth_version_after=retired_version FOR UPDATE;
  IF NOT FOUND OR saved.restored_at IS NOT NULL THEN
    RETURN false;
  END IF;

  SELECT status='disabled' AND auth_version=saved.auth_version_after AND updated_at=saved.retired_at
      AND role IN ('student', 'mentor')
    INTO unchanged FROM users WHERE id=saved.user_id FOR NO KEY UPDATE;
  IF unchanged IS DISTINCT FROM true THEN
    RAISE EXCEPTION 'account changed since retirement; review before restoring';
  END IF;

  SELECT status, updated_at INTO current_status, last_update
    FROM student_profiles WHERE user_id=saved.user_id FOR NO KEY UPDATE;
  IF current_status IS DISTINCT FROM (CASE WHEN saved.previous_student_status IS NOT NULL THEN 'disabled' END)
      OR (saved.previous_student_status='active' AND last_update IS DISTINCT FROM saved.retired_at) THEN
    RAISE EXCEPTION 'student profile changed since retirement; review before restoring';
  END IF;
  SELECT status, updated_at INTO current_status, last_update
    FROM mentor_profiles WHERE user_id=saved.user_id FOR NO KEY UPDATE;
  IF current_status IS DISTINCT FROM (CASE WHEN saved.previous_mentor_status IS NOT NULL THEN 'disabled' END)
      OR (saved.previous_mentor_status='active' AND last_update IS DISTINCT FROM saved.retired_at) THEN
    RAISE EXCEPTION 'mentor profile changed since retirement; review before restoring';
  END IF;

  restore_time := clock_timestamp();
  -- Keep all old access tokens, login challenges and refresh sessions invalid.
  UPDATE users SET status=saved.previous_user_status, auth_version=auth_version+1, updated_at=restore_time
    WHERE id=saved.user_id;
  IF saved.previous_student_status='active' THEN
    UPDATE student_profiles SET status='active', updated_at=restore_time WHERE user_id=saved.user_id;
  END IF;
  IF saved.previous_mentor_status='active' THEN
    UPDATE mentor_profiles SET status='active', updated_at=restore_time WHERE user_id=saved.user_id;
  END IF;
  UPDATE test_account_retirement_audits SET restored_at=restore_time, restored_by=current_user
    WHERE user_id=target_id AND auth_version_after=retired_version;
  RETURN true;
END;
$$;
