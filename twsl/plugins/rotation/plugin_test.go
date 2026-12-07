package rotation

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	twsltypes "github.com/twsl/bifrost/twsl/types"
)

func testSettings() Settings {
	return Settings{Rules: []Rule{{
		Model:    "team-chat",
		Strategy: StrategyOrdered,
		Groups: []Group{
			{
				Name: "opencode", Strategy: StrategyOrdered, Weight: 0.9,
				Members: []Member{
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-a", Weight: 0.5},
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-b", Weight: 0.4},
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-c", Weight: 0.3},
				},
			},
			{
				Name: "deepseek", Strategy: StrategyOrdered, Weight: 0.1,
				Members: []Member{
					{Provider: "deepseek", Model: "deepseek-chat", KeyID: "prepaid-a", Weight: 0.5},
					{Provider: "deepseek", Model: "deepseek-chat", KeyID: "prepaid-b", Weight: 0.4},
				},
			},
		},
	}}}
}

func rotatingRequest(t *testing.T, alias string) (*schemas.BifrostContext, *schemas.BifrostRequest) {
	t.Helper()
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, alias)
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "openai", Model: alias}}
	return ctx, req
}

func fixedRandom(value float64) func() float64 {
	return func() float64 { return value }
}

func chainOf(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) []target {
	provider, model, fallbacks := req.GetRequestFields()
	// Core commits the primary's pin from the routing pin context key; the
	// request itself only carries the fallback pins.
	pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string)
	chain := []target{{provider: provider, model: model, keyID: pin}}
	for _, f := range fallbacks {
		chain = append(chain, target{provider: f.Provider, model: f.Model, keyID: f.KeyID})
	}
	return chain
}

func assertChain(t *testing.T, got, want []target) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("chain length %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("chain[%d] = %+v, want %+v (full chain %+v)", i, got[i], want[i], got)
		}
	}
}

func TestOrderedGroupsKeepGroupAndMemberOrder(t *testing.T) {
	plugin, err := New(testSettings(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := rotatingRequest(t, "team-chat")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{
		{provider: "opencode-go", model: "flash", keyID: "sub-a"},
		{provider: "opencode-go", model: "flash", keyID: "sub-b"},
		{provider: "opencode-go", model: "flash", keyID: "sub-c"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-a"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-b"},
	})
	if pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); pin != "sub-a" {
		t.Fatalf("primary key pin = %q, want sub-a", pin)
	}
}

func TestWeightedRulePicksGroupThenMember(t *testing.T) {
	settings := testSettings()
	settings.Rules[0].Strategy = StrategyWeighted
	settings.Rules[0].Groups[1].Strategy = StrategyWeighted
	plugin, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 0.95 draws the second (deepseek) group; within it the late draw picks the second key.
	plugin.rnd = fixedRandom(0.95)
	ctx, req := rotatingRequest(t, "team-chat")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-b"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-a"},
		{provider: "opencode-go", model: "flash", keyID: "sub-a"},
		{provider: "opencode-go", model: "flash", keyID: "sub-b"},
		{provider: "opencode-go", model: "flash", keyID: "sub-c"},
	})
	if pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); pin != "prepaid-b" {
		t.Fatalf("primary key pin = %q, want prepaid-b", pin)
	}
}

func TestWeightedGroupInsideOrderedRule(t *testing.T) {
	settings := testSettings()
	settings.Rules[0].Groups[0].Strategy = StrategyWeighted
	plugin, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A late draw picks the last member of the first (opencode) group.
	plugin.rnd = fixedRandom(0.99)
	ctx, req := rotatingRequest(t, "team-chat")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{
		{provider: "opencode-go", model: "flash", keyID: "sub-c"},
		{provider: "opencode-go", model: "flash", keyID: "sub-a"},
		{provider: "opencode-go", model: "flash", keyID: "sub-b"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-a"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-b"},
	})
}

func TestUnmatchedRequestsAreUntouched(t *testing.T) {
	plugin, err := New(testSettings(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := rotatingRequest(t, "other-alias")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{{provider: "openai", model: "other-alias"}})
}

func TestRuleIsAStandaloneVirtualProvider(t *testing.T) {
	plugin, err := New(testSettings(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "team-chat")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Model: "team-chat"}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{
		{provider: "opencode-go", model: "flash", keyID: "sub-a"},
		{provider: "opencode-go", model: "flash", keyID: "sub-b"},
		{provider: "opencode-go", model: "flash", keyID: "sub-c"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-a"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-b"},
	})
	if rotating, _ := ctx.Value(schemas.BifrostContextKeyRoutingTargetRotation).(bool); !rotating {
		t.Fatal("standalone virtual provider must mark the request as rotating")
	}
}

