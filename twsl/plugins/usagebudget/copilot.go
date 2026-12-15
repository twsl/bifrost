package usagebudget

import (
	"context"
	"fmt"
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
func parseCopilotWindows(root gjson.Result, now time.Time) []Window {
	snapshots := root.Get("quota_snapshots")
	if !snapshots.Exists() {
		return nil
	}
	topReset := copilotResetAt(root, now)

	var entries []copilotEntry
	snapshots.ForEach(func(key, detail gjson.Result) bool {
		entries = append(entries, copilotEntry{name: strings.TrimSpace(key.String()), detail: detail})
		return true
	})
	hasChatQuota := slices.ContainsFunc(entries, func(e copilotEntry) bool { return !e.isCompletions() })
	slices.SortStableFunc(entries, func(a, b copilotEntry) int {
		return copilotRank(a) - copilotRank(b)
	})

	seen := make(map[string]bool)
	var windows []Window
	for _, entry := range entries {
		if hasChatQuota && entry.isCompletions() {
			continue
		}
		window, ok := entry.window(topReset, now)
		if !ok || seen[window.Name] {
			continue
		}
		seen[window.Name] = true
		windows = append(windows, window)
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

// copilotRank orders the snapshots that bind Bifrost requests first, so a
// duplicated quota keeps the premium-interactions reading.
func copilotRank(e copilotEntry) int {
	switch {
	case e.name == "premium_interactions" || e.quotaID() == "premium_interactions":
		return 0
	case e.name == "chat" || e.quotaID() == "chat":
		return 1
	default:
		return 2
	}
}

func (e copilotEntry) window(topReset, now time.Time) (Window, bool) {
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

	if unlimited := e.detail.Get("unlimited"); unlimited.Exists() && isAvailable(unlimited) {
		window.Unit = "requests"
		return window, true
	}

	entitlement := numberValue(e.detail.Get("entitlement"))
	remaining := e.detail.Get("remaining")
	if !remaining.Exists() {
		remaining = e.detail.Get("quota_remaining")
	}
	percent := e.detail.Get("percent_remaining")

	switch {
	case entitlement > 0 && remaining.Exists():
		window.Limit = entitlement
		window.Unit = "requests"
		left := numberValue(remaining)
		window.Used = entitlement - left
		if window.Used < 0 {
			window.Used = 0
		}
		if left <= 0 {
			window.Status = "rate-limited"
		}
	case entitlement > 0 && percent.Exists():
		window.Limit = entitlement
		window.Unit = "requests"
		left := entitlement * numberValue(percent) / 100
		window.Used = entitlement - left
		if window.Used < 0 {
			window.Used = 0
		}
		if numberValue(percent) <= 0 {
			window.Status = "rate-limited"
		}
	case percent.Exists():
		window.Limit = 100
		window.Unit = "percent"
		window.Used = 100 - numberValue(percent)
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
