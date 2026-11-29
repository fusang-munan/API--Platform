ALTER TABLE gateway_call_turns ADD CONSTRAINT gateway_call_turns_id_scope_unique
    UNIQUE (id, project_id, user_id, api_key_id);

CREATE TABLE gateway_call_turn_correlations (
    project_id uuid NOT NULL,
    user_id uuid NOT NULL,
    api_key_id uuid NOT NULL,
    client_ref_sha256 bytea NOT NULL CHECK (octet_length(client_ref_sha256)=32),
    turn_id uuid NOT NULL,
    PRIMARY KEY (project_id, user_id, api_key_id, client_ref_sha256),
    FOREIGN KEY (turn_id, project_id, user_id, api_key_id)
        REFERENCES gateway_call_turns(id, project_id, user_id, api_key_id) ON DELETE CASCADE
);
CREATE INDEX gateway_call_turn_correlations_turn ON gateway_call_turn_correlations(turn_id);

-- A historical UUID might have been sent by a client or assigned by the
-- server. Preserve it as a correlation for its recorded scope in both cases.
INSERT INTO gateway_call_turn_correlations(project_id,user_id,api_key_id,client_ref_sha256,turn_id)
SELECT project_id,user_id,api_key_id,sha256(convert_to(id::text,'UTF8')),id
FROM gateway_call_turns;

-- The original data stays available for restricted recovery. The API serves
-- rebuilt rows when a known mixed turn, or one old enough for call pruning,
-- cannot prove the origin of its stored prompt or totals.
CREATE TABLE gateway_call_turn_scope_history (
    turn_id uuid PRIMARY KEY,
    current_turn_id uuid NOT NULL REFERENCES gateway_call_turns(id) ON DELETE CASCADE,
    snapshot jsonb NOT NULL
);
CREATE INDEX gateway_call_turn_scope_history_current ON gateway_call_turn_scope_history(current_turn_id);
CREATE TABLE gateway_call_turn_scope_faults (
    id uuid PRIMARY KEY,
    turn_id uuid NOT NULL,
    call_id uuid,
    reason varchar(64) NOT NULL,
    evidence jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (turn_id, reason)
);
CREATE INDEX gateway_call_turn_scope_faults_turn ON gateway_call_turn_scope_faults(turn_id, created_at);

CREATE TEMP TABLE turn_scope_repairs ON COMMIT DROP AS
SELECT t.id AS old_turn_id
FROM gateway_call_turns t
WHERE t.created_at < now() - interval '365 days'
   OR EXISTS (
       SELECT 1 FROM gateway_calls c
       WHERE c.turn_id=t.id AND (c.project_id,c.user_id,c.api_key_id)<>(t.project_id,t.user_id,t.api_key_id)
   );
CREATE UNIQUE INDEX ON turn_scope_repairs(old_turn_id);

INSERT INTO gateway_call_turn_scope_history(turn_id,current_turn_id,snapshot)
SELECT t.id,t.id,to_jsonb(t)
FROM gateway_call_turns t JOIN turn_scope_repairs r ON r.old_turn_id=t.id;

CREATE TEMP TABLE turn_scope_moves ON COMMIT DROP AS
SELECT gen_random_uuid() AS new_turn_id, source.*
FROM (
    SELECT DISTINCT ON (c.turn_id,c.project_id,c.user_id,c.api_key_id)
           c.turn_id AS old_turn_id,c.project_id,c.user_id,c.api_key_id,c.model_id,c.task_key,
           c.project_name,c.user_name,c.api_key_name,c.model_name,c.created_at
    FROM turn_scope_repairs r
    JOIN gateway_call_turns t ON t.id=r.old_turn_id
    JOIN gateway_calls c ON c.turn_id=t.id
    JOIN projects p ON p.id=c.project_id
    WHERE (c.project_id,c.user_id,c.api_key_id)<>(t.project_id,t.user_id,t.api_key_id)
    ORDER BY c.turn_id,c.project_id,c.user_id,c.api_key_id,c.created_at,c.call_index,c.id
) source;
CREATE UNIQUE INDEX ON turn_scope_moves(old_turn_id,project_id,user_id,api_key_id);

