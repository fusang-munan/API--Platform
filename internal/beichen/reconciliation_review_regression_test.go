package beichen

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	security "github.com/starprince1234/Nebula-api/internal/infrastructure/crypto"
)

func TestReconciliationSeparatesLegacyBalanceFromUSDPostgres(t *testing.T) {
	ctx, tx := reconciliationTestTransaction(t)
	provider, credential := uuid.New(), uuid.New()
	execTestSQL(t, ctx, tx, "INSERT INTO providers VALUES($1,$2,'active')", provider, origin)
	execTestSQL(t, ctx, tx, `INSERT INTO provider_credentials(id,provider_id,label,created_at,status)
VALUES($1,$2,'currency fixture','2026-11-20 00:00+08','active')`, credential, provider)
	execTestSQL(t, ctx, tx, `INSERT INTO beichen_daily_usage(provider_id,credential_id,day,model,requests,
input_tokens,output_tokens,billed_upstream_micros,source,actor_id)
VALUES($1,$2,'2026-11-28','same-model',2,28,8,3534600,'export',$3)`,
		provider, credential, reportImportActor)
	execTestSQL(t, ctx, tx, `INSERT INTO beichen_usage_checkpoints(credential_id,revision,upstream_key_id,
upstream_user_id,confirmed_through)
VALUES($1,'2026-11-20 00:00+08',101,121,'2026-11-28 00:00+08')`, credential)
	execTestSQL(t, ctx, tx, `INSERT INTO beichen_upstream_usage_rows(upstream_user_id,row_id,upstream_key_id,
provider_id,credential_id,channel,model,occurred_at,actual_cost,currency,billing_type,cost_details,input_tokens,output_tokens)
VALUES(121,510,101,$1,$2,'G3','same-model','2026-11-27 01:00+08',0.25,'USD',0,'{}',11,4)`,
		provider, credential)

	now := time.Date(2026, 11, 29, 12, 0, 0, 0, beijing)
	period, _ := reportPeriod("all", now)
	report, err := readReconciliation(ctx, tx, provider, period, now)
	if err != nil {
		t.Fatal(err)
	}
	side := report.Totals.Upstream
	if side.Requests != 3 || !side.MixedUnits || side.ActualCost != nil || side.Unit != nil || report.Totals.Money.ActualYuan != nil {
		t.Fatalf("USD and Beichen balance were summed: %+v / %+v", side, report.Totals.Money)
	}
	amounts := map[string]string{}
	for _, amount := range side.AmountsByUnit {
		if amount.Unit != nil && amount.ActualCost != nil {
			amounts[*amount.Unit] = *amount.ActualCost
		}
	}
	if amounts["USD"] != "3.5346" || amounts["CNY"] != "0.25" || len(amounts) != 2 {
		t.Fatalf("wrong original currency breakdown: %v", amounts)
	}
}

func TestReconciliationDedupesWebsiteKeyAcrossCredentialsPostgres(t *testing.T) {
	ctx, tx := reconciliationTestTransaction(t)
	provider, first, second := uuid.New(), uuid.New(), uuid.New()
	execTestSQL(t, ctx, tx, "INSERT INTO providers VALUES($1,$2,'active')", provider, origin)
	execTestSQL(t, ctx, tx, `INSERT INTO provider_credentials(id,provider_id,label,created_at,status)
VALUES($1,$3,'original','2026-11-20 00:00+08','inactive'),
       ($2,$3,'successor','2026-11-21 00:00+08','active')`, first, second, provider)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, beijing)
	for _, credential := range []uuid.UUID{first, second} {
		seedVerifiedKeyDay(t, ctx, tx, credential, 81, "2026-11-20", now, "USD",
			`{"requests":1,"actual_cost":0.75}`, `[{"model":"audit-original","requests":1,"actual_cost":0.75}]`)
	}
	period, _ := reportPeriod("all", now)
	report, err := readReconciliation(ctx, tx, provider, period, now)
	if err != nil {
		t.Fatal(err)
	}
	if report.Totals.Upstream.Requests != 1 || reportDecimal(report.Totals.Upstream.ActualCost) != "0.75" ||
		report.Totals.Upstream.Unit == nil || *report.Totals.Upstream.Unit != "USD" {
		t.Fatalf("one website Key day was counted under two credentials: %+v", report.Totals.Upstream)
	}
	execTestSQL(t, ctx, tx, `INSERT INTO beichen_daily_usage(provider_id,credential_id,day,model,requests,
billed_upstream_micros,source,actor_id) VALUES
($1,$2,'2026-11-20','audit-original',1,900000,'csv',$4),
($1,$3,'2026-11-20','audit-original',1,900000,'csv',$4)`, provider, first, second, reportImportActor)
	report, err = readReconciliation(ctx, tx, provider, period, now)
	if err != nil || report.Totals.Upstream.Requests != 1 || reportDecimal(report.Totals.Upstream.ActualCost) != "0.9" {
		t.Fatalf("duplicate imports under two credentials were counted twice: %+v / %v", report.Totals.Upstream, err)
	}
}