func TestWildcardRuleAndExtraFallbacks(t *testing.T) {
	settings := testSettings()
	settings.Rules[0].Model = "*"
	plugin, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := rotatingRequest(t, "some-alias")
	req.SetFallbacks([]schemas.Fallback{{Provider: "groq", Model: "llama", KeyID: "extra"}})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	chain := chainOf(ctx, req)
	if chain[len(chain)-1] != (target{provider: "groq", model: "llama", keyID: "extra"}) {
		t.Fatalf("extra rule fallback was dropped: %+v", chain)
	}
}

func TestUnpinnedPrimaryClearsRoutingPin(t *testing.T) {
	settings := Settings{Rules: []Rule{{
		Model: "pool-alias", Strategy: StrategyOrdered,
		Groups: []Group{{Name: "pool", Members: []Member{{Provider: "deepseek", Model: "chat", Weight: 1}}}},
	}}}
	plugin, err := New(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := rotatingRequest(t, "pool-alias")
	ctx.SetValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID, "stale")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); pin != "" {
		t.Fatalf("stale pin survived: %q", pin)
	}
}

func TestKeyNameResolvesToCurrentProviderKeyID(t *testing.T) {
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	if err := live.LoadRecords(t.Context(), []livestore.Record{
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: "opencode-go"}),
		livestore.Rec(live.Collections.ProviderKeys, &registry.ProviderKey{
			Provider: "opencode-go", Order: 1, Key: schemas.Key{ID: "uuid-sub-1", Name: "sub-1"},
		}),
	}); err != nil {
		t.Fatal(err)
	}
	settings := Settings{Rules: []Rule{{
		Model: "named-alias",
		Groups: []Group{{Name: "opencode", Members: []Member{{
			Provider: "opencode-go", Model: "flash", KeyName: "sub-1", Weight: 1,
		}}}},
	}}}
	plugin, err := New(settings, live)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := rotatingRequest(t, "named-alias")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); pin != "uuid-sub-1" {
		t.Fatalf("resolved pin = %q, want uuid-sub-1", pin)
	}
}

func TestUnknownKeyNameDropsItsMember(t *testing.T) {
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	if err := live.LoadRecords(t.Context(), []livestore.Record{
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: "opencode-go"}),
		livestore.Rec(live.Collections.ProviderKeys, &registry.ProviderKey{
			Provider: "opencode-go", Order: 1, Key: schemas.Key{ID: "uuid-sub-1", Name: "sub-1"},
		}),
	}); err != nil {
		t.Fatal(err)
	}
	settings := Settings{Rules: []Rule{{
		Model: "named-alias",
		Groups: []Group{{Name: "opencode", Members: []Member{
			{Provider: "opencode-go", Model: "flash", KeyName: "missing", Weight: 1},
			{Provider: "opencode-go", Model: "flash", KeyName: "sub-1", Weight: 0.5},
		}}},
	}}}
	plugin, err := New(settings, live)
	if err != nil {
		t.Fatal(err)
	}
	chain := plugin.plan(&settings.Rules[0])
	if len(chain) != 1 || chain[0].keyID != "uuid-sub-1" {
		t.Fatalf("stale member should be dropped: %+v", chain)
	}
}

func TestValidateSettings(t *testing.T) {
	bad := Settings{Rules: []Rule{{Model: "x", Strategy: "round-robin", Groups: []Group{{Name: "g", Members: []Member{{Provider: "p", Model: "m"}}}}}}}
	if err := ValidateSettings(bad); err == nil {
		t.Fatal("expected invalid strategy to fail")
	}
	bad = Settings{Rules: []Rule{{Model: "x", Groups: []Group{{Name: "g", Members: []Member{{Provider: "", Model: "m"}}}}}}}
	if err := ValidateSettings(bad); err == nil {
		t.Fatal("expected missing provider to fail")
	}
	good := testSettings()
	if err := ValidateSettings(good); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	if good.Rules[0].Strategy != StrategyOrdered {
		t.Fatal("validation should default an empty strategy to ordered")
	}
}

