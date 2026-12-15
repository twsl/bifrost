package usagebudget

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
)

func testUsagePlugin(t testing.TB) *Plugin {
	t.Helper()
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	const provider = schemas.OpencodeGo
	a := &registry.ProviderKey{Provider: provider, Order: 1, Key: schemas.Key{ID: "a"}}
	b := &registry.ProviderKey{Provider: provider, Order: 2, Key: schemas.Key{ID: "b"}}
	c := &registry.ProviderKey{Provider: provider, Order: 3, Key: schemas.Key{ID: "c"}}
	if err := live.LoadRecords(t.Context(), []livestore.Record{
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: provider}),
		livestore.Rec(live.Collections.ProviderKeys, a),
		livestore.Rec(live.Collections.ProviderKeys, b),
		livestore.Rec(live.Collections.ProviderKeys, c),
	}); err != nil {
		t.Fatal(err)
	}
	settings, err := live.NewTable[string, Settings](t.Context(), "test_settings")
	if err != nil {
		t.Fatal(err)
	}
	preferences, err := live.NewTable[string, bool](t.Context(), "test_preferences")
	if err != nil {
		t.Fatal(err)
	}
	providerPreferences, err := live.NewTable[string, bool](t.Context(), "test_provider_preferences")
	if err != nil {
		t.Fatal(err)
	}
	readings, err := live.NewTable[string, *reading](t.Context(), "test_readings")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := live.NewTable[string, *counters](t.Context(), "test_requests")
	if err != nil {
		t.Fatal(err)
	}
	cooldowns, err := live.NewTable[string, *Cooldown](t.Context(), "test_cooldowns")
	if err != nil {
		t.Fatal(err)
	}
	policy := Policy{Enabled: true}
	settings.Put(PluginName, Settings{Providers: map[schemas.ModelProvider]Policy{provider: policy}})
	key, _ := live.Collections.ProviderKeys.Get("a")
	readings.Put("a", &reading{key: key, policy: policy, snapshot: &Snapshot{Windows: []Window{{Status: "rate-limited"}}}})
	return &Plugin{live: live, settings: settings, preferences: preferences, providerPreferences: providerPreferences, readings: readings, requests: requests, cooldowns: cooldowns}
}

func TestUsageBudgetIntersectsGovernanceKeyRestrictions(t *testing.T) {
	p := testUsagePlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.BlockRestrictedWrites()
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo}}
	ctx.SetValue(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys, []string{"a", "b"})
	_, short, err := p.PreLLMHook(ctx, req)
	if err != nil || short != nil {
		t.Fatalf("unexpected result: %v, %v", short, err)
	}
	allowed, _ := ctx.Value(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys).([]string)
	if !slices.Equal(allowed, []string{"b"}) {
		t.Fatalf("allowed keys = %v, want [b]", allowed)
	}

	ctx.SetValue(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys, []string{"a"})
	_, short, err = p.PreLLMHook(ctx, req)
	if err != nil || short == nil || short.Error == nil || short.Error.StatusCode == nil || *short.Error.StatusCode != 429 {
		t.Fatalf("expected 429 when only the exhausted key is allowed, got %v, %v", short, err)
	}
}

func BenchmarkUsageBudgetUntrackedProvider(b *testing.B) {
	p := testUsagePlugin(b)
	ctx := schemas.NewBifrostContext(b.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpenAI}}
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = p.PreLLMHook(ctx, req)
	}
}

func TestUsageBudgetProviderStatusUsesKeyOnlySettings(t *testing.T) {
	p := testUsagePlugin(t)
	p.settings.Put(PluginName, Settings{Keys: map[string]Policy{"a": {Enabled: true}}})
	status := p.ProviderStatus(schemas.OpencodeGo)
	if !status.Enabled {
		t.Fatal("a provider whose configured key is on must report Enabled")
	}
}

func TestUsageBudgetConfigDisabledKeyCannotRun(t *testing.T) {
	p := testUsagePlugin(t)
	enabled := false
	key := &registry.ProviderKey{Provider: schemas.OpencodeGo, Key: schemas.Key{ID: "a", Enabled: &enabled}}
	res := p.resolve(schemas.OpencodeGo, key)
	if res.keyEligible || res.policy.Enabled {
		t.Fatalf("config-disabled key resolved as eligible: %+v", res)
	}
}

func BenchmarkUsageBudgetTrackedProvider(b *testing.B) {
	p := testUsagePlugin(b)
	ctx := schemas.NewBifrostContext(b.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo}}
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = p.PreLLMHook(ctx, req)
	}
}

func BenchmarkUsageBudgetDefaultOnProvider(b *testing.B) {
	p := testUsagePlugin(b)
	p.settings.Put(PluginName, Settings{})
	ctx := schemas.NewBifrostContext(b.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo}}
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = p.PreLLMHook(ctx, req)
	}
}

func BenchmarkUsageBudgetLimited(b *testing.B) {
	p := testUsagePlugin(b)
	ctx := schemas.NewBifrostContext(b.Context(), time.Time{})
	b.ReportAllocs()
	for b.Loop() {
		_ = p.Limited(ctx, schemas.OpencodeGo, "model", "a")
	}
}

