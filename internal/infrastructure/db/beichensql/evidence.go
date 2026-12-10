// Package beichensql shares current Key and pricing evidence between route
// qualification and dispatch-time billing.
package beichensql

const (
	GroupDenialKey        = "beichen_group_denial/"
	CatalogAuthKey        = "beichen_catalog_auth/"
	CatalogShrinkKey      = "beichen_catalog_shrink/"
	CatalogGraceKey       = "beichen_catalog_grace/"
	WebsiteGroupChangeKey = "beichen_website_group/"
	GraceWindowSQL        = `interval '72 hours'`
)

// A confirmed restriction differs from a group that is still awaiting review.
const GroupUnavailableSQL = `e.group_status IN ('not_allowed','not_found')`

const GroupAllowsRouteSQL = `(NOT (` + GroupUnavailableSQL + `) AND e.group_status<>'pending')`

const CatalogAuthFailureSQL = `EXISTS (
  SELECT 1 FROM maintenance_state s
  CROSS JOIN LATERAL (SELECT beichen_try_json(s.last_error)->>'credential_revision' AS revision) evidence
  WHERE s.name='` + CatalogAuthKey + `'||e.credential_id::text
    AND CASE WHEN pg_input_is_valid(evidence.revision,'timestamptz')
      THEN evidence.revision::timestamptz END=e.revision
)`

const CatalogAuthReadySQL = `NOT (` + CatalogAuthFailureSQL + `)`

// Existing website-only bindings can be used until a complete catalog for
// the current Key and group is known. They cannot qualify a new grant.
const WebsiteCatalogBeforeKeySyncSQL = `(k.catalog_source='website'
 AND (e.catalog_complete_at IS NULL OR e.catalog_complete_at<e.evidence_since)
 AND (e.evidence_since=e.revision OR k.last_seen_at>=e.evidence_since))`

const CatalogGraceSQL = `(e.catalog_grace_failure_at IS NOT NULL AND e.catalog_at IS NOT NULL
 AND e.catalog_grace_failure_at BETWEEN e.evidence_since AND statement_timestamp()
 AND e.catalog_grace_revision=e.revision AND e.key_enabled
 AND (NOT e.catalog_grace_has_group OR e.catalog_grace_group_id IS NOT DISTINCT FROM e.group_id)
 AND ` + GroupAllowsRouteSQL + ` AND ` + CatalogAuthReadySQL + `
 AND ` + CatalogGraceSuccessSQL + ` BETWEEN e.evidence_since AND statement_timestamp()
 AND ` + CatalogGraceSuccessSQL + `>statement_timestamp()-` + GraceWindowSQL + `)`

const CatalogGraceSuccessSQL = `LEAST(e.catalog_grace_success_at,e.catalog_at)`

// A model needs both its own observation and the Key-level catalog success to
// be current. A partial scan refreshes only the rows it saw; an old success
// cannot make an unseen model current again.
const CatalogModelCurrentSQL = `COALESCE((k.catalog_source IN ('key','both') AND k.last_seen_at>=e.evidence_since
 AND NOT COALESCE(jsonb_exists(e.catalog_missing,lower(btrim(k.model_id::text))),false) AND (
  (e.catalog_error IS NULL AND k.last_seen_at>statement_timestamp()-interval '30 minutes'
   AND COALESCE(e.catalog_at,k.last_seen_at)>=e.evidence_since
   AND COALESCE(e.catalog_at,k.last_seen_at)>statement_timestamp()-interval '30 minutes')
  OR (` + CatalogGraceSQL + ` AND k.last_seen_at>statement_timestamp()-` + GraceWindowSQL + `)
 )),false)`

