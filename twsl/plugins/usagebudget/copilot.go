package usagebudget

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

const (
	copilotBaseURL = "https://api.github.com"
	// copilotUserAgent matches the identity the Copilot provider sends on its
	// own seat lookup against the same endpoint.
	copilotUserAgent = "GitHubCopilotChat/0.40.0"
)

type copilotSource struct{}

func (s *copilotSource) Name() string { return "copilot" }

func (s *copilotSource) Fetch(ctx context.Context, cfg Config, key schemas.Key) (*Snapshot, error) {
	token := strings.TrimSpace(key.Value.GetValue())
	switch {
	case token == "":
		return nil, fmt.Errorf("usagebudget: copilot source requires a GitHub token on the key (a fine-grained personal access token, or a Sign in with GitHub token)")
	case strings.HasPrefix(token, "ghp_"), strings.HasPrefix(token, "ghs_"):
		return nil, fmt.Errorf("usagebudget: classic personal access tokens (ghp_) and GitHub App installation tokens (ghs_) cannot read Copilot quota; use a fine-grained personal access token or Sign in with GitHub")
	case !isGitHubToken(token):
		return nil, fmt.Errorf("usagebudget: a pre-minted Copilot API token cannot read Copilot quota; use a fine-grained personal access token or Sign in with GitHub")
	}

	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		base := strings.TrimSpace(cfg.BaseURL)
		if base == "" {
			base = copilotBaseURL
		}
		endpoint = strings.TrimRight(base, "/") + "/copilot_internal/user"
	}

	// The seat endpoint takes the GitHub token scheme, not a bearer token; this
	// is the same authentication the Copilot provider uses for its seat lookup.
	headers := map[string]string{
		"Authorization": "token " + token,
		"Accept":        "application/vnd.github+json",
		"User-Agent":    copilotUserAgent,
	}
	body, err := doGetJSON(ctx, endpoint, headers)
	if err != nil {
		return nil, err
	}

	root := gjson.ParseBytes(body)
	if !root.Get("quota_snapshots").Exists() {
		return nil, fmt.Errorf("usagebudget: Copilot response has no quota_snapshots")
	}
	windows := parseCopilotWindows(root, time.Now())
	if len(windows) == 0 {
		return nil, fmt.Errorf("usagebudget: Copilot response has no usable quota snapshots")
	}

	return &Snapshot{
		Provider:  cfg.Provider,
		Source:    s.Name(),
		Windows:   windows,
		FetchedAt: time.Now(),
	}, nil
}

// isGitHubToken reports whether a key value is a token the seat endpoint
// accepts: a fine-grained PAT, or a GitHub OAuth user token.
func isGitHubToken(value string) bool {
	return strings.HasPrefix(value, "github_pat_") ||
		strings.HasPrefix(value, "gho_") ||
		strings.HasPrefix(value, "ghu_")
}

// parseCopilotWindows maps the seat's quota snapshots to windows. The
// inline-completions snapshot is dropped while another snapshot exists:
// Bifrost never serves inline completions, so its exhaustion must not retire
// a key whose chat quota is healthy. The reset time falls back to the
// response-level quota_reset_date when a snapshot carries none of its own.
//
// Copilot now bills chat in AI credits (1 credit = $0.01) rather than premium
// requests, and a credit balance moves in fractions — one interaction can cost
// 0.7 credits. Credits are therefore float end to end, never rounded to whole
// requests. When a credits snapshot carries a real limit it supersedes the
// legacy premium-interactions mirror of the same pool, and a finite chat
// snapshot mirroring that pool is dropped with it.
func parseCopilotWindows(root gjson.Result, now time.Time) []Window {
	snapshots := root.Get("quota_snapshots")
	if !snapshots.Exists() {
		return nil
	}
	topReset := copilotResetAt(root, now)
	plan := copilotPlanOf(root)

	var entries []copilotEntry
	snapshots.ForEach(func(key, detail gjson.Result) bool {
		entries = append(entries, copilotEntry{name: strings.TrimSpace(key.String()), detail: detail})
		return true
	})
	hasChatQuota := slices.ContainsFunc(entries, func(e copilotEntry) bool { return !e.isCompletions() })
	slices.SortStableFunc(entries, func(a, b copilotEntry) int {
		return copilotRank(a) - copilotRank(b)
	})

	type parsed struct {
		entry  copilotEntry
		window Window
	}
	seen := make(map[string]bool)
	var parsedWindows []parsed
	for _, entry := range entries {
		if hasChatQuota && entry.isCompletions() {
			continue
		}
		window, ok := entry.window(topReset, now, plan)
		if !ok || seen[window.Name] {
			continue
		}
		seen[window.Name] = true
		parsedWindows = append(parsedWindows, parsed{entry: entry, window: window})
	}
	hasCreditsLimit := slices.ContainsFunc(parsedWindows, func(p parsed) bool {
		return p.entry.isCredits() && p.window.Unit == "credits" && p.window.Limit > 0
	})
	windows := make([]Window, 0, len(parsedWindows))
	for _, p := range parsedWindows {
		if hasCreditsLimit && p.entry.isPremium() {
			continue
		}
		if hasCreditsLimit && p.entry.isChat() && p.window.Limit > 0 {
			continue
		}
		windows = append(windows, p.window)
	}
	return windows
}

