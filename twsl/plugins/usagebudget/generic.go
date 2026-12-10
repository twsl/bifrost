package usagebudget

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

type genericSource struct{}

func (s *genericSource) Name() string { return "generic" }

func (s *genericSource) Fetch(ctx context.Context, cfg Config, key schemas.Key) (*Snapshot, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("usagebudget: generic source requires an absolute endpoint URL")
	}

	now := time.Now()
	body, err := doGetJSON(ctx, endpoint, bearerHeaders(key))
	if err != nil {
		return nil, err
	}

	var windows []Window
	root := gjson.ParseBytes(body)
	if list := root.Get("windows"); list.Exists() && list.IsArray() {
		list.ForEach(func(_, item gjson.Result) bool {
			name := strings.TrimSpace(item.Get("name").String())
			if name == "" {
				name = strings.TrimSpace(item.Get("id").String())
			}
			windows = append(windows, windowFromResult(item, name, now))
			return true
		})
	}

	return &Snapshot{
		Provider:  cfg.Provider,
		Source:    s.Name(),
		Windows:   windows,
		FetchedAt: now,
	}, nil
}