INSERT INTO gateway_call_turns(id,project_id,user_id,api_key_id,model_id,task_key,project_name,user_name,
                              api_key_name,model_name,started_at,created_at,updated_at)
SELECT new_turn_id,project_id,user_id,api_key_id,model_id,task_key,project_name,user_name,
       api_key_name,model_name,created_at,created_at,created_at
FROM turn_scope_moves;

INSERT INTO gateway_call_turn_correlations(project_id,user_id,api_key_id,client_ref_sha256,turn_id)
SELECT project_id,user_id,api_key_id,sha256(convert_to(old_turn_id::text,'UTF8')),new_turn_id
FROM turn_scope_moves;

-- A call whose project record is already missing keeps its call ID and
-- evidence but loses the invalid turn link.
UPDATE gateway_calls c
SET turn_id=(
    SELECT m.new_turn_id FROM turn_scope_moves m
    WHERE (m.old_turn_id,m.project_id,m.user_id,m.api_key_id)=(t.id,c.project_id,c.user_id,c.api_key_id)
)
FROM turn_scope_repairs r JOIN gateway_call_turns t ON t.id=r.old_turn_id
WHERE c.turn_id=t.id AND (c.project_id,c.user_id,c.api_key_id)<>(t.project_id,t.user_id,t.api_key_id);

CREATE TEMP TABLE turn_scope_rebuilt ON COMMIT DROP AS
SELECT old_turn_id AS id FROM turn_scope_repairs
UNION ALL SELECT new_turn_id FROM turn_scope_moves;

WITH indexed AS (
    SELECT c.id,row_number() OVER (PARTITION BY c.turn_id ORDER BY c.created_at,c.call_index,c.id) AS position
    FROM gateway_calls c JOIN turn_scope_rebuilt r ON r.id=c.turn_id
)
UPDATE gateway_calls c SET call_index=i.position
FROM indexed i WHERE c.id=i.id AND c.call_index<>i.position;

-- Preserve the historical call rows when their aggregate cannot fit the
-- existing bigint turn columns. The fault remains queryable and only this
-- turn skips the cached aggregate rewrite.
WITH totals AS (
    SELECT r.id,count(c.id) AS call_count,
           sum(COALESCE(c.beichen_credit_exact*1000,c.credit_milli)) FILTER (WHERE c.billing_state='charged') AS credits,
           sum(c.prompt_tokens) AS prompt_tokens,
           sum(c.completion_tokens) AS completion_tokens,
           sum(c.total_tokens) AS total_tokens
    FROM turn_scope_rebuilt r LEFT JOIN gateway_calls c ON c.turn_id=r.id
    GROUP BY r.id
), faults AS (
    SELECT *, CASE
        WHEN credits > 9223372036854775807 OR credits < 0 THEN 'credit_aggregate_overflow'
        WHEN call_count > 2147483647 THEN 'call_count_overflow'
        WHEN prompt_tokens > 9223372036854775807 OR prompt_tokens < 0 THEN 'prompt_token_aggregate_overflow'
        WHEN completion_tokens > 9223372036854775807 OR completion_tokens < 0 THEN 'completion_token_aggregate_overflow'
        WHEN total_tokens > 9223372036854775807 OR total_tokens < 0 THEN 'total_token_aggregate_overflow'
    END AS reason
    FROM totals
)
INSERT INTO gateway_call_turn_scope_faults(id,turn_id,call_id,reason,evidence)
SELECT gen_random_uuid(),f.id,
       (SELECT c.id FROM gateway_calls c WHERE c.turn_id=f.id
        ORDER BY c.credit_milli DESC,c.prompt_tokens DESC NULLS LAST,c.id LIMIT 1),
       f.reason,
       jsonb_build_object(
           'call_count',f.call_count,
           'credit_milli',f.credits::text,
           'prompt_tokens',f.prompt_tokens::text,
           'completion_tokens',f.completion_tokens::text,
           'total_tokens',f.total_tokens::text,
           'call_ids',(SELECT jsonb_agg(c.id ORDER BY c.call_index,c.created_at,c.id)
                       FROM gateway_calls c WHERE c.turn_id=f.id)
       )