type copilotEntry struct {
	name   string
	detail gjson.Result
}

func (e copilotEntry) quotaID() string {
	return strings.TrimSpace(e.detail.Get("quota_id").String())
}

func (e copilotEntry) isCompletions() bool {
	return e.name == "completions" || e.quotaID() == "completions"
}

func (e copilotEntry) isCredits() bool {
	return strings.Contains(e.name, "credit") || strings.Contains(e.quotaID(), "credit")
}

func (e copilotEntry) isPremium() bool {
	return e.name == "premium_interactions" || e.quotaID() == "premium_interactions"
}

func (e copilotEntry) isChat() bool {
	return e.name == "chat" || e.quotaID() == "chat"
}

// copilotRank orders the snapshots that bind Bifrost requests first, so a
// duplicated quota keeps the credits reading, then the legacy
// premium-interactions one.
func copilotRank(e copilotEntry) int {
	switch {
	case e.isCredits():
		return 0
	case e.isPremium():
		return 1
	case e.isChat():
		return 2
	default:
		return 3
	}
}

// copilotPlan is the account tier the seat response reports. The plan only
// supplies a limit when a snapshot carries none of its own; an entitlement the
// seat reports always wins, since it already reflects the plan, any flex
// allotment and any pooled org allowance.
type copilotPlan string

const (
	copilotPlanUnknown    copilotPlan = ""
	copilotPlanFree       copilotPlan = "free"
	copilotPlanPro        copilotPlan = "pro"
	copilotPlanProPlus    copilotPlan = "pro_plus"
	copilotPlanMax        copilotPlan = "max"
	copilotPlanStudent    copilotPlan = "student"
	copilotPlanBusiness   copilotPlan = "business"
	copilotPlanEnterprise copilotPlan = "enterprise"
)

// Monthly AI-credit allowances by plan, base plus flex allotment. Free and
// Student allowances are not published, so they get no fallback limit and a
// credits snapshot without an entitlement stays a percent window.
var copilotCreditsByPlan = map[copilotPlan]float64{
	copilotPlanPro:        1500,
	copilotPlanProPlus:    7000,
	copilotPlanMax:        20000,
	copilotPlanBusiness:   1900,
	copilotPlanEnterprise: 3900,
}

// Legacy monthly premium-request allowances by plan, used only when a
// premium-interactions snapshot reports a percent and no entitlement.
var copilotPremiumByPlan = map[copilotPlan]float64{
	copilotPlanFree:       50,
	copilotPlanPro:        300,
	copilotPlanProPlus:    1500,
	copilotPlanMax:        1500,
	copilotPlanStudent:    300,
	copilotPlanBusiness:   300,
	copilotPlanEnterprise: 300,
}

func copilotPlanOf(root gjson.Result) copilotPlan {
	for _, field := range []string{"copilot_plan", "plan", "access_type_sku", "sku", "subscription_plan"} {
		plan := copilotPlanFromText(root.Get(field).String())
		if plan != copilotPlanUnknown {
			return plan
		}
	}
	return copilotPlanUnknown
}

