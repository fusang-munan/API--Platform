package beichen

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestReconciliationPostgresExportDoesNotConvertUSD(t *testing.T) {
	ctx, tx := reconciliationTestTransaction(t)
	provider, credential := uuid.New(), uuid.New()
	execTestSQL(t, ctx, tx, "INSERT INTO providers VALUES($1,$2,'active')", provider, origin)
	execTestSQL(t, ctx, tx, `INSERT INTO provider_credentials(id,provider_id,label,created_at,status)
VALUES($1,$2,$3,'2026-11-18 00:00+08','active')`, credential, provider, exportFixtureLabel)
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, beijing)
	s := New(nil, nil)
	s.now = func() time.Time { return now }
	rows, label, err := parseUsageExportText(usageExportFixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveImportedUsage(ctx, tx, provider, credential, uuid.MustParse(reportImportActor), label, rows); err != nil {
		t.Fatal(err)
	}
	period, _ := reportPeriod("month", now)
	report, err := readReconciliation(ctx, tx, provider, period, now)
	if err != nil {
		t.Fatal(err)
	}
	totals := report.Totals
	if totals.Upstream.Requests != 3 || reportDecimal(totals.Upstream.ActualCost) != "0.000002" ||
		reportDecimal(totals.Upstream.Unit) != "USD" || totals.Money.ActualYuan != nil || totals.Money.MarginYuan != nil ||
		totals.Money.MarginAvailable || report.ComparableOnly != nil || report.Coverage.SyncedDays != 0 {
		t.Fatalf("USD evidence was converted or accepted as a fully verified day: %+v / %+v", totals, report.Coverage)
	}
}

func TestReconciliationPostgresCorrectsOnlyOneSnapshotModel(t *testing.T) {
	for _, tc := range []struct {
		name, dayTotal, wantTotal string
		synced                    int64
	}{
		{"complete breakdown", "0.75", "1", 1},
		{"incomplete breakdown", "1.75", "<null>", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, tx := reconciliationTestTransaction(t)
			provider, credential := uuid.New(), uuid.New()
			execTestSQL(t, ctx, tx, "INSERT INTO providers VALUES($1,$2,'active')", provider, origin)
			execTestSQL(t, ctx, tx, `INSERT INTO provider_credentials(id,provider_id,label,created_at,status)
VALUES($1,$2,'fixture','2026-11-18 00:00+08','active')`, credential, provider)
			now := time.Date(2026, 11, 19, 12, 0, 0, 0, beijing)
			seedVerifiedKeyDay(t, ctx, tx, credential, 41, "2026-11-18", now, "CNY",
				`{"requests":3,"actual_cost":`+tc.dayTotal+`}`,
				`[{"model":"corrected","requests":1,"input_tokens":3,"actual_cost":0.25},
                   {"model":"untouched","requests":2,"input_tokens":60,"actual_cost":0.50}]`)
			execTestSQL(t, ctx, tx, `INSERT INTO beichen_daily_usage(provider_id,credential_id,day,model,requests,input_tokens,billed_upstream_micros,source,actor_id)
VALUES($1,$2,'2026-11-18','corrected',1,5,500000,'csv',$3)`, provider, credential, reportImportActor)
			period, _ := reportPeriod("all", now)
			report, err := readReconciliation(ctx, tx, provider, period, now)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Models) != 2 || report.Models[1].Model != "untouched" || report.Models[1].Upstream.InputTokens != 60 ||
				report.Totals.Upstream.Requests != 3 || reportDecimal(report.Totals.Money.ActualYuan) != tc.wantTotal ||
				report.Coverage.SyncedDays != tc.synced {
				t.Fatalf("correction lost a website model or misreported coverage: %+v", report)
			}
		})
	}
}

