package usagebudget

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse test time %q: %v", value, err)
	}
	return parsed
}

type expectedWindow struct {
	name       string
	used       float64
	limit      float64
	unit       string
	status     string
	resetAt    time.Time
	resetAfter time.Duration
}

func checkWindows(t *testing.T, got []Window, want []expectedWindow, start time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d windows (%+v), want %d", len(got), got, len(want))
	}
	for i, expected := range want {
		window := got[i]
		if window.Name != expected.name || window.Used != expected.used || window.Limit != expected.limit ||
			window.Unit != expected.unit || window.Status != expected.status {
			t.Errorf("window %d = %+v, want %+v", i, window, expected)
		}
		switch {
		case !expected.resetAt.IsZero():
			if !window.ResetAt.Equal(expected.resetAt) {
				t.Errorf("window %q ResetAt = %v, want %v", window.Name, window.ResetAt, expected.resetAt)
			}
		case expected.resetAfter > 0:
			delta := window.ResetAt.Sub(start.Add(expected.resetAfter))
			if delta < -2*time.Second || delta > 2*time.Second {
				t.Errorf("window %q ResetAt = %v, want about %v", window.Name, window.ResetAt, start.Add(expected.resetAfter))
			}
		case !window.ResetAt.IsZero():
			t.Errorf("window %q ResetAt = %v, want zero", window.Name, window.ResetAt)
		}
	}
}

func testServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func assertBearer(t *testing.T, request *http.Request, want string) {
	t.Helper()
	if got := request.Header.Get("Authorization"); got != "Bearer "+want {
		t.Errorf("Authorization = %q, want %q", got, "Bearer "+want)
	}
}

func TestOpenCodeFetch(t *testing.T) {
	const fixedReset = "2026-12-06T00:00:00Z"
	resetAt, err := time.Parse(time.RFC3339, fixedReset)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		body string
		want []expectedWindow
	}{
		{
			name: "usage object with percent and used/limit windows",
			body: `{"usage":{"rolling":{"status":"ok","percent":3,"resetsAt":"2026-12-06T00:00:00Z"},"weekly":{"status":"ok","used":8.42,"limit":12,"unit":"dollars","resetInSec":3600},"monthly":{"status":"ok","used":50,"limit":100}}}`,
			want: []expectedWindow{
				{name: "rolling", used: 3, limit: 100, unit: "percent", status: "ok", resetAt: resetAt},
				{name: "weekly", used: 8.42, limit: 12, unit: "dollars", status: "ok", resetAfter: time.Hour},
				{name: "monthly", used: 50, limit: 100, unit: "dollars", status: "ok"},
			},
		},
		{
			name: "rate-limited rolling window keeps its status and reset time",
			body: `{"usage":{"rolling":{"status":"rate-limited","percent":100,"resetsAt":"2026-08-18T06:15:07.176Z"},"weekly":{"status":"ok","percent":40,"resetsAt":"2026-08-24T00:00:00.176Z"},"monthly":{"status":"ok","percent":20,"resetsAt":"2026-09-13T04:31:52.176Z"}}}`,
			want: []expectedWindow{
				{name: "rolling", used: 100, limit: 100, unit: "percent", status: "rate-limited", resetAt: mustParseTime(t, "2026-08-18T06:15:07.176Z")},
				{name: "weekly", used: 40, limit: 100, unit: "percent", status: "ok", resetAt: mustParseTime(t, "2026-08-24T00:00:00.176Z")},
				{name: "monthly", used: 20, limit: 100, unit: "percent", status: "ok", resetAt: mustParseTime(t, "2026-09-13T04:31:52.176Z")},
			},
		},
		{
			name: "windows array with legacy resetInSec and percent-only window",
			body: `{"windows":[{"name":"5-hour","used":8.42,"limit":12,"resetInSec":8100},{"name":"weekly","used":20,"limit":30,"unit":"tokens"},{"name":"monthly","percent":42}]}`,
			want: []expectedWindow{
				{name: "5-hour", used: 8.42, limit: 12, unit: "dollars", resetAfter: 8100 * time.Second},
				{name: "weekly", used: 20, limit: 30, unit: "tokens"},
				{name: "monthly", used: 42, limit: 100, unit: "percent"},
			},
		},
		{
			name: "legacy usage fields are ordered rolling weekly monthly",
			body: `{"monthlyUsage":{"used":3,"limit":6,"unit":"requests"},"rollingUsage":{"used":1,"limit":2},"weeklyUsage":{"percent":5}}`,
			want: []expectedWindow{
				{name: "rolling", used: 1, limit: 2, unit: "dollars"},
				{name: "weekly", used: 5, limit: 100, unit: "percent"},
				{name: "monthly", used: 3, limit: 6, unit: "requests"},
			},
		},
	}

	source := &opencodeSource{}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/usage" {
					t.Errorf("path = %q, want /usage", r.URL.Path)
				}
				assertBearer(t, r, "oc-secret")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(test.body))
			})

			start := time.Now()
			snapshot, err := source.Fetch(context.Background(), Config{
				Provider: schemas.OpencodeGo,
				Endpoint: server.URL + "/usage",
			}, schemas.Key{Value: schemas.SecretVar{Val: "oc-secret"}})
			if err != nil {
				t.Fatalf("Fetch() error: %v", err)
			}
			if snapshot.Provider != schemas.OpencodeGo || snapshot.Source != "opencode" {
				t.Errorf("snapshot provider/source = %q/%q", snapshot.Provider, snapshot.Source)
			}
			if snapshot.FetchedAt.Before(start) {
				t.Errorf("FetchedAt = %v, want at least %v", snapshot.FetchedAt, start)
			}
			checkWindows(t, snapshot.Windows, test.want, start)
		})
	}
}