func TestUsageBudgetReturnsFallbackEligibleErrorForExhaustedPin(t *testing.T) {
	p := testUsagePlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetFallbackPinnedAPIKeyID("a")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo}}
	_, short, err := p.PreLLMHook(ctx, req)
	if err != nil || short == nil || short.Error == nil || *short.Error.StatusCode != 429 ||
		short.Error.AllowFallbacks == nil || !*short.Error.AllowFallbacks {
		t.Fatalf("expected fallback-eligible 429 for the pinned key, got %v, %v", short, err)
	}
}

type testBudgetCost struct{}

func (testBudgetCost) CalculateRequestCost(*schemas.BifrostContext, *schemas.BifrostResponse) float64 {
	return 0.25
}

func TestUsageBudgetRegistrationAndRequestUpdates(t *testing.T) {
	p := testUsagePlugin(t)
	p.cost = testBudgetCost{}
	key, _ := p.live.Collections.ProviderKeys.Get("a")
	var calls atomic.Int32
	server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"windows":[{"name":"request-quota","used":1,"limit":2,"unit":"requests"},{"name":"token-quota","used":5,"limit":20,"unit":"tokens"},{"name":"balance","used":2,"unit":"USD"},{"name":"rolling-usage","percent":42}]}`)
	})
	p.settings.Put(PluginName, Settings{Keys: map[string]Policy{
		"a": {Source: "generic", Endpoint: server.URL, Mode: "prepaid"},
	}})
	if got := p.List(key.Provider); len(got) != 3 || got[0].KeyID != "a" || got[0].Enabled {
		t.Fatalf("disabled key should be listed with its state: %+v", got)
	}
	if status, _ := p.Status("a"); !status.Available {
		t.Fatal("a key-specific policy should be available without a provider default")
	}
	p.SetProviderPreference(string(key.Provider), true)
	p.SetPreference("a", true)
	p.refreshKey(t.Context(), key, false)
	before := p.List(key.Provider)
	if len(before) != 3 || before[0].KeyID != "a" || before[0].Snapshot == nil || !before[0].Enabled {
		t.Fatalf("enabled budget was not registered with its provider snapshot: %+v", before)
	}

	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetFallbackPinnedAPIKeyID("a")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: key.Provider}}
	if _, short, err := p.PreLLMHook(ctx, req); short != nil || err != nil {
		t.Fatalf("request should fit the budget: %v, %v", short, err)
	}
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{KeyID: "a"}})
	resp := &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{
		Usage: &schemas.BifrostLLMUsage{TotalTokens: 7},
	}}
	p.PostLLMHook(ctx, resp, nil)
	p.PostLLMHook(ctx, resp, nil)
	p.refreshKey(t.Context(), key, false)
	after := p.List(key.Provider)
	windows := after[0].Snapshot.Windows
	if windows[0].Used != 2 || windows[1].Used != 12 || windows[2].Used != 1.75 || windows[3].Used != 42 || !after[0].Exhausted {
		t.Fatalf("unexpected usage after one request: %+v (exhausted=%v)", windows, after[0].Exhausted)
	}
	if before[0].Snapshot.Windows[0].Used != 1 || calls.Load() != 1 {
		t.Fatal("local usage mutated the provider snapshot or refetched within the interval")
	}
	if _, short, _ := p.PreLLMHook(ctx, req); short == nil || short.Error == nil || *short.Error.StatusCode != 429 {
		t.Fatalf("exhausted request window should refuse the pinned key: %v", short)
	}
	p.SetPreference("a", false)
	if got := p.List(key.Provider); len(got) != 3 || got[0].Enabled {
		t.Fatalf("disabled budget should stay listed as disabled: %+v", got)
	}
}

func TestUsageBudgetPolicyResolvesKeyByName(t *testing.T) {
	p := testUsagePlugin(t)
	p.settings.Put(PluginName, Settings{Keys: map[string]Policy{
		"a-name": {Mode: "prepaid", UsageType: "dollars", Enabled: true},
	}})
	key := &registry.ProviderKey{Provider: schemas.OpencodeGo, Key: schemas.Key{ID: "a", Name: "a-name"}}
	policy, _, ok := p.policy(key)
	if !ok || policy.Mode != "prepaid" || policy.UsageType != "dollars" || !policy.Enabled {
		t.Fatalf("name-keyed policy was not resolved: %+v, ok=%v", policy, ok)
	}
}

func TestUsageBudgetListCoversEveryProviderKey(t *testing.T) {
	p := testUsagePlugin(t)
	p.settings.Put(PluginName, Settings{})
	p.SetProviderPreference(string(schemas.OpencodeGo), true)
	p.preferences.Put("c", false)

	got := p.List(schemas.OpencodeGo)
	if len(got) != 3 {
		t.Fatalf("all provider keys should be listed: %+v", got)
	}
	byID := map[string]RegisteredBudget{}
	for _, budget := range got {
		byID[budget.KeyID] = budget
	}
	for _, id := range []string{"a", "b", "c"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("key %s missing from list: %+v", id, got)
		}
	}
	if !byID["a"].Enabled || !byID["b"].Enabled || byID["c"].Enabled {
		t.Fatalf("keys of an enabled provider should default on unless turned off: %+v", byID)
	}
	if byID["b"].Mode != "" {
		t.Fatalf("a key with no explicit policy should have no mode: %+v", byID["b"])
	}
}

func TestUsageBudgetMirrorRefreshesAfterRequests(t *testing.T) {
	p := testUsagePlugin(t)
	key, _ := p.live.Collections.ProviderKeys.Get("a")
	var calls atomic.Int32
	server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"windows":[{"name":"rolling","percent":%d}]}`, calls.Add(1))
	})
	p.settings.Put(PluginName, Settings{Keys: map[string]Policy{
		"a": {Enabled: true, Source: "generic", Endpoint: server.URL, Mode: "mirror"},
	}})
	p.refreshKey(t.Context(), key, false)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: key.Provider}}
	p.PreLLMHook(ctx, req)
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{KeyID: "a"}})
	p.PostLLMHook(ctx, &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{}}, nil)
	p.refreshKey(t.Context(), key, false)
	status, _ := p.Status("a")
	if status.Snapshot == nil || status.Snapshot.Windows[0].Used != 2 {
		t.Fatalf("completed request did not trigger a new reading: %+v", status)
	}
}

