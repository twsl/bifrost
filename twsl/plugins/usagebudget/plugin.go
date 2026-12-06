package usagebudget

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
)

const PluginName = "provider-usage-budget"

type Policy struct {
	Mode      string `json:"mode"`
	UsageType string `json:"usage_type"`

	Enabled              bool   `json:"enabled"`
	Source               string `json:"source"`
	Endpoint             string `json:"endpoint"`
	SessionCookie        string `json:"session_cookie"`
	RefreshSeconds       int    `json:"refresh_interval_seconds"`
	RefreshAfterRequests uint64 `json:"refresh_after_requests"`
}

type Settings struct {
	Providers map[schemas.ModelProvider]Policy `json:"providers"`
	Keys      map[string]Policy                `json:"keys"`
}

type Status struct {
	Exhausted     bool      `json:"exhausted"`
	Available     bool      `json:"available"`
	Editable      bool      `json:"editable"`
	Enabled       bool      `json:"enabled"`
	Snapshot      *Snapshot `json:"snapshot,omitempty"`
	RefreshFailed bool      `json:"refresh_failed,omitempty"`
}

type counters struct {
	requests atomic.Uint64
	tokens   atomic.Uint64
	cost     atomic.Uint64
}

func (c *counters) addCost(amount float64) {
	if amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return
	}
	for old := c.cost.Load(); ; old = c.cost.Load() {
		if c.cost.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+amount)) {
			return
		}
	}
}

func (c *counters) usage(kind string) float64 {
	switch kind {
	case "tokens":
		return float64(c.tokens.Load())
	case "requests":
		return float64(c.requests.Load())
	case "dollars":
		return math.Float64frombits(c.cost.Load())
	default:
		return 0
	}
}

type reading struct {
	requestBase uint64
	usageBase   float64
	counters    *counters
	key         *registry.ProviderKey
	policy      Policy
	snapshot    *Snapshot
	attemptedAt time.Time
	failed      bool
}

type attemptKey struct{}

type costCalculator interface {
	CalculateRequestCost(*schemas.BifrostContext, *schemas.BifrostResponse) float64
}

