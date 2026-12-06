package main

import (
	"context"
	"database/sql"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type tableRef struct {
	schema string
	name   string
}

func countReferences(ctx context.Context, tx *sql.Tx, id uuid.UUID) (map[string]int64, error) {
	var schema string
	if err := tx.QueryRowContext(ctx, `SELECT ns.nspname FROM pg_class c
		JOIN pg_namespace ns ON ns.oid=c.relnamespace WHERE c.oid='users'::regclass`).Scan(&schema); err != nil {
		return nil, dbFailure("find account schema", err)
	}
	// Group references by table so that a row naming the user twice counts once.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ns.nspname,cl.relname,a.attname
		FROM pg_constraint c JOIN pg_class cl ON cl.oid=c.conrelid
		JOIN pg_namespace ns ON ns.oid=cl.relnamespace
		JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=c.conkey[1]
		JOIN pg_attribute target ON target.attrelid=c.confrelid AND target.attnum=c.confkey[1]
		WHERE c.contype='f' AND c.confrelid='users'::regclass
		  AND cardinality(c.conkey)=1 AND target.attname='id'`)
	if err != nil {
		return nil, dbFailure("enumerate account foreign keys", err)
	}
	defer rows.Close()
	filters := map[tableRef][]string{}
	for rows.Next() {
		var table tableRef
		var column string
		if err := rows.Scan(&table.schema, &table.name, &column); err != nil {
			return nil, dbFailure("read account foreign key", err)
		}
		filters[table] = append(filters[table], pgx.Identifier{column}.Sanitize()+"=$1")
	}
	if err := rows.Err(); err != nil {
		return nil, dbFailure("read account foreign keys", err)
	}
	// The original ownership snapshots and Key associations have no direct
	// users FK. Include them alongside the live relational references.
	const ownedKeys = "api_key_id IN (SELECT id FROM api_keys WHERE owner_user_id=$1)"
	for name, condition := range map[string]string{
		"api_key_audits":                 ownedKeys,
		"api_key_models":                 ownedKeys,
		"api_key_month_credit_buckets":   ownedKeys,
		"gateway_calls":                  "user_id=$1",
		"gateway_call_turns":             "user_id=$1",
		"gateway_call_turn_correlations": "user_id=$1",
		"monthly_usage_cube":             "user_id=$1",
		"monitored_inputs":               "user_id=$1",
		"prompt_access_audits":           "actor_user_id=$1",
		"quota_adjustment_audits":        "actor_user_id=$1 OR (owner_type='member' AND owner_id=$1) OR (owner_type='api_key' AND owner_id IN (SELECT id FROM api_keys WHERE owner_user_id=$1))",
		"model_multiplier_audits":        "actor_user_id=$1",
		"legacy_key_model_migration":     "student_id=$1",
	} {
		table := tableRef{schema, name}
		filters[table] = append(filters[table], condition)
	}

	counts := make(map[string]int64, len(filters))
	for table, conditions := range filters {
		label := table.name
		if table.schema != schema {
			label = table.schema + "." + table.name
		}
		query := "SELECT count(*) FROM " + pgx.Identifier{table.schema, table.name}.Sanitize() + " WHERE " + strings.Join(conditions, " OR ")
		var count int64
		if err := tx.QueryRowContext(ctx, query, id).Scan(&count); err != nil {
			return nil, dbFailure("count references in "+label, err)
		}
		counts[label] = count
	}
	return counts, nil
}

type quotaAdjustmentReferences struct {
	AsActor     int64 `json:"as_actor"`
	AsMember    int64 `json:"as_member"`
	OnOwnedKeys int64 `json:"on_owned_keys"`
}

func countQuotaAdjustments(ctx context.Context, tx *sql.Tx, id uuid.UUID) (quotaAdjustmentReferences, error) {
	var result quotaAdjustmentReferences
	err := tx.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE actor_user_id=$1),
		count(*) FILTER (WHERE owner_type='member' AND owner_id=$1),
		count(*) FILTER (WHERE owner_type='api_key' AND owner_id IN (
			SELECT id FROM api_keys WHERE owner_user_id=$1))
		FROM quota_adjustment_audits`, id).Scan(&result.AsActor, &result.AsMember, &result.OnOwnedKeys)
	if err != nil {
		return quotaAdjustmentReferences{}, dbFailure("count Key and member quota adjustments", err)
	}
	return result, nil
}

