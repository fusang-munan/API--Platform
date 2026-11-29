CREATE TABLE gateway_call_finalizations (
    call_id uuid PRIMARY KEY REFERENCES gateway_calls(id) ON DELETE CASCADE,
    terminal jsonb NOT NULL,
    retry_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX gateway_call_finalizations_retry ON gateway_call_finalizations(retry_at, call_id);

ALTER TABLE gateway_calls ALTER COLUMN upstream_response_id TYPE varchar(256);