FROM faults f
WHERE f.reason IS NOT NULL
ON CONFLICT (turn_id,reason) DO NOTHING;

WITH totals AS (
    SELECT r.id,count(c.id) AS call_count,min(c.created_at) AS started_at,max(c.finalized_at) AS finished_at,
           sum(COALESCE(c.beichen_credit_exact*1000,c.credit_milli)) FILTER (WHERE c.billing_state='charged') AS credits,
           sum(c.prompt_tokens) AS prompt_tokens,sum(c.completion_tokens) AS completion_tokens,sum(c.total_tokens) AS total_tokens,
           count(*) FILTER (WHERE c.outcome='succeeded') AS succeeded,
           count(*) FILTER (WHERE c.outcome NOT IN ('succeeded','pending')) AS failed,
           max(c.finalized_at-c.created_at) AS slowest,
           bool_or(c.outcome='pending' AND c.created_at < now() - interval '10 minutes') AS stuck,
           (array_agg(c.outcome ORDER BY c.created_at DESC,c.id DESC)
                FILTER (WHERE c.outcome NOT IN ('succeeded','pending')))[1] AS last_failure,
           (array_agg(c.task_key ORDER BY c.call_index)
                FILTER (WHERE COALESCE(c.task_key,'')<>''))[1] AS task_key
    FROM turn_scope_rebuilt r LEFT JOIN gateway_calls c ON c.turn_id=r.id
    GROUP BY r.id
), prompts AS (
    SELECT DISTINCT ON (t.id) t.id,i.content
    FROM turn_scope_rebuilt r JOIN gateway_call_turns t ON t.id=r.id
    JOIN gateway_calls c ON (c.turn_id,c.project_id,c.user_id,c.api_key_id)=(t.id,t.project_id,t.user_id,t.api_key_id)
    JOIN monitored_inputs i ON (i.call_id,i.project_id,i.user_id)=(c.id,c.project_id,c.user_id)
    WHERE i.content<>''
    ORDER BY t.id,(i.content=t.root_prompt) DESC,c.call_index
)
UPDATE gateway_call_turns t
SET root_prompt=COALESCE(p.content,''),root_prompt_bytes=COALESCE(octet_length(p.content),0),
    task_key=a.task_key,call_count=GREATEST(a.call_count,1),
    credit_milli=COALESCE(trunc(a.credits),0),charged_milli_remainder=COALESCE(mod(a.credits,1),0),
    prompt_tokens=COALESCE(a.prompt_tokens,0),completion_tokens=COALESCE(a.completion_tokens,0),
    total_tokens=COALESCE(a.total_tokens,0),started_at=COALESCE(a.started_at,t.started_at),finished_at=a.finished_at,
    outcome=CASE
        WHEN a.call_count=0 THEN 'outcome_unknown'
        WHEN a.failed*5 > a.failed+a.succeeded OR a.slowest >= interval '10 minutes' OR a.stuck
            THEN COALESCE(a.last_failure,'upstream_failed')
        WHEN a.succeeded>0 THEN 'succeeded'
        ELSE COALESCE(a.last_failure,'pending')
    END
FROM totals a LEFT JOIN prompts p ON p.id=a.id
WHERE t.id=a.id
  AND NOT EXISTS (SELECT 1 FROM gateway_call_turn_scope_faults f WHERE f.turn_id=a.id);

ALTER TABLE gateway_calls DROP CONSTRAINT gateway_calls_turn_id_fkey;
ALTER TABLE gateway_calls ADD CONSTRAINT gateway_calls_turn_scope_fkey
    FOREIGN KEY (turn_id, project_id, user_id, api_key_id)
    REFERENCES gateway_call_turns(id, project_id, user_id, api_key_id)
    ON DELETE SET NULL (turn_id);
