-- A single Key can have up to 2,000 models. Truncating the JSON would lose
-- per-route denials and missing-model counts, and varchar(1000) aborts the scan.
ALTER TABLE maintenance_state ALTER COLUMN last_error TYPE text;
