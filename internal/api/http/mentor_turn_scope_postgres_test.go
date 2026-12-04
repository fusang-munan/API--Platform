package httpapi

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

type historicalTurnCall struct {
	project, key, model, call, input uuid.UUID
	name, prompt                     string
	tokens, credit                   int
}

func TestMentorTurnScopeAndPromptAuditHTTPPostgres(t *testing.T) {
	oldTurn, prunedTurn, partialTurn, repairTurn := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	org := uuid.New()
	var student, mentorA, mentorB uuid.UUID
	var teacherID uuid.UUID
	var tokenA, tokenB, teacherToken string
	a := historicalTurnCall{uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), "Alpha", "Alpha question", 3, 1000}
	b := historicalTurnCall{uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), "Beta", "Beta question", 7, 100}
	c := historicalTurnCall{a.project, a.key, a.model, uuid.New(), uuid.New(), "Alpha", "Partial historical question", 15, 1250}
	d := historicalTurnCall{a.project, a.key, a.model, uuid.New(), uuid.New(), "Alpha", "Repair question", 15, 1250}
	const prunedPrompt = "Historical prompt without call evidence"
	const partialPrompt = "Historical partial prompt with one retained call"
	const repairPrompt = "Repair question"
	f := newUsageHTTPFixture(t, func(f *usageHTTPFixture, migration string) {
		if migration != "0088_gateway_turn_scope.sql" {
			return
		}
		student, _ = f.account(t, "student")
		f.exec(t, `INSERT INTO organizations(id,name,created_at,updated_at) VALUES($1,'Fixture organization',now(),now())`, org)
		f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, student)
		for _, scope := range []historicalTurnCall{a, b} {
			f.exec(t, `INSERT INTO projects(id,organization_id,name,monthly_credit_quota_milli,created_at,updated_at)
				VALUES($1,$2,$3,10000,now(),now())`,
				scope.project, org, scope.name)
			f.exec(t, `INSERT INTO project_members(id,project_id,user_id,monthly_credit_quota_milli,created_at)
				VALUES(gen_random_uuid(),$1,$2,10000,now())`, scope.project, student)
			f.exec(t, `INSERT INTO api_keys(id,project_id,owner_user_id,name,status,key_hash,key_prefix,claimed_at,created_at,updated_at)
				VALUES($1,$2,$3,$4,'active',digest($1::uuid::text,'sha256'),'fixture',now(),now(),now())`,
				scope.key, scope.project, student, scope.name)
			f.exec(t, `INSERT INTO models(id,model_id,display_name,status,credit_multiplier_milli,created_at,updated_at)
				VALUES($1,$2::text,$2::text,'active',1000,now(),now())`, scope.model, scope.name)
			f.exec(t, `INSERT INTO api_key_models(id,api_key_id,model_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`,
				scope.key, scope.model)
		}
		mentorA, tokenA = assignFixtureTurnMentor(t, f, org, a.project)
		mentorB, tokenB = assignFixtureTurnMentor(t, f, org, b.project)
		f.exec(t, `INSERT INTO gateway_call_turns(id,project_id,user_id,api_key_id,model_id,project_name,user_name,
			api_key_name,model_name,root_prompt,root_prompt_bytes,call_count,credit_milli,total_tokens,outcome,started_at,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,'Alpha','Fixture student','Alpha','Alpha',$6,octet_length($6::text),2,1100,10,'succeeded',now(),now(),now()),
			      ($7,$2,$3,$4,$5,'Alpha','Fixture student','Alpha','Alpha',$12,octet_length($12::text),1,1250,15,'succeeded',
				now()-interval '366 days',now()-interval '366 days',now()-interval '366 days'),
			      ($8,$2,$3,$4,$5,'Alpha','Fixture student','Alpha','Alpha',$9,octet_length($9::text),2,2500,30,'succeeded',
				now()-interval '366 days',now()-interval '366 days',now()-interval '366 days'),
			      ($10,$2,$3,$4,$5,'Alpha','Fixture student','Alpha','Alpha',$11,octet_length($11::text),1,1250,15,'succeeded',now(),now(),now())`,
			oldTurn, a.project, student, a.key, a.model, b.prompt, prunedTurn, partialTurn, partialPrompt, repairTurn, repairPrompt,
			prunedPrompt)
		for _, call := range []struct {
			historicalTurnCall
			turn uuid.UUID
		}{
			{historicalTurnCall: a, turn: oldTurn},
			{historicalTurnCall: b, turn: oldTurn},
			{historicalTurnCall: c, turn: partialTurn},
			{historicalTurnCall: d, turn: repairTurn},
		} {
			scope := call.historicalTurnCall
			f.exec(t, `INSERT INTO gateway_calls(id,request_id,month,organization_id,project_id,user_id,api_key_id,model_id,
				organization_name,project_name,user_name,api_key_name,model_name,protocol,request_path,multiplier_milli,
				credit_milli,billing_state,outcome,turn_id,total_tokens,created_at,finalized_at)
				VALUES($1,$1::uuid::text,date_trunc('month',now() AT TIME ZONE 'Asia/Shanghai') AT TIME ZONE 'Asia/Shanghai',$2,$3,$4,$5,$6,'Fixture organization',$7,'Fixture student',$7,$7,
					'openai_responses','/v1/responses',1000,$10,'charged','succeeded',$8,$9,now(),now())`,
				scope.call, org, scope.project, student, scope.key, scope.model, scope.name, call.turn, scope.tokens, scope.credit)
			f.exec(t, `INSERT INTO monitored_inputs(id,call_id,project_id,user_id,source,content,content_bytes,visible,created_at)
				VALUES($1,$2,$3,$4,'input',$5,octet_length($5::text),true,now())`,
				scope.input, scope.call, scope.project, student, scope.prompt)
		}
		f.exec(t, `UPDATE gateway_calls SET beichen_state='charged',beichen_credit_exact=0.1005,credit_milli=100 WHERE id=$1`, b.call)
	})
	if mentorA == uuid.Nil || mentorB == uuid.Nil {
		t.Fatal("fixture did not seed history before the turn scope migration")
	}
	teacherID, teacherToken = f.account(t, "teacher")
	studentToken, _, err := f.manager.IssueAccessToken(student, "student")
	if err != nil {
		t.Fatal(err)
	}

	var splitTurn uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, "SELECT turn_id FROM gateway_calls WHERE id=$1", b.call).Scan(&splitTurn); err != nil {
		t.Fatal(err)
	}
	if splitTurn == oldTurn {
		t.Fatal("legacy cross-project history was not split")
	}
	const turns = "/api/v1/mentor/call-turns"
	const logs = "/api/v1/mentor/call-logs"
	const inputs = "/api/v1/mentor/input-monitor"
	for _, check := range []struct {
		token string
		turn  uuid.UUID
		scope historicalTurnCall
		cost  string
	}{
		{tokenA, oldTurn, a, "1.000"},
		{tokenB, splitTurn, b, "0.1005"},
	} {
		row := readUsageHTTPData[usage.CallTurn](t, f.get(turns+"/"+check.turn.String(), check.token))
		if row.ID != check.turn.String() || row.RootPrompt != check.scope.prompt ||
			row.ModelID != check.scope.name || row.ModelName != check.scope.name || row.ProjectID != check.scope.project.String() ||
			row.APIKeyID != check.scope.key.String() || row.UserID != student.String() ||
			row.CallCount != 1 || row.TotalTokens != int64(check.scope.tokens) || row.Credits != check.cost ||
			len(row.Calls) != 1 || row.Calls[0].ID != check.scope.call.String() {
			t.Fatalf("incorrect migrated turn: %+v", row)
		}
	}
	for _, path := range []string{turns + "/" + splitTurn.String(), inputs + "/" + b.call.String()} {
		expectAuthStatus(t, f.get(path, tokenA), http.StatusNotFound)
	}
	expectAuthStatus(t, f.get(turns+"/"+oldTurn.String(), tokenB), http.StatusNotFound)

	filter := "?project_id=" + a.project.String() + "&user_id=" + student.String() + "&api_key_id=" + a.key.String()
	turnPage := readUsageHTTPData[usage.Page[usage.CallTurn]](t, f.get(turns+filter, tokenA))
	inputPage := readUsageHTTPData[usage.Page[usage.InputMonitorItem]](t, f.get(inputs+filter+"&q=Alpha", tokenA))
	callPage := readUsageHTTPData[usage.Page[usage.CallLog]](t, f.get(logs+filter, tokenA))
	detail := readUsageHTTPData[usage.InputMonitorItem](t, f.get(inputs+"/"+a.call.String(), tokenA))
	turnIDs := map[string]bool{}
	for _, item := range turnPage.Items {
		turnIDs[item.ID] = true
	}
	if len(turnPage.Items) != 4 || !turnIDs[oldTurn.String()] || !turnIDs[prunedTurn.String()] ||
		!turnIDs[partialTurn.String()] || !turnIDs[repairTurn.String()] ||
		len(callPage.Items) != 3 || len(inputPage.Items) != 1 || inputPage.Items[0].CallID != a.call.String() ||
		detail.Content == nil || *detail.Content != a.prompt {
		t.Fatal("mentor's own scoped prompt results are incomplete")
	}

	for _, audit := range []struct {
		kind   string
		target uuid.UUID
		count  int
	}{
		{"turn_list", oldTurn, 4},
		{"turn_detail", oldTurn, 1},
		{"list", a.input, 1},
		{"detail", a.input, 1},
	} {
		var resultCount int
		var contains bool
		var project, user, key string
		var monitorID sql.NullString
		var sanitized bool
		err := f.db.QueryRowContext(f.ctx, `SELECT result_count,result_ids @> jsonb_build_array($3::text),project_id::text,query_scope->>'user_id',
			query_scope->>'api_key_id',monitored_input_id::text,
			NOT (query_scope ? 'q') AND position($4 in query_scope::text)=0
			FROM prompt_access_audits WHERE actor_user_id=$1 AND access_type=$2`, mentorA, audit.kind,
			audit.target.String(), a.prompt).
			Scan(&resultCount, &contains, &project, &user, &key, &monitorID, &sanitized)
		if err != nil || resultCount != audit.count || !contains ||
			project != a.project.String() || user != student.String() || key != a.key.String() || !sanitized ||
			monitorID.Valid != (audit.kind == "detail") || (monitorID.Valid && monitorID.String != a.input.String()) {
			t.Fatalf("missing or incorrect %s audit: %v", audit.kind, err)
		}
	}
	var auditCount int
	if err := f.db.QueryRowContext(f.ctx, "SELECT count(*) FROM prompt_access_audits WHERE actor_user_id=$1", mentorA).
		Scan(&auditCount); err != nil || auditCount != 4 {
		t.Fatalf("denied details changed the successful-read audit count: %d, %v", auditCount, err)
	}
	countAudits := func(mentor uuid.UUID) int {
		t.Helper()
		var count int
		if err := f.db.QueryRowContext(f.ctx, "SELECT count(*) FROM prompt_access_audits WHERE actor_user_id=$1", mentor).
			Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	beforeA, beforeB := countAudits(mentorA), countAudits(mentorB)
	for _, foreign := range []struct {
		token string
		query string
	}{
		{tokenA, "?project_id=" + b.project.String()},
		{tokenB, "?project_id=" + a.project.String()},
	} {
		for _, path := range []string{turns, logs, inputs} {
			response := f.get(path+foreign.query, foreign.token)
			expectAuthStatus(t, response, http.StatusForbidden)
			if !strings.Contains(response.Body.String(), `"code":"FORBIDDEN"`) {
				t.Fatalf("foreign project filter did not return FORBIDDEN: %s", response.Body)
			}
		}
	}
	if afterA, afterB := countAudits(mentorA), countAudits(mentorB); afterA != beforeA || afterB != beforeB {
		t.Fatalf("denied project filters wrote empty audits: A %d->%d, B %d->%d", beforeA, afterA, beforeB, afterB)
	}

	pruned := readUsageHTTPData[usage.CallTurn](t, f.get(turns+"/"+prunedTurn.String(), tokenA))
	if pruned.RootPrompt != prunedPrompt || pruned.RootPromptBytes != int64(len(prunedPrompt)) ||
		pruned.CallCount != 1 || pruned.LinkedCallCount != 0 || pruned.TotalTokens != 15 ||
		pruned.Credits != "1.250" || pruned.Outcome != "succeeded" ||
		!pruned.HistoryReadOnly || !pruned.HistoryScopeUnknown || len(pruned.Calls) != 0 {
		t.Fatalf("pruned history was not exposed read-only: %+v", pruned)
	}
	partial := readUsageHTTPData[usage.CallTurn](t, f.get(turns+"/"+partialTurn.String(), tokenA))
	if partial.RootPrompt != partialPrompt || partial.RootPromptBytes != int64(len(partialPrompt)) ||
		partial.CallCount != 2 || partial.LinkedCallCount != 1 || partial.TotalTokens != 30 ||
		partial.Credits != "2.500" || partial.Outcome != "succeeded" ||
		!partial.HistoryReadOnly || !partial.HistoryScopeUnknown || len(partial.Calls) != 1 ||
		partial.Calls[0].ID != c.call.String() {
		t.Fatalf("partial history was not exposed with its remaining call: %+v", partial)
	}
	for id, prompt := range map[uuid.UUID]string{
		oldTurn: b.prompt, prunedTurn: prunedPrompt, partialTurn: partialPrompt,
	} {
		var archived string
		if err := f.db.QueryRowContext(f.ctx, "SELECT snapshot->>'root_prompt' FROM gateway_call_turn_scope_history WHERE turn_id=$1", id).
			Scan(&archived); err != nil || archived != prompt {
			t.Fatalf("original historical prompt was not preserved: %v", err)
		}
	}
	var historyMonth string
	if err := f.db.QueryRowContext(f.ctx, `SELECT to_char(started_at AT TIME ZONE 'Asia/Shanghai','YYYY-MM')
		FROM gateway_call_turn_legacy_views WHERE turn_id=$1`, prunedTurn).Scan(&historyMonth); err != nil {
		t.Fatal(err)
	}
	var callMonth string
	if err := f.db.QueryRowContext(f.ctx, `SELECT to_char(month AT TIME ZONE 'Asia/Shanghai','YYYY-MM')
		FROM gateway_calls WHERE id=$1`, c.call).Scan(&callMonth); err != nil {
		t.Fatal(err)
	}
	if callMonth == historyMonth {
		t.Fatalf("fixture must keep the surviving call in the current ledger month: %s", callMonth)
	}
	teacherDetail := readUsageHTTPData[usage.TeacherStudentUsageDetail](t,
		f.get("/api/v1/teacher/usage/students/"+student.String()+"?month="+callMonth, teacherToken))
	if len(teacherDetail.HistoricalTurns) != 2 {
		t.Fatalf("teacher detail should list exactly two historical turns: %+v", teacherDetail.HistoricalTurns)
	}
	if len(teacherDetail.Projects) != 2 {
		t.Fatalf("teacher detail lost the current-month billing summary beside the historical turns: projects=%d",
			len(teacherDetail.Projects))
	}
	historicalByID := map[string]usage.CallTurn{}
	for _, turn := range teacherDetail.HistoricalTurns {
		historicalByID[turn.ID] = turn
	}
	for id, prompt := range map[uuid.UUID]string{prunedTurn: prunedPrompt, partialTurn: partialPrompt} {
		turn, ok := historicalByID[id.String()]
		if !ok || turn.RootPrompt != prompt || !turn.HistoryReadOnly || !turn.HistoryScopeUnknown ||
			turn.Credits == "0.000" || (id == prunedTurn && (turn.Credits != "1.250" || turn.TotalTokens != 15 || turn.LinkedCallCount != 0)) ||
			(id == partialTurn && (turn.Credits != "2.500" || turn.TotalTokens != 30 || turn.LinkedCallCount != 1)) {
			t.Fatalf("teacher historical turn missing or incomplete for %s: %+v", id, turn)
		}
	}
	var teacherHistoryAudits int
	var teacherAuditTarget, teacherAuditStudent bool
	if err := f.db.QueryRowContext(f.ctx, `SELECT count(*),
		COALESCE(bool_or(result_ids @> jsonb_build_array($2::text)),false),
		COALESCE(bool_or(query_scope->>'user_id'=$3),false)
		FROM prompt_access_audits WHERE actor_user_id=$1 AND access_type='teacher_history'`,
		teacherID, prunedTurn.String(), student.String()).
		Scan(&teacherHistoryAudits, &teacherAuditTarget, &teacherAuditStudent); err != nil ||
		teacherHistoryAudits != 1 || !teacherAuditTarget || !teacherAuditStudent {
		t.Fatalf("teacher historical prompt audit missing: count=%d target=%t student=%t err=%v",
			teacherHistoryAudits, teacherAuditTarget, teacherAuditStudent, err)
	}
	teacherProjectOnly := readUsageHTTPData[usage.TeacherStudentUsageDetail](t,
		f.get("/api/v1/teacher/usage/students/"+student.String()+"?month="+callMonth+"&project_id="+b.project.String(), teacherToken))
	if len(teacherProjectOnly.HistoricalTurns) != 0 {
		t.Fatalf("teacher project filter leaked another project's historical turns: %+v", teacherProjectOnly.HistoricalTurns)
	}
	teacherCallsPath := "/api/v1/teacher/usage/students/" + student.String() + "/calls?month=" + callMonth +
		"&key_id=" + a.key.String() + "&model_id=" + a.name
	teacherCalls := readUsageHTTPData[usage.TeacherStudentUsageCallsPage](t, f.get(teacherCallsPath, teacherToken))
	teacherCallIDs := map[string]bool{}
	for _, call := range teacherCalls.Items {
		teacherCallIDs[call.ID] = true
	}
	if len(teacherCalls.Items) != 3 || !teacherCallIDs[c.call.String()] {
		t.Fatalf("teacher call list did not return the surviving historical call: %+v", teacherCalls)
	}
	expectAuthStatus(t, f.get(turns+"/"+prunedTurn.String(), teacherToken), http.StatusForbidden)
	expectAuthStatus(t, f.get(turns+"/"+prunedTurn.String(), studentToken), http.StatusForbidden)
	expectAuthStatus(t, f.get("/api/v1/teacher/usage/students/"+student.String()+"?month="+callMonth, tokenA), http.StatusForbidden)
	expectAuthStatus(t, f.get("/api/v1/teacher/usage/students/"+student.String()+"?month="+callMonth, studentToken), http.StatusForbidden)
	expectAuthStatus(t, f.get(teacherCallsPath, tokenA), http.StatusForbidden)
	expectAuthStatus(t, f.get(teacherCallsPath, studentToken), http.StatusForbidden)
	countRepairAudits := func() int {
		t.Helper()
		var count int
		if err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM prompt_access_audits
			WHERE actor_user_id=$1 AND result_ids @> jsonb_build_array($2::text)`,
			mentorA, repairTurn.String()).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	repairAuditsBeforeMove := countRepairAudits()
	f.exec(t, `UPDATE gateway_calls SET project_id=$2,user_id=$3,api_key_id=$4 WHERE id=$1`,
		d.call, b.project, student, b.key)
	f.exec(t, `UPDATE monitored_inputs SET project_id=$2,user_id=$3 WHERE id=$1`,
		d.input, b.project, student)
	expectAuthStatus(t, f.get(turns+"/"+repairTurn.String(), tokenA), http.StatusNotFound)
	expectAuthStatus(t, f.get(logs+"/"+d.call.String(), tokenA), http.StatusNotFound)
	expectAuthStatus(t, f.get(inputs+"/"+d.call.String(), tokenA), http.StatusNotFound)
	repairedCall := readUsageHTTPData[usage.CallLog](t, f.get(logs+"/"+d.call.String(), tokenB))
	repairedInput := readUsageHTTPData[usage.InputMonitorItem](t, f.get(inputs+"/"+d.call.String(), tokenB))
	if repairedCall.ID != d.call.String() || repairedCall.Credits != "1.250" ||
		repairedInput.Content == nil || *repairedInput.Content != repairPrompt {
		t.Fatalf("corrected call was not visible in its new scope: call=%+v input=%+v", repairedCall, repairedInput)
	}
	if repairAuditsAfterMove := countRepairAudits(); repairAuditsAfterMove != repairAuditsBeforeMove {
		t.Fatalf("detached old turn wrote a prompt audit: %d -> %d", repairAuditsBeforeMove, repairAuditsAfterMove)
	}
	for _, check := range []struct {
		scope historicalTurnCall
		want  uuid.UUID
	}{{a, oldTurn}, {b, splitTurn}} {
		call, err := usage.NewStore(f.db).Reserve(f.ctx, check.scope.key, check.scope.model, uuid.NewString(), "openai_responses",
			"/v1/responses", "", "", usage.CallCorrelation{ClientTurnRef: strings.ToUpper(oldTurn.String()), QuestionState: usage.QuestionContinue})
		if err != nil || call.TurnID != check.want || call.CallIndex != 2 {
			t.Fatalf("legacy client reference did not continue its own turn: %s/%d, %v", call.TurnID, call.CallIndex, err)
		}
	}
	for _, check := range []struct {
		scope historicalTurnCall
		own   bool
	}{{a, true}, {b, false}} {
		call, err := usage.NewStore(f.db).Reserve(f.ctx, check.scope.key, check.scope.model, uuid.NewString(), "openai_responses",
			"/v1/responses", "", "", usage.CallCorrelation{PinnedTurnID: oldTurn, QuestionState: usage.QuestionContinue})
		if err != nil || (call.TurnID == oldTurn) != check.own {
			t.Fatalf("server turn pin ignored scope: %s, %v", call.TurnID, err)
		}
	}

	for field, wrong := range map[string]uuid.UUID{"project_id": b.project, "user_id": mentorA, "api_key_id": b.key} {
		f.exec(t, "UPDATE gateway_calls SET "+field+"=$2 WHERE id=$1", a.call, wrong)
		var turn uuid.NullUUID
		var credits int64
		if err := f.db.QueryRowContext(f.ctx, "SELECT turn_id,credit_milli FROM gateway_calls WHERE id=$1", a.call).
			Scan(&turn, &credits); err != nil || turn.Valid || credits != 1000 {
			t.Fatalf("legacy %s update lost the call or kept a stale turn: turn=%v credits=%d err=%v",
				field, turn, credits, err)
		}
	}
	f.exec(t, `UPDATE gateway_calls SET project_id=$2,user_id=$3,api_key_id=$4,turn_id=$5 WHERE id=$1`,
		a.call, a.project, student, a.key, oldTurn)
	f.exec(t, "UPDATE monitored_inputs SET project_id=$2 WHERE id=$1", b.input, a.project)
	for _, token := range []string{tokenA, tokenB} {
		expectAuthStatus(t, f.get(inputs+"/"+b.call.String(), token), http.StatusNotFound)
	}
	f.exec(t, "UPDATE monitored_inputs SET project_id=$2,user_id=$3 WHERE id=$1", b.input, b.project, mentorA)
	expectAuthStatus(t, f.get(inputs+"/"+b.call.String(), tokenB), http.StatusNotFound)
	bInputPage := readUsageHTTPData[usage.Page[usage.InputMonitorItem]](t, f.get(inputs, tokenB))
	if len(bInputPage.Items) != 1 || bInputPage.Items[0].CallID != d.call.String() {
		t.Fatalf("scoped input list included an inconsistent row: %+v", bInputPage.Items)
	}

	// A write failure must prevent both previews and complete text from leaving the store.
	f.exec(t, "ALTER TABLE prompt_access_audits ADD CONSTRAINT deny_fixture_audits CHECK (false) NOT VALID")
	for _, path := range []string{turns + filter, turns + "/" + oldTurn.String(), inputs + filter, inputs + "/" + a.call.String()} {
		w := f.get(path, tokenA)
		expectAuthStatus(t, w, http.StatusInternalServerError)
		if strings.Contains(w.Body.String(), a.prompt) {
			t.Fatal("prompt was returned after its audit write failed")
		}
	}
	teacherDenied := f.get("/api/v1/teacher/usage/students/"+student.String()+"?month="+callMonth, teacherToken)
	expectAuthStatus(t, teacherDenied, http.StatusServiceUnavailable)
	if strings.Contains(teacherDenied.Body.String(), prunedPrompt) {
		t.Fatal("teacher historical prompt was returned after its audit write failed")
	}
}

func assignFixtureTurnMentor(t *testing.T, f *usageHTTPFixture, org, project uuid.UUID) (uuid.UUID, string) {
	t.Helper()
	user, _ := f.account(t, "student")
	f.exec(t, `INSERT INTO mentor_profiles(id,user_id,created_at,updated_at) VALUES(gen_random_uuid(),$1,now(),now())`, user)
	f.exec(t, `INSERT INTO organization_members(id,organization_id,user_id,created_at) VALUES(gen_random_uuid(),$1,$2,now())`, org, user)
	f.exec(t, `INSERT INTO project_mentor_assignments(project_id,user_id) VALUES($1,$2)`, project, user)
	token, _, err := f.manager.IssueAccessToken(user, "mentor")
	if err != nil {
		t.Fatal(err)
	}
	return user, token
}
