ALTER TABLE gateway_calls
  ADD COLUMN beichen_pending_since timestamptz,
  ALTER COLUMN school_absorbed_credits DROP NOT NULL,
  ADD CONSTRAINT gateway_calls_unknown_school_cost CHECK (school_absorbed_credits IS NOT NULL OR (
    pricing_detail->>'amount_source' IS NOT DISTINCT FROM 'insufficient_evidence_closed'
    AND actual_credits IS NULL AND student_credits IS NOT DISTINCT FROM 0::numeric
  )) NOT VALID;

COMMENT ON COLUMN gateway_calls.school_absorbed_credits IS 'School liability in credits; NULL for evidence-closed calls until a cost is verified';

-- Do not backdate existing reviews. They get a full evidence window on enrollment.
CREATE FUNCTION mark_beichen_pending_since() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.beichen_state='pending_review' AND NEW.beichen_pending_since IS NULL
      AND (TG_OP='INSERT' OR OLD.beichen_state IS DISTINCT FROM 'pending_review') THEN
    NEW.beichen_pending_since := clock_timestamp();
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER gateway_calls_beichen_pending_since
  BEFORE INSERT OR UPDATE OF beichen_state ON gateway_calls
  FOR EACH ROW EXECUTE FUNCTION mark_beichen_pending_since();

CREATE TABLE beichen_pending_settlements (
  call_id uuid PRIMARY KEY REFERENCES gateway_calls(id) ON DELETE CASCADE,
  policy_version text NOT NULL,
  pending_since timestamptz NOT NULL,
  enrolled_at timestamptz NOT NULL DEFAULT statement_timestamp(),
  deadline_at timestamptz NOT NULL CHECK (deadline_at > pending_since),
  state text NOT NULL DEFAULT 'waiting' CHECK (state IN (
    'waiting','retry','settled','insufficient_evidence','resolved_elsewhere'
  )),
  next_attempt_at timestamptz DEFAULT statement_timestamp(),
  reviewed_at timestamptz,
  completed_at timestamptz,
  review_reason text NOT NULL,
  reason text,
  consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
  error_code text,
  evidence jsonb,
  receipt_evidence jsonb,
  receipt_observed_at timestamptz,
  late_terminal_at timestamptz,
  late_receipt_row_id bigint REFERENCES beichen_call_receipts(row_id),
  late_recheck_at timestamptz,
  released_whole_credits bigint CHECK (released_whole_credits >= 0),
  CHECK ((state IN ('waiting','retry')) = (completed_at IS NULL)),
  CHECK ((completed_at IS NULL) = (next_attempt_at IS NOT NULL)),
  CHECK ((receipt_evidence IS NULL) = (receipt_observed_at IS NULL)),
  CHECK ((state IN ('settled','insufficient_evidence')) = (released_whole_credits IS NOT NULL)),
  CHECK (state <> 'retry' OR (consecutive_failures > 0 AND error_code IS NOT NULL))
);

CREATE INDEX beichen_pending_settlements_due ON beichen_pending_settlements(next_attempt_at,deadline_at,call_id)
  WHERE next_attempt_at IS NOT NULL;

CREATE INDEX beichen_pending_settlements_late_receipts ON beichen_pending_settlements(late_recheck_at,call_id)
  WHERE late_recheck_at IS NOT NULL;