func TestReconciliationPostgresKeepsOriginalWebsiteKeysAfterRotation(t *testing.T) {
	ctx, tx := reconciliationTestTransaction(t)
	provider, credential := uuid.New(), uuid.New()
	execTestSQL(t, ctx, tx, "INSERT INTO providers VALUES($1,$2,'active')", provider, origin)
	execTestSQL(t, ctx, tx, `INSERT INTO provider_credentials(id,provider_id,label,created_at,status,updated_at)
VALUES($1,$2,'fixture','2026-11-17 00:00+08','active','2026-11-17 00:00+08')`, credential, provider)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, beijing)
	seedVerifiedKeyDay(t, ctx, tx, credential, 41, "2026-11-17", now, "CNY", `{"requests":1,"actual_cost":0.1}`,
		`[{"model":"old-snapshot","requests":1,"actual_cost":0.1}]`)
	execTestSQL(t, ctx, tx, `INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,upstream_user_id,confirmed_through)
VALUES($1,'2026-11-17 00:00+08',41,13,'2026-11-19 00:00+08')`, credential)
	execTestSQL(t, ctx, tx, `INSERT INTO beichen_upstream_usage_rows(upstream_user_id,row_id,upstream_key_id,
provider_id,credential_id,channel,model,occurred_at,actual_cost,currency,billing_type,cost_details)
VALUES(13,1,41,$1,$2,'fixture','old-archive','2026-11-18 00:00+08',0.2,'CNY',0,'{}')`, provider, credential)
	// The same encrypted credential can acquire a different website Key ID.
	seedVerifiedKeyDay(t, ctx, tx, credential, 42, "2026-11-17", now, "CNY", `{"requests":1,"actual_cost":0.3}`,
		`[{"model":"rebound-snapshot","requests":1,"actual_cost":0.3}]`)
	execTestSQL(t, ctx, tx, `UPDATE provider_credentials SET updated_at='2026-11-19 00:00+08',
credential_ciphertext='rotated-fixture' WHERE id=$1`, credential)
	execTestSQL(t, ctx, tx, `INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,upstream_user_id,page)
VALUES($1,'2026-11-19 00:00+08',43,13,1)`, credential)
	seedVerifiedKeyDay(t, ctx, tx, credential, 43, "2026-11-19", now, "CNY", `{"requests":1,"actual_cost":0.4}`,
		`[{"model":"new-snapshot","requests":1,"actual_cost":0.4}]`)
	period, _ := reportPeriod("all", now)
	report, err := readReconciliation(ctx, tx, provider, period, now)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := map[string]int64{"old-snapshot": 41, "old-archive": 41, "rebound-snapshot": 42, "new-snapshot": 43}
	if len(report.Models) != len(wantIDs) || len(report.Keys) != 1 || report.Totals.Upstream.Requests != 4 ||
		reportDecimal(report.Totals.Money.ActualYuan) != "1" || !reflect.DeepEqual(report.Keys[0].Upstream.WebsiteKeyIDs, []int64{41, 42, 43}) {
		t.Fatalf("old Key evidence disappeared or doubled after rotation: %+v", report)
	}
	wantRequests := map[int64]int64{41: 2, 42: 1, 43: 1}
	wantAmounts := map[int64]string{41: "0.3", 42: "0.3", 43: "0.4"}
	for _, key := range report.Keys[0].Upstream.WebsiteKeys {
		if key.Requests != wantRequests[key.WebsiteKeyID] || len(key.Amounts) != 1 ||
			reportDecimal(key.Amounts[0].ActualCost) != wantAmounts[key.WebsiteKeyID] {
			t.Errorf("wrong historical subtotal: %+v", key)
		}
		delete(wantRequests, key.WebsiteKeyID)
	}
	if len(wantRequests) != 0 {
		t.Errorf("missing historical subtotals: %v", wantRequests)
	}
	for _, model := range report.Models {
		if !reflect.DeepEqual(model.Upstream.WebsiteKeyIDs, []int64{wantIDs[model.Model]}) {
			t.Errorf("changed original Key for %s: %v", model.Model, model.Upstream.WebsiteKeyIDs)
		}
	}
}

