package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestGatewayTurnScopeFaultIsolatesOneAggregatePostgres(t *testing.T) {
	ctx, database := openMigrationTestDB(t)
	applyChecksummedMigrationTestBaseline(t, ctx, database, "0088_")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().UTC().Add(-400 * 24 * time.Hour).Truncate(time.Microsecond)
	badTurn, normalTurn := uuid.New(), uuid.New()
	badProject, normalProject := uuid.New(), uuid.New()
	org, user, model := uuid.New(), uuid.New(), uuid.New()
	badKey, normalKey := uuid.New(), uuid.New()
	exec(`INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fault organization',now(),now())`, org)
	exec(`INSERT INTO projects(id,organization_id,name,created_at,updated_at)
		VALUES($1,$3,'Fault project',now(),now()),($2,$3,'Normal project',now(),now())`,
		badProject, normalProject, org)
	insertTurn := func(turn, project, key uuid.UUID, prompt string) {
		t.Helper()
		exec(`INSERT INTO gateway_call_turns(
			id,project_id,user_id,api_key_id,model_id,project_name,user_name,api_key_name,model_name,
			root_prompt,root_prompt_bytes,call_count,credit_milli,total_tokens,outcome,started_at,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,'Project','Student','Key','Model',$6,octet_length($6::text),2,$7,30,'succeeded',$8,$8,$8)`,
			turn, project, user, key, model, prompt, func() int64 {
				if turn == badTurn {
					return 1250
				}
				return 2500
			}(), old)
	}
	insertTurn(badTurn, badProject, badKey, "fault prompt")
	insertTurn(normalTurn, normalProject, normalKey, "normal prompt")
	insertCalls := func(turn, project, key uuid.UUID, prompt string, amounts []int64) {
		t.Helper()
		for i, amount := range amounts {
			call := uuid.New()
			exec(`INSERT INTO gateway_calls(
				id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
				organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,
				multiplier_milli,credit_milli,billing_state,outcome,turn_id,call_index,total_tokens,created_at,finalized_at)
				VALUES($1,$1::uuid::text,date_trunc('month',now()),$2,$3,$4,$5,$6,
				'Organization','Project','Student','Key','Model','openai_responses','/v1/responses',
				1000,$7,'charged','succeeded',$8,$9,15,$10,$11)`,
				call, org, project, user, key, model, amount, turn, i+1, old, old.Add(time.Second))
			exec(`INSERT INTO monitored_inputs(id,call_id,project_id,user_id,source,content,content_bytes,visible,created_at)
				VALUES($1,$2,$3,$4,'input',$5,octet_length($5::text),true,$6)`,
				uuid.New(), call, project, user, prompt, old)
		}
	}
	insertCalls(badTurn, badProject, badKey, "fault prompt", []int64{9223372036854775807, 1250})
	insertCalls(normalTurn, normalProject, normalKey, "normal prompt", []int64{1250, 1250})

	if err := Migrate(ctx, database); err != nil {
		t.Fatalf("migration stopped on one bad aggregate: %v", err)
	}
	for _, version := range []string{
		"0088_gateway_turn_scope.sql", "0089_gateway_turn_scope_legacy_compat.sql",
		"0090_gateway_turn_legacy_views.sql",
	} {
		var applied bool
		if err := database.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)", version).
			Scan(&applied); err != nil || !applied {
			t.Fatalf("missing migration %s: %v", version, err)
		}
	}
	var badCalls int
	var badCredits int64
	var badPrompt string
	if err := database.QueryRowContext(ctx, `SELECT call_count,credit_milli,root_prompt
		FROM gateway_call_turns WHERE id=$1`, badTurn).Scan(&badCalls, &badCredits, &badPrompt); err != nil {
		t.Fatal(err)
	}
	if badCalls != 2 || badCredits != 1250 || badPrompt != "fault prompt" {
		t.Fatalf("bad turn was not isolated in place: calls=%d credits=%d prompt=%q", badCalls, badCredits, badPrompt)
	}
	var badLinked, normalLinked int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls WHERE turn_id=$1`, badTurn).Scan(&badLinked); err != nil ||
		badLinked != 2 {
		t.Fatalf("normal call in the faulty turn was not retained: %d, %v", badLinked, err)
	}
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls WHERE turn_id=$1`, normalTurn).Scan(&normalLinked); err != nil ||
		normalLinked != 2 {
		t.Fatalf("normal turn calls were not retained: %d, %v", normalLinked, err)
	}
	var normalCalls int
	var normalCredits int64
	if err := database.QueryRowContext(ctx, `SELECT call_count,credit_milli
		FROM gateway_call_turns WHERE id=$1`, normalTurn).Scan(&normalCalls, &normalCredits); err != nil {
		t.Fatal(err)
	}
	if normalCalls != 2 || normalCredits != 2500 {
		t.Fatalf("normal turn did not migrate: calls=%d credits=%d", normalCalls, normalCredits)
	}
	var reason, evidence string
	var callID sql.NullString
	if err := database.QueryRowContext(ctx, `SELECT reason,evidence->>'credit_milli',call_id::text
		FROM gateway_call_turn_scope_faults WHERE turn_id=$1`, badTurn).Scan(&reason, &evidence, &callID); err != nil {
		t.Fatal(err)
	}
	if reason != "credit_aggregate_overflow" || evidence != "9223372036854777057" || !callID.Valid {
		t.Fatalf("fault evidence is incomplete: reason=%q sum=%q call=%v", reason, evidence, callID)
	}
	var legacyViews int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM gateway_call_turn_legacy_views
		WHERE turn_id IN ($1,$2)`, badTurn, normalTurn).Scan(&legacyViews); err != nil || legacyViews != 0 {
		t.Fatalf("fault or intact turn was exposed as a legacy view: %d, %v", legacyViews, err)
	}

	if err := Migrate(ctx, database); err != nil {
		t.Fatalf("migration rerun was not idempotent: %v", err)
	}
	var faultCount int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM gateway_call_turn_scope_faults
		WHERE turn_id=$1`, badTurn).Scan(&faultCount); err != nil || faultCount != 1 {
		t.Fatalf("rerun changed fault isolation: %d, %v", faultCount, err)
	}
}

func applyChecksummedMigrationTestBaseline(t *testing.T, ctx context.Context, database *sql.DB, before string) {
	t.Helper()
	if _, err := database.ExecContext(ctx, `CREATE TABLE schema_migrations(
		version varchar(128) PRIMARY KEY,applied_at timestamptz NOT NULL DEFAULT now(),checksum_sha256 text)`); err != nil {
		t.Fatal(err)
	}
	files, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.name >= before {
			break
		}
		if _, err := database.ExecContext(ctx, file.script); err != nil {
			t.Fatalf("apply baseline %s: %v", file.name, err)
		}
		if _, err := database.ExecContext(ctx,
			"INSERT INTO schema_migrations(version,checksum_sha256) VALUES($1,$2)", file.name, file.checksum); err != nil {
			t.Fatal(err)
		}
	}
}