func TestDeepSeekFetch(t *testing.T) {
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			t.Errorf("path = %q, want /user/balance", r.URL.Path)
		}
		assertBearer(t, r, "ds-secret")
		_, _ = w.Write([]byte(`{"balance_infos":[{"total_balance":"8.25","granted_balance":"2.5","topped_up_balance":"0","currency":"CNY","is_available":true}]}`))
	})

	snapshot, err := (&deepseekSource{}).Fetch(context.Background(), Config{
		Provider: schemas.DeepSeek,
		BaseURL:  server.URL,
	}, schemas.Key{Value: schemas.SecretVar{Val: "ds-secret"}})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if snapshot.Source != "deepseek" || snapshot.Provider != schemas.DeepSeek {
		t.Errorf("snapshot provider/source = %q/%q", snapshot.Provider, snapshot.Source)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "balance", used: 8.25, unit: "CNY", status: "ok"},
		{name: "granted", used: 2.5, unit: "CNY", status: "ok"},
	}, time.Now())
}

func TestDeepSeekUnavailable(t *testing.T) {
	server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"balance_infos":[{"total_balance":1,"granted_balance":0,"topped_up_balance":2,"currency":"USD","is_available":false}]}`))
	})
	snapshot, err := (&deepseekSource{}).Fetch(context.Background(), Config{BaseURL: server.URL}, schemas.Key{})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "balance", used: 1, unit: "USD", status: "unavailable"},
		{name: "topped_up", used: 2, unit: "USD", status: "unavailable"},
	}, time.Now())
}

func TestPerplexityFetch(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "")
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Cookie"); got != "__Secure-next-auth.session-token=sess-abc" {
			t.Errorf("Cookie = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want none", got)
		}
		switch r.URL.Path {
		case "/rest/pplx-api/v2/groups":
			_, _ = w.Write([]byte(`{"groups":[{"id":"other","is_default_org":false},{"id":"org-123","is_default_org":true}]}`))
		case "/rest/pplx-api/v2/groups/org-123":
			_, _ = w.Write([]byte(`{"customerInfo":{"balance":42.5,"pending_balance":1.25,"spend":{"total_spend":7.75},"auto_top_up_amount":10,"auto_top_up_threshold":5}}`))
		case "/api/auth/session":
			if got := r.Header.Get("Cookie"); got != "__Secure-next-auth.session-token=sess-abc" {
				t.Errorf("session Cookie = %q", got)
			}
			if r.URL.Query().Get("version") != "2.18" || r.URL.Query().Get("source") != "default" {
				t.Errorf("session query = %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"user":{"id":"acct-123"}}`))
		case "/rest/rate-limit/all":
			if got := r.Header.Get("Cookie"); got != "__Secure-next-auth.session-token=sess-abc" {
				t.Errorf("rate-limit Cookie = %q", got)
			}
			if got := r.Header.Get("x-pplx-account"); got != "acct-123" {
				t.Errorf("rate-limit x-pplx-account = %q, want the session user id", got)
			}
			if got := r.Header.Get("x-app-apiclient"); got != "default" {
				t.Errorf("rate-limit x-app-apiclient = %q", got)
			}
			if got := r.Header.Get("x-app-apiversion"); got != "2.18" {
				t.Errorf("rate-limit x-app-apiversion = %q", got)
			}
			if r.URL.Query().Get("version") != "2.18" || r.URL.Query().Get("source") != "default" {
				t.Errorf("rate-limit query = %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"free_queries":{"available":true,"remaining_detail":{"kind":"not_provided"}},"model_specific_limits":{"sonar":{"remaining":80,"limit":100}},"remaining_agentic_research":0,"remaining_labs":0,"remaining_pro":12,"remaining_research":3,"sources":{"source_to_limit":{"web":{"monthly_limit":null,"remaining":null},"notion_mcp_merge":{"monthly_limit":10,"remaining":4},"github_mcp_direct":{"monthly_limit":0,"remaining":0}}}}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	t.Setenv("BIFROST_TEST_PPLX_COOKIE", "sess-abc")
	snapshot, err := (&perplexitySource{}).Fetch(context.Background(), Config{
		Provider:      schemas.Perplexity,
		BaseURL:       server.URL,
		SessionCookie: "env.BIFROST_TEST_PPLX_COOKIE",
	}, schemas.Key{})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if snapshot.Source != "perplexity" || snapshot.Provider != schemas.Perplexity {
		t.Errorf("snapshot provider/source = %q/%q", snapshot.Provider, snapshot.Source)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "balance", used: 42.5, unit: "USD"},
		{name: "auto_top_up_amount", used: 10, unit: "USD"},
		{name: "auto_top_up_threshold", used: 5, unit: "USD"},
		{name: "remaining_pro", used: 12, unit: "requests"},
		{name: "remaining_research", used: 3, unit: "requests"},
		{name: "remaining_labs", used: 0, unit: "requests"},
		{name: "remaining_agentic_research", used: 0, unit: "requests"},
		{name: "model:sonar", used: 20, limit: 100, unit: "requests"},
		{name: "source:notion_mcp_merge", used: 6, limit: 10, unit: "requests"},
	}, time.Now())
}