func readBlockedProjects(ctx context.Context, tx *sql.Tx, ids []uuid.UUID) ([]blockedProject, error) {
	if len(ids) == 0 {
		return []blockedProject{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name FROM projects WHERE id=ANY($1) ORDER BY name,id`, ids)
	if err != nil {
		return nil, dbFailure("read projects returned by retirement", err)
	}
	defer rows.Close()
	projects := []blockedProject{}
	for rows.Next() {
		var project blockedProject
		if err := rows.Scan(&project.ID, &project.Name); err != nil {
			return nil, dbFailure("read affected retirement project", err)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, dbFailure("read affected retirement projects", err)
	}
	return projects, nil
}

type openRecords struct {
	OwnedKeysPending     int64 `json:"owned_keys_pending"`
	OwnedKeysActive      int64 `json:"owned_keys_active"`
	StudentApplications  int64 `json:"pending_model_applications_as_student"`
	MentorApplications   int64 `json:"pending_project_applications_as_mentor"`
	UnrevokedModelGrants int64 `json:"unrevoked_model_grants"`
}

type projectHandoff struct {
	ID                  uuid.UUID `json:"id"`
	Name                string    `json:"name"`
	Active              bool      `json:"active"`
	Assigned            bool      `json:"assigned"`
	OtherActiveMentors  int64     `json:"other_active_mentors"`
	PendingKeyReviews   int64     `json:"pending_key_reviews_for_others"`
	PendingModelReviews int64     `json:"pending_model_reviews_for_others"`
}

func readHandoffs(ctx context.Context, tx *sql.Tx, id uuid.UUID) (openRecords, []projectHandoff, error) {
	var records openRecords
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM api_keys WHERE owner_user_id=$1 AND status IN ('pending_mentor','pending_teacher')),
		(SELECT count(*) FROM api_keys WHERE owner_user_id=$1 AND status='active'),
		(SELECT count(*) FROM student_model_applications WHERE student_id=$1 AND status='pending_mentor'),
		(SELECT count(*) FROM mentor_project_applications WHERE mentor_id=$1 AND status='pending'),
		(SELECT count(*) FROM student_project_model_grants WHERE student_id=$1 AND revoked_at IS NULL)`, id).
		Scan(&records.OwnedKeysPending, &records.OwnedKeysActive, &records.StudentApplications,
			&records.MentorApplications, &records.UnrevokedModelGrants)
	if err != nil {
		return records, nil, dbFailure("count open applications and grants", err)
	}
	rows, err := tx.QueryContext(ctx, `WITH key_reviews AS (
			SELECT project_id,count(*) AS total FROM api_keys
			WHERE review_mentor_id=$1 AND owner_user_id<>$1 AND status IN ('pending_mentor','pending_teacher')
			GROUP BY project_id
		), model_reviews AS (
			SELECT project_id,count(*) AS total FROM student_model_applications
			WHERE mentor_id=$1 AND student_id<>$1 AND status='pending_mentor' GROUP BY project_id
		), affected AS (
			SELECT project_id FROM project_mentor_assignments WHERE user_id=$1
			UNION SELECT project_id FROM key_reviews
			UNION SELECT project_id FROM model_reviews
		)
		SELECT p.id,p.name,p.status='active' AND o.status='active',
		  EXISTS(SELECT 1 FROM project_mentor_assignments a WHERE a.project_id=p.id AND a.user_id=$1),
		  (SELECT count(*) FROM active_project_mentors am WHERE am.project_id=p.id AND am.user_id<>$1),
		  COALESCE(k.total,0),COALESCE(m.total,0)
		FROM affected a JOIN projects p ON p.id=a.project_id JOIN organizations o ON o.id=p.organization_id
		LEFT JOIN key_reviews k ON k.project_id=p.id LEFT JOIN model_reviews m ON m.project_id=p.id
		ORDER BY p.name,p.id`, id)
	if err != nil {
		return records, nil, dbFailure("inventory project handoffs", err)
	}
	defer rows.Close()
	handoffs := []projectHandoff{}
	for rows.Next() {
		var h projectHandoff
		if err := rows.Scan(&h.ID, &h.Name, &h.Active, &h.Assigned, &h.OtherActiveMentors,
			&h.PendingKeyReviews, &h.PendingModelReviews); err != nil {
			return records, nil, dbFailure("read project handoff", err)
		}
		handoffs = append(handoffs, h)
	}
	if err := rows.Err(); err != nil {
		return records, nil, dbFailure("read project handoffs", err)
	}
	return records, handoffs, nil
}
