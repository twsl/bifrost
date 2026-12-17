package usagebudget

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
)

const PluginName = "provider-usage-budget"

type Policy struct {
	Mode      string `json:"mode"`
	UsageType string `json:"usage_type"`

	Enabled              bool   `json:"enabled"`
	Source               string `json:"source"`
	Endpoint             string `json:"endpoint"`
	SessionCookie        string `json:"session_cookie"`
	AnalyticsAPIKey      string `json:"analytics_api_key"`
	RefreshSeconds       int    `json:"refresh_interval_seconds"`
	RefreshAfterRequests uint64 `json:"refresh_after_requests"`
}

type Settings struct {
	Providers map[schemas.ModelProvider]Policy `json:"providers"`
	Keys      map[string]Policy                `json:"keys"`
}

type RegisteredBudget struct {
	KeyID    string `json:"key_id"`
	KeyName  string `json:"key_name"`
	Provider string `json:"provider"`
	Status
}

// Status is one key's budget state. Source and the refresh fields are the
// effective values the key's policy resolves to, so a client shows the settings
// a budget actually runs with.
type Status struct {
	Mode            string `json:"mode"`
	UsageType       string `json:"usage_type,omitempty"`
	Source          string `json:"source,omitempty"`
	Exhausted       bool   `json:"exhausted"`
	Supported       bool   `json:"supported"`
	Available       bool   `json:"available"`
	Editable        bool   `json:"editable"`
	Enabled         bool   `json:"enabled"`
	ProviderEnabled bool   `json:"provider_enabled"`
	// RefreshIntervalSeconds is the polling interval after the policy default is applied.
	RefreshIntervalSeconds int `json:"refresh_interval_seconds"`
	// RefreshAfterRequests refreshes the reading after this many requests; zero means none.
	RefreshAfterRequests uint64 `json:"refresh_after_requests,omitempty"`
	// LastAttemptAt is when the current reading was last fetched; omitted before the first attempt.
	LastAttemptAt time.Time `json:"last_attempt_at,omitzero"`
	Snapshot      *Snapshot `json:"snapshot,omitempty"`
	RefreshFailed bool      `json:"refresh_failed,omitempty"`
	// Cooldown is the saved provider wait still in force for this key, when one
	// was observed from a refused or rate-limited response.
	Cooldown *Cooldown `json:"cooldown,omitempty"`
}

