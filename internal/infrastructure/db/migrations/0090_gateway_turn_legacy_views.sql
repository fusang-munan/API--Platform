-- A pruned historical call can no longer prove its old turn's scope or
-- aggregate. Keep a read-only business projection of the original row so the
-- mentor review still shows what was retained before call-history cleanup.
CREATE TABLE IF NOT EXISTS gateway_call_turn_scope_faults (
    id uuid PRIMARY KEY,
    turn_id uuid NOT NULL,
    call_id uuid,
    reason varchar(64) NOT NULL,
    evidence jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (turn_id, reason)
);
CREATE INDEX IF NOT EXISTS gateway_call_turn_scope_faults_turn
    ON gateway_call_turn_scope_faults(turn_id, created_at);

CREATE TABLE gateway_call_turn_legacy_views (
    turn_id uuid PRIMARY KEY REFERENCES gateway_call_turns(id) ON DELETE CASCADE,
    root_prompt text NOT NULL,
    root_prompt_bytes bigint NOT NULL CHECK (root_prompt_bytes >= 0),
    call_count int NOT NULL CHECK (call_count >= 1),
    credit_milli bigint NOT NULL CHECK (credit_milli >= 0),
    charged_milli_remainder numeric NOT NULL DEFAULT 0
        CHECK (charged_milli_remainder >= 0 AND charged_milli_remainder < 1),
    prompt_tokens bigint NOT NULL DEFAULT 0 CHECK (prompt_tokens >= 0),
    completion_tokens bigint NOT NULL DEFAULT 0 CHECK (completion_tokens >= 0),
    total_tokens bigint NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    outcome varchar(32) NOT NULL,
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    reason varchar(64) NOT NULL DEFAULT 'pruned_call_history',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Recompute the cached fields of turns whose call set changed after the
-- original turn was written, including a call moved by the 0089 compatibility
-- trigger. A turn with no calls keeps a placeholder count but is hidden by the
-- read queries unless a historical view above exists.
CREATE FUNCTION refresh_gateway_call_turn_scope(p_turn_id uuid) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
  IF p_turn_id IS NULL OR EXISTS (
      SELECT 1 FROM gateway_call_turn_scope_faults f WHERE f.turn_id=p_turn_id
  ) THEN
    RETURN;
  END IF;
  WITH totals AS (
      SELECT t.id,
             count(c.id)::bigint AS call_count,
             min(c.created_at) AS started_at,
             max(c.finalized_at) AS finished_at,
             COALESCE(sum(COALESCE(c.beichen_credit_exact*1000,c.credit_milli))
                      FILTER (WHERE c.billing_state='charged'),0) AS credits,
             COALESCE(sum(c.prompt_tokens),0) AS prompt_tokens,
             COALESCE(sum(c.completion_tokens),0) AS completion_tokens,
             COALESCE(sum(c.total_tokens),0) AS total_tokens,
             count(*) FILTER (WHERE c.outcome='succeeded') AS succeeded,
             count(*) FILTER (WHERE c.outcome NOT IN ('succeeded','pending')) AS failed,
             max(c.finalized_at-c.created_at) AS slowest,
             bool_or(c.outcome='pending' AND c.created_at < now() - interval '10 minutes') AS stuck,
             (array_agg(c.outcome ORDER BY c.created_at DESC,c.id DESC)
                  FILTER (WHERE c.outcome NOT IN ('succeeded','pending')))[1] AS last_failure,
             (array_agg(c.task_key ORDER BY c.call_index,c.created_at,c.id)
                  FILTER (WHERE COALESCE(c.task_key,'')<>''))[1] AS task_key
      FROM gateway_call_turns t
      LEFT JOIN gateway_calls c
        ON (c.turn_id,c.project_id,c.user_id,c.api_key_id)=
           (t.id,t.project_id,t.user_id,t.api_key_id)
      WHERE t.id=p_turn_id
      GROUP BY t.id
  ), prompt AS (
      SELECT c.turn_id,i.content
      FROM gateway_calls c
      JOIN monitored_inputs i
        ON (i.call_id,i.project_id,i.user_id)=(c.id,c.project_id,c.user_id)
      WHERE c.turn_id=p_turn_id AND i.content<>''
      ORDER BY (i.content=(SELECT root_prompt FROM gateway_call_turns WHERE id=p_turn_id)) DESC,
               c.call_index,c.created_at,c.id
      LIMIT 1
  )
  UPDATE gateway_call_turns t
  SET root_prompt=COALESCE(p.content,''),
      root_prompt_bytes=COALESCE(octet_length(p.content),0),
      task_key=a.task_key,
      call_count=LEAST(GREATEST(a.call_count,1),2147483647),
      credit_milli=COALESCE(trunc(a.credits),0),
      charged_milli_remainder=COALESCE(mod(a.credits,1),0),
      prompt_tokens=a.prompt_tokens,
      completion_tokens=a.completion_tokens,
      total_tokens=a.total_tokens,
      started_at=COALESCE(a.started_at,t.started_at),
      finished_at=a.finished_at,
      outcome=CASE
          WHEN a.call_count=0 THEN 'outcome_unknown'
          WHEN a.failed*5 > a.failed+a.succeeded OR a.slowest >= interval '10 minutes' OR a.stuck
              THEN COALESCE(a.last_failure,'upstream_failed')
          WHEN a.succeeded>0 THEN 'succeeded'
          WHEN a.failed>0 THEN COALESCE(a.last_failure,'upstream_failed')
          ELSE 'pending'
      END,
      updated_at=now()
  FROM totals a LEFT JOIN prompt p ON p.turn_id=a.id
  WHERE t.id=a.id;
END;
$$;

DO $$
DECLARE target uuid;
BEGIN
    FOR target IN
        SELECT t.id
        FROM gateway_call_turns t
        WHERE t.call_count <> (
            SELECT count(*)::int
            FROM gateway_calls c
            WHERE (c.turn_id,c.project_id,c.user_id,c.api_key_id)=
                  (t.id,t.project_id,t.user_id,t.api_key_id)
        )
    LOOP
        PERFORM refresh_gateway_call_turn_scope(target);
    END LOOP;
END;
$$;

INSERT INTO gateway_call_turn_legacy_views(
    turn_id,root_prompt,root_prompt_bytes,call_count,credit_milli,charged_milli_remainder,
    prompt_tokens,completion_tokens,total_tokens,outcome,started_at,finished_at)
SELECT h.turn_id,
       h.snapshot->>'root_prompt',
       COALESCE((h.snapshot->>'root_prompt_bytes')::bigint,octet_length(h.snapshot->>'root_prompt')),
       GREATEST(COALESCE((h.snapshot->>'call_count')::int,1),1),
       COALESCE((h.snapshot->>'credit_milli')::bigint,0),
       COALESCE((h.snapshot->>'charged_milli_remainder')::numeric,0),
       COALESCE((h.snapshot->>'prompt_tokens')::bigint,0),
       COALESCE((h.snapshot->>'completion_tokens')::bigint,0),
       COALESCE((h.snapshot->>'total_tokens')::bigint,0),
       COALESCE(h.snapshot->>'outcome','outcome_unknown'),
       COALESCE(NULLIF(h.snapshot->>'started_at','')::timestamptz,t.started_at),
       COALESCE(NULLIF(h.snapshot->>'finished_at','')::timestamptz,t.finished_at)
FROM gateway_call_turn_scope_history h
JOIN gateway_call_turns t ON t.id=h.turn_id
WHERE t.created_at < now() - interval '365 days'
  AND COALESCE(h.snapshot->>'root_prompt','') <> ''
  AND (
      NOT EXISTS (
          SELECT 1 FROM gateway_calls c
          WHERE (c.turn_id,c.project_id,c.user_id,c.api_key_id)=
                (t.id,t.project_id,t.user_id,t.api_key_id)
      )
      OR COALESCE((h.snapshot->>'call_count')::int,1) > (
          SELECT count(*)::int FROM gateway_calls c
          WHERE (c.turn_id,c.project_id,c.user_id,c.api_key_id)=
                (t.id,t.project_id,t.user_id,t.api_key_id)
      )
      OR (COALESCE(t.root_prompt,'')='' AND COALESCE(h.snapshot->>'root_prompt','')<>'')
  )
  AND NOT EXISTS (
      SELECT 1
      FROM gateway_call_turn_correlations alias
      WHERE alias.client_ref_sha256=sha256(convert_to(h.turn_id::text,'UTF8'))
        AND alias.turn_id<>h.turn_id
  )
ON CONFLICT (turn_id) DO NOTHING;

CREATE FUNCTION refresh_gateway_call_turns_after_scope_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.turn_id IS NOT NULL AND OLD.turn_id IS DISTINCT FROM NEW.turn_id THEN
    PERFORM refresh_gateway_call_turn_scope(OLD.turn_id);
  END IF;
  IF NEW.turn_id IS NOT NULL AND NEW.turn_id IS DISTINCT FROM OLD.turn_id THEN
    PERFORM refresh_gateway_call_turn_scope(NEW.turn_id);
  END IF;
  RETURN NULL;
END;
$$;

CREATE TRIGGER gateway_calls_refresh_turn_scope
  AFTER UPDATE OF turn_id, project_id, user_id, api_key_id ON gateway_calls
  FOR EACH ROW EXECUTE FUNCTION refresh_gateway_call_turns_after_scope_change();
