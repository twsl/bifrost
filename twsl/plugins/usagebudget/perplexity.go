package usagebudget

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

const (
	perplexityBaseURL   = "https://console.perplexity.ai"
	perplexityCookieKey = "__Secure-next-auth.session-token"
	// perplexityRateLimitURL serves the consumer-web quotas (remaining pro,
	// research and source queries) to a www.perplexity.ai session cookie. The
	// console API above serves the API balance. Neither accepts the
	// provider's API key: the API key's own rate limits (usage tiers) are not
	// exposed by any endpoint, so they are enforced from the 429 and
	// x-ratelimit response headers instead (see cooldown.go).
	//
	// The www endpoints are versioned and tenant-scoped: they expect
	// ?version=2.18&source=default, the x-app-apiclient/x-app-apiversion
	// headers, and an x-pplx-account header carrying the session's user id
	// (from /api/auth/session). Without the account header the answer falls
	// back to the anonymous quotas (every remaining count zero).
	perplexityWebBaseURL   = "https://www.perplexity.ai"
	perplexityWebVersion   = "2.18"
	perplexityRateLimitURL = perplexityWebBaseURL + "/rest/rate-limit/all?version=" + perplexityWebVersion + "&source=default"
	// perplexityAnalyticsBaseURL serves the organization Analytics API. It
	// takes its own analytics-only key (never the standard provider API key)
	// and reports usage time series, not remaining limits.
	perplexityAnalyticsBaseURL = "https://api.perplexity.ai"
	analyticsWindowDays        = 7
	analyticsMaxPages          = 10
)

type perplexitySource struct{}

func (s *perplexitySource) Name() string { return "perplexity" }

func (s *perplexitySource) Fetch(ctx context.Context, cfg Config, key schemas.Key) (*Snapshot, error) {
	cookie := cfg.resolvedCookie()
	analyticsKey := cfg.resolvedAnalyticsKey()
	if cookie == "" && analyticsKey == "" {
		return nil, fmt.Errorf("usagebudget: perplexity source requires a session cookie in session_cookie (for example env.PERPLEXITY_SESSION_COOKIE) or an analytics API key in analytics_api_key (for example env.PERPLEXITY_ANALYTICS_API_KEY)")
	}

	var windows []Window
	if cookie != "" {
		cookieWindows, err := s.fetchCookieWindows(ctx, cfg, cookie)
		if err != nil {
			return nil, err
		}
		windows = append(windows, cookieWindows...)
	}
	if analyticsKey != "" {
		analyticsWindows, err := s.fetchAnalytics(ctx, cfg, analyticsKey)
		if err != nil {
			// With no cookie reading the analytics answer is the whole
			// refresh; beside one it is a second, independent reading and
			// its failure keeps the cookie windows.
			if cookie == "" {
				return nil, err
			}
		} else {
			windows = append(windows, analyticsWindows...)
		}
	}

	return &Snapshot{
		Provider:  cfg.Provider,
		Source:    s.Name(),
		Windows:   windows,
		FetchedAt: time.Now(),
	}, nil
}

// fetchCookieWindows reads the console balance and the www consumer quotas
// with the session cookie. The www quotas are best-effort: a failure there
// keeps the balance windows.
func (s *perplexitySource) fetchCookieWindows(ctx context.Context, cfg Config, cookie string) ([]Window, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = perplexityBaseURL
	}
	base = strings.TrimRight(base, "/")

	headers := map[string]string{
		"Cookie":        perplexityCookieKey + "=" + cookie,
		"Accept":        "application/json",
		"x-app-name":    "web",
		"x-app-version": "1",
	}

	body, err := doGetJSON(ctx, base+"/rest/pplx-api/v2/groups", headers)
	if err != nil {
		return nil, err
	}
	root := gjson.ParseBytes(body)
	groups := root.Get("groups")
	if !groups.Exists() {
		groups = root
	}
	orgID := perplexityOrgID(groups)
	if orgID == "" {
		return nil, fmt.Errorf("usagebudget: perplexity groups response contains no organization ID")
	}

	detail, err := doGetJSON(ctx, base+"/rest/pplx-api/v2/groups/"+url.PathEscape(orgID), headers)
	if err != nil {
		return nil, err
	}
	account := parsePerplexityAccount(gjson.ParseBytes(detail).Get("customerInfo"))

	windows := []Window{{
		Name:  "balance",
		Used:  account.balance,
		Limit: 0,
		Unit:  "USD",
	}}
	if account.autoTopUpAmount > 0 {
		windows = append(windows, Window{Name: "auto_top_up_amount", Used: account.autoTopUpAmount, Unit: "USD"})
	}
	if account.autoTopUpThreshold > 0 {
		windows = append(windows, Window{Name: "auto_top_up_threshold", Used: account.autoTopUpThreshold, Unit: "USD"})
	}
	if rateWindows := s.fetchRateLimits(ctx, cfg, headers); len(rateWindows) > 0 {
		windows = append(windows, rateWindows...)
	}
	return windows, nil
}