// ProviderStatus is the provider-level switch for usage-synced budgets. Enabled
// is the effective state after the provider preference and config.json, and on
// by default for a configured provider with a usable source; keys of the
// provider are on by default while it is on.
type ProviderStatus struct {
	Provider  string `json:"provider"`
	Supported bool   `json:"supported"`
	Available bool   `json:"available"`
	Editable  bool   `json:"editable"`
	Enabled   bool   `json:"enabled"`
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

func (c *counters) spent() float64 {
	return math.Float64frombits(c.cost.Load())
}

type reading struct {
	requestBase        uint64
	refreshRequestBase uint64
	tokenBase          uint64
	costBase           float64
	counters           *counters
	key                *registry.ProviderKey
	policy             Policy
	snapshot           *Snapshot
	attemptedAt        time.Time
	failed             bool
	// observedWindows are the rate-limit windows parsed from the last
	// response's headers; observedAt is when they were read. They replace a
	// polled window of the same name only while they are fresher than the
	// polled snapshot.
	observedWindows []Window
	observedAt      time.Time
}

type attemptKey struct{}

// attemptModelKey carries the attempt's requested model from PreLLMHook to
// PostLLMHook so a saved cooldown is scoped to the model that was refused.
// It holds one small string, never stream-sized data.
type attemptModelKey struct{}

type costCalculator interface {
	CalculateRequestCost(*schemas.BifrostContext, *schemas.BifrostResponse) float64
}

type Plugin struct {
	cost                costCalculator
	logger              schemas.Logger
	live                *livestore.Store
	settings            *livestore.Table[string, Settings]
	preferences         *livestore.Table[string, bool]
	providerPreferences *livestore.Table[string, bool]
	readings            *livestore.Table[string, *reading]
	requests            *livestore.Table[string, *counters]
	cooldowns           *livestore.Table[string, *Cooldown]
	editable            bool
	cancel              context.CancelFunc
	wg                  sync.WaitGroup
	// refreshMu serializes fetches: the background loop and a manual refresh
	// must not fetch the same key at once or race on its reading bases.
	refreshMu sync.Mutex
}

var (
	_ schemas.LLMPlugin = (*Plugin)(nil)
	_ rotation.Gate     = (*Plugin)(nil)
)

// Init builds the plugin. preferences holds per-key switches by key ID and
// providerPreferences holds the provider-level switch by provider name.
func Init(ctx context.Context, live *livestore.Store, logger schemas.Logger, settings Settings, preferences, providerPreferences map[string]bool, editable bool, cost costCalculator) (*Plugin, error) {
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
	providerPrefs, err := live.NewTable[string, bool](ctx, "twsl_usage_budget_provider_preferences")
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
	cooldowns, err := live.NewTable[string, *Cooldown](ctx, "twsl_usage_budget_cooldowns")
	if err != nil {
		return nil, err
	}
	config.Put(PluginName, settings)
	for id, enabled := range preferences {
		prefs.Put(id, enabled)
	}
	for provider, enabled := range providerPreferences {
		providerPrefs.Put(provider, enabled)
	}
	ctx, cancel := context.WithCancel(ctx)
	p := &Plugin{cost: cost, logger: logger, live: live, settings: config, preferences: prefs, providerPreferences: providerPrefs, readings: readings, requests: requests, cooldowns: cooldowns, editable: editable, cancel: cancel}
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

// resolution is the enablement state of one provider key, or of a provider
// when key is nil.
type resolution struct {
	policy      Policy
	cfg         Config
	supported   bool
	providerOn  bool
	keyEligible bool
}

// resolve applies the provider switch and then the key switch. A provider is
// supported when config.json names it, names one of its keys, or it has a
// usage source of its own. Its switch is the provider preference, else its
// config.json entry, else (for one key) that key's own config.json policy,
// else on when the provider is configured here and its source is usable.
// Keys of an on provider are on unless the key preference or the key's
// config.json policy turns them off.
func (p *Plugin) resolve(provider schemas.ModelProvider, key *registry.ProviderKey) resolution {
	settings, _ := p.settings.Get(PluginName)
	providerPolicy, providerConfigured := settings.Providers[provider]
	var keyID string
	var keyPolicy Policy
	keyConfigured := false
	if key == nil {
		// A provider without its own policy is on when one of its configured
		// keys is on. Legacy key-only documents have no provider entry, so
		// asking about the provider must still find that key policy.
		keyPolicy, keyConfigured = p.anyKeyPolicy(settings, provider)
	}
	if key != nil {
		keyID = key.Key.ID
		keyPolicy, keyConfigured = settings.Keys[keyID]
		if !keyConfigured {
			// config.json and the seeded example may name a key instead of using
			// its generated ID. Resolve by name before falling back to the provider
			// default, so a named key policy actually registers.
			keyPolicy, keyConfigured = settings.Keys[key.Key.Name]
		}
	}
	policy := providerPolicy
	if keyConfigured {
		policy = keyPolicy
	}
	res := resolution{
		policy:      policy,
		cfg:         Config{Provider: provider, Source: policy.Source, Endpoint: policy.Endpoint, SessionCookie: policy.SessionCookie, AnalyticsAPIKey: policy.AnalyticsAPIKey},
		supported:   providerConfigured || keyConfigured || inferSource(provider) != "generic",
		keyEligible: true,
	}
	res.policy.Enabled = false
	if !res.supported {
		return res
	}
	res.providerOn = p.providerOn(settings, provider, keyPolicy, keyConfigured)
	if key != nil && key.Key.Enabled != nil && !*key.Key.Enabled {
		// A config-disabled key cannot run a budget whichever switch is set.
		res.keyEligible = false
		return res
	}
	if !res.providerOn || key == nil {
		return res
	}
	if enabled, ok := p.preferences.Get(keyID); ok {
		res.policy.Enabled = enabled
	} else if keyConfigured {
		res.policy.Enabled = keyPolicy.Enabled
	} else {
		res.policy.Enabled = true
	}
	return res
}

// anyKeyPolicy finds a configured policy for one of the provider's keys. It
// backs ProviderStatus for documents that name keys but no provider.
func (p *Plugin) anyKeyPolicy(settings Settings, provider schemas.ModelProvider) (Policy, bool) {
	if p.live == nil {
		return Policy{}, false
	}
	keys, ok := p.live.Views.ProviderKeyLists.Get(string(provider))
	if !ok || keys == nil {
		return Policy{}, false
	}
	for _, key := range *keys {
		if policy, found := settings.Keys[key.ID]; found {
			return policy, true
		}
		if policy, found := settings.Keys[key.Name]; found {
			return policy, true
		}
	}
	return Policy{}, false
}

func (p *Plugin) providerOn(settings Settings, provider schemas.ModelProvider, keyPolicy Policy, keyConfigured bool) bool {
	if enabled, ok := p.providerPreferences.Get(string(provider)); ok {
		return enabled
	}
	if providerPolicy, ok := settings.Providers[provider]; ok {
		return providerPolicy.Enabled
	}
	if keyConfigured {
		return keyPolicy.Enabled
	}
	// Default on for a provider configured here whose source is usable. A
	// provider the gateway does not serve stays off, as does a source that
	// needs credentials it does not have (a session cookie, an endpoint)
	// until its policy supplies them.
	if _, present := p.live.Collections.Providers.Get(string(provider)); !present {
		return false
	}
	return sourceAvailable(Config{Provider: provider})
}

// providerPreferred reports whether the provider preference explicitly turns
// the provider on.
func (p *Plugin) providerPreferred(provider schemas.ModelProvider) bool {
	enabled, ok := p.providerPreferences.Get(string(provider))
	return ok && enabled
}

func (p *Plugin) policy(key *registry.ProviderKey) (Policy, Config, bool) {
	res := p.resolve(key.Provider, key)
	return res.policy, res.cfg, res.supported
}

// SetPreference applies a switch on this node. The row is durable, but there
// is no cross-node change broadcast for edition preferences: a peer picks the
// switch up on its next reload or boot. Callers that need an immediate answer
// on a peer must route the write to that peer.
func (p *Plugin) SetPreference(id string, enabled bool) { p.preferences.Put(id, enabled) }

// ForgetProvider drops the provider switch and the switches of its keys from
// memory after their rows were deleted. The keys are the ones the provider had
// when it was removed.
func (p *Plugin) ForgetProvider(provider string, keyIDs []string) {
	p.providerPreferences.Delete(provider)
	for _, id := range keyIDs {
		p.ForgetKey(id)
	}
}

// ForgetKey drops one key's switch from memory after its row was deleted.
func (p *Plugin) ForgetKey(id string) {
	p.preferences.Delete(id)
	p.deleteCooldowns(id)
}

// SetProviderPreference stores the provider-level switch. It takes effect
// immediately for every key of the provider.
func (p *Plugin) SetProviderPreference(provider string, enabled bool) {
	p.providerPreferences.Put(provider, enabled)
}

// ProviderStatus reports the provider-level switch and whether the provider
// has a usable usage source.
func (p *Plugin) ProviderStatus(provider schemas.ModelProvider) ProviderStatus {
	res := p.resolve(provider, nil)
	return ProviderStatus{
		Provider:  string(provider),
		Supported: res.supported,
		Available: res.supported && sourceAvailable(res.cfg),
		Editable:  p.editable,
		Enabled:   res.providerOn,
	}
}

func (p *Plugin) Preview(id string, provider schemas.ModelProvider) Status {
	key := &registry.ProviderKey{Provider: provider, Key: schemas.Key{ID: id}}
	res := p.resolve(provider, key)
	return Status{
		Source:                 sourceName(res.cfg),
		RefreshIntervalSeconds: refreshSeconds(res.policy),
		RefreshAfterRequests:   res.policy.RefreshAfterRequests,
		Supported:              res.supported,
		Available:              res.supported && res.keyEligible && sourceAvailable(res.cfg),
		Editable:               p.editable,
		Enabled:                res.policy.Enabled,
		ProviderEnabled:        res.providerOn,
	}
}

// sourceName is the usage source the config resolves to: the policy's source
// when it names one, else the one inferred from the provider.
func sourceName(cfg Config) string {
	if source := strings.ToLower(strings.TrimSpace(cfg.Source)); source != "" {
		return source
	}
	return inferSource(cfg.Provider)
}

func refreshSeconds(policy Policy) int {
	return int(refreshInterval(policy) / time.Second)
}

func sourceAvailable(cfg Config) bool {
	switch sourceName(cfg) {
	case "opencode", "opencode-go", "opencode-zen", "deepseek", "copilot", "github-copilot", "githubcopilot":
		return true
	case "perplexity":
		return cfg.resolvedCookie() != "" || cfg.resolvedAnalyticsKey() != ""
	case "generic", "custom":
		return strings.TrimSpace(cfg.Endpoint) != ""
	default:
		return false
	}
}

func (p *Plugin) Status(id string) (Status, bool) {
	key, ok := p.live.Collections.ProviderKeys.Get(id)
	if !ok {
		return Status{}, false
	}
	return p.statusOf(key), true
}

// statusOf builds the budget state of one key record.
func (p *Plugin) statusOf(key *registry.ProviderKey) Status {
	res := p.resolve(key.Provider, key)
	policy := res.policy
	status := Status{
		Mode:                   policy.Mode,
		UsageType:              policy.UsageType,
		Source:                 sourceName(res.cfg),
		Supported:              res.supported,
		Available:              res.supported && res.keyEligible && sourceAvailable(res.cfg),
		Editable:               p.editable,
		Enabled:                policy.Enabled,
		ProviderEnabled:        res.providerOn,
		RefreshIntervalSeconds: refreshSeconds(policy),
		RefreshAfterRequests:   policy.RefreshAfterRequests,
	}
	if r, ok := p.readings.Get(key.Key.ID); ok && r.key == key && r.policy == policy {
		status.Snapshot, status.RefreshFailed = r.projectedSnapshot(time.Now()), r.failed
		status.Exhausted = policy.Enabled && exhausted(r, time.Now())
		status.LastAttemptAt = r.attemptedAt
	}
	now := time.Now()
	status.Cooldown = p.activeCooldown(key.Key.ID, now)
	if status.Cooldown != nil && policy.Enabled {
		status.Exhausted = true
	}
	return status
}

// ListAll returns the budget state of every provider key across all providers,
// sorted by provider, key name and key ID. With onlyEnabled set, only keys whose
// effective Enabled is true are returned. No key credentials leave the plugin.
func (p *Plugin) ListAll(onlyEnabled bool) []RegisteredBudget {
	budgets := []RegisteredBudget{}
	p.live.Collections.ProviderKeys.Range(func(key *registry.ProviderKey) bool {
		status := p.statusOf(key)
		if onlyEnabled && !status.Enabled {
			return true
		}
		budgets = append(budgets, RegisteredBudget{KeyID: key.Key.ID, KeyName: key.Key.Name, Provider: string(key.Provider), Status: status})
		return true
	})
	slices.SortFunc(budgets, func(a, b RegisteredBudget) int {
		return cmp.Or(strings.Compare(a.Provider, b.Provider), strings.Compare(a.KeyName, b.KeyName), strings.Compare(a.KeyID, b.KeyID))
	})
	return budgets
}

// List returns every key of the provider with its budget state, including keys
// with no budget enabled. Callers can show one row per key and distinguish a
// registered, active budget from a key that has none. No key credentials leave
// the plugin.
func (p *Plugin) List(provider schemas.ModelProvider) []RegisteredBudget {
	budgets := []RegisteredBudget{}
	keys, ok := p.live.Views.ProviderKeyLists.Get(string(provider))
	if !ok {
		return budgets
	}
	for _, key := range *keys {
		status, ok := p.Status(key.ID)
		if !ok {
			continue
		}
		budgets = append(budgets, RegisteredBudget{KeyID: key.ID, KeyName: key.Name, Provider: string(provider), Status: status})
	}
	return budgets
}

func (r *reading) localUsage(unit string) float64 {
	switch {
	case sameUnit("requests", unit):
		return float64(r.counters.requests.Load() - r.requestBase)
	case sameUnit("tokens", unit):
		return float64(r.counters.tokens.Load() - r.tokenBase)
	case sameUnit("dollars", unit):
		return r.counters.spent() - r.costBase
	default:
		return 0
	}
}

// mergedWindows returns base with the header-observed windows applied: an
// observed window replaces a polled window of the same name while it is
// fresher than the polled snapshot, and is appended when the snapshot has no
// window of that name.
func (r *reading) mergedWindows(base []Window) []Window {
	if len(r.observedWindows) == 0 {
		return base
	}
	fresher := r.snapshot == nil || !r.observedAt.Before(r.snapshot.FetchedAt)
	out := slices.Clone(base)
	for _, observed := range r.observedWindows {
		replaced := false
		for i := range out {
			if out[i].Name == observed.Name {
				if fresher {
					out[i] = observed
				}
				replaced = true
				break
			}
		}
		if !replaced && (fresher || !observed.ResetAt.IsZero()) {
			// A stale observation with no reset would exhaust the key
			// forever: no new response arrives to replace it while the
			// key is parked. Reset-bearing windows expire on their own.
			out = append(out, observed)
		}
	}
	return out
}

func (r *reading) effectiveSnapshot() *Snapshot {
	if r.snapshot != nil {
		return r.snapshot
	}
	if len(r.observedWindows) == 0 {
		return nil
	}
	source := "generic"
	var provider schemas.ModelProvider
	if r.key != nil {
		provider = r.key.Provider
		source = sourceName(Config{Provider: provider, Source: r.policy.Source})
	}
	return &Snapshot{Provider: provider, Source: source, Windows: r.observedWindows, FetchedAt: r.observedAt}
}

func (r *reading) projectedSnapshot(now time.Time) *Snapshot {
	if r.snapshot == nil {
		if len(r.observedWindows) == 0 {
			return nil
		}
		snapshot := r.effectiveSnapshot()
		if snapshot == nil {
			return nil
		}
		merged := *snapshot
		merged.Windows = r.mergedWindows(nil)
		return &merged
	}
	if !r.policy.tracksLocalUsage() {
		if len(r.observedWindows) == 0 {
			return r.snapshot
		}
		merged := *r.snapshot
		merged.Windows = r.mergedWindows(r.snapshot.Windows)
		return &merged
	}
	snapshot := *r.snapshot
	snapshot.Windows = slices.Clone(snapshot.Windows)
	for i := range snapshot.Windows {
		window := &snapshot.Windows[i]
		if r.policy.Mode != "prepaid" && !window.ResetAt.IsZero() && !now.Before(window.ResetAt) {
			continue
		}
		if !r.policy.tracksUnit(window.Unit) {
			continue
		}
		usage := r.localUsage(window.Unit)
		if window.Limit > 0 {
			window.Used += usage
		} else if window.Name == "balance" {
			window.Used = math.Max(0, window.Used-usage)
		}
	}
	snapshot.Windows = r.mergedWindows(snapshot.Windows)
	return &snapshot
}

func (p Policy) tracksUnit(unit string) bool {
	if p.UsageType != "" {
		return sameUnit(p.UsageType, unit)
	}
	return sameUnit("requests", unit) || sameUnit("tokens", unit) || sameUnit("dollars", unit)
}

func (p Policy) tracksLocalUsage() bool {
	return p.Mode == "remaining" || p.Mode == "prepaid"
}

func refreshInterval(policy Policy) time.Duration {
	if policy.RefreshSeconds <= 0 {
		return time.Minute
	}
	return time.Duration(policy.RefreshSeconds) * time.Second
}

// Refresh fetches one key's usage now, ignoring its refresh interval, and
// reports the fresh status. The background loop's due checks stay in place for
// scheduled refreshes.
func (p *Plugin) Refresh(ctx context.Context, id string) (Status, bool) {
	key, ok := p.live.Collections.ProviderKeys.Get(id)
	if !ok {
		return Status{}, false
	}
	p.refreshKey(ctx, key, true)
	return p.statusOf(key), true
}

func (p *Plugin) refresh(ctx context.Context) {
	p.live.Collections.ProviderKeys.Range(func(key *registry.ProviderKey) bool {
		if ctx.Err() != nil {
			return false
		}
		p.refreshKey(ctx, key, false)
		return true
	})
	p.readings.Range(func(id string, _ *reading) bool {
		if _, ok := p.live.Collections.ProviderKeys.Get(id); !ok {
			p.readings.Delete(id)
			p.requests.Delete(id)
			p.deleteCooldowns(id)
		}
		return true
	})
	if p.cooldowns != nil {
		now := time.Now()
		p.cooldowns.Range(func(id string, cooldown *Cooldown) bool {
			if cooldown == nil || !now.Before(cooldown.Until) {
				p.cooldowns.Delete(id)
			}
			return true
		})
	}
}

func (p *Plugin) refreshKey(ctx context.Context, key *registry.ProviderKey, force bool) {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	policy, cfg, _ := p.policy(key)
	id := key.Key.ID
	if !policy.Enabled || (key.Key.Enabled != nil && !*key.Key.Enabled) {
		p.readings.Delete(id)
		p.requests.Delete(id)
		p.deleteCooldowns(id)
		return
	}
	now := time.Now()
	old, ok := p.readings.Get(id)
	current := ok && old.key == key && old.policy == policy
	count := p.counter(id)
	if current {
		due := now.Sub(old.attemptedAt) >= refreshInterval(policy)
		threshold := policy.RefreshAfterRequests
		if threshold == 0 && !policy.tracksLocalUsage() {
			threshold = 1
		}
		requestDue := threshold > 0 && count.requests.Load()-old.refreshRequestBase >= threshold && !old.failed
		if old.snapshot != nil && !old.failed && policy.Mode != "prepaid" {
			for _, window := range old.snapshot.Windows {
				due = due || (window.ResetAt.After(old.snapshot.FetchedAt) && !window.ResetAt.After(now))
			}
		}
		if !force && !due && !requestDue {
			return
		}
	}
	requestBase := count.requests.Load()
	tokenBase := count.tokens.Load()
	costBase := count.spent()
	result := &reading{key: key, policy: policy, attemptedAt: now, counters: count, refreshRequestBase: requestBase,
		requestBase: requestBase, tokenBase: tokenBase, costBase: costBase}
	if current {
		result.snapshot = old.snapshot
		result.requestBase = old.requestBase
		result.tokenBase = old.tokenBase
		result.costBase = old.costBase
		result.observedWindows = old.observedWindows
		result.observedAt = old.observedAt
	}
	source, err := New(cfg)
	if err == nil {
		var snapshot *Snapshot
		snapshot, err = source.Fetch(ctx, cfg, key.Key)
		if err == nil && snapshot != nil && len(snapshot.Windows) > 0 {
			result.snapshot = snapshot
			result.requestBase, result.tokenBase, result.costBase = requestBase, tokenBase, costBase
		} else {
			if err == nil {
				err = fmt.Errorf("usagebudget: %s source returned no usage windows", sourceName(cfg))
			}
			result.failed = true
		}
	}
	if result.failed && p.logger != nil {
		label := key.Key.Name
		if label == "" {
			label = key.Key.ID
		}
		p.logger.Warn("usage budget refresh failed for provider %s key %s (%s): %v", key.Provider, label, sourceName(cfg), err)
	}
	p.readings.Put(id, result)
}

func (p *Plugin) counter(id string) *counters {
	return p.requests.GetOrCompute(id, func() (*counters, time.Duration, bool) {
		return &counters{}, 0, true
	})
}

func exhausted(r *reading, now time.Time) bool {
	snapshot := r.effectiveSnapshot()
	if snapshot == nil {
		return false
	}
	for _, window := range r.mergedWindows(snapshot.Windows) {
		if r.policy.Mode != "prepaid" && !window.ResetAt.IsZero() && !now.Before(window.ResetAt) {
			continue
		}
		status := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(window.Status), "_", "-"))
		switch status {
		case "rate-limited", "limited", "exceeded":
			return true
		}
		if r.policy.tracksLocalUsage() && r.policy.tracksUnit(window.Unit) &&
			(window.Limit > 0 || window.Name == "balance") {
			remaining := window.Used
			if window.Limit > 0 {
				remaining = window.Limit - window.Used
			}
			if r.localUsage(window.Unit) >= remaining {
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

// spentFor reports whether the key has no usage left for model: its reading
// is exhausted, or a saved cooldown is still running. A key-wide cooldown
// applies to every model, a model-scoped one only to its model.
func (p *Plugin) spentFor(record *registry.ProviderKey, policy Policy, model string, now time.Time) bool {
	if _, ok := p.cooldownFor(record.Key.ID, model, now); ok {
		return true
	}
	r, ok := p.readings.Get(record.Key.ID)
	return ok && r.key == record && policy == r.policy && exhausted(r, now)
}

func cooldownTableKey(keyID, model string) string {
	return livestore.EncodeKey(keyID, model)
}

// saveCooldown stores a provider wait, keeping a longer active wait over a
// shorter new one so a brief hint cannot shorten a park already in force.
func (p *Plugin) saveCooldown(cooldown *Cooldown) {
	if p.cooldowns == nil || cooldown == nil {
		return
	}
	now := time.Now()
	if !cooldown.Until.After(now) {
		return
	}
	tableKey := cooldownTableKey(cooldown.KeyID, cooldown.Model)
	if existing, ok := p.cooldowns.Get(tableKey); ok && existing != nil && existing.Until.After(cooldown.Until) {
		return
	}
	p.cooldowns.PutWithTTL(tableKey, cooldown, cooldown.Until.Sub(now))
}

// cooldownFor returns the active cooldown for a key and model, falling back
// to the key-wide entry.
func (p *Plugin) cooldownFor(keyID, model string, now time.Time) (*Cooldown, bool) {
	if p.cooldowns == nil {
		return nil, false
	}
	if cooldown, ok := p.cooldowns.Get(cooldownTableKey(keyID, model)); ok && cooldown != nil && now.Before(cooldown.Until) {
		return cooldown, true
	}
	if model != "" {
		if cooldown, ok := p.cooldowns.Get(cooldownTableKey(keyID, "")); ok && cooldown != nil && now.Before(cooldown.Until) {
			return cooldown, true
		}
	}
	return nil, false
}

// activeCooldown returns the key-wide cooldown still in force, else the
// model-scoped one that ends latest.
func (p *Plugin) activeCooldown(keyID string, now time.Time) *Cooldown {
	if cooldown, ok := p.cooldownFor(keyID, "", now); ok {
		return cooldown
	}
	if p.cooldowns == nil {
		return nil
	}
	var best *Cooldown
	p.cooldowns.Range(func(_ string, cooldown *Cooldown) bool {
		if cooldown != nil && cooldown.KeyID == keyID && now.Before(cooldown.Until) &&
			(best == nil || cooldown.Until.After(best.Until)) {
			best = cooldown
		}
		return true
	})
	return best
}

func (p *Plugin) deleteCooldowns(keyID string) {
	if p.cooldowns == nil {
		return
	}
	p.cooldowns.Delete(cooldownTableKey(keyID, ""))
	p.cooldowns.Range(func(tableKey string, cooldown *Cooldown) bool {
		if cooldown != nil && cooldown.KeyID == keyID {
			p.cooldowns.Delete(tableKey)
		}
		return true
	})
}

// Limited implements rotation.Gate: a virtual provider leaves a key out of its
// rotation while its budget is spent or its saved cooldown is still running.
// Budgets belong to keys, so a question about a provider as a whole is never
// limited; a model-scoped cooldown limits only its model.
func (p *Plugin) Limited(_ *schemas.BifrostContext, _ schemas.ModelProvider, model, keyID string) rotation.LimitReason {
	if keyID == "" {
		return ""
	}
	record, ok := p.live.Collections.ProviderKeys.Get(keyID)
	if !ok {
		return ""
	}
	if policy, _, configured := p.policy(record); configured && policy.Enabled && p.spentFor(record, policy, model, time.Now()) {
		return rotation.LimitUsageBudget
	}
	return ""
}

func (p *Plugin) PreRequestHook(*schemas.BifrostContext, *schemas.BifrostRequest) error { return nil }

func (p *Plugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	if active, _ := ctx.Value(attemptKey{}).(bool); active {
		ctx.ClearValue(attemptKey{})
	}
	if _, direct := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key); direct {
		return req, nil, nil
	}
	provider, model, _ := req.GetRequestFields()
	settings, _ := p.settings.Get(PluginName)
	if _, configured := settings.Providers[provider]; !configured && len(settings.Keys) == 0 && inferSource(provider) == "generic" && !p.providerPreferred(provider) {
		return req, nil, nil
	}
	keys, ok := p.live.Views.ProviderKeyLists.Get(string(provider))
	if !ok {
		return req, nil, nil
	}
	allowed, restricted := ctx.Value(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys).([]string)
	pinID, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string)
	pinName, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyName).(string)
	pinID, pinName = strings.TrimSpace(pinID), strings.TrimSpace(pinName)
	eligible := func(key schemas.Key) bool {
		if restricted && !contains(allowed, key.ID) {
			return false
		}
		if pinID != "" {
			return pinID == key.ID
		}
		return pinName == "" || pinName == key.Name
	}
	now := time.Now()
	var filtered []string
	active := false
	for i, key := range *keys {
		if !eligible(key) {
			continue
		}
		if record, present := p.live.Collections.ProviderKeys.Get(key.ID); present {
			policy, _, configured := p.policy(record)
			if configured && policy.Enabled {
				active = true
				if p.spentFor(record, policy, model, now) {
					if filtered == nil {
						filtered = make([]string, 0, len(*keys)-1)
						for _, previous := range (*keys)[:i] {
							if eligible(previous) {
								filtered = append(filtered, previous.ID)
							}
						}
					}
					continue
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
		if model != "" {
			ctx.SetValue(attemptModelKey{}, model)
		} else {
			ctx.ClearValue(attemptModelKey{})
		}
	} else {
		ctx.ClearValue(attemptKey{})
		ctx.ClearValue(attemptModelKey{})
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
	if resp != nil && bifrostErr == nil {
		if fields := resp.GetExtraFields(); fields != nil && bifrost.IsStreamRequestType(fields.RequestType) && !bifrost.IsFinalChunk(ctx) {
			return resp, bifrostErr, nil
		}
	}
	if ctx.GetAndSetValue(attemptKey{}, false) != true {
		return resp, bifrostErr, nil
	}
	trail, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord)
	if len(trail) == 0 {
		return resp, bifrostErr, nil
	}
	key, ok := p.live.Collections.ProviderKeys.Get(trail[len(trail)-1].KeyID)
	if !ok {
		return resp, bifrostErr, nil
	}
	policy, _, configured := p.policy(key)
	if !configured || !policy.Enabled {
		return resp, bifrostErr, nil
	}
	model, _ := ctx.Value(attemptModelKey{}).(string)
	p.observeResponse(ctx, resp, bifrostErr, trail, model)
	count := p.counter(key.Key.ID)
	if resp != nil && bifrostErr == nil && policy.tracksLocalUsage() {
		if policy.tracksUnit("tokens") {
			if n := responseTokens(resp); n > 0 {
				count.tokens.Add(uint64(n))
			}
		}
		if p.cost != nil && policy.tracksUnit("dollars") {
			count.addCost(p.cost.CalculateRequestCost(ctx, resp))
		}
	}
	count.requests.Add(1)
	return resp, bifrostErr, nil
}

// observeResponse saves what the provider said about its limits on this
// attempt: the rate-limit windows its headers carry, and a cooldown for every
// refused key the provider gave a wait for. A window whose remaining count is
// zero also parks its key until the window refills. Headers belong to the
// last attempt core ran, so the windows are saved on that attempt's key.
func (p *Plugin) observeResponse(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError, trail []schemas.KeyAttemptRecord, model string) {
	now := time.Now()
	headers, _ := ctx.Value(schemas.BifrostContextKeyProviderResponseHeaders).(map[string]string)
	if len(headers) == 0 && resp != nil {
		if fields := resp.GetExtraFields(); fields != nil {
			headers = fields.ProviderResponseHeaders
		}
	}
	windows := rateLimitWindows(headers, now)

	var errRetryAfterMs int64
	statusCode := 0
	if bifrostErr != nil {
		errRetryAfterMs = bifrostErr.ExtraFields.RetryAfter
		if bifrostErr.StatusCode != nil {
			statusCode = *bifrostErr.StatusCode
		}
	}

	// Rate-limit windows describe the account behind the last attempt's key.
	if len(trail) > 0 && len(windows) > 0 {
		p.saveObservedWindows(trail[len(trail)-1].KeyID, windows, now)
	}

	for _, attempt := range trail {
		if attempt.FailReason == nil {
			continue
		}
		quotaOrRateLimit := attempt.FailureClass == schemas.FailureClassQuota || attempt.FailureClass == schemas.FailureClassRateLimit
		if !quotaOrRateLimit && attempt.RetryAfter <= 0 && errRetryAfterMs <= 0 {
			continue
		}
		duration, source, ok := parseCooldownHint(headers, attempt.RetryAfter, now)
		if !ok && quotaOrRateLimit {
			// The provider refused for quota or rate but gave no wait:
			// hold the key briefly rather than retrying it at once.
			duration, source, ok = defaultRefusalCooldown, "default", true
		}
		if !ok {
			continue
		}
		scopeModel := model
		if attempt.FailureClass.CoversAllModels() {
			scopeModel = ""
		}
		code := statusCode
		if attempt.StatusCode != nil {
			code = *attempt.StatusCode
		}
		record, present := p.live.Collections.ProviderKeys.Get(attempt.KeyID)
		if !present {
			continue
		}
		p.saveCooldown(&Cooldown{
			Provider:     string(record.Provider),
			Model:        scopeModel,
			KeyID:        attempt.KeyID,
			Until:        now.Add(duration),
			DurationMs:   duration.Milliseconds(),
			Source:       source,
			StatusCode:   code,
			ObservedAt:   now,
			FailureClass: string(attempt.FailureClass),
		})
	}

	// A successful response can still report an exhausted window (remaining
	// zero until its reset); park the served key until then.
	if bifrostErr == nil && len(trail) > 0 {
		servedID := trail[len(trail)-1].KeyID
		for _, window := range windows {
			if window.Status != "rate-limited" || window.ResetAt.IsZero() || !window.ResetAt.After(now) {
				continue
			}
			record, present := p.live.Collections.ProviderKeys.Get(servedID)
			if !present {
				continue
			}
			p.saveCooldown(&Cooldown{
				Provider:   string(record.Provider),
				Model:      model,
				KeyID:      servedID,
				Until:      window.ResetAt,
				DurationMs: window.ResetAt.Sub(now).Milliseconds(),
				Source:     "x-ratelimit-reset",
				StatusCode: 429,
				ObservedAt: now,
			})
		}
	}
}

// saveObservedWindows stores the header windows on the key's current reading,
// replacing any earlier observation. A key with no reading yet (its first
// attempt raced the polling refresh) gets one holding only the observation.
func (p *Plugin) saveObservedWindows(keyID string, windows []Window, now time.Time) {
	if p.readings == nil {
		return
	}
	record, present := p.live.Collections.ProviderKeys.Get(keyID)
	if !present {
		return
	}
	policy, _, _ := p.policy(record)
	if current, ok := p.readings.Get(keyID); ok && current.key == record && current.policy == policy {
		next := *current
		next.observedWindows = windows
		next.observedAt = now
		p.readings.Put(keyID, &next)
		return
	}
	p.readings.Put(keyID, &reading{
		key:             record,
		policy:          policy,
		counters:        p.counter(keyID),
		observedWindows: windows,
		observedAt:      now,
	})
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
		case "", "mirror", "usage":
		case "remaining", "prepaid":
			switch policy.UsageType {
			case "", "requests", "tokens", "dollars":
			default:
				return fmt.Errorf("usage_type must be requests, tokens, or dollars when specified")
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