// The www quotas are a second reading: their failure keeps the balance
// windows instead of failing the refresh.
func TestPerplexityRateLimitFailureKeepsBalance(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "")
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/pplx-api/v2/groups":
			_, _ = w.Write([]byte(`{"groups":[{"id":"org-1","is_default_org":true}]}`))
		case "/rest/pplx-api/v2/groups/org-1":
			_, _ = w.Write([]byte(`{"customerInfo":{"balance":9.5}}`))
		case "/api/auth/session":
			w.WriteHeader(http.StatusInternalServerError)
		case "/rest/rate-limit/all":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	snapshot, err := (&perplexitySource{}).Fetch(context.Background(), Config{
		Provider:      schemas.Perplexity,
		BaseURL:       server.URL,
		SessionCookie: "sess-abc",
	}, schemas.Key{})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "balance", used: 9.5, unit: "USD"},
	}, time.Now())
}

// A session that resolves to no account still fetches the quotas, just
// without the account header (the anonymous reading).
func TestPerplexityRateLimitsWithoutAccount(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "")
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/pplx-api/v2/groups":
			_, _ = w.Write([]byte(`{"groups":[{"id":"org-1","is_default_org":true}]}`))
		case "/rest/pplx-api/v2/groups/org-1":
			_, _ = w.Write([]byte(`{"customerInfo":{"balance":3}}`))
		case "/api/auth/session":
			w.WriteHeader(http.StatusInternalServerError)
		case "/rest/rate-limit/all":
			if got := r.Header.Get("x-pplx-account"); got != "" {
				t.Errorf("x-pplx-account = %q, want none when the session fails", got)
			}
			_, _ = w.Write([]byte(`{"remaining_pro":5,"remaining_research":2,"remaining_labs":1,"remaining_agentic_research":7,"model_specific_limits":{},"sources":{"source_to_limit":{}}}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	snapshot, err := (&perplexitySource{}).Fetch(context.Background(), Config{
		Provider:      schemas.Perplexity,
		BaseURL:       server.URL,
		SessionCookie: "sess-abc",
	}, schemas.Key{})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "balance", used: 3, unit: "USD"},
		{name: "remaining_pro", used: 5, unit: "requests"},
		{name: "remaining_research", used: 2, unit: "requests"},
		{name: "remaining_labs", used: 1, unit: "requests"},
		{name: "remaining_agentic_research", used: 7, unit: "requests"},
	}, time.Now())
}

// The Analytics API reports organization usage (credits and queries over
// complete days) under its own analytics-only key; no session cookie is
// involved. Buckets are summed across pages, with the Model breakdown of
// credit usage summed per model.
func TestPerplexityAnalyticsFetch(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "")
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/analytics/computer/usage" {
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer analytics-secret" {
			t.Errorf("Authorization = %q, want the analytics key", got)
		}
		query := r.URL.Query()
		if query.Get("bucket_width") != "1d" {
			t.Errorf("bucket_width = %q", query.Get("bucket_width"))
		}
		start, _ := strconv.ParseInt(query.Get("start_time"), 10, 64)
		end, _ := strconv.ParseInt(query.Get("end_time"), 10, 64)
		if end-start != 7*86400 {
			t.Errorf("window = %d..%d, want seven days", start, end)
		}
		switch query.Get("dataset") {
		case "credit_usage":
			if query.Get("page") == "" {
				_, _ = w.Write([]byte(`{"categories":["Model"],"data":[{"start_time":1746057600,"end_time":1746144000,"count":350,"by_categories":{"Model":[{"category":"claude-opus-5-5","count":210},{"category":"claude-sonnet-5-5","count":120}]}}],"has_more":true,"next_page":"tok-2"}`))
			} else if query.Get("page") == "tok-2" {
				_, _ = w.Write([]byte(`{"categories":["Model"],"data":[{"start_time":1746144000,"end_time":1746230400,"count":10,"by_categories":{"Model":[{"category":"claude-opus-5-5","count":10}]}}],"has_more":false,"next_page":null}`))
			} else {
				t.Errorf("unexpected page %q", query.Get("page"))
				w.WriteHeader(http.StatusBadRequest)
			}
		case "query_volume":
			_, _ = w.Write([]byte(`{"categories":["Feature"],"data":[{"start_time":1746057600,"end_time":1746144000,"count":30,"by_categories":{"Feature":[{"category":"Search","count":20},{"category":"Computer","count":10}]}}],"has_more":false,"next_page":null}`))
		default:
			t.Errorf("unexpected dataset %q", query.Get("dataset"))
			w.WriteHeader(http.StatusBadRequest)
		}
	})

	snapshot, err := (&perplexitySource{}).Fetch(context.Background(), Config{
		Provider:        schemas.Perplexity,
		BaseURL:         server.URL,
		AnalyticsAPIKey: "analytics-secret",
	}, schemas.Key{})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if snapshot.Source != "perplexity" || snapshot.Provider != schemas.Perplexity {
		t.Errorf("snapshot provider/source = %q/%q", snapshot.Provider, snapshot.Source)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "credit_usage", used: 360, unit: "credits"},
		{name: "query_volume", used: 30, unit: "queries"},
		{name: "credit_model:claude-opus-5-5", used: 220, unit: "credits"},
		{name: "credit_model:claude-sonnet-5-5", used: 120, unit: "credits"},
	}, time.Now())
}

func TestResolvedAnalyticsKey(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "from-env")
	if got := (Config{}).resolvedAnalyticsKey(); got != "from-env" {
		t.Errorf("environment fallback = %q, want from-env", got)
	}
	if got := (Config{AnalyticsAPIKey: "env.PERPLEXITY_ANALYTICS_API_KEY"}).resolvedAnalyticsKey(); got != "from-env" {
		t.Errorf("env reference = %q, want from-env", got)
	}
	if got := (Config{AnalyticsAPIKey: "explicit"}).resolvedAnalyticsKey(); got != "explicit" {
		t.Errorf("explicit key = %q, want explicit", got)
	}
}

func TestPerplexityRequiresCookie(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "")
	_, err := (&perplexitySource{}).Fetch(context.Background(), Config{Provider: schemas.Perplexity}, schemas.Key{})
	if err == nil || !strings.Contains(err.Error(), "session cookie") {
		t.Fatalf("Fetch() error = %v, want a missing-cookie error", err)
	}
}

func TestCopilotFetch(t *testing.T) {
	resetAt, err := time.Parse(time.RFC3339, "2027-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	chatResetAt, err := time.Parse(time.RFC3339, "2027-02-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}

	for _, token := range []string{"github_pat_test-token", "gho_test-token"} {
		t.Run(token[:6], func(t *testing.T) {
			server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/copilot_internal/user" {
					t.Errorf("path = %q, want /copilot_internal/user", r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "token "+token {
					t.Errorf("Authorization = %q, want %q", got, "token "+token)
				}
				if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
					t.Errorf("Accept = %q, want application/vnd.github+json", got)
				}
				_, _ = w.Write([]byte(`{"login":"octocat","copilot_plan":"individual","quota_reset_date":"2027-01-01","quota_snapshots":{"completions":{"entitlement":2000,"remaining":0,"percent_remaining":0,"quota_id":"completions","unlimited":false},"chat":{"entitlement":50,"remaining":50,"percent_remaining":100,"quota_id":"chat","quota_reset_date":"2027-02-01","unlimited":false},"premium_interactions":{"entitlement":300,"remaining":250,"percent_remaining":83.33,"quota_id":"premium_interactions","unlimited":false}}}`))
			})

			snapshot, err := (&copilotSource{}).Fetch(context.Background(), Config{
				Provider: schemas.GithubCopilot,
				BaseURL:  server.URL,
			}, schemas.Key{Value: schemas.SecretVar{Val: token}})
			if err != nil {
				t.Fatalf("Fetch() error: %v", err)
			}
			if snapshot.Source != "copilot" || snapshot.Provider != schemas.GithubCopilot {
				t.Errorf("snapshot provider/source = %q/%q", snapshot.Provider, snapshot.Source)
			}
			// The exhausted inline-completions quota is not a window: Bifrost
			// never serves it, so it must not retire the key.
			checkWindows(t, snapshot.Windows, []expectedWindow{
				{name: "premium_interactions", used: 50, limit: 300, unit: "requests", status: "ok", resetAt: resetAt},
				{name: "chat", used: 0, limit: 50, unit: "requests", status: "ok", resetAt: chatResetAt},
			}, time.Now())
		})
	}
}

func TestCopilotFetchUnlimitedAndPercentOnly(t *testing.T) {
	server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"quota_snapshots":{"premium_interactions":{"entitlement":0,"remaining":0,"percent_remaining":100,"quota_id":"premium_interactions","unlimited":true},"credits":{"percent_remaining":25,"quota_id":"ai_credits","unlimited":false}}}`))
	})

	snapshot, err := (&copilotSource{}).Fetch(context.Background(), Config{
		Provider: schemas.GithubCopilot,
		BaseURL:  server.URL,
	}, schemas.Key{Value: schemas.SecretVar{Val: "github_pat_test-token"}})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "ai_credits", used: 75, limit: 100, unit: "percent", status: "ok"},
		{name: "premium_interactions", used: 0, limit: 0, unit: "requests", status: "ok"},
	}, time.Now())
	if exhausted(&reading{counters: &counters{}, snapshot: snapshot}, time.Now()) {
		t.Fatal("an unlimited quota must never exhaust the key")
	}
}