func TestReconciliationPostgresLegacyAndExactCreditsAgreeWithModelReport(t *testing.T) {
	ctx, tx := reconciliationTestTransaction(t)
	provider, credential := uuid.New(), uuid.New()
	execTestSQL(t, ctx, tx, "INSERT INTO providers VALUES($1,$2,'active')", provider, origin)
	execTestSQL(t, ctx, tx, `INSERT INTO provider_credentials(id,provider_id,label,created_at)
VALUES($1,$2,'fixture','2026-11-20 00:00+08')`, credential, provider)
	call := reportCallFixture{provider: provider, credential: credential, project: uuid.New(), user: uuid.New(), key: uuid.New(),
		model: "old", sent: "2026-11-20T01:00:00+08:00", protocol: "anthropic", credits: "0", multiplier: "1", legacy: true}
	insertReportCall(t, ctx, tx, call)
	execTestSQL(t, ctx, tx, "UPDATE gateway_calls SET beichen_state=NULL,beichen_credit_exact=NULL,billing_state='charged',credit_milli=400")
	call.model, call.legacy, call.state, call.credits = "exact", false, "charged", "2.7500001"
	insertReportCall(t, ctx, tx, call)
	execTestSQL(t, ctx, tx, "UPDATE gateway_calls SET student_credits=2.7500001,credit_milli=2750 WHERE beichen_state='charged'")
	call.model, call.state, call.credits = "pending", "pending_review", "1000"
	insertReportCall(t, ctx, tx, call)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, beijing)
	period, _ := reportPeriod("day", now)
	models, err := readModelUsage(ctx, tx, &provider, period)
	if err != nil {
		t.Fatal(err)
	}
	report, err := readReconciliation(ctx, tx, provider, period, now)
	if err != nil || report.Totals.Local.Credits != "3.1500001" || report.Totals.Local.Credits != models.Totals.Credits ||
		report.Totals.Money.StudentYuan != "0.031500001" {
		t.Fatalf("different settled credits: interval=%s models=%s: %v", report.Totals.Local.Credits, models.Totals.Credits, err)
	}
}

func TestReconciliationPostgresRequiresUniqueKeyModelAndTime(t *testing.T) {
	ctx, tx := reconciliationTestTransaction(t)
	provider, credential := uuid.New(), uuid.New()
	execTestSQL(t, ctx, tx, "INSERT INTO providers VALUES($1,$2,'active')", provider, origin)
	execTestSQL(t, ctx, tx, `INSERT INTO provider_credentials(id,provider_id,label,created_at)
VALUES($1,$2,'fixture','2026-11-20 00:00+08')`, credential, provider)
	start, _ := dayStart("2026-11-20")
	sent := start.Add(time.Hour)
	for index, tc := range []struct {
		model, websiteModel string
		key                 int
		when                time.Duration
		rows, calls         int
	}{
		{"unique", "UNIQUE", 41, -2 * time.Second, 1, 1},
		{"wrong-key", "wrong-key", 42, 0, 1, 1},
		{"wrong-model", "other-model", 41, 0, 1, 1},
		{"wrong-time", "wrong-time", 41, -3 * time.Second, 1, 1},
		{"duplicate-rows", "duplicate-rows", 41, 0, 2, 1},
		{"duplicate-calls", "duplicate-calls", 41, 0, 1, 2},
	} {
		call, response := uuid.New(), uuid.New()
		execTestSQL(t, ctx, tx, `INSERT INTO gateway_calls(id,provider_id,beichen_dispatch_credential_id,beichen_dispatch_kind,
 beichen_dispatch_model,beichen_receipt_response_id,beichen_receipt_api_key_id,beichen_state,sent_at,finalized_at)
SELECT CASE WHEN n=1 THEN $1::uuid ELSE gen_random_uuid() END,$2,$3,'beichen',$4,$5,41,'pending_review',$6,$6
FROM generate_series(1,$7::int) n`, call, provider, credential, tc.model, response, sent, tc.calls)
		execTestSQL(t, ctx, tx, `INSERT INTO beichen_receipt_response_claims(response_id,first_call_id) VALUES($1,$2)`, response, call)
		execTestSQL(t, ctx, tx, `INSERT INTO beichen_upstream_usage_rows(upstream_user_id,row_id,upstream_key_id,
 provider_id,credential_id,channel,model,occurred_at,request_id,cost_details)
SELECT 13,$1::bigint+n,$2,$3,$4,'fixture',$5,$6,'client:'||$7::text,'{}'
FROM generate_series(1,$8::int) n`, (index+1)*10, tc.key, provider, credential, tc.websiteModel, sent.Add(tc.when), response, tc.rows)
	}
	page, err := readUnmatchedUpstream(ctx, tx, provider, &start, start.AddDate(0, 0, 1), nil, unmatchedScopeObserved, "")
	if err != nil || len(page.Rows) != 7 || page.Total != 7 {
		t.Fatalf("invalid unmatched result: %+v, %v", page, err)
	}
	for _, row := range page.Rows {
		if row.Model == "UNIQUE" {
			if reportDecimal(row.LocalSource) != "unique_claim" || reportDecimal(row.LocalStatus) != "pending_review" || row.WebsiteKeyID != 41 {
				t.Errorf("unique candidate lost its claim: %+v", row)
			}
		} else if row.LocalSource != nil || row.LocalStatus != nil {
			t.Errorf("unqualified or ambiguous candidate was claimed: %+v", row)
		}
	}
}
