-- Keep terminal verdicts and the evidence observed before dispatch.
ALTER TABLE beichen_probe_usage
  ADD COLUMN terminal_result jsonb,
  ADD COLUMN evidence_since timestamptz,
  ADD COLUMN group_id bigint;

-- Enforce the shape on new writes without scanning historical usage rows.
ALTER TABLE beichen_probe_usage
  ADD CONSTRAINT beichen_probe_usage_terminal_result_object
  CHECK (jsonb_typeof(terminal_result) = 'object') NOT VALID;
