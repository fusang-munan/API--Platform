ALTER TABLE gateway_call_finalizations
    ADD COLUMN failed_attempts bigint NOT NULL DEFAULT 0,
    ADD COLUMN last_error_code text;

COMMENT ON COLUMN gateway_call_finalizations.failed_attempts IS 'Failed attempts to replay an observed gateway terminal result';
COMMENT ON COLUMN gateway_call_finalizations.last_error_code IS 'Sanitized error code from the latest replay failure';