// A manual refresh fetches again inside the refresh interval, where a
// scheduled refresh would stand down.
func TestUsageBudgetManualRefreshForcesFetch(t *testing.T) {
	p := testUsagePlugin(t)
	key, _ := p.live.Collections.ProviderKeys.Get("a")
	var calls atomic.Int32
	server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"windows":[{"name":"rolling","percent":%d}]}`, calls.Add(1))
	})
	p.settings.Put(PluginName, Settings{Keys: map[string]Policy{
		"a": {Enabled: true, Source: "generic", Endpoint: server.URL, Mode: "mirror"},
	}})
	p.refreshKey(t.Context(), key, false)
	p.refreshKey(t.Context(), key, false)
	status, ok := p.Refresh(t.Context(), "a")
	if !ok || calls.Load() != 2 {
		t.Fatalf("manual refresh: ok=%v calls=%d, want a second fetch", ok, calls.Load())
	}
	if status.Snapshot == nil || status.Snapshot.Windows[0].Used != 2 {
		t.Fatalf("status after manual refresh = %+v, want the new reading", status)
	}
	if _, ok := p.Refresh(t.Context(), "missing"); ok {
		t.Fatal("manual refresh of an unknown key must report not-found")
	}
}

func TestUsageBudgetEffectiveEnablement(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name         string
		settings     Settings
		providerPref *bool
		keyPref      *bool
		wantProvider bool
		wantKey      bool
	}{
		{name: "no config and no preferences defaults on for a present provider", settings: Settings{}, wantProvider: true, wantKey: true},
		{name: "provider preference on with no key preference", settings: Settings{}, providerPref: &on, wantProvider: true, wantKey: true},
		{name: "provider preference on and key preference off", settings: Settings{}, providerPref: &on, keyPref: &off, wantProvider: true},
		{name: "provider preference off and key preference on", settings: Settings{}, providerPref: &off, keyPref: &on},
		{name: "config provider policy enabled", settings: Settings{Providers: map[schemas.ModelProvider]Policy{schemas.OpencodeGo: {Enabled: true}}}, wantProvider: true, wantKey: true},
		{name: "config provider policy disabled, provider preference on", settings: Settings{Providers: map[schemas.ModelProvider]Policy{schemas.OpencodeGo: {Enabled: false}}}, providerPref: &on, wantProvider: true, wantKey: true},
		{name: "legacy config key policy enabled", settings: Settings{Keys: map[string]Policy{"a": {Enabled: true}}}, wantProvider: true, wantKey: true},
		{name: "legacy config key policy enabled, key preference off", settings: Settings{Keys: map[string]Policy{"a": {Enabled: true}}}, keyPref: &off, wantProvider: true},
		{name: "config key policy disabled, provider preference on", settings: Settings{Keys: map[string]Policy{"a": {Enabled: false}}}, providerPref: &on, wantProvider: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := testUsagePlugin(t)
			p.settings.Put(PluginName, tc.settings)
			if tc.providerPref != nil {
				p.SetProviderPreference(string(schemas.OpencodeGo), *tc.providerPref)
			}
			if tc.keyPref != nil {
				p.SetPreference("a", *tc.keyPref)
			}
			status, ok := p.Status("a")
			if !ok || !status.Supported {
				t.Fatalf("key a should be supported: %+v, ok=%v", status, ok)
			}
			if status.ProviderEnabled != tc.wantProvider || status.Enabled != tc.wantKey {
				t.Fatalf("provider_enabled=%v enabled=%v, want %v and %v", status.ProviderEnabled, status.Enabled, tc.wantProvider, tc.wantKey)
			}
			key, _ := p.live.Collections.ProviderKeys.Get("a")
			if policy, _, _ := p.policy(key); policy.Enabled != tc.wantKey {
				t.Fatalf("refresh policy enabled=%v, want %v", policy.Enabled, tc.wantKey)
			}
		})
	}
}

func TestUsageBudgetUnsupportedProviderIsOff(t *testing.T) {
	p := testUsagePlugin(t)
	p.SetProviderPreference(string(schemas.OpenAI), true)
	status := p.Preview("new", schemas.OpenAI)
	if status.Supported || status.Enabled || status.ProviderEnabled || status.Available {
		t.Fatalf("generic provider without config should be unsupported and off: %+v", status)
	}
	provider := p.ProviderStatus(schemas.OpenAI)
	if provider.Supported || provider.Enabled || provider.Available {
		t.Fatalf("generic provider without config should be unsupported and off: %+v", provider)
	}
}

func TestUsageBudgetPreviewNewKeyFollowsProvider(t *testing.T) {
	p := testUsagePlugin(t)
	p.settings.Put(PluginName, Settings{})
	if status := p.Preview("new", schemas.OpencodeGo); !status.Supported || !status.ProviderEnabled || !status.Enabled {
		t.Fatalf("a present provider with an available source should preview on by default: %+v", status)
	}
	p.SetProviderPreference(string(schemas.OpencodeGo), false)
	if status := p.Preview("new", schemas.OpencodeGo); status.ProviderEnabled || status.Enabled {
		t.Fatalf("provider preference off should preview off: %+v", status)
	}
	p.SetProviderPreference(string(schemas.OpencodeGo), true)
	status := p.Preview("new", schemas.OpencodeGo)
	if !status.Supported || !status.ProviderEnabled || !status.Enabled {
		t.Fatalf("provider on should preview a new key on: %+v", status)
	}
}

func TestUsageBudgetCopilotIsSupportedAndAvailable(t *testing.T) {
	p := testUsagePlugin(t)
	status := p.Preview("new", schemas.GithubCopilot)
	if !status.Supported || !status.Available || status.Source != "copilot" {
		t.Fatalf("copilot should preview as a supported, available source: %+v", status)
	}
	if got := p.ProviderStatus(schemas.GithubCopilot); !got.Supported || !got.Available {
		t.Fatalf("copilot provider status = %+v, want supported and available", got)
	}
	p.SetProviderPreference(string(schemas.GithubCopilot), true)
	if status := p.Preview("new", schemas.GithubCopilot); !status.ProviderEnabled || !status.Enabled {
		t.Fatalf("copilot should preview on once its provider switch is on: %+v", status)
	}
}

func TestUsageBudgetDefaultsOnOnlyForPresentAvailableProviders(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "")
	p := testMultiProviderPlugin(t)
	p.settings.Put(PluginName, Settings{})

	if status := p.Preview("key-alpha", schemas.OpencodeGo); !status.ProviderEnabled || !status.Enabled {
		t.Fatalf("present provider with an available source should default on: %+v", status)
	}
	if status := p.Preview("key-gamma", schemas.Perplexity); !status.Supported || status.Available || status.ProviderEnabled || status.Enabled {
		t.Fatalf("present provider without a usable source should stay off: %+v", status)
	}
	if status := p.Preview("new", schemas.DeepSeek); !status.Supported || status.ProviderEnabled || status.Enabled {
		t.Fatalf("a provider that is not configured should stay off by default: %+v", status)
	}
}

func TestUsageBudgetProviderStatus(t *testing.T) {
	t.Setenv("PERPLEXITY_ANALYTICS_API_KEY", "")
	p := testUsagePlugin(t)
	p.settings.Put(PluginName, Settings{})

	got := p.ProviderStatus(schemas.OpencodeGo)
	if !got.Supported || !got.Available || !got.Enabled || got.Provider != string(schemas.OpencodeGo) {
		t.Fatalf("unexpected provider status with no preference: %+v", got)
	}
	p.SetProviderPreference(string(schemas.OpencodeGo), true)
	if got := p.ProviderStatus(schemas.OpencodeGo); !got.Enabled {
		t.Fatalf("provider preference should enable the provider: %+v", got)
	}
	p.SetProviderPreference(string(schemas.OpencodeGo), false)
	if got := p.ProviderStatus(schemas.OpencodeGo); got.Enabled {
		t.Fatalf("provider preference off should disable the provider: %+v", got)
	}

	// Perplexity is supported by its source but needs a session cookie to be available.
	p.SetProviderPreference(string(schemas.Perplexity), true)
	if got := p.ProviderStatus(schemas.Perplexity); !got.Supported || got.Available || !got.Enabled {
		t.Fatalf("perplexity without a cookie should be supported but unavailable: %+v", got)
	}
	p.settings.Put(PluginName, Settings{Providers: map[schemas.ModelProvider]Policy{schemas.Perplexity: {SessionCookie: "cookie"}}})
	if got := p.ProviderStatus(schemas.Perplexity); !got.Available {
		t.Fatalf("perplexity with a cookie should be available: %+v", got)
	}
	p.settings.Put(PluginName, Settings{Providers: map[schemas.ModelProvider]Policy{schemas.Perplexity: {AnalyticsAPIKey: "analytics-secret"}}})
	if got := p.ProviderStatus(schemas.Perplexity); !got.Available {
		t.Fatalf("perplexity with an analytics key should be available: %+v", got)
	}

	encoded, err := json.Marshal(p.ProviderStatus(schemas.OpencodeGo))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"provider"`, `"supported"`, `"available"`, `"editable"`, `"enabled"`} {
		if !strings.Contains(string(encoded), field) {
			t.Fatalf("provider status JSON %s lacks %s", encoded, field)
		}
	}
}

