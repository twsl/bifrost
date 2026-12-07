package usagebudget

import (
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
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
	readings, err := live.NewTable[string, *reading](t.Context(), "test_readings")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := live.NewTable[string, *counters](t.Context(), "test_requests")
	if err != nil {
		t.Fatal(err)
	}
	policy := Policy{Enabled: true}
	settings.Put(PluginName, Settings{Providers: map[schemas.ModelProvider]Policy{provider: policy}})
	key, _ := live.Collections.ProviderKeys.Get("a")
	readings.Put("a", &reading{key: key, policy: policy, snapshot: &Snapshot{Windows: []Window{{Status: "rate-limited"}}}})
	return &Plugin{live: live, settings: settings, preferences: preferences, readings: readings, requests: requests}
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
	p.SetPreference("a", true)
	p.refreshKey(t.Context(), key)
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
	p.refreshKey(t.Context(), key)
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
	p.preferences.Put("b", true)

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
	if byID["b"].Enabled != true || byID["a"].Enabled != false || byID["c"].Enabled != false {
		t.Fatalf("unexpected per-key enabled states: %+v", byID)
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
	p.refreshKey(t.Context(), key)
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: key.Provider}}
	p.PreLLMHook(ctx, req)
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{KeyID: "a"}})
	p.PostLLMHook(ctx, &schemas.BifrostResponse{ChatResponse: &schemas.BifrostChatResponse{}}, nil)
	p.refreshKey(t.Context(), key)
	status, _ := p.Status("a")
	if status.Snapshot == nil || status.Snapshot.Windows[0].Used != 2 {
		t.Fatalf("completed request did not trigger a new reading: %+v", status)
	}
}