func TestCopilotParseDedupsSharedQuotaAndExhaustsAtZeroRemaining(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	root := gjson.Parse(`{"quota_reset_date":"2027-01-01","quota_snapshots":{"chat":{"entitlement":300,"remaining":0,"quota_id":"premium_interactions","unlimited":false},"premium_interactions":{"entitlement":300,"remaining":0,"quota_id":"premium_interactions","unlimited":false}}}`)
	windows := parseCopilotWindows(root, now)
	if len(windows) != 1 || windows[0].Name != "premium_interactions" {
		t.Fatalf("windows = %+v, want one deduplicated premium_interactions window", windows)
	}
	r := &reading{counters: &counters{}, snapshot: &Snapshot{Source: "copilot", Windows: windows}}
	if !exhausted(r, now) {
		t.Fatal("a quota with nothing remaining must exhaust the key until its reset")
	}
	if exhausted(r, now.AddDate(2, 0, 0)) {
		t.Fatal("the quota must stop exhausting the key after its reset date")
	}
}

func TestCopilotCreditsAreFloatAndSupersedeLegacyPremium(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	root := gjson.Parse(`{"copilot_plan":"individual","quota_reset_date":"2027-01-01","quota_snapshots":{"premium_interactions":{"entitlement":300,"remaining":300,"percent_remaining":100,"quota_id":"premium_interactions","unlimited":false},"ai_credits":{"entitlement":1500,"remaining":1499.3,"percent_remaining":99.95,"quota_id":"ai_credits","unlimited":false}}}`)
	windows := parseCopilotWindows(root, now)
	if len(windows) != 1 {
		t.Fatalf("windows = %+v, want only the credits window (the legacy premium mirror is superseded)", windows)
	}
	window := windows[0]
	if window.Name != "ai_credits" || window.Unit != "credits" || window.Limit != 1500 || window.Used != 0.7 {
		t.Fatalf("window = %+v, want ai_credits used 0.7 of 1500 credits", window)
	}
	encoded, err := json.Marshal(window.Used)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != "0.7" {
		t.Fatalf("used marshals as %s, want 0.7", encoded)
	}
}

