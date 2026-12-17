package beichen

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBeichenCrawlFixture(t *testing.T) {
	fixture, err := os.ReadFile("testdata/website-directory.json")
	if err != nil {
		t.Fatal(err)
	}
	// Independently count the raw names before exercising the production parser.
	var raw struct {
		Data []struct {
			Platforms []map[string]json.RawMessage `json:"platforms"`
		} `json:"data"`
	}
	if err := json.Unmarshal(fixture, &raw); err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{}
	for _, channel := range raw.Data {
		for _, platform := range channel.Platforms {
			for _, field := range []string{"models", "supported_models"} {
				if platform[field] == nil {
					continue
				}
				var models []struct {
					Name string
					ID   json.RawMessage
				}
				if err := json.Unmarshal(platform[field], &models); err != nil {
					t.Fatal(err)
				}
				for _, model := range models {
					name := model.Name
					if name == "" {
						if err := json.Unmarshal(model.ID, &name); err != nil {
							t.Fatal(err)
						}
					}
					expected[name] = true
				}
			}
		}
	}
	report, err := New(nil, nil).CrawlDirectory(context.Background(), CrawlOptions{Fixture: fixture})
	if err != nil || !report.Complete || report.Source != "fixture" || report.KeyMatching != "not_checked" ||
		report.PlatformCount != 9 || report.GroupCount != 5 || report.ModelCount != 20 ||
		report.ExpectedModelCount != len(expected) || len(report.Models) != len(expected) || len(report.Failures) != 0 {
		t.Fatalf("invalid report counts or status: %+v, %v", report.CrawlRun, err)
	}
	for _, model := range report.Models {
		if !expected[model.Name] {
			t.Fatalf("unexpected or duplicate model %q", model.Name)
		}
		delete(expected, model.Name)
	}
	model := crawlTestModel(t, report, "grok-4.1")
	if len(model.Sources) != 2 || model.Sources[0].Groups[0].ID != 27 || model.Sources[1].Groups[0].ID != 28 {
		t.Fatalf("duplicate model lost group sources: %+v", model)
	}
	price := crawlTestModel(t, report, "grok-4.2").Sources[0]
	if !price.PriceComplete || !slices.Equal(price.IgnoredFields, []string{"per_request_price"}) {
		t.Fatalf("zero rates or ignored pricing field lost: %+v", price)
	}
	for _, name := range []string{"Claude Fable 5", "claude-opus-5", "glm-5-turbo", "kimi-k3-preview"} {
		if source := crawlTestModel(t, report, name).Sources[0]; source.PriceComplete || source.PriceBlocker != "missing_price" {
			t.Fatalf("missing price misclassified for %q: %+v", name, source)
		}
	}
}

func crawlTestModel(t *testing.T, report CrawlReport, name string) CrawlModel {
	t.Helper()
	for _, model := range report.Models {
		if model.Name == name {
			return model
		}
	}
	t.Fatalf("report is missing %q", name)
	return CrawlModel{}
}

func TestBeichenCrawlPartialFixture(t *testing.T) {
	body := []byte(`{"code":0,"data":[{"id":9,"name":"Fixture","platforms":[
		{"platform":"broken-list","groups":null,"models":{}},
		{"platform":"readable","groups":[{"id":3}],"models":[{"name":"no-price"},{"name":"bad-price","pricing":{"input_price":{}}}],
			"supported_models":[{"name":"empty-price","pricing":{"input_price":"","output_price":null}},null]},
		{"platform":[],"models":[{"name":"unlocated"}]},
		{"platform":"also-readable","models":[{"name":"works","pricing":{"input_price":0,"output_price":0}}]}
	]}]}`)
	report, err := New(nil, nil).CrawlDirectory(context.Background(), CrawlOptions{Fixture: body})
	if !errors.Is(err, errWebsiteDirectoryPartial) || report.Complete || report.ModelCount != 4 ||
		report.ExpectedModelCount != 5 || report.PlatformCount != 2 || report.GroupCount != 1 || len(report.Failures) != 3 {
		t.Fatalf("partial crawl lost readable results or failure evidence: %+v, %v", report.CrawlRun, err)
	}
	first := report.Failures[0]
	if first.Platform != "broken-list" || first.ChannelID != 9 || first.Path != "data[0].platforms[0]" ||
		!strings.Contains(first.Reason, "models 不是模型数组") {
		t.Fatalf("invalid platform failure detail: %+v", first)
	}
	if price := crawlTestModel(t, report, "bad-price").Sources[0]; price.PriceBlocker != crawlPriceInvalid {
		t.Fatalf("malformed price lost the model or diagnostic: %+v", price)
	}
	if price := crawlTestModel(t, report, "works").Sources[0]; !price.PriceComplete {
		t.Fatalf("failed sibling affected the healthy platform: %+v", price)
	}
}

