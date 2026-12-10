package usagebudget

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

const (
	perplexityBaseURL   = "https://console.perplexity.ai"
	perplexityCookieKey = "__Secure-next-auth.session-token"
)

type perplexitySource struct{}

func (s *perplexitySource) Name() string { return "perplexity" }

func (s *perplexitySource) Fetch(ctx context.Context, cfg Config, key schemas.Key) (*Snapshot, error) {
	cookie := cfg.resolvedCookie()
	if cookie == "" {
		return nil, fmt.Errorf("usagebudget: perplexity source requires a session cookie in session_cookie (for example env.PERPLEXITY_SESSION_COOKIE)")
	}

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

	return &Snapshot{
		Provider:  cfg.Provider,
		Source:    s.Name(),
		Windows:   windows,
		FetchedAt: time.Now(),
	}, nil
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

func parsePerplexityAccount(info gjson.Result) perplexityAccount {
	return perplexityAccount{
		balance:            numberValue(info.Get("balance")),
		pendingBalance:     numberValue(info.Get("pending_balance")),
		totalSpend:         numberValue(info.Get("spend.total_spend")),
		autoTopUpAmount:    numberValue(info.Get("auto_top_up_amount")),
		autoTopUpThreshold: numberValue(info.Get("auto_top_up_threshold")),
	}
}