func TestCopilotFractionalPremiumIsCredits(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	root := gjson.Parse(`{"copilot_plan":"individual","quota_snapshots":{"premium_interactions":{"entitlement":1500,"remaining":1499.3,"quota_id":"premium_interactions","unlimited":false}}}`)
	windows := parseCopilotWindows(root, now)
	if len(windows) != 1 || windows[0].Unit != "credits" || windows[0].Used != 0.7 || windows[0].Limit != 1500 {
		t.Fatalf("windows = %+v, want one credits window used 0.7 of 1500", windows)
	}
}

func TestCopilotPlanDrivesFallbackLimit(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		body       string
		windowName string
		used       float64
		limit      float64
		unit       string
	}{
		{
			name:       "pro account percent-only credits use the pro allowance",
			body:       `{"copilot_plan":"individual","quota_snapshots":{"ai_credits":{"percent_remaining":50,"quota_id":"ai_credits","unlimited":false}}}`,
			windowName: "ai_credits", used: 750, limit: 1500, unit: "credits",
		},
		{
			name:       "free account percent-only premium uses the free premium limit",
			body:       `{"copilot_plan":"free","quota_snapshots":{"premium_interactions":{"percent_remaining":50,"quota_id":"premium_interactions","unlimited":false}}}`,
			windowName: "premium_interactions", used: 25, limit: 50, unit: "requests",
		},
		{
			name:       "pro account percent-only premium uses the pro premium limit",
			body:       `{"copilot_plan":"individual","quota_snapshots":{"premium_interactions":{"percent_remaining":50,"quota_id":"premium_interactions","unlimited":false}}}`,
			windowName: "premium_interactions", used: 150, limit: 300, unit: "requests",
		},
		{
			name:       "free account percent-only credits stay a percent window",
			body:       `{"copilot_plan":"free","quota_snapshots":{"ai_credits":{"percent_remaining":50,"quota_id":"ai_credits","unlimited":false}}}`,
			windowName: "ai_credits", used: 50, limit: 100, unit: "percent",
		},
		{
			name:       "pro account remaining-only credits use the pro allowance",
			body:       `{"copilot_plan":"individual","quota_snapshots":{"ai_credits":{"remaining":1499.3,"quota_id":"ai_credits","unlimited":false}}}`,
			windowName: "ai_credits", used: 0.7, limit: 1500, unit: "credits",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			windows := parseCopilotWindows(gjson.Parse(test.body), now)
			if len(windows) != 1 {
				t.Fatalf("windows = %+v, want one window", windows)
			}
			window := windows[0]
			if window.Name != test.windowName || window.Used != test.used || window.Limit != test.limit || window.Unit != test.unit {
				t.Fatalf("window = %+v, want used %v of %v %s", window, test.used, test.limit, test.unit)
			}
		})
	}
}

