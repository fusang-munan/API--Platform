package usage

// BeichenDailyEvidenceSQL selects official evidence by website Key and Beijing
// day, then applies imported model corrections. The caller supplies
// usage_scope(provider_id, first_day, end_day, today, as_of).
const BeichenDailyEvidenceSQL = `
, snapshot_candidates AS (
 SELECT s.provider_id,d.credential_id,d.website_key_id,d.day,d.unit,d.model_stats,d.fetched_at,
   c.created_at AS credential_created_at,s.today,
   m.requests,m.input_tokens,m.output_tokens,m.cache_read_tokens,m.cache_write_tokens,m.total_tokens,m.actual_cost,
   CASE WHEN d.day < s.today THEN d.fetched_at < ((d.day+1)::timestamp AT TIME ZONE 'Asia/Shanghai')
        ELSE d.key_digest IS DISTINCT FROM sha256(c.credential_ciphertext) OR o.website_key_id IS DISTINCT FROM d.website_key_id
          OR o.usage_error IS NOT NULL OR d.fetched_at < GREATEST(o.usage_fetched_at,s.as_of - interval '30 minutes')
   END AS stale
 FROM usage_scope s JOIN provider_credentials c ON c.provider_id=s.provider_id
 JOIN beichen_key_usage_days d ON d.credential_id=c.id AND d.website_key_id IS NOT NULL
 LEFT JOIN beichen_key_observations o ON o.credential_id=d.credential_id AND o.key_digest=d.key_digest
 CROSS JOIN LATERAL jsonb_to_record(d.daily_usage) AS m(requests bigint,input_tokens bigint,output_tokens bigint,
   cache_read_tokens bigint,cache_write_tokens bigint,total_tokens bigint,actual_cost numeric)
 WHERE (s.first_day IS NULL OR d.day >= s.first_day) AND d.day < s.end_day
), scoped_days AS (
 SELECT DISTINCT ON (provider_id,website_key_id,day)
   provider_id,credential_id,website_key_id,day,unit,model_stats,fetched_at,today,
   requests,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,total_tokens,actual_cost,stale
 FROM snapshot_candidates
 ORDER BY provider_id,website_key_id,day,
   CASE WHEN day < today THEN CASE WHEN NOT stale THEN 0 ELSE 1 END
        ELSE CASE WHEN stale THEN 1 ELSE 0 END END,
   CASE WHEN day < today THEN credential_created_at END,
   fetched_at DESC,credential_id
), archive_checkpoints AS (
 SELECT c.provider_id,cp.credential_id,cp.upstream_key_id,cp.upstream_user_id,
   max(cp.confirmed_through) AS confirmed_through, max(cp.confirmed_through)
       FILTER (WHERE cp.revision=c.updated_at AND cp.caught_up AND cp.last_error IS NULL) AS live_confirmed_through
 FROM usage_scope s JOIN provider_credentials c ON c.provider_id=s.provider_id
 JOIN beichen_usage_checkpoints cp ON cp.credential_id=c.id AND cp.upstream_user_id IS NOT NULL
 GROUP BY c.provider_id,cp.credential_id,cp.upstream_key_id,cp.upstream_user_id
), archive_scope AS (
 SELECT u.provider_id,u.credential_id,u.upstream_key_id AS website_key_id,u.model,u.input_tokens,u.output_tokens,
   u.cache_read_tokens,u.cache_write_tokens,(u.occurred_at AT TIME ZONE 'Asia/Shanghai')::date AS day,
   CASE WHEN u.billing_type=0 AND u.subscription_id IS NULL
     AND COALESCE(NULLIF(upper(btrim(u.currency)),''),'USD') IN ('USD','CNY')
     THEN 'CNY'
     ELSE COALESCE(NULLIF(upper(btrim(u.currency)),''),'unknown') END AS unit,
   CASE WHEN u.billing_type=0 AND u.subscription_id IS NULL
     AND COALESCE(NULLIF(upper(btrim(u.currency)),''),'USD') IN ('USD','CNY')
     THEN u.actual_cost END AS actual_cost,
   s.today, cp.confirmed_through, cp.live_confirmed_through
 FROM usage_scope s JOIN beichen_upstream_usage_rows u ON u.provider_id=s.provider_id
 JOIN archive_checkpoints cp ON (cp.provider_id,cp.credential_id,cp.upstream_key_id,cp.upstream_user_id)=
   (u.provider_id,u.credential_id,u.upstream_key_id,u.upstream_user_id)
 WHERE (s.first_day IS NULL OR u.occurred_at >= s.first_day::timestamp AT TIME ZONE 'Asia/Shanghai')
   AND u.occurred_at < s.end_day::timestamp AT TIME ZONE 'Asia/Shanghai'
), website_rows AS (
 SELECT u.* FROM archive_scope u
 LEFT JOIN scoped_days d USING (provider_id,credential_id,website_key_id,day)
 WHERE (u.day < u.today AND u.confirmed_through >= ((u.day+1)::timestamp AT TIME ZONE 'Asia/Shanghai'))
    OR (u.day = u.today AND u.live_confirmed_through >= d.fetched_at)
), website_days AS (
 SELECT DISTINCT provider_id,credential_id,website_key_id,day FROM website_rows
), snapshot_days AS (
 SELECT d.*, COALESCE((
   SELECT count(*)=count(DISTINCT m.model) AND count(m.requests)=count(*) AND count(m.actual_cost)=count(*)
     AND COALESCE(sum(m.requests),0)=d.requests AND COALESCE(sum(m.actual_cost),0)=d.actual_cost
   FROM jsonb_to_recordset(d.model_stats) AS m(model text,requests bigint,actual_cost numeric)
 ),false) AND d.model_stats IS NOT NULL AS models_covered
 FROM scoped_days d
 WHERE NOT EXISTS (SELECT 1 FROM website_days w
   WHERE (w.provider_id,w.website_key_id,w.day)=(d.provider_id,d.website_key_id,d.day))
), website_model_rows AS (
 SELECT d.provider_id,d.credential_id,d.website_key_id,d.day,m.model,m.requests::numeric,m.input_tokens::numeric,
   m.output_tokens::numeric,m.cache_read_tokens::numeric,m.cache_write_tokens::numeric,m.total_tokens::numeric,
   'key_usage' AS source,d.unit,m.actual_cost,d.stale
 FROM snapshot_days d
 CROSS JOIN LATERAL jsonb_to_recordset(d.model_stats) AS m(model text,requests bigint,input_tokens bigint,output_tokens bigint,
   cache_read_tokens bigint,cache_write_tokens bigint,total_tokens bigint,actual_cost numeric)
 UNION ALL
 SELECT w.provider_id,w.credential_id,w.website_key_id,w.day,w.model,1,w.input_tokens,w.output_tokens,
   w.cache_read_tokens,w.cache_write_tokens,NULL,'website_receipts',w.unit,w.actual_cost,false
 FROM website_rows w
) , official_model_bindings AS (
 SELECT d.provider_id,d.credential_id,d.website_key_id,d.day,m.model
 FROM snapshot_candidates d
 CROSS JOIN LATERAL jsonb_to_recordset(COALESCE(d.model_stats,'[]')) AS m(model text)
 UNION ALL
 SELECT w.provider_id,w.credential_id,w.website_key_id,w.day,w.model FROM website_rows w
), official_days AS (
 SELECT w.*,true AS synced,false AS stale FROM website_days w
 UNION ALL
 SELECT provider_id,credential_id,website_key_id,day,NOT stale,stale FROM snapshot_days
 UNION ALL
 SELECT DISTINCT a.provider_id,a.credential_id,a.website_key_id,a.day,false,false FROM archive_scope a
 WHERE NOT EXISTS (SELECT 1 FROM website_days w
   WHERE (w.provider_id,w.website_key_id,w.day)=(a.provider_id,a.website_key_id,a.day))
   AND NOT EXISTS (SELECT 1 FROM snapshot_days d
   WHERE (d.provider_id,d.website_key_id,d.day)=(a.provider_id,a.website_key_id,a.day))
), logical_day_credentials AS (
 SELECT provider_id,website_key_id,day,(array_agg(credential_id ORDER BY credential_id))[1] AS credential_id
 FROM official_days GROUP BY provider_id,website_key_id,day
), imports AS (
 SELECT u.provider_id,COALESCE(chosen.credential_id,u.credential_id) AS credential_id,
   CASE WHEN k.model_keys=1 THEN k.model_key
        WHEN k.model_keys=0 AND k.all_keys=1 THEN k.only_key END AS website_key_id,
   u.day,u.model::text,u.requests::numeric,u.input_tokens::numeric,u.output_tokens::numeric,
   u.cache_read_tokens::numeric,u.cache_write_tokens::numeric,NULL::numeric AS total_tokens,
   u.source,u.currency AS unit,u.billed_upstream_micros * 0.000001::numeric AS actual_cost,
   false AS stale, k.model_keys>1 OR (k.model_keys=0 AND k.all_keys>1) AS ambiguous
 FROM beichen_daily_usage u JOIN usage_scope s ON s.provider_id=u.provider_id
 CROSS JOIN LATERAL (
   SELECT count(DISTINCT b.website_key_id) AS all_keys,min(b.website_key_id) AS only_key,
     count(DISTINCT b.website_key_id) FILTER (WHERE lower(b.model)=lower(u.model)) AS model_keys,
     min(b.website_key_id) FILTER (WHERE lower(b.model)=lower(u.model)) AS model_key
   FROM official_model_bindings b
   WHERE (b.provider_id,b.credential_id,b.day)=(u.provider_id,u.credential_id,u.day)
 ) k
 LEFT JOIN logical_day_credentials chosen ON chosen.provider_id=u.provider_id AND chosen.day=u.day
   AND chosen.website_key_id=CASE WHEN k.model_keys=1 THEN k.model_key
     WHEN k.model_keys=0 AND k.all_keys=1 THEN k.only_key END
 WHERE (u.source='csv' OR (u.source='export' AND NOT COALESCE((
   SELECT bool_or(d.synced) FROM official_days d
   WHERE d.provider_id=u.provider_id AND d.day=u.day
     AND (d.credential_id=u.credential_id OR d.website_key_id=chosen.website_key_id)
 ),false)))
   AND (s.first_day IS NULL OR u.day >= s.first_day) AND u.day < s.end_day
), selected_imports AS (
 (SELECT DISTINCT ON (provider_id,website_key_id,day,model)
   provider_id,credential_id,website_key_id,day,model,requests,input_tokens,output_tokens,cache_read_tokens,
   cache_write_tokens,total_tokens,source,unit,actual_cost,stale FROM imports WHERE NOT ambiguous
   AND website_key_id IS NOT NULL
 ORDER BY provider_id,website_key_id,day,model,source,credential_id)
 UNION ALL
 (SELECT DISTINCT ON (provider_id,credential_id,day,model)
   provider_id,credential_id,website_key_id,day,model,requests,input_tokens,output_tokens,cache_read_tokens,
   cache_write_tokens,total_tokens,source,unit,actual_cost,stale FROM imports WHERE NOT ambiguous
   AND website_key_id IS NULL
  ORDER BY provider_id,credential_id,day,model,source)
), key_usage_days AS (
 SELECT d.*, EXISTS (SELECT 1 FROM selected_imports c
   WHERE (c.provider_id,c.credential_id,c.website_key_id,c.day)=(d.provider_id,d.credential_id,d.website_key_id,d.day)) AS corrected
 FROM snapshot_days d
), model_usage_rows AS (
 SELECT * FROM selected_imports
 UNION ALL
 SELECT w.* FROM website_model_rows w
 WHERE NOT EXISTS (SELECT 1 FROM selected_imports m
   WHERE (m.provider_id,m.credential_id,m.website_key_id,m.day,m.model)=
         (w.provider_id,w.credential_id,w.website_key_id,w.day,w.model))
), daily_coverage AS (
 SELECT d.provider_id,d.credential_id,d.day,
   bool_and(d.synced) AND NOT bool_or(COALESCE(k.corrected AND NOT k.models_covered,false))
     AND NOT EXISTS (SELECT 1 FROM imports m WHERE m.ambiguous
        AND (m.provider_id,m.credential_id,m.day)=(d.provider_id,d.credential_id,d.day)) AS synced,
   bool_or(d.stale) AS stale
 FROM official_days d LEFT JOIN key_usage_days k USING (provider_id,credential_id,website_key_id,day)
 GROUP BY d.provider_id,d.credential_id,d.day
), confirmed_empty_days AS (
 SELECT provider_id,credential_id,day FROM key_usage_days k
 GROUP BY provider_id,credential_id,day
 HAVING bool_and(NOT k.stale AND k.requests IS NOT DISTINCT FROM 0)
 AND NOT EXISTS (SELECT 1 FROM model_usage_rows m
   WHERE (m.provider_id,m.credential_id,m.day)=(k.provider_id,k.credential_id,k.day)
 ) AND NOT EXISTS (SELECT 1 FROM official_days d
   WHERE (d.provider_id,d.credential_id,d.day)=(k.provider_id,k.credential_id,k.day) AND NOT d.synced)
)`