type captureLogger struct {
	warns []string
}

func (l *captureLogger) Debug(string, ...any) {}
func (l *captureLogger) Info(string, ...any)  {}
func (l *captureLogger) Warn(msg string, args ...any) {
	l.warns = append(l.warns, fmt.Sprintf(msg, args...))
}
func (l *captureLogger) Error(string, ...any)                   {}
func (l *captureLogger) Fatal(string, ...any)                   {}
func (l *captureLogger) SetLevel(schemas.LogLevel)              {}
func (l *captureLogger) SetOutputType(schemas.LoggerOutputType) {}
func (l *captureLogger) LogHTTPRequest(schemas.LogLevel, string) schemas.LogEventBuilder {
	return schemas.NoopLogEvent
}

// A failed usage refresh must leave a log line naming the provider, the key
// and the reason, or a budget that can never refresh (perplexity without a
// session cookie, an expired cookie, a 403) is invisible in the server log.
func TestUsageBudgetRefreshFailureIsLogged(t *testing.T) {
	p := testMultiProviderPlugin(t)
	logger := &captureLogger{}
	p.logger = logger
	p.SetProviderPreference(string(schemas.Perplexity), true)
	gamma, ok := p.live.Collections.ProviderKeys.Get("key-gamma")
	if !ok {
		t.Fatal("perplexity key gamma not found")
	}
	p.refreshKey(t.Context(), gamma, false)
	status, ok := p.Status("key-gamma")
	if !ok || !status.RefreshFailed {
		t.Fatalf("status after failed refresh = %+v, %v; want refresh_failed", status, ok)
	}
	if len(logger.warns) != 1 {
		t.Fatalf("warn logs = %v, want exactly one refresh failure", logger.warns)
	}
	for _, want := range []string{"perplexity", "gamma", "session cookie"} {
		if !strings.Contains(logger.warns[0], want) {
			t.Fatalf("warn log %q does not contain %q", logger.warns[0], want)
		}
	}
}

