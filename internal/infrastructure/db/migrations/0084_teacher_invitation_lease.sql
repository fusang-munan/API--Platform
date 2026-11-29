ALTER TABLE users ADD COLUMN teacher_invite_expires_at timestamptz;

-- Only invitation placeholders can hold an email lease. Tokens stay in Redis.
ALTER TABLE users ADD CONSTRAINT users_teacher_invite_lease_state CHECK (
  teacher_invite_expires_at IS NULL OR (role='teacher' AND status='pending_invite')
);
