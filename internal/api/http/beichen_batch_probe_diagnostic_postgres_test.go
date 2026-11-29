package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBeichenBatchProbeDiagnosticsKeepSingleRouteCodesHTTPPostgres(t *testing.T) {
	f := newUsageHTTPFixture(t)
	_, token := f.account(t, "teacher")
	var provider uuid.UUID
	if err := f.db.QueryRowContext(f.ctx, `SELECT id FROM providers
WHERE lower(btrim(base_url)) IN ('https://api.beichenapi.com','https://api.beichenapi.com/','https://api.beichenapi.com/v1','https://api.beichenapi.com/v1/')`).
		Scan(&provider); err != nil {
		t.Fatal(err)
	}
	credential := uuid.New()
	ciphertext, err := f.manager.EncryptCredential("probe-diagnostic-key")
	if err != nil {
		t.Fatal(err)
	}
	const upstream = "review-probe-404"
	f.exec(t, `INSERT INTO provider_credentials(id,provider_id,label,credential_ciphertext,created_at,updated_at)
VALUES($1,$2,'probe diagnostic',$3,now(),now())`, credential, provider, ciphertext)
	f.exec(t, `INSERT INTO beichen_datasets(credential_id,kind,last_success)
VALUES($1,'catalog',clock_timestamp()),($1,'billing',clock_timestamp())`, credential)
	f.exec(t, `INSERT INTO provider_model_catalog
(id,provider_id,credential_id,model_id,raw_entry,supported_protocols,last_seen_at,synced_at,created_at,updated_at)
VALUES(gen_random_uuid(),$1,$2,$3::text,jsonb_build_object('id',$3::text),ARRAY['openai_responses']::text[],
clock_timestamp(),clock_timestamp(),now(),now())`, provider, credential, upstream)
	f.exec(t, `INSERT INTO upstream_probes(provider_id,credential_id,model,protocol,status_code,error_code,duration_ms,checked_at,detail)
VALUES($1,$2,$3,'openai_responses',404,'http_error',2,clock_timestamp(),
jsonb_build_object('failure_code','endpoint_unsupported'))`, provider, credential, upstream)

	overview := f.get("/api/v1/teacher/providers/"+provider.String()+"/beichen?day=2026-11-29", token)
	if overview.Code != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", overview.Code, overview.Body.String())
	}
	var overviewEnvelope struct {
		Data struct {
			ModelCatalog []struct {
				Model    string `json:"model"`
				Blockers []struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"blockers"`
			} `json:"model_catalog"`
		} `json:"data"`
	}
	if err := json.Unmarshal(overview.Body.Bytes(), &overviewEnvelope); err != nil {
		t.Fatal(err)
	}
	var preview *struct {
		Model    string `json:"model"`
		Blockers []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"blockers"`
	}
	for i := range overviewEnvelope.Data.ModelCatalog {
		if overviewEnvelope.Data.ModelCatalog[i].Model == upstream {
			preview = &overviewEnvelope.Data.ModelCatalog[i]
			break
		}
	}
	probeBlocked := false
	if preview != nil {
		for _, blocker := range preview.Blockers {
			probeBlocked = probeBlocked || blocker.Code == "probe_failed" &&
				strings.Contains(blocker.Message, "探活失败") &&
				strings.Contains(blocker.Message, "HTTP 404")
		}
	}
	if !probeBlocked {
		t.Fatalf("overview preview lost probe evidence: %+v", preview)
	}

	base := "/api/v1/teacher/providers/" + provider.String() + "/beichen/models"
	batch := writeProviderRoutingHTTP(f, token, http.MethodPost, base+"/enable-batch",
		`{"models":["`+upstream+`","missing-probe-diagnostic"]}`)
	if batch.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%s", batch.Code, batch.Body.String())
	}
	var batchEnvelope struct {
		Data struct {
			Skipped []struct {
				Model   string         `json:"model"`
				Reason  string         `json:"reason"`
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Details map[string]any `json:"details"`
			} `json:"skipped"`
		} `json:"data"`
	}
	if err := json.Unmarshal(batch.Body.Bytes(), &batchEnvelope); err != nil {
		t.Fatal(err)
	}
	if len(batchEnvelope.Data.Skipped) != 2 ||
		batchEnvelope.Data.Skipped[0].Model != upstream ||
		batchEnvelope.Data.Skipped[0].Reason != "route_not_ready" ||
		batchEnvelope.Data.Skipped[0].Code != "probe_failed" ||
		!strings.Contains(batchEnvelope.Data.Skipped[0].Message, "探活失败") ||
		!strings.Contains(batchEnvelope.Data.Skipped[0].Message, "HTTP 404") ||
		batchEnvelope.Data.Skipped[1].Model != "missing-probe-diagnostic" ||
		batchEnvelope.Data.Skipped[1].Reason != "not_found" {
		t.Fatalf("probe failure lost its route or leaked into the next item: %+v", batchEnvelope.Data.Skipped)
	}
	assertProbeDiagnosticDetails(t, batchEnvelope.Data.Skipped[0].Details, false)

	single := writeProviderRoutingHTTP(f, token, http.MethodPost, base+"/enable",
		`{"model":"`+upstream+`"}`)
	if single.Code != http.StatusBadRequest {
		t.Fatalf("single status=%d body=%s", single.Code, single.Body.String())
	}
	var failure struct {
		Error struct {
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(single.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	assertProbeDiagnosticDetails(t, failure.Error.Details, true)
}

func assertProbeDiagnosticDetails(t *testing.T, details map[string]any, codeInDetails bool) {
	t.Helper()
	if codeInDetails && details["code"] != "probe_failed" {
		t.Fatalf("probe blocker code lost: %+v", details)
	}
	codes, ok := details["probe_codes"].([]any)
	if !ok || len(codes) != 1 || codes[0] != "model_probe_404" {
		t.Fatalf("probe code lost: %+v", details["probe_codes"])
	}
	failures, ok := details["probe_failures"].([]any)
	if !ok || len(failures) != 1 {
		t.Fatalf("probe evidence lost: %+v", details["probe_failures"])
	}
	failure, ok := failures[0].(map[string]any)
	if !ok || failure["protocol"] != "openai_responses" || failure["error_code"] != "http_error" ||
		failure["failure_code"] != "endpoint_unsupported" || failure["status_code"] != float64(http.StatusNotFound) {
		t.Fatalf("unexpected probe evidence: %+v", failure)
	}
}