// testMultiProviderPlugin loads two providers: opencode-go with keys beta (order
// 1) and alpha (order 2), and perplexity with key gamma.
func testMultiProviderPlugin(t testing.TB) *Plugin {
	t.Helper()
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	beta := &registry.ProviderKey{Provider: schemas.OpencodeGo, Order: 1, Key: schemas.Key{ID: "key-beta", Name: "beta"}}
	alpha := &registry.ProviderKey{Provider: schemas.OpencodeGo, Order: 2, Key: schemas.Key{ID: "key-alpha", Name: "alpha"}}
	gamma := &registry.ProviderKey{Provider: schemas.Perplexity, Order: 1, Key: schemas.Key{ID: "key-gamma", Name: "gamma"}}
	if err := live.LoadRecords(t.Context(), []livestore.Record{
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: schemas.OpencodeGo}),
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: schemas.Perplexity}),
		livestore.Rec(live.Collections.ProviderKeys, beta),
		livestore.Rec(live.Collections.ProviderKeys, alpha),
		livestore.Rec(live.Collections.ProviderKeys, gamma),
	}); err != nil {
		t.Fatal(err)
	}
	settings, err := live.NewTable[string, Settings](t.Context(), "test_multi_settings")
	if err != nil {
		t.Fatal(err)
	}
	preferences, err := live.NewTable[string, bool](t.Context(), "test_multi_preferences")
	if err != nil {
		t.Fatal(err)
	}
	providerPreferences, err := live.NewTable[string, bool](t.Context(), "test_multi_provider_preferences")
	if err != nil {
		t.Fatal(err)
	}
	readings, err := live.NewTable[string, *reading](t.Context(), "test_multi_readings")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := live.NewTable[string, *counters](t.Context(), "test_multi_requests")
	if err != nil {
		t.Fatal(err)
	}
	cooldowns, err := live.NewTable[string, *Cooldown](t.Context(), "test_multi_cooldowns")
	if err != nil {
		t.Fatal(err)
	}
	settings.Put(PluginName, Settings{Providers: map[schemas.ModelProvider]Policy{schemas.OpencodeGo: {Enabled: true}}})
	return &Plugin{live: live, settings: settings, preferences: preferences, providerPreferences: providerPreferences, readings: readings, requests: requests, cooldowns: cooldowns}
}

