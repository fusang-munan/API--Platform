-- Preserve the legacy multiplier and all historical references to the model.
UPDATE models SET status='inactive', updated_at=statement_timestamp()
WHERE status='active' AND (
    credit_multiplier_milli IS NULL
    OR credit_multiplier_milli < 10
    OR credit_multiplier_milli % 10 <> 0
);

ALTER TABLE models
    DROP CONSTRAINT active_model_requires_credit_multiplier,
    ADD CONSTRAINT active_model_requires_credit_multiplier
        CHECK (status <> 'active' OR (
            credit_multiplier_milli IS NOT NULL
            AND credit_multiplier_milli >= 10
            AND credit_multiplier_milli % 10 = 0
        ));