func TestCopilotFetchRejectsTokensOtherThanGitHubTokens(t *testing.T) {
	tests := []struct{ name, token, want string }{
		{name: "no token", token: "", want: "requires a GitHub token"},
		{name: "classic PAT", token: "ghp_classic", want: "classic personal access tokens"},
		{name: "app installation token", token: "ghs_app", want: "classic personal access tokens"},
		{name: "pre-minted copilot token", token: "tid=abc;exp=123", want: "pre-minted Copilot API token"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var hits atomic.Int32
			server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				_, _ = w.Write([]byte(`{}`))
			})
			_, err := (&copilotSource{}).Fetch(context.Background(), Config{
				Provider: schemas.GithubCopilot,
				BaseURL:  server.URL,
			}, schemas.Key{Value: schemas.SecretVar{Val: test.token}})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Fetch() error = %v, want it to contain %q", err, test.want)
			}
			if hits.Load() != 0 {
				t.Fatal("Fetch() called the seat endpoint with an unusable token")
			}
		})
	}
}

func TestCopilotFetchNoUsableQuota(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{name: "no snapshots", body: `{}`, want: "no quota_snapshots"},
		{name: "empty snapshot", body: `{"quota_snapshots":{"chat":{}}}`, want: "no usable quota"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(test.body))
			})
			_, err := (&copilotSource{}).Fetch(context.Background(), Config{
				Provider: schemas.GithubCopilot,
				BaseURL:  server.URL,
			}, schemas.Key{Value: schemas.SecretVar{Val: "github_pat_test-token"}})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Fetch() error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestGenericFetch(t *testing.T) {
	start := time.Now()
	resetAt := start.Add(2 * time.Hour).UTC().Format(time.RFC3339)

	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r, "generic-secret")
		_, _ = w.Write([]byte(`{"windows":[{"name":"daily","used":12,"limit":20,"unit":"requests","resetAt":"` + resetAt + `"},{"name":"quota","percent":75,"resetInSec":600}]}`))
	})

	snapshot, err := (&genericSource{}).Fetch(context.Background(), Config{
		Provider: schemas.OpenAI,
		Endpoint: server.URL,
	}, schemas.Key{Value: schemas.SecretVar{Val: "generic-secret"}})
	if err != nil {
		t.Fatalf("Fetch() error: %v", err)
	}
	if snapshot.Source != "generic" || snapshot.Provider != schemas.OpenAI {
		t.Errorf("snapshot provider/source = %q/%q", snapshot.Provider, snapshot.Source)
	}
	parsedReset, err := time.Parse(time.RFC3339, resetAt)
	if err != nil {
		t.Fatal(err)
	}
	checkWindows(t, snapshot.Windows, []expectedWindow{
		{name: "daily", used: 12, limit: 20, unit: "requests", resetAt: parsedReset},
		{name: "quota", used: 75, limit: 100, unit: "percent", resetAfter: 600 * time.Second},
	}, start)
}

