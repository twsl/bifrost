package usagebudget

import (
	"context"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

const opencodeUsageURL = "https://opencode.ai/inference/go/v1/usage"

type opencodeSource struct{}

func (s *opencodeSource) Name() string { return "opencode" }

func (s *opencodeSource) Fetch(ctx context.Context, cfg Config, key schemas.Key) (*Snapshot, error) {
	now := time.Now()
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		endpoint = opencodeUsageURL
	}

	body, err := doGetJSON(ctx, endpoint, bearerHeaders(key))
	if err != nil {
		return nil, err
	}

	return &Snapshot{
		Provider:  cfg.Provider,
		Source:    s.Name(),
		Windows:   parseOpenCodeWindows(gjson.ParseBytes(body), now),
		FetchedAt: now,
	}, nil
}

// parseOpenCodeWindows accepts the usage-object shape and the windows-array
// shape (including the legacy rollingUsage/weeklyUsage/monthlyUsage fields).
func parseOpenCodeWindows(root gjson.Result, now time.Time) []Window {
	var windows []Window

	if list := root.Get("windows"); list.Exists() && list.IsArray() {
		list.ForEach(func(_, item gjson.Result) bool {
			name := strings.TrimSpace(item.Get("name").String())
			if name == "" {
				name = strings.TrimSpace(item.Get("id").String())
			}
			windows = append(windows, windowFromResult(item, name, now))
			return true
		})
		return windows
	}

	usage := root.Get("usage")
	for _, name := range []string{"rolling", "weekly", "monthly"} {
		if window := usage.Get(name); window.Exists() {
			windows = append(windows, windowFromResult(window, name, now))
		}
	}

	for _, legacy := range []struct{ name, field string }{
		{"rolling", "rollingUsage"},
		{"weekly", "weeklyUsage"},
		{"monthly", "monthlyUsage"},
	} {
		window := root.Get(legacy.field)
		if !window.Exists() {
			window = usage.Get(legacy.field)
		}
		if window.Exists() {
			windows = append(windows, windowFromResult(window, legacy.name, now))
		}
	}

	return orderedWindows(windows)
}
