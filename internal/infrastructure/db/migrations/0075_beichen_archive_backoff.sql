-- A channel whose website read keeps failing must not stay first in every
-- archive round. Record when the last read failed so healthy channels are
-- re-read first while the failing one is retried after a short backoff.

ALTER TABLE beichen_usage_checkpoints
  ADD COLUMN failed_at timestamptz;

CREATE INDEX beichen_usage_checkpoints_failed_at
  ON beichen_usage_checkpoints (failed_at);