func TestFetchNon2xx(t *testing.T) {
	const keyValue = "never-echo-secret"
	tests := []struct {
		name   string
		source Source
		config func(string) Config
	}{
		{
			name:   "opencode",
			source: &opencodeSource{},
			config: func(url string) Config { return Config{Endpoint: url} },
		},
		{
			name:   "deepseek",
			source: &deepseekSource{},
			config: func(url string) Config { return Config{BaseURL: url} },
		},
		{
			name:   "perplexity",
			source: &perplexitySource{},
			config: func(url string) Config {
				return Config{BaseURL: url, SessionCookie: "sess-abc"}
			},
		},
		{
			name:   "generic",
			source: &genericSource{},
			config: func(url string) Config { return Config{Endpoint: url} },
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("rate limited for " + strings.Repeat("x", 2048)))
			})
			_, err := test.source.Fetch(context.Background(), test.config(server.URL), schemas.Key{
				Value: schemas.SecretVar{Val: keyValue},
			})
			if err == nil {
				t.Fatal("Fetch() error = nil, want status error")
			}
			for _, want := range []string{"429", "rate limited", "...(truncated)"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Fetch() error %q does not contain %q", err, want)
				}
			}
			if strings.Contains(err.Error(), keyValue) {
				t.Errorf("Fetch() error leaked the key value: %q", err)
			}
		})
	}
}

