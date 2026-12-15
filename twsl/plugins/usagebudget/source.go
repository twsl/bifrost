// Package usagebudget provides portable adapters that read provider-reported
// usage and turn it into a common snapshot shape.
package usagebudget

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/network"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

// Window is a provider-reported quota or balance.
type Window struct {
	Name    string    `json:"name"`
	Used    float64   `json:"used"`
	Limit   float64   `json:"limit"`
	ResetAt time.Time `json:"reset_at"`
	Unit    string    `json:"unit"`
	Status  string    `json:"status"`
}

type Snapshot struct {
	Provider  schemas.ModelProvider `json:"provider"`
	Source    string                `json:"source"`
	Windows   []Window              `json:"windows"`
	FetchedAt time.Time             `json:"fetched_at"`
}

const (
	requestTimeout = 15 * time.Second
	maxReadBytes   = 1 << 20
	maxErrorBytes  = 1024
)

// Config selects a usage source and supplies the values it needs.
type Config struct {
	Provider        schemas.ModelProvider
	Source          string
	Endpoint        string
	BaseURL         string
	SessionCookie   string
	AnalyticsAPIKey string
}

// Source fetches a usage snapshot from a provider-specific API.
type Source interface {
	Name() string
	Fetch(ctx context.Context, cfg Config, key schemas.Key) (*Snapshot, error)
}

// resolvedCookie resolves an env.NAME reference to its environment value.
func (c Config) resolvedCookie() string {
	return resolveEnvRef(c.SessionCookie)
}

// resolvedAnalyticsKey resolves the Perplexity analytics key the same way,
// falling back to PERPLEXITY_ANALYTICS_API_KEY from the environment when the
// policy does not name one.
func (c Config) resolvedAnalyticsKey() string {
	if key := resolveEnvRef(c.AnalyticsAPIKey); key != "" {
		return key
	}
	return strings.TrimSpace(os.Getenv("PERPLEXITY_ANALYTICS_API_KEY"))
}

func resolveEnvRef(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "env.") {
		return strings.TrimSpace(os.Getenv(strings.TrimSpace(strings.TrimPrefix(value, "env."))))
	}
	return value
}

// New builds the source named by cfg.Source, or infers it from cfg.Provider.
func New(cfg Config) (Source, error) {
	source := strings.ToLower(strings.TrimSpace(cfg.Source))
	if source == "" {
		source = inferSource(cfg.Provider)
	}

	switch source {
	case "opencode", "opencode-go", "opencode-zen":
		return &opencodeSource{}, nil
	case "deepseek":
		return &deepseekSource{}, nil
	case "perplexity":
		return &perplexitySource{}, nil
	case "copilot", "github-copilot", "githubcopilot":
		return &copilotSource{}, nil
	case "generic", "custom":
		return &genericSource{}, nil
	default:
		return nil, fmt.Errorf("usagebudget: unsupported source %q", cfg.Source)
	}
}

func inferSource(provider schemas.ModelProvider) string {
	switch provider {
	case schemas.OpencodeGo, schemas.OpencodeZen:
		return "opencode"
	case schemas.DeepSeek:
		return "deepseek"
	case schemas.Perplexity:
		return "perplexity"
	case schemas.GithubCopilot:
		return "copilot"
	default:
		return "generic"
	}
}

var (
	publicHTTPClient   = network.NewSSRFSafeHTTPClient(requestTimeout)
	loopbackHTTPClient = &http.Client{Timeout: requestTimeout, Transport: &http.Transport{Proxy: nil}}
)

// clientForURL keeps the strict SSRF policy for configured public endpoints.
// Loopback is reserved for local/test servers; a plain client is used there so
// a self-hosted or httptest endpoint is reachable.
func clientForURL(rawURL string) *http.Client {
	parsed, err := url.Parse(rawURL)
	if err != nil || isLoopbackHost(parsed.Hostname()) {
		return loopbackHTTPClient
	}
	return publicHTTPClient
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func doGetJSON(ctx context.Context, rawURL string, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("usagebudget: build request: %w", err)
	}
	for name, value := range headers {
		if value != "" {
			req.Header.Set(name, value)
		}
	}

	resp, err := clientForURL(rawURL).Do(req)
	if err != nil {
		return nil, fmt.Errorf("usagebudget: GET %s: %w", safeURL(rawURL), err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReadBytes))
	if err != nil {
		return nil, fmt.Errorf("usagebudget: read %s: %w", safeURL(rawURL), err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("usagebudget: GET %s returned status %d: %s", safeURL(rawURL), resp.StatusCode, truncateBody(body))
	}
	return body, nil
}

func safeURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" {
		return "<url>"
	}
	return parsed.Scheme + "://" + parsed.Host + parsed.Path
}

func truncateBody(body []byte) string {
	text := strings.ToValidUTF8(string(body), "")
	if len(text) > maxErrorBytes {
		text = text[:maxErrorBytes] + "...(truncated)"
	}
	return strings.TrimSpace(text)
}

func bearerHeaders(key schemas.Key) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + key.Value.GetValue(),
		"Accept":        "application/json",
	}
}

func numberValue(result gjson.Result) float64 {
	if result.Type == gjson.String {
		value, _ := strconv.ParseFloat(result.String(), 64)
		return value
	}
	return result.Float()
}

// windowFromResult maps one JSON object to a Window. A percent-only object
// becomes a 0-100 window; otherwise the unit defaults to dollars.
func windowFromResult(obj gjson.Result, name string, now time.Time) Window {
	window := Window{
		Name:    name,
		Status:  obj.Get("status").String(),
		ResetAt: parseResetAt(obj, now),
	}
	if percent := obj.Get("percent"); percent.Exists() {
		used := obj.Get("used")
		limit := obj.Get("limit")
		if !used.Exists() && !limit.Exists() || numberValue(used) == 0 && numberValue(limit) == 0 {
			window.Used = numberValue(percent)
			window.Limit = 100
			window.Unit = "percent"
			return window
		}
	}
	window.Used = numberValue(obj.Get("used"))
	window.Limit = numberValue(obj.Get("limit"))
	window.Unit = obj.Get("unit").String()
	if window.Unit == "" {
		window.Unit = "dollars"
	}
	return window
}

func parseResetAt(obj gjson.Result, now time.Time) time.Time {
	for _, field := range []string{"resetsAt", "resetAt", "resets_at", "reset_at"} {
		value := obj.Get(field)
		if !value.Exists() {
			continue
		}
		text := strings.TrimSpace(value.String())
		if parsed, err := time.Parse(time.RFC3339, text); err == nil {
			return parsed
		}
	}
	for _, field := range []string{"resetInSec", "reset_in_sec", "resetInSeconds"} {
		value := obj.Get(field)
		if value.Exists() && numberValue(value) > 0 {
			return now.Add(time.Duration(numberValue(value) * float64(time.Second)))
		}
	}
	return time.Time{}
}

// orderedWindows puts known opencode window names in a stable order, keeping
// any additional names in their original order at the end.
func orderedWindows(windows []Window) []Window {
	rank := map[string]int{"rolling": 0, "weekly": 1, "monthly": 2}
	ordered := make([]Window, 0, len(windows))
	for target := 0; target < len(rank); target++ {
		for _, window := range windows {
			if rank[window.Name] == target {
				ordered = append(ordered, window)
			}
		}
	}
	for _, window := range windows {
		if _, known := rank[window.Name]; !known {
			ordered = append(ordered, window)
		}
	}
	return ordered
}
