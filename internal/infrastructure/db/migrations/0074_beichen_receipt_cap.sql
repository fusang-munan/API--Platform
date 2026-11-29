-- A verified receipt may complete a partially charged call while the dispatch
-- cap still limits the student debit. Store the cap so the receipt row can
-- prove the exact relationship between the base, the school multiplier (1.10)
-- and the booked student credits instead of comparing against the upstream
-- actual cost. Existing rows keep their original meaning: a row without a
-- base still ties credits_booked to actual_cost * 100.

ALTER TABLE beichen_call_receipts
  ADD COLUMN cap_credits numeric CHECK (cap_credits >= 0);

ALTER TABLE beichen_call_receipts
  DROP CONSTRAINT IF EXISTS beichen_call_receipts_check,
  DROP CONSTRAINT IF EXISTS beichen_call_receipts_check1,
  DROP CONSTRAINT IF EXISTS beichen_call_receipts_basis_pair_check;

-- The 0039 rewrite reused the free generic name for the basis pair, so the
-- old applied check lived on as beichen_call_receipts_check1. Recreate both
-- with explicit names so a future migration cannot drop the wrong one.
ALTER TABLE beichen_call_receipts
  ADD CONSTRAINT beichen_call_receipts_basis_pair_check
  CHECK ((base_credits IS NULL) = (school_multiplier IS NULL));

ALTER TABLE beichen_call_receipts
  ADD CONSTRAINT beichen_call_receipts_check CHECK (
    CASE WHEN base_credits IS NULL
      THEN NOT applied OR credits_booked = actual_cost*100
      ELSE credits_booked = LEAST(base_credits*school_multiplier,
        COALESCE(cap_credits,'Infinity'::numeric))
    END);