func TestBeichenCrawlModelProtocolDecoding(t *testing.T) {
	for _, tc := range []struct {
		field    string
		expected []string
		invalid  bool
	}{
		{field: ""},
		{field: `,"supported_protocols":[]`, expected: []string{}},
		{field: `,"supported_protocols":["anthropic"]`, expected: []string{"anthropic"}},
		{field: `,"supported_protocols":"anthropic"`, invalid: true},
		{field: `,"supported_protocols":null`},
		{field: `,"supported_protocols":["anthropic",null]`, invalid: true},
		{field: `,"supported_protocols":["anthropic",42]`, invalid: true},
		{field: `,"supported_protocols":["anthropic"," "]`, invalid: true},
	} {
		model, membershipIssue, protocolIssue := decodeDirectoryModel(
			json.RawMessage(`{"id":"fixture-model","platform":"anthropic","group_id":"6"`+tc.field+`}`), time.Now())
		if membershipIssue != "" || protocolIssue != tc.invalid || model.Name != "fixture-model" ||
			model.GroupID != 6 || (model.Protocols == nil) != (tc.expected == nil) || !slices.Equal(model.Protocols, tc.expected) {
			t.Errorf("wrong decoding for %q: model=%+v, membership issue=%q, protocol issue=%t", tc.field, model, membershipIssue, protocolIssue)
		}
	}
}

func TestBeichenCrawlBrokenSiblingKeepsVerifiedGroup(t *testing.T) {
	body := websiteGroupFixture(6, "1", `{"name":"fixture-model","pricing":{"input_price":0.000001,"output_price":0.000002}}`)
	body = strings.TrimSuffix(body, "]}") + `,{"id":8,"platforms":null}]}`
	service := New(nil, nil)
	service.client.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		return scanResponse(http.StatusOK, body), nil
	})
	read := func(group int64) (websiteKeyCatalog, error) {
		return service.fetchWebsiteKeyCatalog(context.Background(), "fixture-session", listedKey{ID: 1, GroupID: group})
	}
	if group, err := read(6); err != nil || len(group.prices["fixture-model"]) == 0 {
		t.Fatalf("unrelated broken channel blocked the verified price: %v", err)
	}
	if _, err := read(8); !errors.Is(err, errWebsiteDirectoryPartial) {
		t.Fatalf("an unreadable group was mistaken for an absent group: %v", err)
	}
}