func TestUsageBudgetListAllAcrossProviders(t *testing.T) {
	p := testMultiProviderPlugin(t)
	p.SetPreference("key-beta", false)

	all := p.ListAll(false)
	if len(all) != 3 {
		t.Fatalf("ListAll(false) returned %d budgets, want 3", len(all))
	}
	wantOrder := []struct{ provider, keyID, keyName string }{
		{string(schemas.OpencodeGo), "key-alpha", "alpha"},
		{string(schemas.OpencodeGo), "key-beta", "beta"},
		{string(schemas.Perplexity), "key-gamma", "gamma"},
	}
	for i, want := range wantOrder {
		got := all[i]
		if got.Provider != want.provider || got.KeyID != want.keyID || got.KeyName != want.keyName {
			t.Fatalf("budget %d = %s/%s/%s, want %s/%s/%s", i, got.Provider, got.KeyID, got.KeyName, want.provider, want.keyID, want.keyName)
		}
	}
	if all[0].Source != "opencode" || all[2].Source != "perplexity" {
		t.Fatalf("sources = %q and %q, want opencode and perplexity", all[0].Source, all[2].Source)
	}

	enabled := p.ListAll(true)
	if len(enabled) != 1 || enabled[0].KeyID != "key-alpha" || !enabled[0].Enabled {
		t.Fatalf("ListAll(true) = %+v, want only key-alpha", enabled)
	}
}

func TestUsageBudgetStatusCarriesResolvedRefreshSettings(t *testing.T) {
	p := testUsagePlugin(t)
	status, ok := p.Status("a")
	if !ok {
		t.Fatal("key a not found")
	}
	if status.Source != "opencode" || status.RefreshIntervalSeconds != 60 || status.RefreshAfterRequests != 0 {
		t.Fatalf("status = source %q, interval %d, after %d; want opencode, 60, 0",
			status.Source, status.RefreshIntervalSeconds, status.RefreshAfterRequests)
	}
	if !status.LastAttemptAt.IsZero() {
		t.Fatalf("LastAttemptAt = %v before any attempt, want zero", status.LastAttemptAt)
	}
	encoded, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "last_attempt_at") {
		t.Fatalf("status JSON %s carries last_attempt_at before any attempt", encoded)
	}

	attemptedAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	policy := Policy{Enabled: true, Source: " DeepSeek ", RefreshSeconds: 30, RefreshAfterRequests: 5}
	settings, _ := p.settings.Get(PluginName)
	settings.Providers[schemas.OpencodeGo] = policy
	p.settings.Put(PluginName, settings)
	key, _ := p.live.Collections.ProviderKeys.Get("a")
	p.readings.Put("a", &reading{key: key, policy: policy, attemptedAt: attemptedAt})
	status, _ = p.Status("a")
	if status.Source != "deepseek" || status.RefreshIntervalSeconds != 30 || status.RefreshAfterRequests != 5 {
		t.Fatalf("status = source %q, interval %d, after %d; want deepseek, 30, 5",
			status.Source, status.RefreshIntervalSeconds, status.RefreshAfterRequests)
	}
	if !status.LastAttemptAt.Equal(attemptedAt) {
		t.Fatalf("LastAttemptAt = %v, want %v", status.LastAttemptAt, attemptedAt)
	}
}

func TestUsageBudgetForgetProviderDropsSwitches(t *testing.T) {
	p := testMultiProviderPlugin(t)
	p.SetPreference("key-alpha", false)
	p.SetPreference("key-beta", false)
	p.SetPreference("key-gamma", false)
	p.SetProviderPreference(string(schemas.OpencodeGo), false)

	p.ForgetProvider(string(schemas.OpencodeGo), []string{"key-alpha", "key-beta"})
	if _, ok := p.preferences.Get("key-alpha"); ok {
		t.Fatal("key-alpha switch survived ForgetProvider")
	}
	if _, ok := p.preferences.Get("key-beta"); ok {
		t.Fatal("key-beta switch survived ForgetProvider")
	}
	if _, ok := p.providerPreferences.Get(string(schemas.OpencodeGo)); ok {
		t.Fatal("provider switch survived ForgetProvider")
	}
	if enabled, ok := p.preferences.Get("key-gamma"); !ok || enabled {
		t.Fatal("a key outside the forgotten provider lost its switch")
	}

	p.ForgetKey("key-gamma")
	if _, ok := p.preferences.Get("key-gamma"); ok {
		t.Fatal("key-gamma switch survived ForgetKey")
	}
}

func TestUsageBudgetLimitsOnlySpentKeys(t *testing.T) {
	p := testUsagePlugin(t)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	if got := p.Limited(ctx, schemas.OpencodeGo, "m", "a"); got != rotation.LimitUsageBudget {
		t.Fatalf("spent key: reason = %q", got)
	}
	for _, keyID := range []string{"b", "missing", ""} {
		if got := p.Limited(ctx, schemas.OpencodeGo, "m", keyID); got != "" {
			t.Fatalf("key %q: reason = %q, want none", keyID, got)
		}
	}
	p.SetPreference("a", false)
	if got := p.Limited(ctx, schemas.OpencodeGo, "m", "a"); got != "" {
		t.Fatalf("budget switched off: reason = %q, want none", got)
	}
}