// fetchAnalytics reads the organization usage time series over the last
// analyticsWindowDays complete days: total credits with their per-model
// breakdown, and total queries. The Analytics API reports usage only, never
// remaining limits, so the windows carry no limit. Buckets are summed across
// every page; only complete UTC days are served, so the current day is not
// included.
func (s *perplexitySource) fetchAnalytics(ctx context.Context, cfg Config, apiKey string) ([]Window, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = perplexityAnalyticsBaseURL
	}
	base = strings.TrimRight(base, "/")
	headers := map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	}
	now := time.Now()
	start := now.AddDate(0, 0, -analyticsWindowDays)

	credits, byModel, err := s.analyticsDataset(ctx, base, headers, "credit_usage", start, now, true)
	if err != nil {
		return nil, err
	}
	queries, _, err := s.analyticsDataset(ctx, base, headers, "query_volume", start, now, false)
	if err != nil {
		return nil, err
	}

	windows := []Window{
		{Name: "credit_usage", Used: credits, Unit: "credits"},
		{Name: "query_volume", Used: queries, Unit: "queries"},
	}
	models := make([]string, 0, len(byModel))
	for model := range byModel {
		models = append(models, model)
	}
	slices.Sort(models)
	for _, model := range models {
		windows = append(windows, Window{Name: "credit_model:" + model, Used: byModel[model], Unit: "credits"})
	}
	return windows, nil
}

// analyticsDataset sums one dataset over the window, following pagination
// cursors. With modelBreakdown it also sums the Model axis per category.
func (s *perplexitySource) analyticsDataset(ctx context.Context, base string, headers map[string]string, dataset string, start, end time.Time, modelBreakdown bool) (float64, map[string]float64, error) {
	values := url.Values{}
	values.Set("dataset", dataset)
	values.Set("start_time", strconv.FormatInt(start.Unix(), 10))
	values.Set("end_time", strconv.FormatInt(end.Unix(), 10))
	values.Set("bucket_width", "1d")
	values.Set("limit", "31")
	endpoint := base + "/v1/analytics/computer/usage"

	var total float64
	var byModel map[string]float64
	if modelBreakdown {
		byModel = make(map[string]float64)
	}
	for page := 0; page < analyticsMaxPages; page++ {
		body, err := doGetJSON(ctx, endpoint+"?"+values.Encode(), headers)
		if err != nil {
			return 0, nil, err
		}
		root := gjson.ParseBytes(body)
		root.Get("data").ForEach(func(_, bucket gjson.Result) bool {
			total += numberValue(bucket.Get("count"))
			if modelBreakdown {
				bucket.Get("by_categories.Model").ForEach(func(_, entry gjson.Result) bool {
					category := strings.TrimSpace(entry.Get("category").String())
					if category != "" {
						byModel[category] += numberValue(entry.Get("count"))
					}
					return true
				})
			}
			return true
		})
		if !root.Get("has_more").Bool() {
			break
		}
		next := strings.TrimSpace(root.Get("next_page").String())
		if next == "" {
			break
		}
		values.Set("page", next)
	}
	return total, byModel, nil
}

func perplexityOrgID(groups gjson.Result) string {
	var first string
	groups.ForEach(func(_, group gjson.Result) bool {
		id := strings.TrimSpace(group.Get("id").String())
		if id == "" {
			id = strings.TrimSpace(group.Get("uuid").String())
		}
		if id == "" {
			return true
		}
		if first == "" {
			first = id
		}
		if group.Get("is_default_org").Bool() {
			first = id
			return false
		}
		return true
	})
	return first
}

type perplexityAccount struct {
	balance            float64
	pendingBalance     float64
	totalSpend         float64
	autoTopUpAmount    float64
	autoTopUpThreshold float64
}

// fetchRateLimits reads the www consumer quotas with the same session
// cookie as the console balance. The URL is the configured endpoint when one
// is set, else the test seam base, else the www endpoint. The session's
// account id is resolved first and sent as x-pplx-account; without it the
// endpoint answers the anonymous quotas, so a failed resolution still fetches
// (and parses) whatever it returns.
func (s *perplexitySource) fetchRateLimits(ctx context.Context, cfg Config, headers map[string]string) []Window {
	rateURL, webBase := perplexityRateLimitURLs(cfg)
	reqHeaders := make(map[string]string, len(headers)+3)
	for name, value := range headers {
		reqHeaders[name] = value
	}
	reqHeaders["x-app-apiclient"] = "default"
	reqHeaders["x-app-apiversion"] = perplexityWebVersion
	if accountID := perplexityAccountID(ctx, webBase, reqHeaders); accountID != "" {
		reqHeaders["x-pplx-account"] = accountID
	}
	body, err := doGetJSON(ctx, rateURL, reqHeaders)
	if err != nil {
		return nil
	}
	return parsePerplexityRateLimits(gjson.ParseBytes(body), time.Now())
}

