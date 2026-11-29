CREATE TABLE auth_audits (
  id uuid PRIMARY KEY,
  occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  event varchar(32) NOT NULL CHECK (event IN ('login','password_reset','teacher_activation')),
  outcome varchar(16) NOT NULL CHECK (outcome IN ('succeeded','failed')),
  user_id uuid REFERENCES users(id) ON DELETE RESTRICT,
  email citext,
  identity varchar(16),
  failure_code varchar(64),
  request_id varchar(128),
  CHECK ((outcome='failed') = (failure_code IS NOT NULL))
);

CREATE INDEX auth_audits_occurred_at ON auth_audits(occurred_at DESC, id DESC);
CREATE INDEX auth_audits_user_occurred_at ON auth_audits(user_id, occurred_at DESC) WHERE user_id IS NOT NULL;
CREATE INDEX auth_audits_email_occurred_at ON auth_audits(email, occurred_at DESC) WHERE email IS NOT NULL;