func TestUpstreamArchiveIsolatesMalformedRowsPostgres(t *testing.T) {
	ctx, db, provider, teacher, keys := newActionsPostgres(t)
	credential := keys[2]
	manager, err := security.NewManager(make([]byte, 32), make([]byte, 32), make([]byte, 32), make([]byte, 32), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, manager)
	s.now = func() time.Time { return time.Date(2026, 11, 22, 12, 0, 0, 0, beijing) }
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO beichen_provision_channels(credential_id,channel,key_fingerprint,discover_ids)
VALUES($1,'G3',sha256('archive-isolation'::bytea),false)`, credential)
	key := int64(42)
	if err := s.SetPanelAccess(ctx, provider, credential, teacher, PanelAccessInput{
		Enabled: true, GroupID: 3, UpstreamKeyID: &key, Token: "archive-isolation-panel",
	}); err != nil {
		t.Fatal(err)
	}
	goodFirst := receiptFixture(s.now().AddDate(0, 0, -2), 3001, "clean-earlier-day")
	goodLast := receiptFixture(s.now().AddDate(0, 0, -1), 3003, "clean-later-day")
	goodFirst.ActualCost, goodLast.ActualCost = json.RawMessage("0.25"), json.RawMessage("0.75")
	bad := receiptFixture(s.now().AddDate(0, 0, -2).Add(time.Minute), 3002, "bad-cost")
	bad.ActualCost = json.RawMessage(`"malformed"`)
	badMode := true
	s.client.Transport = receiptTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "beichenapi.com" || req.URL.Path != "/api/v1/usage" ||
			req.URL.Query().Get("api_key_id") != "42" {
			return nil, errors.New("unexpected archive request")
		}
		if !badMode {
			bad.ActualCost = json.RawMessage("null")
		}
		items, err := json.Marshal([]receiptRow{goodFirst, bad, goodLast})
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(map[string]any{"code": 0, "data": map[string]any{
			"items": json.RawMessage(items), "total": 3, "page": 1, "page_size": receiptPageSize, "pages": 1,
		}})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	if err := s.archiveUsage(ctx); err != nil {
		t.Fatal(err)
	}
	var rows, attempts int
	var reason string
	var caughtUp bool
	if err := db.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM beichen_upstream_usage_rows WHERE credential_id=$1 AND row_id IN (3001,3003)),
attempts,reason_code,caught_up FROM beichen_page_rejections r
JOIN beichen_usage_checkpoints c USING (credential_id)
WHERE r.credential_id=$1 AND r.resolved_at IS NULL`, credential).Scan(&rows, &attempts, &reason, &caughtUp); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || attempts != 1 || reason != "invalid_actual_cost" || caughtUp {
		t.Fatalf("valid rows or rejection reason incorrect: rows=%d attempts=%d reason=%s caught_up=%t", rows, attempts, reason, caughtUp)
	}
	report, err := s.Reconciliation(ctx, provider, "all", s.now())
	if err != nil || report.Coverage.RejectedRows != 1 || len(report.Coverage.RejectionReasons) != 1 ||
		report.Coverage.RejectionReasons[0] != "invalid_actual_cost" {
		t.Fatalf("rejection reason missing from reconciliation: %+v / %v", report.Coverage, err)
	}
	exec("UPDATE beichen_usage_checkpoints SET retry_at=NULL WHERE credential_id=$1", credential)
	if err := s.archiveUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM beichen_upstream_usage_rows WHERE credential_id=$1 AND row_id IN (3001,3003)),
attempts,caught_up FROM beichen_page_rejections r JOIN beichen_usage_checkpoints c USING (credential_id)
WHERE r.credential_id=$1 AND r.resolved_at IS NULL`, credential).Scan(&rows, &attempts, &caughtUp); err != nil || rows != 2 || attempts != 2 || caughtUp {
		t.Fatalf("unchanged malformed row was not retried: rows=%d attempts=%d caught_up=%t err=%v",
			rows, attempts, caughtUp, err)
	}
	badMode = false
	exec("UPDATE beichen_usage_checkpoints SET retry_at=NULL WHERE credential_id=$1", credential)
	if err := s.archiveUsage(ctx); err != nil {
		t.Fatal(err)
	}
	var total, unresolved int
	var resolved bool
	if err := db.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM beichen_upstream_usage_rows WHERE credential_id=$1 AND row_id IN (3001,3002,3003)),
(SELECT count(*) FROM beichen_page_rejections WHERE credential_id=$1 AND resolved_at IS NULL),
(SELECT bool_and(resolved_at IS NOT NULL) FROM beichen_page_rejections WHERE credential_id=$1)`, credential).
		Scan(&total, &unresolved, &resolved); err != nil || total != 3 || unresolved != 0 || !resolved {
		t.Fatalf("automatic replay did not resolve the malformed row: total=%d unresolved=%d resolved=%t err=%v",
			total, unresolved, resolved, err)
	}
	report, err = s.Reconciliation(ctx, provider, "all", s.now())
	if err != nil || report.Coverage.RejectedRows != 0 || len(report.Coverage.RejectionReasons) != 0 {
		t.Fatalf("resolved rejection remained visible: %+v / %v", report.Coverage, err)
	}
}