func copilotPlanFromText(text string) copilotPlan {
	normalized := strings.ToLower(strings.TrimSpace(text))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	normalized = strings.ReplaceAll(normalized, " ", "_")
	switch {
	case normalized == "":
		return copilotPlanUnknown
	case strings.Contains(normalized, "enterprise"):
		return copilotPlanEnterprise
	case strings.Contains(normalized, "business"):
		return copilotPlanBusiness
	case strings.Contains(normalized, "max"):
		return copilotPlanMax
	case strings.Contains(normalized, "pro_plus") || strings.Contains(normalized, "proplus"):
		return copilotPlanProPlus
	case strings.Contains(normalized, "student") || strings.Contains(normalized, "academic"):
		return copilotPlanStudent
	case strings.Contains(normalized, "free"):
		return copilotPlanFree
	case strings.Contains(normalized, "pro") || normalized == "individual" || strings.Contains(normalized, "individual"):
		// The seat reports a paid individual subscription as "individual".
		return copilotPlanPro
	default:
		return copilotPlanUnknown
	}
}

// planLimit is the fallback limit for a snapshot that reports usage but no
// entitlement of its own: the plan's credit allowance for a credits snapshot,
// its legacy premium allowance for a premium one, and nothing for any other.
func (e copilotEntry) planLimit(plan copilotPlan) float64 {
	switch {
	case e.isCredits():
		return copilotCreditsByPlan[plan]
	case e.isPremium():
		return copilotPremiumByPlan[plan]
	default:
		return 0
	}
}

// roundCopilotAmount keeps derived credit arithmetic (1500 - 1499.3) from
// surfacing binary float noise (0.7000000000000455) in the API and the UI.
func roundCopilotAmount(value float64) float64 {
	return math.Round(value*1e6) / 1e6
}

func isFractional(value float64) bool {
	return value != math.Trunc(value)
}

func (e copilotEntry) window(topReset, now time.Time, plan copilotPlan) (Window, bool) {
	name := e.quotaID()
	if name == "" {
		name = e.name
	}
	if name == "" {
		return Window{}, false
	}
	resetAt := copilotResetAt(e.detail, now)
	if resetAt.IsZero() {
		resetAt = topReset
	}
	window := Window{Name: name, ResetAt: resetAt, Status: "ok"}
	unit := "requests"
	if e.isCredits() {
		unit = "credits"
	}

	if unlimited := e.detail.Get("unlimited"); unlimited.Exists() && isAvailable(unlimited) {
		window.Unit = unit
		return window, true
	}

	entitlement := numberValue(e.detail.Get("entitlement"))
	remaining := e.detail.Get("remaining")
	if !remaining.Exists() {
		remaining = e.detail.Get("quota_remaining")
	}
	percent := e.detail.Get("percent_remaining")
	// A premium snapshot whose numbers move in fractions is a credit balance
	// under its legacy name: premium requests are whole counts, credits are
	// not (an interaction can cost 0.7 credits).
	if !e.isCredits() && (isFractional(entitlement) || (remaining.Exists() && isFractional(numberValue(remaining)))) {
		unit = "credits"
	}
	limit := entitlement
	if limit <= 0 {
		limit = e.planLimit(plan)
	}

	switch {
	case limit > 0 && remaining.Exists():
		window.Limit = roundCopilotAmount(limit)
		window.Unit = unit
		left := numberValue(remaining)
		window.Used = roundCopilotAmount(limit - left)
		if window.Used < 0 {
			window.Used = 0
		}
		if left <= 0 {
			window.Status = "rate-limited"
		}
	case limit > 0 && percent.Exists():
		window.Limit = roundCopilotAmount(limit)
		window.Unit = unit
		left := limit * numberValue(percent) / 100
		window.Used = roundCopilotAmount(limit - left)
		if window.Used < 0 {
			window.Used = 0
		}
		if numberValue(percent) <= 0 {
			window.Status = "rate-limited"
		}
	case percent.Exists():
		window.Limit = 100
		window.Unit = "percent"
		window.Used = roundCopilotAmount(100 - numberValue(percent))
		if window.Used < 0 {
			window.Used = 0
		}
		if numberValue(percent) <= 0 {
			window.Status = "rate-limited"
		}
	default:
		return Window{}, false
	}
	return window, true
}

// copilotResetAt reads a reset time from the fields the seat response uses:
// an RFC3339 time, a date-only quota_reset_date, or a relative reset.
func copilotResetAt(obj gjson.Result, now time.Time) time.Time {
	if reset := parseResetAt(obj, now); !reset.IsZero() {
		return reset
	}
	for _, field := range []string{"quota_reset_date", "quotaResetDate", "quota_reset_at", "quotaResetAt", "reset_date"} {
		text := strings.TrimSpace(obj.Get(field).String())
		if text == "" {
			continue
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
			if parsed, err := time.Parse(layout, text); err == nil {
				return parsed
			}
		}
	}
	return time.Time{}
}
