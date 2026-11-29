package beichen

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/starprince1234/Nebula-api/internal/catalog"
)

func TestCatalogDifferenceRejectsDuplicateModelsPostgres(t *testing.T) {
	const price = `{"name":"fixture-model","pricing":{"input_price":0.000001,"output_price":0.000002,"cache_read_price":0,"cache_write_price":0}}`
	const regular = `{"data":[{"id":"fixture-model"}],"total":1}`
	for _, name := range []string{"missing_pagination_evidence", "repeat_across_pages", "repeated_group_in_another_channel", "same_page_duplicate_key", "same_list_duplicate_website_model"} {
		t.Run(name, func(t *testing.T) {
			ctx, _, s, job := newKeyScanFixture(t)
			s.ConfigurePanelFallback("fixture-catalog-difference-web")
			phase := false
			s.client.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/v1/models":
					body := regular
					if phase {
						switch name {
						case "missing_pagination_evidence":
							body = `{"data":[{"id":"fixture-model"}]}`
						case "repeat_across_pages":
							if r.URL.Query().Has("page_token") {
								body = `{"data":[{"id":"fixture-model"}],"total":2}`
							} else {
								body = `{"data":[{"id":"fixture-model"}],"total":2,"next_page_token":"second"}`
							}
						case "same_page_duplicate_key":
							body = `{"data":[{"id":"fixture-model"},{"id":"fixture-model","description":"different record"}],"total":1}`
						}
					}
					return scanResponse(200, body), nil
				case "/api/v1/groups/rates":
					return scanResponse(200, "{\"code\":0,\"data\":{\"11\":1}}"), nil
				case "/api/v1/keys":
					return scanResponse(200, websiteKeyListFixture("sk-fixture-scan-key", "Gemini", 42, 11)), nil
				case "/api/v1/channels/available":
					body := websiteGroupFixture(11, "1", price)
					if phase {
						switch name {
						case "repeated_group_in_another_channel":
							var envelope struct {
								Data []map[string]any `json:"data"`
							}
							if err := json.Unmarshal([]byte(body), &envelope); err != nil {
								return nil, err
							}
							var other map[string]any
							clone, _ := json.Marshal(envelope.Data[0])
							if err := json.Unmarshal(clone, &other); err != nil {
								return nil, err
							}
							other["id"], other["name"] = 6, "Second fixture channel"
							envelope.Data = append(envelope.Data, other)
							encoded, _ := json.Marshal(envelope)
							body = string(encoded)
						case "same_list_duplicate_website_model":
							body = websiteGroupFixture(11, "1", price+","+price)
						}
					}
					return scanResponse(200, body), nil
				default:
					return nil, fmt.Errorf("unexpected catalog compare path %s", r.URL.Path)
				}
			})
			if inventory, err := s.RefreshWebsiteKeys(ctx, job.provider); err != nil || inventory.Status != "current" {
				t.Fatalf("inventory: %s %v", inventory.Status, err)
			}
			if _, err := s.CrawlPanelDirectory(ctx, job.provider); err != nil {
				t.Fatal(err)
			}
			if _, err := s.runJob(ctx, syncJob{provider: job.provider, credential: job.credential, kind: "billing"}, true); err != nil {
				t.Fatal(err)
			}
			read := func() Overview {
				t.Helper()
				view, err := s.Overview(ctx, job.provider, "")
				if err != nil || len(view.CatalogDifferences) != 1 {
					t.Fatalf("catalog difference view: count=%d error=%v", len(view.CatalogDifferences), err)
				}
				return view
			}
			baseline := read()
			diff := baseline.CatalogDifferences[0]
			if diff.State != "compared" || baseline.WebsiteOnlyStatus != "compared" || len(diff.WebsiteOnly) != 0 || len(diff.KeyOnly) != 0 {
				t.Fatalf("complete baseline did not compare equally: %+v global=%s", diff, baseline.WebsiteOnlyStatus)
			}
			phase = true
			var scanErr error
			if name == "repeated_group_in_another_channel" || name == "same_list_duplicate_website_model" {
				_, scanErr = s.CrawlPanelDirectory(ctx, job.provider)
			} else {
				scanErr = s.RescanCatalog(ctx, job.provider, job.credential)
			}
			got := read()
			diff = got.CatalogDifferences[0]
			t.Logf("fixture=%s scan_error=%v key_diff=%s global=%s site_only=%v key_only=%v",
				name, scanErr, diff.State, got.WebsiteOnlyStatus, diff.WebsiteOnly, diff.KeyOnly)
			if diff.State == "compared" || got.WebsiteOnlyStatus == "compared" {
				t.Fatalf("unusable snapshot was announced as compared; per-Key=%s global=%s, differences website=%v and key=%v", diff.State, got.WebsiteOnlyStatus, diff.WebsiteOnly, diff.KeyOnly)
			}
		})
	}
}

