-- Opt-in maintenance only. Requires the audit schema from 0102.
-- The retirement function rechecks the exact pair and local profile shape
-- under lock before changing either account.
WITH targets AS MATERIALIZED (
  SELECT u.id FROM users u
  WHERE u.role='student' AND (
    (u.email::text='student@megaflow' AND u.name='Test Student')
    OR (u.email::text='mentor@megaflow' AND u.name='Test Mentor')
  )
  ORDER BY u.id FOR NO KEY UPDATE OF u
)
SELECT t.id AS user_id, retirement.affected_projects, retirement.changed_auth_version AS audit_auth_version
FROM targets t
CROSS JOIN LATERAL retire_test_account(t.id, '0101', false) AS retirement;
