-- Keep the terminal probe verdict separate from usage accounting errors.
ALTER TABLE beichen_probe_usage
  ADD COLUMN terminal_result jsonb CHECK (jsonb_typeof(terminal_result) = 'object');