func TestParseCooldownHint(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		headers    map[string]string
		errMs      int64
		wantDur    time.Duration
		wantSource string
		wantOK     bool
	}{
		{name: "error hint wins over headers", headers: map[string]string{"Retry-After": "9"}, errMs: 7000, wantDur: 7 * time.Second, wantSource: "retry_after_ms", wantOK: true},
		{name: "retry-after-ms is milliseconds", headers: map[string]string{"retry-after-ms": "2500"}, wantDur: 2500 * time.Millisecond, wantSource: "retry-after-ms", wantOK: true},
		{name: "retry-after seconds", headers: map[string]string{"Retry-After": "120"}, wantDur: 2 * time.Minute, wantSource: "Retry-After", wantOK: true},
		{name: "retry-after fractional seconds", headers: map[string]string{"Retry-After": "1.5"}, wantDur: 1500 * time.Millisecond, wantSource: "Retry-After", wantOK: true},
		{name: "retry-after http date", headers: map[string]string{"Retry-After": now.Add(time.Minute).Format(http.TimeFormat)}, wantDur: time.Minute, wantSource: "Retry-After", wantOK: true},
		{name: "huge hint clamps to a day", headers: map[string]string{"Retry-After": "999999999"}, wantDur: maxCooldown, wantSource: "Retry-After", wantOK: true},
		{name: "sub-second hint clamps to a second", headers: map[string]string{"retry-after-ms": "10"}, wantDur: time.Second, wantSource: "retry-after-ms", wantOK: true},
		{name: "no hint", headers: map[string]string{"x-ratelimit-limit": "10"}, wantOK: false},
		{name: "bad hint", headers: map[string]string{"Retry-After": "soon"}, wantOK: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dur, source, ok := parseCooldownHint(test.headers, test.errMs, now)
			if ok != test.wantOK || dur != test.wantDur || source != test.wantSource {
				t.Fatalf("parseCooldownHint() = %v, %q, %v; want %v, %q, %v", dur, source, ok, test.wantDur, test.wantSource, test.wantOK)
			}
		})
	}
}

func TestRateLimitWindowsFromHeaders(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	reset := now.Add(90 * time.Second)

	t.Run("perplexity un-suffixed request limit with unix reset", func(t *testing.T) {
		windows := rateLimitWindows(map[string]string{
			"x-ratelimit-limit": "33", "x-ratelimit-remaining": "0", "x-ratelimit-used": "33",
			"x-ratelimit-reset": strconv.FormatInt(reset.Unix(), 10),
		}, now)
		if len(windows) != 1 {
			t.Fatalf("windows = %+v, want one", windows)
		}
		w := windows[0]
		if w.Name != "requests" || w.Unit != "requests" || w.Used != 33 || w.Limit != 33 || w.Status != "rate-limited" || !w.ResetAt.Equal(reset) {
			t.Fatalf("window = %+v", w)
		}
	})

	t.Run("suffixed requests and tokens families", func(t *testing.T) {
		windows := rateLimitWindows(map[string]string{
			"x-ratelimit-limit-requests": "100", "x-ratelimit-remaining-requests": "40", "x-ratelimit-reset-requests": "20s",
			"x-ratelimit-limit-tokens": "10000", "x-ratelimit-remaining-tokens": "9000",
		}, now)
		if len(windows) != 2 {
			t.Fatalf("windows = %+v, want two", windows)
		}
		byName := map[string]Window{}
		for _, w := range windows {
			byName[w.Name] = w
		}
		if w := byName["requests"]; w.Used != 60 || w.Limit != 100 || !w.ResetAt.Equal(now.Add(20*time.Second)) || w.Status != "" {
			t.Errorf("requests window = %+v", w)
		}
		if w := byName["tokens"]; w.Used != 1000 || w.Limit != 10000 || w.Unit != "tokens" {
			t.Errorf("tokens window = %+v", w)
		}
	})

	t.Run("anthropic families with rfc3339 reset", func(t *testing.T) {
		windows := rateLimitWindows(map[string]string{
			"anthropic-ratelimit-requests-limit": "50", "anthropic-ratelimit-requests-remaining": "0",
			"anthropic-ratelimit-requests-reset": reset.Format(time.RFC3339),
		}, now)
		if len(windows) != 1 || windows[0].Name != "requests" || windows[0].Used != 50 || windows[0].Status != "rate-limited" || !windows[0].ResetAt.Equal(reset) {
			t.Fatalf("windows = %+v", windows)
		}
	})

	t.Run("no rate limit headers", func(t *testing.T) {
		if windows := rateLimitWindows(map[string]string{"content-type": "application/json"}, now); windows != nil {
			t.Fatalf("windows = %+v, want nil", windows)
		}
	})
}