func TestBeichenCrawlScopedFaultsKeepBillingGuards(t *testing.T) {
	const price = `{"name":"fixture-model","pricing":{"input_price":0.000001,"output_price":0.000002}}`
	const damagedPrice = `{"name":"fixture-model","pricing":"invalid"}`
	group := websiteGroupFixture(6, "1", price)
	composite := strings.Replace(group, `"platform":"anthropic","subscription_type"`, `"platform":"composite","subscription_type"`, 1)
	composite = strings.Replace(composite, `]}]}]}`, `]},{
"platform":"openai","groups":[{"id":6,"platform":"composite","subscription_type":"standard","rate_multiplier":2,"peak_rate_enabled":false}],
"models":["other-model"]}]}]}`, 1)
	for _, tc := range []struct {
		name string
		body string
		rate json.Number
		want error
	}{
		{name: "duplicate with invalid price", body: websiteGroupFixture(6, "1", damagedPrice+","+price), want: errPanelGroupUnverified},
		{name: "invalid model group id", body: websiteGroupFixture(6, "1", price+`,{"name":"invalid","group_id":[]}`), want: errWebsiteDirectoryPartial},
		{name: "unregistered group id", body: websiteGroupFixture(6, "1", price+`,{"name":"invalid","group_id":7}`), want: errWebsiteDirectoryPartial},
		{name: "invalid model platform", body: websiteGroupFixture(6, "1", price+`,{"name":"invalid","platform":42}`), want: errWebsiteDirectoryPartial},
		{name: "conflicting model platform", body: websiteGroupFixture(6, "1", price+`,{"name":"invalid","platform":"openai"}`), want: errPanelGroupUnverified},
		{name: "invalid model identity", body: websiteGroupFixture(6, "1", price+`,{"id":false}`), want: errWebsiteDirectoryPartial},
		{name: "composite rule mismatch", body: composite, want: errPanelGroupUnverified},
		{name: "inactive channel", body: strings.Replace(group, `"status":"active"`, `"status":"inactive"`, 1), want: errPanelGroupUnverified},
		{name: "inactive group", body: strings.Replace(group, `"id":6`, `"id":6,"status":"inactive"`, 1), want: errPanelGroupUnverified},
		{name: "conflicting group rate", body: group, rate: "2", want: errPanelRulesConflict},
		{name: "invalid groups list", body: `[{"platforms":[{"platform":"anthropic","groups":{},"models":["fixture-model"]}]}]`, want: errWebsiteDirectoryPartial},
		{name: "invalid top level", body: `{"code":0,"data":`},
		{name: "no usable quotes", body: websiteGroupFixture(6, "1", damagedPrice), want: errPanelEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := New(nil, nil)
			service.client.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
				return scanResponse(http.StatusOK, tc.body), nil
			})
			key := listedKey{ID: 1, GroupID: 6, Group: &panelGroup{Rate: tc.rate}}
			directory, err := service.fetchWebsiteKeyCatalog(context.Background(), "fixture-session", key)
			if errors.Is(tc.want, errPanelEmpty) && err == nil {
				rate := json.Number("1")
				directory.group.AccountRate = &rate
				_, quote, billingErr := directory.billing()
				if billingErr != nil || len(quote.terms) != 0 || len(quote.rows) != 0 {
					t.Fatalf("invalid pricing yielded a charge or incorrect billing error: %+v (%v)", quote, billingErr)
				}
				err = quote.err
			}
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("guard failed: err=%v, want %v", err, tc.want)
			}
		})
	}
}

func TestBeichenCrawlWebsiteUsesOnlyPanelEndpoints(t *testing.T) {
	const token = "fixture-access-token"
	for _, login := range []bool{true, false} {
		name := "token"
		if login {
			name = "login"
		}
		t.Run(name, func(t *testing.T) {
			service := New(nil, nil)
			options := CrawlOptions{PanelToken: token}
			if login {
				options.PanelToken = ""
				if err := service.ConfigureWebSession("fixture@example.test", "fixture-password"); err != nil {
					t.Fatal(err)
				}
			}
			var paths []string
			service.client.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
				paths = append(paths, r.Method+" "+r.URL.String())
				body := `{"code":0,"data":[{"platforms":[{"platform":"fixture","models":["fixture-model"]}]}]}`
				switch {
				case login && r.Method == http.MethodPost && r.URL.String() == webAuthURL+"login":
					body = `{"code":0,"data":{"token_type":"Bearer","access_token":"` + token + `"}}`
				case r.Method == http.MethodGet && r.URL.String() == panelURL && r.Header.Get("Authorization") == "Bearer "+token:
				default:
					t.Fatalf("unexpected website crawl request: %s %s", r.Method, r.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			report, err := service.CrawlDirectory(context.Background(), options)
			want := []string{"GET " + panelURL}
			if login {
				want = append([]string{"POST " + webAuthURL + "login"}, want...)
			}
			if err != nil || report.Source != "website" || report.ModelCount != 1 || !slices.Equal(paths, want) {
				t.Fatalf("wrong website crawl: %+v, %v, %v", report.CrawlRun, paths, err)
			}
		})
	}
}