func TestResolvedCookie(t *testing.T) {
	t.Setenv("BIFROST_TEST_COOKIE", "from-env")
	tests := []struct{ name, cookie, want string }{
		{name: "plain", cookie: "plain-cookie", want: "plain-cookie"},
		{name: "environment", cookie: "env.BIFROST_TEST_COOKIE", want: "from-env"},
		{name: "missing environment", cookie: "env.BIFROST_TEST_MISSING", want: ""},
		{name: "blank", cookie: "  ", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := (Config{SessionCookie: test.cookie}).resolvedCookie(); got != test.want {
				t.Errorf("resolvedCookie() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNewSourceSelection(t *testing.T) {
	tests := []struct {
		name    string
		config  Config
		want    string
		wantErr bool
	}{
		{name: "opencode-go inferred", config: Config{Provider: schemas.OpencodeGo}, want: "opencode"},
		{name: "opencode-zen inferred", config: Config{Provider: schemas.OpencodeZen}, want: "opencode"},
		{name: "deepseek inferred", config: Config{Provider: schemas.DeepSeek}, want: "deepseek"},
		{name: "perplexity inferred", config: Config{Provider: schemas.Perplexity}, want: "perplexity"},
		{name: "copilot inferred", config: Config{Provider: schemas.GithubCopilot}, want: "copilot"},
		{name: "copilot alias", config: Config{Source: "github-copilot"}, want: "copilot"},
		{name: "other provider defaults to generic", config: Config{Provider: schemas.OpenAI}, want: "generic"},
		{name: "explicit source wins", config: Config{Provider: schemas.OpenAI, Source: "opencode"}, want: "opencode"},
		{name: "explicit generic", config: Config{Source: "generic"}, want: "generic"},
		{name: "unsupported source", config: Config{Source: "unknown"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source, err := New(test.config)
			if test.wantErr {
				if err == nil {
					t.Fatal("New() error = nil, want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("New() error: %v", err)
			}
			if source.Name() != test.want {
				t.Errorf("Name() = %q, want %q", source.Name(), test.want)
			}
		})
	}
}

func TestGenericRequiresEndpoint(t *testing.T) {
	_, err := (&genericSource{}).Fetch(context.Background(), Config{}, schemas.Key{})
	if err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("Fetch() error = %v, want a missing-endpoint error", err)
	}
}

func TestProviderWindowExhaustion(t *testing.T) {
	now := time.Now()
	usage := &counters{}
	usage.requests.Store(2)
	r := &reading{counters: usage, snapshot: &Snapshot{Windows: []Window{
		{Name: "rolling", Status: "rate-limited", Used: 10, Limit: 100, ResetAt: now.Add(time.Minute)},
	}}}
	if !exhausted(r, now) || exhausted(r, now.Add(2*time.Minute)) {
		t.Fatal("provider status must enforce until its reported reset")
	}
	r.policy = Policy{Mode: "remaining", UsageType: "requests"}
	r.snapshot.Windows[0] = Window{Name: "weekly", Used: 8, Limit: 10, Unit: "requests"}
	if !exhausted(r, now) {
		t.Fatal("local requests must consume provider-reported remaining requests")
	}
	r.snapshot.Windows[0].Unit = "USD"
	if exhausted(r, now) {
		t.Fatal("local usage must not consume a quota expressed in another unit")
	}
}

func BenchmarkUsageBudgetWindow(b *testing.B) {
	now := time.Now()
	r := &reading{snapshot: &Snapshot{Windows: []Window{
		{Name: "rolling", Status: "ok", Used: 10, Limit: 100, ResetAt: now.Add(time.Minute)},
		{Name: "weekly", Status: "ok", Used: 20, Limit: 100, ResetAt: now.Add(time.Hour)},
	}}}
	b.ReportAllocs()
	for b.Loop() {
		exhausted(r, now)
	}
}
