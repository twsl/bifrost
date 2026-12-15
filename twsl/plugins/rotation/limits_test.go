package rotation

import (
	"slices"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

// fakeGate limits the targets named "provider/model" or "provider/model/key".
type fakeGate map[string]LimitReason

func (g fakeGate) Limited(_ *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) LimitReason {
	name := string(provider) + "/" + model
	if keyID != "" {
		name += "/" + keyID
	}
	return g[name]
}

func limitPlugin(t *testing.T, strategy string, gate Gate, entries ...Entry) *Plugin {
	return limitPluginWithName(t, "limited-team", strategy, gate, entries...)
}

func limitPluginWithName(t testing.TB, name, strategy string, gate Gate, entries ...Entry) *Plugin {
	t.Helper()
	live := liveWithKeys(t, map[string]map[string]string{"pooled": {"one": "k1", "two": "k2"}})
	p, err := New(Settings{Providers: []VirtualProvider{{Name: name, Strategy: strategy, Entries: entries}}}, live, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider(schemas.ModelProvider(name)) })
	p.SetGates(gate)
	return p
}

func modelEntry(id, provider string, weight float64) Entry {
	return Entry{ID: id, Type: EntryTypeModel, Provider: provider, Model: "m", Weight: weight}
}

func providersOf(t *testing.T, p *Plugin) []string {
	t.Helper()
	ctx, req := virtualRequest(t, "limited-team", "m")
	if err := p.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, step := range chainOf(ctx, req) {
		out = append(out, string(step.provider))
	}
	return out
}

func TestLimitedTargetsShareIsSplitByWeight(t *testing.T) {
	gate := fakeGate{}
	p := limitPlugin(t, StrategyWeighted, gate, modelEntry("a", "a", 6), modelEntry("b", "b", 3), modelEntry("c", "c", 1))
	gate["a/m"] = LimitCooldown

	// b holds three quarters of what is left, c the rest.
	for draw, want := range map[float64][]string{0: {"b", "c"}, 0.74: {"b", "c"}, 0.76: {"c", "b"}} {
		p.rnd = fixedRandom(draw)
		if got := providersOf(t, p); !slices.Equal(got, want) {
			t.Fatalf("draw %v: chain %v, want %v", draw, got, want)
		}
	}

	delete(gate, "a/m")
	p.rnd = fixedRandom(0)
	if got := providersOf(t, p); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("chain after the limit cleared: %v", got)
	}
}

func TestGroupKeepsItsWeightWhileAMemberCanServe(t *testing.T) {
	gate := fakeGate{"g1/m": LimitUsageBudget}
	group := Entry{ID: "g", Type: EntryTypeGroup, Name: "g", Weight: 9, Strategy: StrategyOrdered,
		Members: []Member{{Provider: "g1", Model: "m"}, {Provider: "g2", Model: "m"}}}
	p := limitPlugin(t, StrategyWeighted, gate, group, modelEntry("c", "c", 1))
	p.rnd = fixedRandom(0.89)
	if got := providersOf(t, p); !slices.Equal(got, []string{"g2", "c"}) {
		t.Fatalf("chain %v, want the group to keep its share", got)
	}

	gate["g2/m"] = LimitUsageBudget
	if got := providersOf(t, p); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("chain %v, want the spent group gone", got)
	}
}

func TestEveryTargetLimitedKeepsTheFullChain(t *testing.T) {
	gate := fakeGate{"a/m": LimitCooldown, "b/m": LimitGovernance}
	p := limitPlugin(t, StrategyOrdered, gate, modelEntry("a", "a", 1), modelEntry("b", "b", 1))
	if got := providersOf(t, p); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("chain %v, want both so their limits are enforced", got)
	}
}

func TestPoolTargetIsLimitedOnlyWhenEveryKeyIs(t *testing.T) {
	gate := fakeGate{"pooled/m/k1": LimitUsageBudget}
	p := limitPlugin(t, StrategyOrdered, gate, modelEntry("p", "pooled", 1), modelEntry("c", "c", 1))
	if got := providersOf(t, p); !slices.Equal(got, []string{"pooled", "c"}) {
		t.Fatalf("chain %v, want the pool while one key has room", got)
	}
	gate["pooled/m/k2"] = LimitCooldown
	if got := providersOf(t, p); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("chain %v, want the spent pool gone", got)
	}

	// The caller's own key answers to none of the gateway's key limits.
	ctx, req := virtualRequest(t, "limited-team", "m")
	ctx.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{ID: "direct"})
	if err := p.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if provider, _, _ := req.GetRequestFields(); provider != "pooled" {
		t.Fatalf("direct key primary = %s, want pooled", provider)
	}
}

func TestLimitsReportsEntriesOutOfRotation(t *testing.T) {
	gate := fakeGate{"a/m": LimitCooldown, "g1/m": LimitUsageBudget, "d/up-1": LimitGovernance}
	group := Entry{ID: "g", Type: EntryTypeGroup, Name: "g",
		Members: []Member{{Provider: "g1", Model: "m"}, {Provider: "g2", Model: "m"}}}
	// One of its two upstream models still serves, so this entry is not reported.
	deployed := modelEntry("d", "d", 1)
	deployed.Deployments = map[string]string{"x": "up-1", "y": "up-2"}
	p := limitPlugin(t, StrategyOrdered, gate, modelEntry("a", "a", 1), group, deployed)

	ctx, _ := virtualRequest(t, "limited-team", "m")
	got := p.Limits(ctx, p.compiledList())["limited-team"]
	want := []EntryLimit{
		{EntryID: "a", Limited: 1, Total: 1, Reason: LimitCooldown},
		{EntryID: "g", Limited: 1, Total: 2, Reason: LimitUsageBudget},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("limits = %+v, want %+v", got, want)
	}
}

// TestLimitsIgnoresDisabledEntries pins that a disabled entry is not reported
// as limited: it is out by the operator's choice, not by a limit.
func TestLimitsIgnoresDisabledEntries(t *testing.T) {
	gate := fakeGate{"off/m": LimitCooldown, "on/m": LimitCooldown}
	p := limitPlugin(t, StrategyOrdered, gate,
		Entry{ID: "off", Type: EntryTypeModel, Provider: "off", Model: "m", Weight: 1, Enabled: boolPtr(false)},
		modelEntry("on", "on", 1))

	ctx, _ := virtualRequest(t, "limited-team", "m")
	got := p.Limits(ctx, p.compiledList())["limited-team"]
	want := []EntryLimit{{EntryID: "on", Limited: 1, Total: 1, Reason: LimitCooldown}}
	if !slices.Equal(got, want) {
		t.Fatalf("limits = %+v, want only the enabled limited entry %+v", got, want)
	}
}

// compiledList returns the published providers.
func (p *Plugin) compiledList() []VirtualProvider {
	var out []VirtualProvider
	for _, provider := range p.compiled.Load().providers {
		out = append(out, *provider)
	}
	return out
}

func BenchmarkVirtualProviderPlanWithGates(b *testing.B) {
	p, err := New(testSettings(), nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { schemas.UnregisterKnownProvider("team-chat") })
	p.SetGates(fakeGate{})
	ctx := schemas.NewBifrostContext(b.Context(), schemas.NoDeadline)
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{}}
	b.ReportAllocs()
	for b.Loop() {
		req.ChatRequest.Provider, req.ChatRequest.Model, req.ChatRequest.Fallbacks = "team-chat", "flash", nil
		if err := p.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
		ctx.ClearValue(schemas.BifrostContextKeyRoutingEngineLogs)
	}
}