// TestValidatedSubscriptionFirstScenario pins the committed example config:
// three ordered subscription keys ahead of two weighted prepaid keys, across
// four flash and five DeepSeek models, with circuit breakers that can cool a
// member of the chain.
func TestValidatedSubscriptionFirstScenario(t *testing.T) {
	data, err := os.ReadFile("../../examples/rotation-groups-config.json")
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Plugins []struct {
			Name   string          `json:"name"`
			Config json.RawMessage `json:"config"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &example); err != nil {
		t.Fatal(err)
	}
	var settings Settings
	var breakers twsltypes.CircuitBreakerConfig
	foundRotation, foundBreakers := false, false
	for _, entry := range example.Plugins {
		switch entry.Name {
		case PluginName:
			if err := json.Unmarshal(entry.Config, &settings); err != nil {
				t.Fatal(err)
			}
			foundRotation = true
		case "circuit-breaker":
			if err := json.Unmarshal(entry.Config, &breakers); err != nil {
				t.Fatal(err)
			}
			foundBreakers = true
		}
	}
	if !foundRotation || !foundBreakers {
		t.Fatalf("example must define rotation and circuit breaker plugins: %+v", example.Plugins)
	}
	if err := twsltypes.ValidateCircuitBreakerConfig(&breakers); err != nil {
		t.Fatalf("invalid circuit breaker policies: %v", err)
	}
	if len(breakers.Policies) != 2 {
		t.Fatalf("expected a policy for each provider: %+v", breakers.Policies)
	}
	for _, policy := range breakers.Policies {
		if policy.DefaultCooldown.Duration <= 0 || policy.CooldownHeader != "retry-after-ms" {
			t.Fatalf("policy %q needs a cooldown and a retry hint: %+v", policy.Name, policy)
		}
		hasStatus := false
		for _, signal := range policy.Condition.Signals {
			if signal.Source == twsltypes.CircuitBreakerSourceStatus && signal.StatusCode == 429 {
				hasStatus = true
			}
		}
		if !hasStatus {
			t.Fatalf("policy %q must cool on 429: %+v", policy.Name, policy.Condition)
		}
	}

	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	records := []livestore.Record{
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: "opencode-go"}),
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: "deepseek"}),
	}
	for i, name := range []string{"sub-1", "sub-2", "sub-3"} {
		records = append(records, livestore.Rec(live.Collections.ProviderKeys, &registry.ProviderKey{
			Provider: "opencode-go", Order: int64(i + 1), Key: schemas.Key{ID: "uuid-" + name, Name: name},
		}))
	}
	for i, name := range []string{"prepaid-1", "prepaid-2"} {
		records = append(records, livestore.Rec(live.Collections.ProviderKeys, &registry.ProviderKey{
			Provider: "deepseek", Order: int64(i + 1), Key: schemas.Key{ID: "uuid-" + name, Name: name},
		}))
	}
	if err := live.LoadRecords(t.Context(), records); err != nil {
		t.Fatal(err)
	}
	plugin, err := New(settings, live)
	if err != nil {
		t.Fatalf("example config rejected: %v", err)
	}
	rule := settings.Rules[0]
	if rule.Model != "team-flash" || rule.Strategy != StrategyOrdered ||
		len(rule.Groups) != 2 || rule.Groups[0].Strategy != StrategyOrdered || rule.Groups[1].Strategy != StrategyWeighted {
		t.Fatalf("unexpected group strategies in example: %+v", rule)
	}
	chain := plugin.plan(&rule)
	if len(chain) != 22 {
		t.Fatalf("expected 12 + 10 members, got %d", len(chain))
	}
	for i, want := range []string{"sub-1", "sub-2", "sub-3", "sub-1", "sub-2", "sub-3"} {
		if chain[i].keyID != "uuid-"+want || chain[i].provider != "opencode-go" {
			t.Fatalf("chain[%d] = %+v, want opencode-go/uuid-%s", i, chain[i], want)
		}
	}
	for i := 12; i < len(chain); i++ {
		if chain[i].provider != "deepseek" {
			t.Fatalf("chain[%d] = %+v, want a deepseek member", i, chain[i])
		}
	}

	// The rule may mix groups by weight instead of by fixed order; the group
	// strategies stay independent of that choice.
	rule.Strategy = StrategyWeighted
	plugin.rnd = fixedRandom(0.95)
	mixed := plugin.plan(&rule)
	if mixed[0].provider != "deepseek" {
		t.Fatalf("weighted rule should be able to pick the prepaid group first: %+v", mixed[0])
	}
	if mixed[12].provider != "opencode-go" {
		t.Fatalf("the subscription group should follow in a weighted rule: %+v", mixed[12])
	}
}

func BenchmarkRotationUnmatched(b *testing.B) {
	plugin, err := New(testSettings(), nil)
	if err != nil {
		b.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "other-alias")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Model: "other-alias"}}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRotationOrderedPlan(b *testing.B) {
	plugin, err := New(testSettings(), nil)
	if err != nil {
		b.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "team-chat")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Model: "team-chat"}}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}