type Plugin struct {
	cost        costCalculator
	live        *livestore.Store
	settings    *livestore.Table[string, Settings]
	preferences *livestore.Table[string, bool]
	readings    *livestore.Table[string, *reading]
	requests    *livestore.Table[string, *counters]
	editable    bool
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

var _ schemas.LLMPlugin = (*Plugin)(nil)

func Init(ctx context.Context, live *livestore.Store, settings Settings, preferences map[string]bool, editable bool, cost costCalculator) (*Plugin, error) {
	if live == nil {
		return nil, livestore.ErrNoLiveStore
	}
	config, err := live.NewTable[string, Settings](ctx, "twsl_usage_budget_settings")
	if err != nil {
		return nil, err
	}
	prefs, err := live.NewTable[string, bool](ctx, "twsl_usage_budget_preferences")
	if err != nil {
		return nil, err
	}
	readings, err := live.NewTable[string, *reading](ctx, "twsl_usage_budget_readings")
	if err != nil {
		return nil, err
	}
	requests, err := live.NewTable[string, *counters](ctx, "twsl_usage_budget_requests")
	if err != nil {
		return nil, err
	}
	config.Put(PluginName, settings)
	for id, enabled := range preferences {
		prefs.Put(id, enabled)
	}
	ctx, cancel := context.WithCancel(ctx)
	p := &Plugin{cost: cost, live: live, settings: config, preferences: prefs, readings: readings, requests: requests, editable: editable, cancel: cancel}
	p.wg.Go(func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			p.refresh(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	return p, nil
}

func (p *Plugin) GetName() string { return PluginName }
func (p *Plugin) Cleanup() error {
	p.cancel()
	p.wg.Wait()
	return nil
}

func (p *Plugin) policy(key *registry.ProviderKey) (Policy, Config, bool) {
	settings, _ := p.settings.Get(PluginName)
	providerPolicy, providerConfigured := settings.Providers[key.Provider]
	policy, ok := settings.Keys[key.Key.ID]
	if !ok {
		policy = providerPolicy
	}
	if providerConfigured {
		if enabled, ok := p.preferences.Get(key.Key.ID); ok {
			policy.Enabled = enabled
		}
	}
	cfg := Config{Provider: key.Provider, Source: policy.Source, Endpoint: policy.Endpoint, SessionCookie: policy.SessionCookie}
	return policy, cfg, providerConfigured
}

func (p *Plugin) SetPreference(id string, enabled bool) { p.preferences.Put(id, enabled) }

func (p *Plugin) Preview(id string, provider schemas.ModelProvider) Status {
	key := &registry.ProviderKey{Provider: provider, Key: schemas.Key{ID: id}}
	policy, cfg, providerConfigured := p.policy(key)
	return Status{Available: providerConfigured && sourceAvailable(cfg), Editable: p.editable, Enabled: policy.Enabled}
}

func sourceAvailable(cfg Config) bool {
	source, err := New(cfg)
	if err != nil {
		return false
	}
	switch source.Name() {
	case "perplexity":
		return cfg.resolvedCookie() != ""
	case "generic":
		return strings.TrimSpace(cfg.Endpoint) != ""
	default:
		return true
	}
}

func (p *Plugin) Status(id string) (Status, bool) {
	key, ok := p.live.Collections.ProviderKeys.Get(id)
	if !ok {
		return Status{}, false
	}
	policy, cfg, providerConfigured := p.policy(key)
	status := Status{Available: providerConfigured && sourceAvailable(cfg), Editable: p.editable, Enabled: policy.Enabled}
	if r, ok := p.readings.Get(id); ok && r.key == key && r.policy == policy {
		status.Snapshot, status.RefreshFailed = r.snapshot, r.failed
		status.Exhausted = policy.Enabled && exhausted(r, time.Now())
	}
	return status, true
}

func refreshInterval(policy Policy) time.Duration {
	if policy.RefreshSeconds <= 0 {
		return time.Minute
	}
	return time.Duration(policy.RefreshSeconds) * time.Second
}

func (p *Plugin) refresh(ctx context.Context) {
	p.live.Collections.ProviderKeys.Range(func(key *registry.ProviderKey) bool {
		if ctx.Err() != nil {
			return false
		}
		p.refreshKey(ctx, key)
		return true
	})
	p.readings.Range(func(id string, _ *reading) bool {
		if _, ok := p.live.Collections.ProviderKeys.Get(id); !ok {
			p.readings.Delete(id)
			p.requests.Delete(id)
		}
		return true
	})
}

func (p *Plugin) refreshKey(ctx context.Context, key *registry.ProviderKey) {
	policy, cfg, _ := p.policy(key)
	id := key.Key.ID
	if !policy.Enabled || (key.Key.Enabled != nil && !*key.Key.Enabled) {
		p.readings.Delete(id)
		p.requests.Delete(id)
		return
	}
	now := time.Now()
	old, ok := p.readings.Get(id)
	current := ok && old.key == key && old.policy == policy
	count := p.counter(id)
	if current {
		due := now.Sub(old.attemptedAt) >= refreshInterval(policy)
		threshold := policy.RefreshAfterRequests > 0 && count.requests.Load()-old.requestBase >= policy.RefreshAfterRequests && !old.failed
		if old.snapshot != nil && !old.failed && policy.Mode != "prepaid" {
			for _, window := range old.snapshot.Windows {
				due = due || (window.ResetAt.After(old.snapshot.FetchedAt) && !window.ResetAt.After(now))
			}
		}
		if !due && !threshold {
			return
		}
	}
	usageBase := count.usage(policy.UsageType)
	result := &reading{key: key, policy: policy, attemptedAt: now, counters: count, requestBase: count.requests.Load(), usageBase: usageBase}
	if current {
		result.snapshot = old.snapshot
		result.usageBase = old.usageBase
	}
	source, err := New(cfg)
	if err == nil {
		snapshot, fetchErr := source.Fetch(ctx, cfg, key.Key)
		if fetchErr == nil && snapshot != nil && len(snapshot.Windows) > 0 {
			result.snapshot = snapshot
			result.usageBase = usageBase
		} else {
			result.failed = true
		}
	} else {
		result.failed = true
	}
	p.readings.Put(id, result)
}

func (p *Plugin) counter(id string) *counters {
	return p.requests.GetOrCompute(id, func() (*counters, time.Duration, bool) {
		return &counters{}, 0, true
	})
}

func exhausted(r *reading, now time.Time) bool {
	snapshot := r.snapshot
	if snapshot == nil {
		return false
	}
	for _, window := range snapshot.Windows {
		if r.policy.Mode != "prepaid" && !window.ResetAt.IsZero() && !now.Before(window.ResetAt) {
			continue
		}
		status := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(window.Status), "_", "-"))
		switch status {
		case "rate-limited", "limited", "exceeded":
			return true
		}
		if (r.policy.Mode == "remaining" || r.policy.Mode == "prepaid") && sameUnit(r.policy.UsageType, window.Unit) &&
			(window.Limit > 0 || window.Name == "balance") {
			remaining := window.Used
			if window.Limit > 0 {
				remaining = window.Limit - window.Used
			}
			if r.counters.usage(r.policy.UsageType)-r.usageBase >= remaining {
				return true
			}
		}
		if window.Limit > 0 && window.Used >= window.Limit {
			return true
		}
		if (snapshot.Source == "deepseek" || snapshot.Source == "perplexity") && window.Name == "balance" && (status == "unavailable" || window.Used <= 0) {
			return true
		}
	}
	return false
}

func sameUnit(kind, unit string) bool {
	switch kind {
	case "dollars":
		return strings.EqualFold(unit, "USD") || strings.EqualFold(unit, "dollars")
	case "tokens", "requests":
		return strings.EqualFold(unit, kind)
	default:
		return false
	}
}

func (p *Plugin) PreRequestHook(*schemas.BifrostContext, *schemas.BifrostRequest) error { return nil }

func (p *Plugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	provider, _, _ := req.GetRequestFields()
	keys, ok := p.live.Views.ProviderKeyLists.Get(string(provider))
	if !ok {
		return req, nil, nil
	}
	allowed, restricted := ctx.Value(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys).([]string)
	now := time.Now()
	var filtered []string
	active := false
	for i, key := range *keys {
		if restricted && !contains(allowed, key.ID) {
			continue
		}
		if r, ok := p.readings.Get(key.ID); ok {
			record, present := p.live.Collections.ProviderKeys.Get(key.ID)
			if present && record == r.key {
				policy, _, _ := p.policy(record)
				if policy.Enabled && policy == r.policy {
					active = true
					if exhausted(r, now) {
						if filtered == nil {
							filtered = make([]string, 0, len(*keys)-1)
							for _, previous := range (*keys)[:i] {
								if !restricted || contains(allowed, previous.ID) {
									filtered = append(filtered, previous.ID)
								}
							}
						}
						continue
					}
				}
			}
		}
		if filtered != nil {
			filtered = append(filtered, key.ID)
		}
	}
	if filtered != nil {
		if len(filtered) == 0 {
			code := 429
			return req, &schemas.LLMPluginShortCircuit{Error: &schemas.BifrostError{
				IsBifrostError: true, StatusCode: &code, AllowFallbacks: schemas.Ptr(true), Error: &schemas.ErrorField{Message: "Provider usage budgets are exhausted"},
			}}, nil
		}
		ctx.SetValue(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys, filtered)
	}
	if active {
		ctx.SetValue(attemptKey{}, true)
	} else {
		ctx.ClearValue(attemptKey{})
	}
	return req, nil, nil
}

func contains(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func (p *Plugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	if active, _ := ctx.Value(attemptKey{}).(bool); !active {
		return resp, bifrostErr, nil
	}
	id, _ := ctx.Value(schemas.BifrostContextKeySelectedKeyID).(string)
	if id == "" {
		if trail, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord); len(trail) != 0 {
			id = trail[len(trail)-1].KeyID
		}
	}
	count, ok := p.requests.Get(id)
	if !ok {
		return resp, bifrostErr, nil
	}
	if resp != nil && bifrostErr == nil {
		if bifrost.IsStreamRequestType(resp.GetExtraFields().RequestType) && !bifrost.IsFinalChunk(ctx) {
			return resp, bifrostErr, nil
		}
	}
	if ctx.GetAndSetValue(attemptKey{}, false) == true {
		count.requests.Add(1)
		if r, ok := p.readings.Get(id); ok && r.policy.Mode != "" && r.policy.Mode != "mirror" && resp != nil {
			switch r.policy.UsageType {
			case "tokens":
				if n := responseTokens(resp); n > 0 {
					count.tokens.Add(uint64(n))
				}
			case "dollars":
				if p.cost != nil {
					count.addCost(p.cost.CalculateRequestCost(ctx, resp))
				}
			}
		}
	}
	return resp, bifrostErr, nil
}

func responseTokens(resp *schemas.BifrostResponse) int {
	switch {
	case resp.ChatResponse != nil && resp.ChatResponse.Usage != nil:
		return resp.ChatResponse.Usage.TotalTokens
	case resp.ResponsesResponse != nil && resp.ResponsesResponse.Usage != nil:
		return resp.ResponsesResponse.Usage.TotalTokens
	case resp.ResponsesStreamResponse != nil && resp.ResponsesStreamResponse.Response != nil && resp.ResponsesStreamResponse.Response.Usage != nil:
		return resp.ResponsesStreamResponse.Response.Usage.TotalTokens
	case resp.EmbeddingResponse != nil && resp.EmbeddingResponse.Usage != nil:
		return resp.EmbeddingResponse.Usage.TotalTokens
	default:
		return 0
	}
}

func ValidateSettings(settings Settings) error {
	validate := func(policy Policy) error {
		switch policy.Mode {
		case "", "mirror":
		case "remaining", "prepaid":
			switch policy.UsageType {
			case "requests", "tokens", "dollars":
			default:
				return fmt.Errorf("local budgets require usage_type requests, tokens, or dollars")
			}
		default:
			return fmt.Errorf("unknown budget mode %q", policy.Mode)
		}
		if policy.RefreshSeconds < 0 || policy.RefreshSeconds > 86400 {
			return fmt.Errorf("refresh_interval_seconds must be between 0 and 86400")
		}
		return nil
	}
	for provider, policy := range settings.Providers {
		if err := validate(policy); err != nil {
			return fmt.Errorf("provider %s: %w", provider, err)
		}
	}
	for id, policy := range settings.Keys {
		if err := validate(policy); err != nil {
			return fmt.Errorf("key %s: %w", id, err)
		}
	}
	return nil
}
