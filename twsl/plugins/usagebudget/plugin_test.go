package usagebudget

import (
	"slices"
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
	policy := Policy{Enabled: true}
	settings.Put(PluginName, Settings{Providers: map[schemas.ModelProvider]Policy{provider: policy}})
	key, _ := live.Collections.ProviderKeys.Get("a")
	readings.Put("a", &reading{key: key, policy: policy, snapshot: &Snapshot{Windows: []Window{{Status: "rate-limited"}}}})
	return &Plugin{live: live, settings: settings, preferences: preferences, readings: readings}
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