func TestBillingAccountRateLimitKeepsLastSuccessPostgres(t *testing.T) {
	ctx, db, s, job := newKeyScanFixture(t)
	s.ConfigurePanelFallback("fixture-billing-daily-session")
	phase := ""
	rateReads, usageReads := 0, 0
	throttle := func() *http.Response {
		r := scanResponse(429, "")
		r.Header.Set("Retry-After", "3600")
		return r
	}
	s.client.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/models":
			return scanResponse(200, `{"data":[{"id":"independent-job-model"}],"total":1}`), nil
		case "/api/v1/keys":
			return scanResponse(200, websiteKeyListFixture("sk-fixture-scan-key", "Gemini", 42, 11)), nil
		case "/api/v1/channels/available":
			return scanResponse(200, websiteGroupFixture(11, "1", `{"name":"independent-job-model","pricing":{"input_price":0.000001,"output_price":0.000002,"cache_read_price":0,"cache_write_price":0}}`)), nil
		case "/api/v1/groups/rates":
			rateReads++
			if phase == "billing" {
				return throttle(), nil
			}
			return scanResponse(200, `{"code":0,"data":{"11":1}}`), nil
		case "/api/v1/usage":
			usageReads++
			if phase == "key_usage" {
				return throttle(), nil
			}
			return scanResponse(200, emptyWebsiteUsageFixture), nil
		default:
			return nil, fmt.Errorf("unexpected request path %s", r.URL.Path)
		}
	})
	read := func(kind string) (time.Time, time.Time) {
		t.Helper()
		var success, retry time.Time
		if err := db.QueryRowContext(ctx, `SELECT last_success,next_attempt FROM beichen_datasets WHERE credential_id=$1 AND kind=$2`, job.credential, kind).Scan(&success, &retry); err != nil {
			t.Fatal(err)
		}
		return success, retry
	}
	for _, kind := range []string{"billing", "key_usage"} {
		t.Run(kind, func(t *testing.T) {
			defer func() { phase = "" }()
			job.kind = kind
			if busy, err := s.runJob(ctx, job, true); busy || err != nil {
				t.Fatalf("%s baseline failed busy=%t err=%v", kind, busy, err)
			}
			old, _ := read(kind)
			phase = kind
			beforeRates, beforeUsage := rateReads, usageReads
			busy, err := s.runJob(ctx, job, true)
			current, next := read(kind)
			targetDelta := rateReads - beforeRates
			if kind == "key_usage" {
				targetDelta = usageReads - beforeUsage
			}
			delay := time.Until(next).Truncate(time.Second)
			t.Logf("path=%s upstream Retry-After=3600s reads=%d busy=%t error=%v last_success_unchanged=%t next_attempt_delay=%s",
				kind, targetDelta, busy, err, current.Equal(old), delay)
			if busy || !errors.Is(err, catalog.BeichenHTTPStatus(429)) || !current.Equal(old) || delay < 59*time.Minute || targetDelta != 1 {
				t.Fatalf("%s did not preserve the prior success and honor the 3600-second upstream deadline", kind)
			}
			afterRates, afterUsage := rateReads, usageReads
			if busy, err := s.runJob(ctx, job, false); !busy || err != nil || rateReads != afterRates || usageReads != afterUsage {
				t.Fatalf("%s early scheduled retry: busy=%t err=%v rates=%d usage=%d", kind, busy, err, rateReads, usageReads)
			}
		})
	}
}

func TestCrawlComparisonRejectsDuplicateWebsiteModels(t *testing.T) {
	group := directoryGroup{WebsiteGroup: WebsiteGroup{ID: 11, Name: "fixture"}, Subscription: "standard"}
	duplicate := directoryCrawl{membershipComplete: true, platforms: []directoryPlatform{{
		ChannelID: 1, Channel: "fixture", Platform: "openai", Groups: []directoryGroup{group},
		Models: []directoryModel{{Name: "fixture-model"}, {Name: "fixture-model"}, {Name: "other"}},
	}}}
	comparison := newCrawlKeyModelComparison("fixture")
	comparison.compare(duplicate, []catalog.ProviderEntry{{ID: "fixture-model"}, {ID: "other"}}, 11)
	if comparison.State == "checked" || comparison.Error == "" {
		t.Fatalf("duplicate website model was compared as complete: %+v", comparison)
	}

	normal := directoryCrawl{membershipComplete: true, platforms: []directoryPlatform{{
		ChannelID: 1, Channel: "fixture", Platform: "openai", Groups: []directoryGroup{group},
		Models: []directoryModel{{Name: "Fixture-Model"}},
	}}}
	comparison = newCrawlKeyModelComparison("fixture")
	comparison.compare(normal, []catalog.ProviderEntry{{ID: "fixture-model"}}, 11)
	if comparison.State != "checked" || comparison.Error != "" || len(comparison.Matched) != 1 {
		t.Fatalf("case-insensitive comparison regressed: %+v", comparison)
	}
}
