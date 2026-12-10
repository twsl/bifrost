package usagebudget

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

const deepseekBaseURL = "https://api.deepseek.com"

type deepseekSource struct{}

func (s *deepseekSource) Name() string { return "deepseek" }

func (s *deepseekSource) Fetch(ctx context.Context, cfg Config, key schemas.Key) (*Snapshot, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = deepseekBaseURL
	}
	base = strings.TrimRight(base, "/")

	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		endpoint = base + "/user/balance"
	}
	body, err := doGetJSON(ctx, endpoint, bearerHeaders(key))
	if err != nil {
		return nil, err
	}

	root := gjson.ParseBytes(body)
	info := root.Get("balance_infos.0")
	if !info.Get("total_balance").Exists() {
		return nil, fmt.Errorf("usagebudget: DeepSeek response has no balance")
	}
	status := "ok"
	if available := root.Get("is_available"); available.Exists() && !isAvailable(available) {
		status = "unavailable"
	}
	if available := info.Get("is_available"); available.Exists() && !isAvailable(available) {
		status = "unavailable"
	}
	currency := info.Get("currency").String()

	windows := []Window{{
		Name:   "balance",
		Used:   numberValue(info.Get("total_balance")),
		Limit:  0,
		Unit:   currency,
		Status: status,
	}}
	for _, extra := range []struct{ name, field string }{
		{"granted", "granted_balance"},
		{"topped_up", "topped_up_balance"},
	} {
		if value := numberValue(info.Get(extra.field)); value != 0 {
			windows = append(windows, Window{
				Name:   extra.name,
				Used:   value,
				Limit:  0,
				Unit:   currency,
				Status: status,
			})
		}
	}

	return &Snapshot{
		Provider:  cfg.Provider,
		Source:    s.Name(),
		Windows:   windows,
		FetchedAt: time.Now(),
	}, nil
}

func isAvailable(result gjson.Result) bool {
	switch result.Type {
	case gjson.True:
		return true
	case gjson.False:
		return false
	case gjson.Number:
		return numberValue(result) != 0
	case gjson.String:
		value := strings.ToLower(strings.TrimSpace(result.String()))
		return value == "true" || value == "1" || value == "yes"
	default:
		return false
	}
}