func TestUsageBudgetSavesCooldownFromRefusal(t *testing.T) {
	reason := "rate limited"
	p := testUsagePlugin(t)
	p.readings.Delete("a")
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo, Model: "sonar"}}
	if _, short, err := p.PreLLMHook(ctx, req); short != nil || err != nil {
		t.Fatalf("PreLLMHook: %v, %v", short, err)
	}
	ctx.SetValue(schemas.BifrostContextKeyProviderResponseHeaders, map[string]string{"Retry-After": "120"})
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{
		KeyID: "a", FailReason: &reason, FailureClass: schemas.FailureClassRateLimit, RetryAfter: 0,
		StatusCode: schemas.Ptr(429),
	}})
	code := 429
	bifrostErr := &schemas.BifrostError{IsBifrostError: true, StatusCode: &code, Error: &schemas.ErrorField{Message: "rate limited"}}
	before := time.Now()
	if _, _, err := p.PostLLMHook(ctx, nil, bifrostErr); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	status, ok := p.Status("a")
	if !ok || status.Cooldown == nil {
		t.Fatalf("status after refusal = %+v, %v; want a saved cooldown", status, ok)
	}
	if status.Cooldown.Source != "Retry-After" || status.Cooldown.Model != "sonar" || status.Cooldown.KeyID != "a" ||
		status.Cooldown.Until.Before(before.Add(119*time.Second)) || status.Cooldown.Until.After(time.Now().Add(121*time.Second)) {
		t.Fatalf("cooldown = %+v", status.Cooldown)
	}
	if !status.Exhausted {
		t.Fatal("a key inside its saved cooldown must report exhausted")
	}
	if got := p.Limited(ctx, schemas.OpencodeGo, "sonar", "a"); got != rotation.LimitUsageBudget {
		t.Fatalf("Limited(sonar) = %q, want usage budget", got)
	}
	if got := p.Limited(ctx, schemas.OpencodeGo, "other", "a"); got != "" {
		t.Fatalf("Limited(other) = %q, want none for a model-scoped cooldown", got)
	}
	ctx.SetFallbackPinnedAPIKeyID("a")
	pinned := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo, Model: "sonar"}}
	if _, short, _ := p.PreLLMHook(ctx, pinned); short == nil || short.Error == nil || short.Error.StatusCode == nil || *short.Error.StatusCode != 429 {
		t.Fatalf("pinned key inside its cooldown: short = %+v, want 429", short)
	}
}

// A quota refusal covers every model, so its cooldown parks the whole key.
func TestUsageBudgetQuotaCooldownCoversAllModels(t *testing.T) {
	reason := "quota exceeded"
	p := testUsagePlugin(t)
	p.readings.Delete("b")
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo, Model: "sonar"}}
	if _, short, err := p.PreLLMHook(ctx, req); short != nil || err != nil {
		t.Fatalf("PreLLMHook: %v, %v", short, err)
	}
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{
		KeyID: "b", FailReason: &reason, FailureClass: schemas.FailureClassQuota, RetryAfter: 60000,
		StatusCode: schemas.Ptr(429),
	}})
	code := 429
	bifrostErr := &schemas.BifrostError{IsBifrostError: true, StatusCode: &code, Error: &schemas.ErrorField{Message: "quota"}}
	if _, _, err := p.PostLLMHook(ctx, nil, bifrostErr); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	status, _ := p.Status("b")
	if status.Cooldown == nil || status.Cooldown.Model != "" || status.Cooldown.Source != "retry_after_ms" {
		t.Fatalf("cooldown = %+v, want a key-wide retry_after_ms cooldown", status.Cooldown)
	}
	if got := p.Limited(ctx, schemas.OpencodeGo, "any-model", "b"); got != rotation.LimitUsageBudget {
		t.Fatalf("Limited(any-model) = %q, want usage budget for a key-wide cooldown", got)
	}
}

func TestUsageBudgetSavesRateLimitWindowsAndParksKey(t *testing.T) {
	p := testUsagePlugin(t)
	p.readings.Delete("a")
	reset := time.Now().Add(time.Minute).Unix()
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: schemas.OpencodeGo, Model: "sonar"}}
	if _, short, err := p.PreLLMHook(ctx, req); short != nil || err != nil {
		t.Fatalf("PreLLMHook: %v, %v", short, err)
	}
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{KeyID: "a"}})
	resp := &schemas.BifrostResponse{
		ChatResponse: &schemas.BifrostChatResponse{},
	}
	resp.ChatResponse.ExtraFields.ProviderResponseHeaders = map[string]string{
		"x-ratelimit-limit": "33", "x-ratelimit-remaining": "0", "x-ratelimit-used": "33",
		"x-ratelimit-reset": strconv.FormatInt(reset, 10),
	}
	if _, _, err := p.PostLLMHook(ctx, resp, nil); err != nil {
		t.Fatalf("PostLLMHook: %v", err)
	}
	status, _ := p.Status("a")
	if status.Snapshot == nil || len(status.Snapshot.Windows) != 1 {
		t.Fatalf("snapshot = %+v, want the observed requests window", status.Snapshot)
	}
	window := status.Snapshot.Windows[0]
	if window.Name != "requests" || window.Used != 33 || window.Limit != 33 || window.Status != "rate-limited" || !window.ResetAt.Equal(time.Unix(reset, 0).UTC()) {
		t.Fatalf("observed window = %+v", window)
	}
	if status.Cooldown == nil || status.Cooldown.Source != "x-ratelimit-reset" || !status.Cooldown.Until.Equal(time.Unix(reset, 0).UTC()) {
		t.Fatalf("cooldown = %+v, want parked until the window reset", status.Cooldown)
	}
	if got := p.Limited(ctx, schemas.OpencodeGo, "sonar", "a"); got != rotation.LimitUsageBudget {
		t.Fatalf("Limited(sonar) = %q, want usage budget", got)
	}
}

func BenchmarkParseCooldownHint(b *testing.B) {
	now := time.Now()
	headers := map[string]string{"Retry-After": "120", "x-ratelimit-limit": "33", "x-ratelimit-remaining": "0"}
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = parseCooldownHint(headers, 0, now)
		_ = rateLimitWindows(headers, now)
	}
}
