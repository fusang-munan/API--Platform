package dataplane

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestGatewayClientTurnCorrelationScopePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := newBeichenGatewayFixture(t, ctx)
	var student, firstProject, organization, model, firstKey uuid.UUID
	if err := f.db.QueryRowContext(ctx, `SELECT k.owner_user_id,k.project_id,p.organization_id,km.model_id,k.id
		FROM api_keys k JOIN projects p ON p.id=k.project_id
		JOIN student_project_model_grants km ON km.student_id=k.owner_user_id AND km.project_id=k.project_id`).
		Scan(&student, &firstProject, &organization, &model, &firstKey); err != nil {
		t.Fatal(err)
	}
	secondProject, secondKey := uuid.New(), uuid.New()
	const secondSecret = "fixture-second-project-key"
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE providers SET base_url='https://fixture-upstream.example.test' WHERE id=$1`, []any{f.provider}},
		{`INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
			VALUES($1,$2,'Second project',10000,now(),now())`,
			[]any{secondProject, organization}},
		{`INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at) VALUES(gen_random_uuid(),$1,$2,10000,now())`,
			[]any{secondProject, student}},
		{`INSERT INTO api_keys(id,owner_user_id,project_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
			VALUES($1,$2,$3,'Second key','active',$4,'fixture',now(),now(),now())`,
			[]any{secondKey, student, secondProject, f.gateway.security.HashAPIKey(secondSecret)}},
		{`INSERT INTO student_project_model_grants(id,student_id,project_id,model_id,granted_at) SELECT gen_random_uuid(),owner_user_id,project_id,$2,now() FROM api_keys WHERE id=$1`,
			[]any{secondKey, model}},
	} {
		if _, err := f.db.ExecContext(ctx, seed.sql, seed.args...); err != nil {
			t.Fatal(err)
		}
	}
	f.gateway.client.Transport = beichenGatewayTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Agent-Turn-Id") != "" {
			t.Error("the gateway forwarded a local turn reference to the upstream")
		}
		_ = r.Body.Close()
		httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"id":"fixture-response","model":"fixture-g3","status":"completed",
				"usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15,"input_tokens_details":{"cached_tokens":0}}}`)),
		}, nil
	})
	send := func(secret, ref, input string, project, key uuid.UUID) (uuid.UUID, int) {
		t.Helper()
		requestID := uuid.NewString()
		r := httptest.NewRequest(http.MethodPost, "/v1/responses",
			strings.NewReader(`{"model":"fixture-public","input":`+input+`}`)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-ID", requestID)
		if ref != "" {
			r.Header.Set("X-Agent-Turn-Id", ref)
		}
		w := httptest.NewRecorder()
		f.gateway.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("gateway status %d: %s", w.Code, w.Body)
		}
		var turnID, savedProject, savedUser, savedKey uuid.UUID
		var index int
		if err := f.db.QueryRowContext(ctx, `SELECT turn_id,call_index,project_id,user_id,api_key_id
			FROM gateway_calls WHERE request_id=$1`, requestID).
			Scan(&turnID, &index, &savedProject, &savedUser, &savedKey); err != nil {
			t.Fatal(err)
		}
		if savedProject != project || savedUser != student || savedKey != key {
			t.Fatalf("unexpected saved call scope: %s/%s/%s", savedProject, savedUser, savedKey)
		}
		return turnID, index
	}
	shared := uuid.New()
	firstTurn, firstIndex := send(studentKey, shared.String(), `"First project question"`, firstProject, firstKey)
	secondTurn, secondIndex := send(secondSecret, shared.String(), `"Second project question"`, secondProject, secondKey)
	continued, followIndex := send(studentKey, shared.String(),
		`[{"type":"function_call_output","call_id":"fixture-tool","output":"done"}]`, firstProject, firstKey)
	if firstTurn == shared || secondTurn == shared || firstTurn == secondTurn ||
		firstIndex != 1 || secondIndex != 1 || continued != firstTurn || followIndex != 2 {
		t.Fatalf("unexpected turn assignment: first=%s/%d second=%s/%d continuation=%s/%d",
			firstTurn, firstIndex, secondTurn, secondIndex, continued, followIndex)
	}
	asOpaque, opaqueIndex := send(studentKey, firstTurn.String(), `"Another question"`, firstProject, firstKey)
	if asOpaque == firstTurn || opaqueIndex != 1 {
		t.Fatalf("the server turn ID was treated as an existing client reference: %s/%d", asOpaque, opaqueIndex)
	}
	const opaque = "client/session#42"
	opaqueTurn, _ := send(secondSecret, opaque, `"Opaque reference question"`, secondProject, secondKey)
	opaqueTool, opaqueFollow := send(secondSecret, opaque,
		`[{"type":"function_call_output","call_id":"fixture-tool","output":"done"}]`, secondProject, secondKey)
	if opaqueTurn != opaqueTool || opaqueFollow != 2 {
		t.Fatalf("opaque reference did not keep the tool continuation in its turn: %s/%d", opaqueTool, opaqueFollow)
	}
}