// KeyEvidenceSQL is shared by model catalogs and activation preview.
// A credential revision or an observed group transition invalidates earlier
// catalog, pricing and probe evidence. Repeated reads of the same group do
// not move that boundary.
const KeyEvidenceSQL = `SELECT c.id AS credential_id, c.updated_at AS revision, c.status='active' AS key_enabled,
   cat.last_success AS catalog_at, cat.last_error AS catalog_error,
   cat.catalog_complete_at AS catalog_complete_at,
   catalog_grace.failure_at AS catalog_grace_failure_at,
   catalog_grace.revision AS catalog_grace_revision,
   catalog_grace.success_at AS catalog_grace_success_at,
   catalog_grace.has_group AS catalog_grace_has_group,
   catalog_grace.group_id AS catalog_grace_group_id,
   CASE WHEN pg_input_is_valid(removals.data->>'revision','timestamptz') THEN
     CASE WHEN (removals.data->>'revision')::timestamptz=c.updated_at THEN removals.data->'missing' END
   END AS catalog_missing,
   billing.last_success AS billing_at, billing.last_error AS billing_error,
   mv.id AS multiplier_version, mv.effective_at AS multiplier_at, mv.stale_at AS multiplier_stale_at,
   boundary.evidence_since, inventory.enabled AS website_key_enabled,
   NULLIF(known.group_id,0) AS group_id,
   GREATEST(CASE WHEN scan_denial.checked_at>=boundary.evidence_since AND
       (known.group_id IS NULL OR scan_denial.group_id IS NOT DISTINCT FROM known.group_id)
     THEN scan_denial.checked_at END,
     COALESCE(GREATEST(identity.checked_at,inventory.last_seen),observed.checked_at,
     w.checked_at,mv.effective_at,access.updated_at)) AS group_checked_at,
   CASE
     WHEN inventory.enabled=false THEN 'not_allowed'
     WHEN scan_denial.checked_at>=boundary.evidence_since AND
       (known.group_id IS NULL OR scan_denial.group_id IS NOT DISTINCT FROM known.group_id) THEN 'not_allowed'
     WHEN known.group_id=0 THEN 'not_found'
     WHEN observed.state='not_allowed' AND observed.group_id IS NOT DISTINCT FROM
          known.group_id THEN observed.state
     WHEN identity.key_id IS NOT NULL AND COALESCE(inventory.group_id,identity.group_id) IS NULL THEN 'pending'
     WHEN observed.state IN ('pending','not_found') AND
          COALESCE(identity.group_id,inventory.group_id) IS NULL THEN observed.state
     WHEN known.group_id>0
       THEN 'assigned'
     ELSE '' END AS group_status,
   CASE WHEN billing.last_error IS NOT NULL THEN 'sync_failed'
     WHEN mv.id IS NULL OR billing.last_success IS NULL THEN 'missing'
     WHEN mv.stale_at IS NOT NULL OR billing.last_success<c.updated_at
       OR billing.last_success<=statement_timestamp()-interval '16 minutes' THEN 'expired'
     ELSE 'current' END AS multiplier_state
 FROM provider_credentials c
 LEFT JOIN beichen_datasets cat ON cat.credential_id=c.id AND cat.kind='catalog'
 LEFT JOIN LATERAL (
   SELECT CASE WHEN pg_input_is_valid(g.data->>'failure_at','timestamptz')
       THEN (g.data->>'failure_at')::timestamptz END AS failure_at,
     CASE WHEN pg_input_is_valid(g.data->>'credential_revision','timestamptz')
       THEN (g.data->>'credential_revision')::timestamptz END AS revision,
     CASE WHEN pg_input_is_valid(g.data->>'success_at','timestamptz')
       THEN (g.data->>'success_at')::timestamptz END AS success_at,
     g.data ? 'group_id' AS has_group,
     CASE WHEN pg_input_is_valid(g.data->>'group_id','bigint')
       THEN (g.data->>'group_id')::bigint END AS group_id
   FROM maintenance_state s
   CROSS JOIN LATERAL (SELECT beichen_try_json(s.last_error) AS data) g
   WHERE s.name='beichen_catalog_grace/'||c.id::text
 ) catalog_grace ON true
 LEFT JOIN maintenance_state shrink ON shrink.name='` + CatalogShrinkKey + `'||c.id::text
 CROSS JOIN LATERAL (SELECT beichen_try_json(shrink.last_error) AS data) removals
 LEFT JOIN beichen_datasets billing ON billing.credential_id=c.id AND billing.kind='billing'
 LEFT JOIN LATERAL (
   SELECT state.updated_at AS checked_at,
     CASE WHEN pg_input_is_valid(denial.group_id,'bigint') THEN denial.group_id::bigint END AS group_id
   FROM maintenance_state state
   CROSS JOIN LATERAL (SELECT beichen_try_json(state.last_error) AS data) evidence
   CROSS JOIN LATERAL (
     SELECT evidence.data->>'credential_revision' AS revision,NULLIF(evidence.data->>'group_id','') AS group_id
   ) denial
   WHERE state.name='` + GroupDenialKey + `'||c.id::text
     AND CASE WHEN starts_with(state.name,'` + GroupDenialKey + `') THEN
       evidence.data->>'code'='GROUP_NOT_ALLOWED'
       AND (evidence.data->'catalog_denied'='true'::jsonb OR
         (evidence.data->>'catalog_denied' IS NULL AND NOT (evidence.data ? 'probe_routes')))
       AND CASE WHEN pg_input_is_valid(denial.revision,'timestamptz')
         THEN denial.revision::timestamptz END=c.updated_at
       AND (denial.group_id IS NULL OR pg_input_is_valid(denial.group_id,'bigint'))
     END
 ) scan_denial ON true
 LEFT JOIN beichen_panel_access access ON access.credential_id=c.id AND access.updated_at=c.updated_at
 LEFT JOIN beichen_website_catalogs w ON w.credential_id=c.id AND w.credential_revision=c.updated_at
 LEFT JOIN maintenance_state website_change ON website_change.name='` + WebsiteGroupChangeKey + `'||c.id::text
 CROSS JOIN LATERAL (SELECT beichen_try_json(website_change.last_error) AS data) website_change_evidence
 LEFT JOIN LATERAL (
   SELECT CASE WHEN pg_input_is_valid(b->>'key_id','bigint') THEN (b->>'key_id')::bigint END AS key_id,
     CASE WHEN pg_input_is_valid(b->>'group_id','bigint') THEN (b->>'group_id')::bigint END AS group_id,
     CASE WHEN pg_input_is_valid(b->>'checked_at','timestamptz') THEN (b->>'checked_at')::timestamptz END AS checked_at,
     CASE WHEN pg_input_is_valid(b->>'changed_at','timestamptz') THEN (b->>'changed_at')::timestamptz END AS changed_at
   FROM jsonb_extract_path(billing.website_group_observation,'confirmed_key_binding') b
   WHERE CASE WHEN pg_input_is_valid(b->>'credential_revision','timestamptz') THEN (b->>'credential_revision')::timestamptz END=c.updated_at
 ) identity ON true
 LEFT JOIN LATERAL (
   SELECT CASE WHEN pg_input_is_valid(o->>'website_key_id','bigint') THEN (o->>'website_key_id')::bigint END AS key_id,
     CASE WHEN pg_input_is_valid(o->>'id','bigint') THEN (o->>'id')::bigint END AS group_id,
     CASE WHEN pg_input_is_valid(o->>'checked_at','timestamptz') THEN (o->>'checked_at')::timestamptz END AS checked_at,
     o->>'group_status' AS state
   FROM (SELECT billing.website_group_observation AS o) data
   WHERE CASE WHEN pg_input_is_valid(o->>'credential_revision','timestamptz') THEN (o->>'credential_revision')::timestamptz END=c.updated_at
 ) observed ON true
 LEFT JOIN LATERAL (
   SELECT i.upstream_key_id,i.group_id,i.enabled,s.last_seen
   FROM beichen_website_keys i JOIN beichen_website_key_sync s ON s.provider_id=i.provider_id
   WHERE i.credential_id=c.id AND i.provider_id=c.provider_id AND i.match_status='matched'
     AND i.ciphertext_digest=sha256(c.credential_ciphertext)
     AND s.last_seen>=COALESCE(identity.checked_at,c.updated_at)
 ) inventory ON true
 LEFT JOIN LATERAL (
   SELECT id,group_id,stale_at,effective_at FROM beichen_multiplier_versions
   WHERE credential_id=c.id AND effective_at<=statement_timestamp()
   ORDER BY effective_at DESC,id DESC LIMIT 1
 ) mv ON true
 LEFT JOIN LATERAL (
   SELECT max(effective_at) AS group_at FROM (
     SELECT effective_at,group_id,lag(group_id) OVER ordered AS prior_group,lag(id) OVER ordered AS prior_id
     FROM beichen_multiplier_versions
     WHERE credential_id=c.id AND effective_at<=statement_timestamp()
     WINDOW ordered AS (ORDER BY effective_at,id)
   ) versions WHERE prior_id IS NOT NULL AND prior_group IS DISTINCT FROM group_id
 ) changed ON true
 LEFT JOIN LATERAL (
   SELECT max(observed_at) AS group_at FROM (
     SELECT observed_at,group_id,lag(group_id) OVER ordered AS prior_group,lag(id) OVER ordered AS prior_id
     FROM beichen_website_key_rate_versions
     WHERE provider_id=c.provider_id AND upstream_key_id=COALESCE(inventory.upstream_key_id,identity.key_id)
     WINDOW ordered AS (ORDER BY id)
   ) versions WHERE prior_id IS NOT NULL AND prior_group IS DISTINCT FROM group_id
 ) history ON true
 CROSS JOIN LATERAL (
   SELECT COALESCE(inventory.group_id,identity.group_id,observed.group_id,w.group_id,mv.group_id,access.group_id) AS group_id
 ) known
 CROSS JOIN LATERAL (
   SELECT GREATEST(c.updated_at, changed.group_at, history.group_at, identity.changed_at,
     CASE WHEN COALESCE(inventory.group_id,identity.group_id,observed.group_id) IS NULL AND w.group_id IS NOT NULL
       THEN COALESCE(
         CASE WHEN CASE WHEN pg_input_is_valid(website_change_evidence.data->>'credential_revision','timestamptz')
              THEN (website_change_evidence.data->>'credential_revision')::timestamptz END=c.updated_at
           AND CASE WHEN pg_input_is_valid(website_change_evidence.data->>'group_id','bigint')
              THEN (website_change_evidence.data->>'group_id')::bigint END=w.group_id
           THEN website_change.updated_at END,
         CASE WHEN w.group_id<>COALESCE(mv.group_id,access.group_id) THEN w.checked_at END)
     END,
     CASE WHEN identity.key_id IS NOT NULL AND
          (observed.key_id <> identity.key_id OR access.upstream_key_id <> identity.key_id)
       THEN identity.checked_at END,
     CASE WHEN COALESCE(inventory.group_id, identity.group_id)>0 AND
          COALESCE(w.group_id, mv.group_id, access.group_id) <>
            COALESCE(inventory.group_id, identity.group_id)
       THEN COALESCE(history.group_at, changed.group_at, GREATEST(identity.checked_at,inventory.last_seen)) END
   ) AS evidence_since
 ) boundary`