// perplexityRateLimitURLs resolves the rate-limit URL and the web base the
// session endpoint lives on. An explicit endpoint is used verbatim and its
// origin is the web base; the seam base and the default www base get the
// versioned path.
func perplexityRateLimitURLs(cfg Config) (rateURL, webBase string) {
	if endpoint := strings.TrimSpace(cfg.Endpoint); endpoint != "" {
		webBase = perplexityWebBaseURL
		if parsed, err := url.Parse(endpoint); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			webBase = parsed.Scheme + "://" + parsed.Host
		}
		return endpoint, webBase
	}
	if base := strings.TrimSpace(cfg.BaseURL); base != "" {
		base = strings.TrimRight(base, "/")
		return base + "/rest/rate-limit/all?version=" + perplexityWebVersion + "&source=default", base
	}
	return perplexityRateLimitURL, perplexityWebBaseURL
}

// perplexityAccountID reads the session's user id from the auth session
// endpoint. An empty result means the session did not resolve to an account.
func perplexityAccountID(ctx context.Context, webBase string, headers map[string]string) string {
	body, err := doGetJSON(ctx, webBase+"/api/auth/session?version="+perplexityWebVersion+"&source=default", headers)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(gjson.ParseBytes(body).Get("user.id").String())
}

// parsePerplexityRateLimits maps one rate-limit/all answer to windows:
//
//   - remaining_pro, remaining_research, remaining_labs and
//     remaining_agentic_research become informational windows whose Used
//     holds the remaining count (their limits are not reported);
//   - model_specific_limits entries become "model:<name>" windows from their
//     used/limit or remaining/limit pairs;
//   - sources.source_to_limit entries become "source:<name>" windows from
//     monthly_limit and remaining, skipping entries with no limit (a null or
//     zero limit means the source is not entitled, not exhausted).
func parsePerplexityRateLimits(root gjson.Result, now time.Time) []Window {
	var windows []Window
	for _, field := range []string{"remaining_pro", "remaining_research", "remaining_labs", "remaining_agentic_research"} {
		if value := root.Get(field); value.Exists() && value.Type == gjson.Number {
			windows = append(windows, Window{Name: field, Used: value.Float(), Unit: "requests"})
		}
	}
	if detail := root.Get("free_queries.remaining_detail"); detail.Exists() {
		remaining, hasRemaining := detail.Get("remaining"), detail.Get("remaining").Exists()
		limit, hasLimit := detail.Get("limit"), detail.Get("limit").Exists()
		if hasRemaining && hasLimit {
			windows = append(windows, Window{
				Name:  "free_queries",
				Used:  max(numberValue(limit)-numberValue(remaining), 0),
				Limit: numberValue(limit),
				Unit:  "requests",
			})
		}
	}
	root.Get("model_specific_limits").ForEach(func(key, value gjson.Result) bool {
		window := Window{Name: "model:" + key.String(), Unit: "requests", ResetAt: parseResetAt(value, now)}
		if value.Get("used").Exists() {
			window.Used = numberValue(value.Get("used"))
			window.Limit = numberValue(value.Get("limit"))
		} else if value.Get("remaining").Exists() && value.Get("limit").Exists() {
			window.Limit = numberValue(value.Get("limit"))
			window.Used = max(window.Limit-numberValue(value.Get("remaining")), 0)
		} else if value.Type == gjson.Number {
			window.Used = value.Float()
		} else {
			return true
		}
		windows = append(windows, window)
		return true
	})
	root.Get("sources.source_to_limit").ForEach(func(key, value gjson.Result) bool {
		limit := value.Get("monthly_limit")
		remaining := value.Get("remaining")
		if !limit.Exists() || !remaining.Exists() || limit.Type == gjson.Null || numberValue(limit) <= 0 {
			return true
		}
		windows = append(windows, Window{
			Name:  "source:" + key.String(),
			Used:  max(numberValue(limit)-numberValue(remaining), 0),
			Limit: numberValue(limit),
			Unit:  "requests",
		})
		return true
	})
	return windows
}

func parsePerplexityAccount(info gjson.Result) perplexityAccount {
	return perplexityAccount{
		balance:            numberValue(info.Get("balance")),
		pendingBalance:     numberValue(info.Get("pending_balance")),
		totalSpend:         numberValue(info.Get("spend.total_spend")),
		autoTopUpAmount:    numberValue(info.Get("auto_top_up_amount")),
		autoTopUpThreshold: numberValue(info.Get("auto_top_up_threshold")),
	}
}
