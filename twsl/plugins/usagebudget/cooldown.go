package usagebudget

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// A saved cooldown is the wait a provider asked for after refusing an attempt
// (or the moment a rate-limit window refills). Hints are clamped to this range:
// below a second invites an immediate retry storm, and beyond a day a header
// value cannot be trusted to park a key.
const (
	minCooldown = time.Second
	maxCooldown = 24 * time.Hour
	// defaultRefusalCooldown holds a key briefly when the provider refused it
	// for quota or rate limit but gave no wait of its own.
	defaultRefusalCooldown = 30 * time.Second
)

// Cooldown is one key's saved wait. Model is empty when the refusal covers
// every model the key serves (a quota or billing refusal); otherwise the wait
// applies only to Model.
type Cooldown struct {
	Provider     string    `json:"provider"`
	Model        string    `json:"model,omitempty"`
	KeyID        string    `json:"key_id"`
	Until        time.Time `json:"until"`
	DurationMs   int64     `json:"duration_ms"`
	Source       string    `json:"source"`
	StatusCode   int       `json:"status_code,omitempty"`
	ObservedAt   time.Time `json:"observed_at"`
	FailureClass string    `json:"failure_class,omitempty"`
}

// headerLookup reads a header map case-insensitively: providers answer with
// different casings and the extraction layer keeps the wire casing.
func headerLookup(headers map[string]string, name string) (string, bool) {
	if value, ok := headers[name]; ok {
		return value, true
	}
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value, true
		}
	}
	return "", false
}

func headerFloat(headers map[string]string, name string) (float64, bool) {
	value, ok := headerLookup(headers, name)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, false
	}
	return parsed, true
}

// clampCooldown bounds a hint before it becomes a duration, so a huge value
// cannot overflow the conversion.
func clampCooldown(duration time.Duration) time.Duration {
	if duration < minCooldown {
		return minCooldown
	}
	if duration > maxCooldown {
		return maxCooldown
	}
	return duration
}

// scaledCooldown converts a count of units to a clamped duration, bounding the
// count first so a huge header value cannot overflow time.Duration.
func scaledCooldown(count float64, unit time.Duration) time.Duration {
	bound := float64(maxCooldown / unit)
	return clampCooldown(time.Duration(min(max(count, 0), bound) * float64(unit)))
}

// parseCooldownHint reads the wait a provider asked for, in priority order:
// the retry hint core already stamped on the error (milliseconds), then the
// retry-after-ms header (milliseconds), then Retry-After (seconds or an HTTP
// date). Source names the header the wait came from.
func parseCooldownHint(headers map[string]string, errRetryAfterMs int64, now time.Time) (time.Duration, string, bool) {
	if errRetryAfterMs > 0 {
		return clampCooldown(time.Duration(errRetryAfterMs) * time.Millisecond), "retry_after_ms", true
	}
	if value, ok := headerLookup(headers, "retry-after-ms"); ok {
		if ms, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil && !math.IsNaN(ms) && !math.IsInf(ms, 0) {
			return scaledCooldown(ms, time.Millisecond), "retry-after-ms", true
		}
	}
	if value, ok := headerLookup(headers, "Retry-After"); ok {
		value = strings.TrimSpace(value)
		if seconds, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) {
			return scaledCooldown(seconds, time.Second), "Retry-After", true
		}
		if at, err := http.ParseTime(value); err == nil {
			return clampCooldown(at.Sub(now)), "Retry-After", true
		}
	}
	return 0, "", false
}

// parseResetValue reads a rate-limit reset header: Unix seconds, an RFC 3339
// time, or a duration such as "120ms" or "1m30s". now anchors durations.
func parseResetValue(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds > 0 {
		return time.Unix(seconds, 0).UTC(), true
	}
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return at.UTC(), true
	}
	if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
		return now.Add(duration).UTC(), true
	}
	return time.Time{}, false
}

// rateLimitFamily is one header family's limit, remaining and reset.
type rateLimitFamily struct {
	window string
	unit   string
	limit  string
	used   string
	remain string
	reset  string
}

// rateLimitWindows maps the rate-limit headers a successful (or refused)
// response carries to usage windows, one per family present:
//
//   - x-ratelimit-limit / -remaining / -used / -reset: the un-suffixed
//     request limit (Perplexity Agent and Context APIs report their request
//     limit this way, with reset as Unix seconds);
//   - x-ratelimit-limit-requests / -tokens and the matching remaining/used/
//     reset headers;
//   - anthropic-ratelimit-requests-limit / -remaining / -reset and the tokens
//     twin, whose reset is an RFC 3339 time.
//
// A window is emitted only when the family carries a limit or a remaining
// count. Remaining zero marks the window rate-limited until its reset.
func rateLimitWindows(headers map[string]string, now time.Time) []Window {
	if len(headers) == 0 {
		return nil
	}
	families := []rateLimitFamily{
		{window: "requests", unit: "requests",
			limit: "x-ratelimit-limit", used: "x-ratelimit-used", remain: "x-ratelimit-remaining", reset: "x-ratelimit-reset"},
		{window: "requests", unit: "requests",
			limit: "x-ratelimit-limit-requests", used: "x-ratelimit-used-requests", remain: "x-ratelimit-remaining-requests", reset: "x-ratelimit-reset-requests"},
		{window: "tokens", unit: "tokens",
			limit: "x-ratelimit-limit-tokens", used: "x-ratelimit-used-tokens", remain: "x-ratelimit-remaining-tokens", reset: "x-ratelimit-reset-tokens"},
		{window: "requests", unit: "requests",
			limit: "anthropic-ratelimit-requests-limit", remain: "anthropic-ratelimit-requests-remaining", reset: "anthropic-ratelimit-requests-reset"},
		{window: "tokens", unit: "tokens",
			limit: "anthropic-ratelimit-tokens-limit", remain: "anthropic-ratelimit-tokens-remaining", reset: "anthropic-ratelimit-tokens-reset"},
	}
	var windows []Window
	seen := make(map[string]bool, len(families))
	for _, family := range families {
		if seen[family.window] {
			continue
		}
		limit, hasLimit := headerFloat(headers, family.limit)
		remaining, hasRemaining := headerFloat(headers, family.remain)
		used, hasUsed := headerFloat(headers, family.used)
		if !hasLimit && !hasRemaining && !hasUsed {
			continue
		}
		seen[family.window] = true
		window := Window{Name: family.window, Limit: limit, Unit: family.unit}
		switch {
		case hasUsed:
			window.Used = used
		case hasLimit && hasRemaining:
			window.Used = max(limit-remaining, 0)
		}
		if hasRemaining && remaining == 0 {
			window.Status = "rate-limited"
		}
		if value, ok := headerLookup(headers, family.reset); ok {
			if at, parsed := parseResetValue(value, now); parsed {
				window.ResetAt = at
			}
		}
		windows = append(windows, window)
	}
	return windows
}
