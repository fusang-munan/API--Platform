ALTER TABLE api_keys
  ADD COLUMN key_version bigint NOT NULL DEFAULT 0 CHECK (key_version >= 0),
  ADD COLUMN legacy_name_duplicate boolean NOT NULL DEFAULT false;

-- Retain each existing key, including inactive keys whose name was reused.
-- Prefer the row that was already covered by the old unique index.
WITH ranked AS (
  SELECT id, row_number() OVER (
    PARTITION BY owner_user_id, name
    ORDER BY (status = 'inactive'), created_at, id
  ) AS name_rank
  FROM api_keys
  WHERE status IN ('pending_mentor', 'pending_teacher', 'approved', 'active', 'inactive')
)
UPDATE api_keys k SET legacy_name_duplicate = true
FROM ranked r WHERE r.id = k.id AND r.name_rank > 1;

DROP INDEX IF EXISTS api_keys_owner_name_live;
DROP INDEX IF EXISTS api_key_owner_user_id_name;
CREATE UNIQUE INDEX api_keys_owner_name_live ON api_keys(owner_user_id, name)
  WHERE NOT legacy_name_duplicate
    AND status IN ('pending_mentor', 'pending_teacher', 'approved', 'active', 'inactive');
CREATE INDEX api_keys_owner_name_legacy_live ON api_keys(owner_user_id, name)
  WHERE legacy_name_duplicate
    AND status IN ('pending_mentor', 'pending_teacher', 'approved', 'active', 'inactive');

ALTER TABLE api_key_audits DROP CONSTRAINT api_key_audits_action_check;
ALTER TABLE api_key_audits ADD CONSTRAINT api_key_audits_action_check CHECK (action IN (
  'mentor_approved', 'mentor_rejected', 'teacher_approved', 'teacher_rejected',
  'mentor_revoked', 'mentor_deactivated', 'mentor_activated', 'student_withdrawn',
  'student_model_added', 'student_model_removed', 'student_claimed', 'student_regenerated'
));
-- Old withdrawal records may predate the required reason. Enforce it for new rows.
ALTER TABLE api_key_audits ADD CONSTRAINT api_key_audit_withdraw_reason_required CHECK (
  action <> 'student_withdrawn' OR (comment IS NOT NULL AND btrim(comment) <> '')
) NOT VALID;
