package rotation

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	twsltypes "github.com/twsl/bifrost/twsl/types"
)

// testSettings holds one virtual provider, team-chat, with an ordered provider
// strategy over two ordered groups.
func testSettings() Settings {
	return Settings{Providers: []VirtualProvider{{
		Name:     "team-chat",
		Strategy: StrategyOrdered,
		Entries: []Entry{
			{
				ID: "opencode", Type: EntryTypeGroup, Name: "opencode", Weight: 0.9, Strategy: StrategyOrdered,
				Members: []Member{
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-a", Weight: 0.5},
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-b", Weight: 0.4},
					{Provider: "opencode-go", Model: "flash", KeyID: "sub-c", Weight: 0.3},
				},
			},
			{
				ID: "deepseek", Type: EntryTypeGroup, Name: "deepseek", Weight: 0.1, Strategy: StrategyOrdered,
				Members: []Member{
					{Provider: "deepseek", Model: "deepseek-chat", KeyID: "prepaid-a", Weight: 0.5},
					{Provider: "deepseek", Model: "deepseek-chat", KeyID: "prepaid-b", Weight: 0.4},
				},
			},
		},
	}}}
}

// virtualRequest builds a request the way the core sees it: the caller's
// provider and model are in the context before routing rewrites the request.
func virtualRequest(t *testing.T, provider schemas.ModelProvider, model string) (*schemas.BifrostContext, *schemas.BifrostRequest) {
	t.Helper()
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRequestedProvider, provider)
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, model)
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: provider, Model: model}}
	return ctx, req
}

func fixedRandom(value float64) func() float64 {
	return func() float64 { return value }
}

func boolPtr(value bool) *bool { return &value }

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

func teamChatChain() []target {
	return []target{
		{provider: "opencode-go", model: "flash", keyID: "sub-a"},
		{provider: "opencode-go", model: "flash", keyID: "sub-b"},
		{provider: "opencode-go", model: "flash", keyID: "sub-c"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-a"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-b"},
	}
}

func TestProviderPrefixKeepsGroupAndMemberOrder(t *testing.T) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "team-chat", "gpt-4o")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), teamChatChain())
	if pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); pin != "sub-a" {
		t.Fatalf("primary key pin = %q, want sub-a", pin)
	}
}

func TestBareNameMatchesWithEmptyModel(t *testing.T) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "", "team-chat")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), teamChatChain())
	if rotating, _ := ctx.Value(schemas.BifrostContextKeyRoutingTargetRotation).(bool); !rotating {
		t.Fatal("a virtual provider must mark the request as rotating")
	}
}

func TestBareModelWithoutMatchingNameIsUntouched(t *testing.T) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "", "team-chat-other")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{{provider: "", model: "team-chat-other"}})
}

func TestUnmatchedProviderIsUntouched(t *testing.T) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "openai", "team-chat")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{{provider: "openai", model: "team-chat"}})
}

func TestOrderedIgnoresWeights(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "ordered-team", Strategy: StrategyOrdered,
		Entries: []Entry{
			{ID: "a", Type: EntryTypeModel, Weight: 0.1, Provider: "openai", Model: "gpt-4o"},
			{ID: "b", Type: EntryTypeModel, Weight: 0.9, Provider: "anthropic", Model: "claude"},
		},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plugin.rnd = fixedRandom(0.99)
	got := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "any")
	assertChain(t, got, []target{
		{provider: "openai", model: "gpt-4o"},
		{provider: "anthropic", model: "claude"},
	})
}

func TestWeightedPicksPrimaryProportionally(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "weighted-team", Strategy: StrategyWeighted,
		Entries: []Entry{
			{ID: "small", Type: EntryTypeModel, Weight: 1, Provider: "openai", Model: "gpt-4o"},
			{ID: "big", Type: EntryTypeModel, Weight: 3, Provider: "anthropic", Model: "claude"},
		},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Weights 3 and 1 total 4: a draw of 0.5 lands in the heavy entry, 0.9 in the light one.
	plugin.rnd = fixedRandom(0.5)
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "any"), []target{
		{provider: "anthropic", model: "claude"},
		{provider: "openai", model: "gpt-4o"},
	})
	plugin.rnd = fixedRandom(0.9)
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "any"), []target{
		{provider: "openai", model: "gpt-4o"},
		{provider: "anthropic", model: "claude"},
	})
}

func TestWeightedRestFollowsDescendingWeight(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "weighted-team", Strategy: StrategyWeighted,
		Entries: []Entry{
			{ID: "one", Type: EntryTypeModel, Weight: 1, Provider: "p1", Model: "m"},
			{ID: "five", Type: EntryTypeModel, Weight: 5, Provider: "p5", Model: "m"},
			{ID: "three", Type: EntryTypeModel, Weight: 3, Provider: "p3", Model: "m"},
		},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plugin.rnd = fixedRandom(0)
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "any"), []target{
		{provider: "p5", model: "m"},
		{provider: "p3", model: "m"},
		{provider: "p1", model: "m"},
	})
}

// statefulPlugin builds a plugin with a live store, which holds the cursors of
// the stateful strategies. Each test uses its own provider name so the global
// known-provider registry stays isolated.
func statefulPlugin(t testing.TB, name, strategy string, entries ...Entry) *Plugin {
	t.Helper()
	live := liveWithKeys(t, map[string]map[string]string{})
	plugin, err := New(Settings{Providers: []VirtualProvider{{
		Name: name, Strategy: strategy, Entries: entries,
	}}}, live, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider(schemas.ModelProvider(name)) })
	return plugin
}

func primaryProviders(t *testing.T, plugin *Plugin, name string, requests int) []string {
	t.Helper()
	out := make([]string, 0, requests)
	for range requests {
		ctx, req := virtualRequest(t, schemas.ModelProvider(name), "m")
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			t.Fatal(err)
		}
		provider, _, _ := req.GetRequestFields()
		out = append(out, string(provider))
	}
	return out
}

// TestRoundRobinRotatesPrimaryAcrossRequests pins that consecutive requests
// take turns in stable identity order, wrapping back to the first target.
func TestRoundRobinRotatesPrimaryAcrossRequests(t *testing.T) {
	plugin := statefulPlugin(t, "rr-team", StrategyRoundRobin,
		modelEntry("c", "c", 1), modelEntry("a", "a", 1), modelEntry("b", "b", 1))
	got := primaryProviders(t, plugin, "rr-team", 4)
	if want := []string{"a", "b", "c", "a"}; !slices.Equal(got, want) {
		t.Fatalf("round-robin primaries = %v, want %v", got, want)
	}
}

// TestRoundRobinResumesAfterALimitClears pins that a target leaving and
// returning to the rotation does not re-seat the ring: the cursor remembers
// the last target served and resumes at its successor.
func TestRoundRobinResumesAfterALimitClears(t *testing.T) {
	gate := fakeGate{"b/m": LimitCooldown}
	plugin := limitPluginWithName(t, "rr-gate-team", StrategyRoundRobin, gate,
		modelEntry("a", "a", 1), modelEntry("b", "b", 1), modelEntry("c", "c", 1))
	if got := primaryProviders(t, plugin, "rr-gate-team", 3); !slices.Equal(got, []string{"a", "c", "a"}) {
		t.Fatalf("primaries with b limited = %v", got)
	}
	delete(gate, "b/m")
	if got := primaryProviders(t, plugin, "rr-gate-team", 2); !slices.Equal(got, []string{"b", "c"}) {
		t.Fatalf("primaries after b recovered = %v", got)
	}
}

// TestFillFirstUsesFirstAvailable pins that the first target is used until a
// limit takes it out, then the next one takes over.
func TestFillFirstUsesFirstAvailable(t *testing.T) {
	gate := fakeGate{}
	plugin := limitPluginWithName(t, "fill-first-team", StrategyFillFirst, gate,
		modelEntry("a", "a", 1), modelEntry("b", "b", 1), modelEntry("c", "c", 1))
	if got := primaryProviders(t, plugin, "fill-first-team", 2); !slices.Equal(got, []string{"a", "a"}) {
		t.Fatalf("fill-first primaries = %v, want a, a", got)
	}
	gate["a/m"] = LimitCooldown
	if got := primaryProviders(t, plugin, "fill-first-team", 2); !slices.Equal(got, []string{"b", "b"}) {
		t.Fatalf("primaries after a is limited = %v", got)
	}
	gate["b/m"] = LimitCooldown
	if got := primaryProviders(t, plugin, "fill-first-team", 1); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("primary after b is limited = %v", got)
	}
}

// TestWeightedRoundRobinIsProportionalAndDeterministic pins smooth weighted
// round robin: weights 1 and 3 give the heavy target three of every four
// requests without a random draw.
func TestWeightedRoundRobinIsProportionalAndDeterministic(t *testing.T) {
	plugin := statefulPlugin(t, "wrr-team", StrategyWeightedRoundRobin,
		modelEntry("a", "a", 1), modelEntry("b", "b", 3))
	plugin.rnd = func() float64 { t.Fatal("weighted-round-robin must not draw randomly"); return 0 }
	counts := map[string]int{}
	for _, provider := range primaryProviders(t, plugin, "wrr-team", 40) {
		counts[provider]++
	}
	if counts["a"] != 10 || counts["b"] != 30 {
		t.Fatalf("weighted-round-robin counts = %v, want a=10 b=30", counts)
	}
}

// TestWeightedRoundRobinWithZeroWeightsIsUniform pins the all-zero fallback:
// every target earns one credit, so they take equal turns.
func TestWeightedRoundRobinWithZeroWeightsIsUniform(t *testing.T) {
	plugin := statefulPlugin(t, "wrr-zero-team", StrategyWeightedRoundRobin,
		modelEntry("a", "a", 0), modelEntry("b", "b", 0), modelEntry("c", "c", 0))
	counts := map[string]int{}
	for _, provider := range primaryProviders(t, plugin, "wrr-zero-team", 30) {
		counts[provider]++
	}
	if counts["a"] != 10 || counts["b"] != 10 || counts["c"] != 10 {
		t.Fatalf("zero-weight counts = %v, want ten each", counts)
	}
}

// TestWeightedRoundRobinRetainsCreditsForLimitedTargets pins that a target
// cooling down keeps its credit, so returning to the rotation resumes its
// share rather than starting from zero.
func TestWeightedRoundRobinRetainsCreditsForLimitedTargets(t *testing.T) {
	gate := fakeGate{}
	plugin := limitPluginWithName(t, "wrr-retain-team", StrategyWeightedRoundRobin, gate,
		modelEntry("a", "a", 1), modelEntry("b", "b", 1), modelEntry("c", "c", 3))
	if got := primaryProviders(t, plugin, "wrr-retain-team", 1); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("first primary = %v, want c", got)
	}
	gate["c/m"] = LimitCooldown
	primaryProviders(t, plugin, "wrr-retain-team", 2)
	scope := livestore.EncodeKey("wrr-retain-team", "m", "entries")
	state, ok := plugin.state.Get(scope)
	if !ok {
		t.Fatal("no rotation state was published")
	}
	want := livestore.EncodeKey("entry", "c")
	found := false
	for _, credit := range state.credits {
		if credit.target == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("limited target lost its credit: %+v", state.credits)
	}
}

// TestStrategyAliasesAreNormalized pins the short spellings CLIProxyAPI
// accepts, so two documents meaning the same strategy compare equal.
func TestStrategyAliasesAreNormalized(t *testing.T) {
	cases := map[string]string{
		"roundrobin":         StrategyRoundRobin,
		"rr":                 StrategyRoundRobin,
		"weightedroundrobin": StrategyWeightedRoundRobin,
		"wrr":                StrategyWeightedRoundRobin,
		"fillfirst":          StrategyFillFirst,
		"FF":                 StrategyFillFirst,
	}
	for input, want := range cases {
		strategy := input
		if err := validateStrategy(&strategy); err != nil {
			t.Fatalf("%q: %v", input, err)
		}
		if strategy != want {
			t.Fatalf("%q normalised to %q, want %q", input, strategy, want)
		}
	}
}

func TestWeightedGroupDrawsItsOwnPrimary(t *testing.T) {
	settings := testSettings()
	settings.Providers[0].Strategy = StrategyWeighted
	settings.Providers[0].Entries[1].Strategy = StrategyWeighted
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 0.95 draws the deepseek group (weights 0.9 and 0.1); within it the same
	// late draw picks the second key.
	plugin.rnd = fixedRandom(0.95)
	ctx, req := virtualRequest(t, "team-chat", "gpt-4o")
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

func TestWeightedGroupInsideOrderedProvider(t *testing.T) {
	settings := testSettings()
	settings.Providers[0].Entries[0].Strategy = StrategyWeighted
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A late draw picks the last member of the first (opencode) group.
	plugin.rnd = fixedRandom(0.99)
	got := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "any")
	assertChain(t, got, []target{
		{provider: "opencode-go", model: "flash", keyID: "sub-c"},
		{provider: "opencode-go", model: "flash", keyID: "sub-a"},
		{provider: "opencode-go", model: "flash", keyID: "sub-b"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-a"},
		{provider: "deepseek", model: "deepseek-chat", keyID: "prepaid-b"},
	})
}

func TestDeploymentsRestrictAndRemapModels(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "deploy-team", Strategy: StrategyOrdered,
		Entries: []Entry{
			{
				ID: "fast-group", Type: EntryTypeGroup, Name: "fast", Strategy: StrategyOrdered,
				Deployments: map[string]string{"fast": "gpt-4o-mini"},
				Members: []Member{
					{Provider: "openai", Model: "gpt-4o", Weight: 1},
					{Provider: "azure", Model: "gpt-4o", Weight: 1},
				},
			},
			{ID: "catch-all", Type: EntryTypeModel, Provider: "anthropic", Model: "claude"},
		},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The group serves only "fast", and there its members run the mapped model.
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "fast"), []target{
		{provider: "openai", model: "gpt-4o-mini"},
		{provider: "azure", model: "gpt-4o-mini"},
		{provider: "anthropic", model: "claude"},
	})
	// Any other model skips the group and falls to the entry without deployments.
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "slow"), []target{
		{provider: "anthropic", model: "claude"},
	})
}

func TestModelEntryDeploymentMapsRequestedModel(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "map-team", Strategy: StrategyOrdered,
		Entries: []Entry{
			{ID: "mapped", Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o",
				Deployments: map[string]string{"fast": "gpt-4o-mini"}},
		},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "map-team", "fast")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{{provider: "openai", model: "gpt-4o-mini"}})

	if got := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "smart"); len(got) != 0 {
		t.Fatalf("a deployment-restricted entry must not serve other models: %+v", got)
	}
}

func TestUnpinnedPrimaryClearsRoutingPin(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "pool-alias", Strategy: StrategyOrdered,
		Entries: []Entry{{ID: "pool", Type: EntryTypeModel, Provider: "deepseek", Model: "chat"}},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "pool-alias", "any")
	ctx.SetValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID, "stale")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); pin != "" {
		t.Fatalf("stale pin survived: %q", pin)
	}
}

func TestExtraRoutingFallbacksAreKept(t *testing.T) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "team-chat", "gpt-4o")
	req.SetFallbacks([]schemas.Fallback{{Provider: "groq", Model: "llama", KeyID: "extra"}})
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	chain := chainOf(ctx, req)
	if chain[len(chain)-1] != (target{provider: "groq", model: "llama", keyID: "extra"}) {
		t.Fatalf("extra routing fallback was dropped: %+v", chain)
	}
}

// liveWithKeys loads providers with their named keys into a live store. The
// outer map is keyed by provider name, the inner one by key name.
func liveWithKeys(t testing.TB, providers map[string]map[string]string) *livestore.Store {
	t.Helper()
	live, err := livestore.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	var records []livestore.Record
	for provider, keys := range providers {
		records = append(records, livestore.Rec(live.Collections.Providers, &registry.Provider{Name: schemas.ModelProvider(provider)}))
		order := int64(0)
		for name, id := range keys {
			order++
			records = append(records, livestore.Rec(live.Collections.ProviderKeys, &registry.ProviderKey{
				Provider: schemas.ModelProvider(provider), Order: order, Key: schemas.Key{ID: id, Name: name},
			}))
		}
	}
	if err := live.LoadRecords(t.Context(), records); err != nil {
		t.Fatal(err)
	}
	return live
}

func TestKeyNameResolvesToCurrentProviderKeyID(t *testing.T) {
	live := liveWithKeys(t, map[string]map[string]string{"opencode-go": {"sub-1": "uuid-sub-1"}})
	settings := Settings{Providers: []VirtualProvider{{
		Name: "named-team",
		Entries: []Entry{{
			ID: "named", Type: EntryTypeModel, Provider: "opencode-go", Model: "flash", KeyName: "sub-1",
		}},
	}}}
	plugin, err := New(settings, live, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := virtualRequest(t, "named-team", "any")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if pin, _ := ctx.Value(schemas.BifrostContextKeyRoutingPinnedAPIKeyID).(string); pin != "uuid-sub-1" {
		t.Fatalf("resolved pin = %q, want uuid-sub-1", pin)
	}
}

func TestUnknownKeyNameDropsItsMember(t *testing.T) {
	live := liveWithKeys(t, map[string]map[string]string{"opencode-go": {"sub-1": "uuid-sub-1"}})
	settings := Settings{Providers: []VirtualProvider{{
		Name: "stale-team",
		Entries: []Entry{{
			ID: "group", Type: EntryTypeGroup, Name: "opencode", Strategy: StrategyOrdered,
			Members: []Member{
				{Provider: "opencode-go", Model: "flash", KeyName: "missing", Weight: 1},
				{Provider: "opencode-go", Model: "flash", KeyName: "sub-1", Weight: 0.5},
			},
		}},
	}}}
	plugin, err := New(settings, live, nil)
	if err != nil {
		t.Fatal(err)
	}
	chain := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "any")
	if len(chain) != 1 || chain[0].keyID != "uuid-sub-1" {
		t.Fatalf("stale member should be dropped: %+v", chain)
	}
}

func TestKnownProvidersFollowReloads(t *testing.T) {
	const name = "rotation-known-team"
	settings := Settings{Providers: []VirtualProvider{{Name: name}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !schemas.IsKnownProvider(name) {
		t.Fatal("a virtual provider must be a known provider after New")
	}
	if provider, model := schemas.ParseModelString(name+"/gpt-4o", ""); string(provider) != name || model != "gpt-4o" {
		t.Fatalf("ParseModelString = %q, %q; want the virtual provider and gpt-4o", provider, model)
	}
	if err := plugin.Reload(Settings{}); err != nil {
		t.Fatal(err)
	}
	if schemas.IsKnownProvider(name) {
		t.Fatal("a dropped virtual provider must be unregistered on reload")
	}
	// A virtual provider cannot take a real provider's name.
	if err := plugin.Reload(Settings{Providers: []VirtualProvider{{Name: "openai"}}}); err == nil {
		t.Fatal("a standard provider name must be rejected")
	}
	if !schemas.IsKnownProvider("openai") {
		t.Fatal("a standard provider must stay known")
	}
}

func TestCleanupUnregistersKnownProviders(t *testing.T) {
	const name = "rotation-cleanup-team"
	plugin, err := New(Settings{Providers: []VirtualProvider{{Name: name}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if schemas.IsKnownProvider(name) {
		t.Fatal("cleanup must unregister names published by reload")
	}
}

func TestLegacyAliasesWithSpecialCharactersLoad(t *testing.T) {
	const legacy = `{"rules":[{"model":"team/flash","groups":[{"name":"g","members":[{"provider":"openai","model":"gpt-4o","weight":1}]}]},` +
		`{"model":"openai","groups":[{"name":"skip","members":[{"provider":"openai","model":"gpt-4o","weight":1}]}]}]}`
	var settings Settings
	if err := json.Unmarshal([]byte(legacy), &settings); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSettings(settings); err != nil {
		t.Fatalf("a legacy alias must keep loading: %v", err)
	}
	if len(settings.Providers) != 1 || settings.Providers[0].Name != "team/flash" {
		t.Fatalf("legacy conversion = %+v, want the team/flash alias only", settings.Providers)
	}
	if _, err := New(settings, nil, nil); err != nil {
		t.Fatalf("a legacy alias must build a plugin: %v", err)
	}
}

func TestReloadRejectsInvalidSettingsWithoutChangingSnapshot(t *testing.T) {
	const name = "rotation-reject-team"
	plugin, err := New(Settings{Providers: []VirtualProvider{{Name: name}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.Reload(Settings{Providers: []VirtualProvider{{Name: "bad name"}}}); err == nil {
		t.Fatal("expected an invalid name to be rejected")
	}
	if !schemas.IsKnownProvider(name) {
		t.Fatal("a rejected reload must leave the previous registrations in place")
	}
}

func TestLegacyRulesConvertToVirtualProviders(t *testing.T) {
	legacy := `{"rules":[
		{"model":"team-flash","strategy":"weighted","groups":[
			{"name":"small","strategy":"ordered","weight":0.1,"members":[
				{"provider":"deepseek","model":"chat","key_id":"p1","weight":1}]},
			{"name":"big","strategy":"ordered","weight":0.9,"members":[
				{"provider":"opencode-go","model":"flash","key_id":"a","weight":1},
				{"provider":"opencode-go","model":"flash","key_id":"b","weight":3}]}]},
		{"model":"*","strategy":"ordered","groups":[
			{"name":"any","strategy":"ordered","weight":1,"members":[
				{"provider":"openai","model":"gpt-4o","weight":1}]}]}
	]}`
	var settings Settings
	if err := json.Unmarshal([]byte(legacy), &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Providers) != 1 {
		t.Fatalf("wildcard rule must be dropped: %+v", settings.Providers)
	}
	provider := settings.Providers[0]
	if provider.Name != "team-flash" || provider.Strategy != StrategyWeighted {
		t.Fatalf("converted provider = %+v", provider)
	}
	if len(provider.Entries) != 2 || provider.Entries[0].Name != "big" || provider.Entries[1].Name != "small" {
		t.Fatalf("groups must be sorted by weight, highest first: %+v", provider.Entries)
	}
	big := provider.Entries[0]
	if big.Type != EntryTypeGroup || big.Members[0].KeyID != "b" || big.Members[1].KeyID != "a" {
		t.Fatalf("members must be sorted by weight, highest first: %+v", big)
	}
	if err := ValidateSettings(settings); err != nil {
		t.Fatalf("converted document rejected: %v", err)
	}
	if provider.Entries[0].ID == "" {
		t.Fatal("validation must fill entry IDs")
	}
}

func TestDocumentWithProvidersIgnoresLegacyRules(t *testing.T) {
	var settings Settings
	doc := `{"providers":[{"name":"team","entries":[]}],"rules":[{"model":"old","groups":[]}]}`
	if err := json.Unmarshal([]byte(doc), &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Providers) != 1 || settings.Providers[0].Name != "team" {
		t.Fatalf("providers document decoded as %+v", settings)
	}
}

func TestValidateSettings(t *testing.T) {
	group := func(members ...Member) Entry {
		return Entry{ID: "g", Type: EntryTypeGroup, Name: "g", Members: members}
	}
	model := Entry{ID: "m", Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o"}
	member := Member{Provider: "p", Model: "m", Weight: 1}
	cases := map[string]Settings{
		"empty name":             {Providers: []VirtualProvider{{Name: ""}}},
		"name with a slash":      {Providers: []VirtualProvider{{Name: "a/b"}}},
		"unknown strategy":       {Providers: []VirtualProvider{{Name: "x", Strategy: "least-used"}}},
		"duplicate names":        {Providers: []VirtualProvider{{Name: "x"}, {Name: "x"}}},
		"duplicate entry ids":    {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{model, model}}}},
		"model without target":   {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{ID: "m", Type: EntryTypeModel, Model: "gpt-4o"}}}}},
		"model with members":     {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{ID: "m", Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o", Members: []Member{member}}}}}},
		"group without name":     {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{ID: "g", Type: EntryTypeGroup, Members: []Member{member}}}}}},
		"group without members":  {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{group()}}}},
		"member without model":   {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{group(Member{Provider: "p"})}}}},
		"negative entry weight":  {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{ID: "m", Type: EntryTypeModel, Provider: "p", Model: "m", Weight: -1}}}}},
		"negative member weight": {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{group(Member{Provider: "p", Model: "m", Weight: -1})}}}},
		"unknown entry type":     {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{ID: "m", Type: "pool", Provider: "p", Model: "m"}}}}},
		"empty deployment key":   {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{ID: "m", Type: EntryTypeModel, Provider: "p", Model: "m", Deployments: map[string]string{"": "gpt"}}}}}},
		"empty deployment value": {Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{ID: "m", Type: EntryTypeModel, Provider: "p", Model: "m", Deployments: map[string]string{"fast": ""}}}}}},
	}
	for name, settings := range cases {
		if err := ValidateSettings(settings); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}

	good := testSettings()
	if err := ValidateSettings(good); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	if good.Providers[0].Strategy != StrategyOrdered {
		t.Fatal("validation should default an empty strategy to ordered")
	}
	empty := Settings{Providers: []VirtualProvider{{Name: "fresh"}}}
	if err := ValidateSettings(empty); err != nil {
		t.Fatalf("a provider without entries must be accepted: %v", err)
	}
	withoutIDs := Settings{Providers: []VirtualProvider{{Name: "x", Entries: []Entry{{Type: EntryTypeModel, Provider: "p", Model: "m"}}}}}
	if err := ValidateSettings(withoutIDs); err != nil {
		t.Fatal(err)
	}
	if id := withoutIDs.Providers[0].Entries[0].ID; len(id) != 36 {
		t.Fatalf("empty entry ID should be filled with a UUID, got %q", id)
	}
}

// TestValidatedSubscriptionFirstScenario pins the committed example config:
// one virtual provider, team-flash, whose ordered subscription group runs three
// keys across four flash models ahead of a weighted prepaid group on five
// DeepSeek models, with circuit breakers that can cool a member of the chain.
func TestValidatedSubscriptionFirstScenario(t *testing.T) {
	data, err := os.ReadFile("../../examples/virtual-providers-config.json")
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

	live := liveWithKeys(t, map[string]map[string]string{
		"opencode-go": {"sub-1": "uuid-sub-1", "sub-2": "uuid-sub-2", "sub-3": "uuid-sub-3"},
		"deepseek":    {"prepaid-1": "uuid-prepaid-1", "prepaid-2": "uuid-prepaid-2"},
	})
	plugin, err := New(settings, live, nil)
	if err != nil {
		t.Fatalf("example config rejected: %v", err)
	}
	provider := settings.Providers[0]
	if provider.Name != "team-flash" || provider.Strategy != StrategyOrdered || len(provider.Entries) != 2 ||
		provider.Entries[0].Strategy != StrategyOrdered || provider.Entries[1].Strategy != StrategyWeighted {
		t.Fatalf("unexpected strategies in example: %+v", provider)
	}
	chain := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &provider, "flash")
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

	// A weighted provider may draw the prepaid group first; the subscription
	// group then follows, and its own order is unchanged.
	provider.Strategy = StrategyWeighted
	plugin.rnd = fixedRandom(0.95)
	mixed := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &provider, "flash")
	if mixed[0].provider != "deepseek" {
		t.Fatalf("weighted provider should be able to pick the prepaid group first: %+v", mixed[0])
	}
	if mixed[10].provider != "opencode-go" {
		t.Fatalf("the subscription group should follow in a weighted provider: %+v", mixed[10])
	}
}

// TestAutoProviderGroupsModelsByStrippedName pins the auto blueprint: models
// are grouped by their name with known provider prefixes stripped, only names
// more than one provider serves are proposed, and each group becomes one
// ordered group entry whose members each answer only its stripped name.
func TestAutoProviderGroupsModelsByStrippedName(t *testing.T) {
	provider := AutoProvider("", []CatalogModel{
		{Provider: "openai", Model: "gpt-4o"},
		{Provider: "anthropic", Model: "gpt-4o"},
		{Provider: "groq", Model: "openai/gpt-4o"},
		{Provider: "openrouter", Model: "openai/gpt-4o"},
		{Provider: "openai", Model: "gpt-4o"}, // a duplicate listing is one entry
		{Provider: "openai", Model: "llama-3"},
		{Provider: "groq", Model: "llama-3"},
		{Provider: "openai", Model: "only-openai"},
		{Provider: "anthropic", Model: "only-anthropic"},
		{Provider: "", Model: "gpt-4o"},
		{Provider: "openai", Model: ""},
	})
	if provider.Name != DefaultAutoProviderName || provider.Blueprint != BlueprintAuto || provider.Strategy != StrategyRoundRobin {
		t.Fatalf("auto provider = %+v, want name %q, blueprint %q, round-robin", provider, DefaultAutoProviderName, BlueprintAuto)
	}
	want := []Entry{
		{Type: EntryTypeGroup, Name: "gpt-4o", Weight: 1, Strategy: StrategyOrdered, Members: []Member{
			{Provider: "anthropic", Model: "gpt-4o", Weight: 1, Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
			{Provider: "groq", Model: "openai/gpt-4o", Weight: 1, Deployments: map[string]string{"gpt-4o": "openai/gpt-4o"}},
			{Provider: "openai", Model: "gpt-4o", Weight: 1, Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
			{Provider: "openrouter", Model: "openai/gpt-4o", Weight: 1, Deployments: map[string]string{"gpt-4o": "openai/gpt-4o"}},
		}},
		{Type: EntryTypeGroup, Name: "llama-3", Weight: 1, Strategy: StrategyOrdered, Members: []Member{
			{Provider: "groq", Model: "llama-3", Weight: 1, Deployments: map[string]string{"llama-3": "llama-3"}},
			{Provider: "openai", Model: "llama-3", Weight: 1, Deployments: map[string]string{"llama-3": "llama-3"}},
		}},
	}
	if len(provider.Entries) != len(want) {
		t.Fatalf("auto entries = %+v, want %+v", provider.Entries, want)
	}
	for i := range want {
		got := provider.Entries[i]
		got.ID = ""
		if got.Type != want[i].Type || got.Name != want[i].Name || got.Weight != want[i].Weight || got.Strategy != want[i].Strategy || len(got.Deployments) != 0 {
			t.Fatalf("entry[%d] = %+v, want %+v", i, provider.Entries[i], want[i])
		}
		if len(got.Members) != len(want[i].Members) {
			t.Fatalf("entry[%d] members = %+v, want %+v", i, got.Members, want[i].Members)
		}
		for j, member := range got.Members {
			if member.Provider != want[i].Members[j].Provider || member.Model != want[i].Members[j].Model || member.Weight != want[i].Members[j].Weight || len(member.Deployments) != 1 {
				t.Fatalf("entry[%d] member[%d] = %+v, want %+v", i, j, member, want[i].Members[j])
			}
			for requested, upstream := range want[i].Members[j].Deployments {
				if member.Deployments[requested] != upstream {
					t.Fatalf("entry[%d] member[%d] deployments = %v, want %v", i, j, member.Deployments, want[i].Members[j].Deployments)
				}
			}
		}
	}
	settings := Settings{Providers: []VirtualProvider{provider}}
	if err := ValidateSettings(settings); err != nil {
		t.Fatalf("a proposed auto provider must validate: %v", err)
	}
	if got := ExposedModels(settings.Providers[0]); !equalStrings(got, []string{"gpt-4o", "llama-3"}) {
		t.Fatalf("exposed models = %v, want the stripped names", got)
	}
}

// TestStrippedModelNameKeepsUnknownPrefixes pins that only known provider
// prefixes strip, repeatedly, while a namespace that is not a provider stays.
func TestStrippedModelNameKeepsUnknownPrefixes(t *testing.T) {
	cases := map[string]string{
		"gpt-4o":                      "gpt-4o",
		"openai/gpt-4o":               "gpt-4o",
		"openrouter/openai/gpt-4o":    "gpt-4o",
		"meta-llama/Llama-3.1-8B":     "meta-llama/Llama-3.1-8B",
		"owner/meta-llama/Llama-3.1":  "owner/meta-llama/Llama-3.1",
		"anthropic/claude-sonnet-4-5": "claude-sonnet-4-5",
		"gpt-4o-free":                 "gpt-4o",
		"openai/gpt-4o-free":          "gpt-4o",
		"llama-3.1:free":              "llama-3.1",
		"gpt-4o-free-free":            "gpt-4o",
		"free":                        "free",
		"-free":                       "-free",
	}
	for model, want := range cases {
		if got := StrippedModelName(model); got != want {
			t.Errorf("StrippedModelName(%q) = %q, want %q", model, got, want)
		}
	}
	// A name only one segment of which is a known provider strips that one
	// segment and keeps the rest, including a further slash.
	provider := AutoProvider("ns", []CatalogModel{
		{Provider: "openai", Model: "meta-llama/Llama-3.1-8B"},
		{Provider: "groq", Model: "meta-llama/Llama-3.1-8B"},
	})
	if len(provider.Entries) != 1 || provider.Entries[0].Type != EntryTypeGroup || len(provider.Entries[0].Members) != 2 {
		t.Fatalf("a shared namespaced name must propose both providers in one group: %+v", provider.Entries)
	}
	for _, member := range provider.Entries[0].Members {
		if member.Deployments["meta-llama/Llama-3.1-8B"] != "meta-llama/Llama-3.1-8B" {
			t.Fatalf("member deployments = %v, want the full namespaced name", member.Deployments)
		}
	}
}

// TestAutoProviderGroupsFreeModelsFirst pins that free variants of a model
// join the group of their stripped name and are placed before the paid
// models of that name, while a free variant only one provider serves is not
// proposed on its own.
func TestAutoProviderGroupsFreeModelsFirst(t *testing.T) {
	provider := AutoProvider("auto", []CatalogModel{
		{Provider: "openai", Model: "gpt-4o"},
		{Provider: "anthropic", Model: "gpt-4o-free"},
		{Provider: "groq", Model: "openai/gpt-4o"},
		{Provider: "openai", Model: "solo"},
		{Provider: "openai", Model: "solo-free"},
		{Provider: "anthropic", Model: "solo-free"},
	})
	// solo-free groups solo across openai and anthropic, so the group is
	// proposed; its free members lead it. Each stripped name is one group
	// entry holding every provider that serves it.
	want := []struct {
		group   string
		members []struct{ provider, model, upstream string }
	}{
		{"gpt-4o", []struct{ provider, model, upstream string }{
			{"anthropic", "gpt-4o-free", "gpt-4o-free"},
			{"groq", "openai/gpt-4o", "openai/gpt-4o"},
			{"openai", "gpt-4o", "gpt-4o"},
		}},
		{"solo", []struct{ provider, model, upstream string }{
			{"anthropic", "solo-free", "solo-free"},
			{"openai", "solo-free", "solo-free"},
			{"openai", "solo", "solo"},
		}},
	}
	if len(provider.Entries) != len(want) {
		t.Fatalf("auto entries = %+v, want %d group entries", provider.Entries, len(want))
	}
	for i, w := range want {
		entry := provider.Entries[i]
		if entry.Type != EntryTypeGroup || entry.Name != w.group || entry.Strategy != StrategyOrdered {
			t.Fatalf("entry[%d] = %+v, want ordered group %q", i, entry, w.group)
		}
		if len(entry.Members) != len(w.members) {
			t.Fatalf("entry[%d] members = %+v, want %d members", i, entry.Members, len(w.members))
		}
		for j, m := range w.members {
			member := entry.Members[j]
			if member.Provider != m.provider || member.Model != m.model {
				t.Fatalf("entry[%d] member[%d] = %s/%s, want %s/%s (full %+v)", i, j, member.Provider, member.Model, m.provider, m.model, entry)
			}
			if member.Deployments[w.group] != m.upstream {
				t.Fatalf("entry[%d] member[%d] deployments = %v, want %s -> %s", i, j, member.Deployments, w.group, m.upstream)
			}
		}
	}

	// The free member is the first attempt for its stripped name, whatever
	// strategy the provider itself carries.
	plugin, err := New(Settings{Providers: []VirtualProvider{provider}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider(schemas.ModelProvider("auto")) })
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &provider, "gpt-4o"), []target{
		{provider: "anthropic", model: "gpt-4o-free"},
		{provider: "groq", model: "openai/gpt-4o"},
		{provider: "openai", model: "gpt-4o"},
	})
}

// TestAutoBlueprintValidation pins that only the auto blueprint (any case) is
// accepted and stored in its canonical spelling.
func TestAutoBlueprintValidation(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{Name: "team", Blueprint: "AUTO"}}}
	if err := ValidateSettings(settings); err != nil {
		t.Fatalf("blueprint AUTO rejected: %v", err)
	}
	if settings.Providers[0].Blueprint != BlueprintAuto {
		t.Fatalf("blueprint normalized to %q, want %q", settings.Providers[0].Blueprint, BlueprintAuto)
	}
	settings = Settings{Providers: []VirtualProvider{{Name: "team", Blueprint: "cheapest"}}}
	if err := ValidateSettings(settings); err == nil {
		t.Fatal("an unknown blueprint must be rejected")
	}
}

// TestAutoBlueprintGroupsFlatEntries pins that validation folds the flat
// per-provider model entries an earlier auto proposal stored into one group
// entry per requested name, keeping member order, weights, keys and
// deployments, while a non-auto provider and a lone model entry keep their
// shape.
func TestAutoBlueprintGroupsFlatEntries(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{
		{Name: "auto", Blueprint: BlueprintAuto, Strategy: StrategyOrdered, Entries: []Entry{
			{ID: "free", Type: EntryTypeModel, Weight: 2, Provider: "anthropic", Model: "gpt-4o-free", Deployments: map[string]string{"gpt-4o": "gpt-4o-free"}},
			{ID: "paid", Type: EntryTypeModel, Weight: 1, Provider: "openai", Model: "gpt-4o", KeyName: "main", Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
			{ID: "solo", Type: EntryTypeModel, Weight: 1, Provider: "openai", Model: "solo", Deployments: map[string]string{"solo": "solo"}},
			{ID: "plain", Type: EntryTypeModel, Weight: 1, Provider: "openai", Model: "plain"},
		}},
		{Name: "manual", Strategy: StrategyOrdered, Entries: []Entry{
			{ID: "m1", Type: EntryTypeModel, Weight: 1, Provider: "openai", Model: "gpt-4o", Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
			{ID: "m2", Type: EntryTypeModel, Weight: 1, Provider: "anthropic", Model: "gpt-4o", Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
		}},
	}}
	if err := ValidateSettings(settings); err != nil {
		t.Fatal(err)
	}
	auto := settings.Providers[0]
	if len(auto.Entries) != 3 {
		t.Fatalf("auto entries = %+v, want one group plus the lone and plain entries", auto.Entries)
	}
	group := auto.Entries[0]
	if group.Type != EntryTypeGroup || group.Name != "gpt-4o" || group.Strategy != StrategyOrdered || group.ID != "free" {
		t.Fatalf("grouped entry = %+v, want ordered group gpt-4o keeping the first entry id", group)
	}
	if len(group.Members) != 2 || group.Members[0].Provider != "anthropic" || group.Members[0].Model != "gpt-4o-free" || group.Members[0].Weight != 2 || group.Members[0].Deployments["gpt-4o"] != "gpt-4o-free" {
		t.Fatalf("group members = %+v, want the free entry first with its weight and deployment", group.Members)
	}
	if group.Members[1].Provider != "openai" || group.Members[1].KeyName != "main" || group.Members[1].Deployments["gpt-4o"] != "gpt-4o" {
		t.Fatalf("group members = %+v, want the paid entry with its key name", group.Members)
	}
	if auto.Entries[1].Type != EntryTypeModel || auto.Entries[1].ID != "solo" || auto.Entries[2].ID != "plain" {
		t.Fatalf("lone entries = %+v, want them kept as model entries", auto.Entries[1:])
	}
	// Regrouping is stable: validating the grouped shape changes nothing.
	before := auto.Entries[0].ID
	if err := ValidateSettings(settings); err != nil {
		t.Fatal(err)
	}
	if settings.Providers[0].Entries[0].ID != before || len(settings.Providers[0].Entries) != 3 {
		t.Fatalf("second validation regrouped again: %+v", settings.Providers[0].Entries)
	}
	if settings.Providers[1].Entries[0].Type != EntryTypeModel {
		t.Fatalf("a manual provider's entries must not be regrouped: %+v", settings.Providers[1].Entries)
	}

	// The regrouped provider routes the shared name free-first; the entry
	// without deployments follows as the catch-all it always was.
	plugin, err := New(settings, liveWithKeys(t, map[string]map[string]string{"openai": {"main": "k-main"}}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider(schemas.ModelProvider("auto")) })
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "gpt-4o"), []target{
		{provider: "anthropic", model: "gpt-4o-free"},
		{provider: "openai", model: "gpt-4o", keyID: "k-main"},
		{provider: "openai", model: "plain"},
	})
}

// TestGroupMemberDeploymentsRestrictAndRemap pins that a group member's own
// deployments restrict it to the requested models it names and remap the
// upstream model per member, ahead of the entry's deployments.
func TestGroupMemberDeploymentsRestrictAndRemap(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "member-deploy", Strategy: StrategyOrdered,
		Entries: []Entry{{
			ID: "group", Type: EntryTypeGroup, Name: "gpt-4o", Strategy: StrategyOrdered,
			Members: []Member{
				{Provider: "anthropic", Model: "gpt-4o-free", Weight: 1, Deployments: map[string]string{"gpt-4o": "gpt-4o-free"}},
				{Provider: "openai", Model: "gpt-4o", Weight: 1, Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
				{Provider: "openai", Model: "other", Weight: 1, Deployments: map[string]string{"other": "other-upstream"}},
			},
		}},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider(schemas.ModelProvider("member-deploy")) })
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "gpt-4o"), []target{
		{provider: "anthropic", model: "gpt-4o-free"},
		{provider: "openai", model: "gpt-4o"},
	})
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "other"), []target{
		{provider: "openai", model: "other-upstream"},
	})
	if got := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "unlisted"); len(got) != 0 {
		t.Fatalf("members naming only other models must not serve: %+v", got)
	}

	bad := Settings{Providers: []VirtualProvider{{
		Name: "bad-member", Strategy: StrategyOrdered,
		Entries: []Entry{{
			Type: EntryTypeGroup, Name: "g", Strategy: StrategyOrdered,
			Members: []Member{{Provider: "openai", Model: "gpt-4o", Deployments: map[string]string{"": "gpt-4o"}}},
		}},
	}}}
	if err := ValidateSettings(bad); err == nil {
		t.Fatal("an empty member deployment key must be rejected")
	}
}

// TestAutoProviderGroupServesSharedModels pins that a proposed auto
// provider serves a shared stripped name from its one group entry, in member
// order, and leaves models no entry serves untouched.
func TestAutoProviderGroupServesSharedModels(t *testing.T) {
	const name = "auto-rr-team"
	proposed := AutoProvider(name, []CatalogModel{
		{Provider: "openai", Model: "gpt-4o"},
		{Provider: "anthropic", Model: "gpt-4o"},
		{Provider: "openai", Model: "only-openai"},
	})
	plugin, err := New(Settings{Providers: []VirtualProvider{proposed}}, liveWithKeys(t, map[string]map[string]string{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider(schemas.ModelProvider(name)) })

	for range 2 {
		ctx, req := virtualRequest(t, schemas.ModelProvider(name), "gpt-4o")
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			t.Fatal(err)
		}
		// The group's members serve in their listed order on every request:
		// the first provider is primary, the other is its only fallback.
		assertChain(t, chainOf(ctx, req), []target{
			{provider: "anthropic", model: "gpt-4o"},
			{provider: "openai", model: "gpt-4o"},
		})
	}

	ctx, req := virtualRequest(t, schemas.ModelProvider(name), "only-openai")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := chainOf(ctx, req); len(got) != 1 || got[0] != (target{provider: schemas.ModelProvider(name), model: "only-openai"}) {
		t.Fatalf("a name no shared entry serves must be untouched: %+v", got)
	}
}

// TestDisabledEntriesAreSkippedAndNotExposed pins that a disabled entry —
// model or group — never enters the chain and its models stop being exposed,
// while an enabled entry after it still serves.
func TestDisabledEntriesAreSkippedAndNotExposed(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "disabled-team", Strategy: StrategyOrdered,
		Entries: []Entry{
			{ID: "off-model", Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o", Enabled: boolPtr(false)},
			{ID: "on-model", Type: EntryTypeModel, Provider: "anthropic", Model: "claude", Enabled: boolPtr(true)},
			{ID: "off-group", Type: EntryTypeGroup, Name: "grp", Strategy: StrategyOrdered, Enabled: boolPtr(false),
				Members: []Member{{Provider: "groq", Model: "llama", Weight: 1}}},
			{ID: "unset", Type: EntryTypeModel, Provider: "deepseek", Model: "chat"},
		},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider("disabled-team") })

	// A disabled entry serves no requested name, not even its own model.
	if got := plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "gpt-4o"); len(got) != 0 {
		// The enabled entries have no deployments, so they serve any name; only the disabled ones are out.
		for _, target := range got {
			if target.provider == "openai" || target.provider == "groq" {
				t.Fatalf("disabled entry served %s/%s in %+v", target.provider, target.model, got)
			}
		}
	}
	assertChain(t, plugin.plan(schemas.NewBifrostContext(t.Context(), time.Time{}), &settings.Providers[0], "anything"), []target{
		{provider: "anthropic", model: "claude"},
		{provider: "deepseek", model: "chat"},
	})

	if got := ExposedModels(settings.Providers[0]); !equalStrings(got, []string{"chat", "claude"}) {
		t.Fatalf("exposed models = %v, want only the enabled entries' models", got)
	}
}

// TestAllEntriesDisabledLeavesTheRequestUntouched pins that a virtual provider
// whose entries are all disabled does not rotate a request, unlike the
// all-limited case which keeps its chain.
func TestAllEntriesDisabledLeavesTheRequestUntouched(t *testing.T) {
	settings := Settings{Providers: []VirtualProvider{{
		Name: "all-off-team", Strategy: StrategyOrdered,
		Entries: []Entry{
			{ID: "a", Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o", Enabled: boolPtr(false)},
		},
	}}}
	plugin, err := New(settings, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { schemas.UnregisterKnownProvider("all-off-team") })

	ctx, req := virtualRequest(t, "all-off-team", "gpt-4o")
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), []target{{provider: "all-off-team", model: "gpt-4o"}})
	if rotating, _ := ctx.Value(schemas.BifrostContextKeyRoutingTargetRotation).(bool); rotating {
		t.Fatal("an all-disabled provider must not mark the request as rotating")
	}
}

// TestDisabledEntryStaysOutWhenEveryEnabledTargetIsLimited pins that the
// all-limited fallback keeps the enabled chain (so its limits are enforced by
// their owners) without resurrecting a disabled entry.
func TestDisabledEntryStaysOutWhenEveryEnabledTargetIsLimited(t *testing.T) {
	gate := fakeGate{"on/m": LimitCooldown}
	plugin := limitPluginWithName(t, "off-limited-team", StrategyOrdered, gate,
		Entry{ID: "off", Type: EntryTypeModel, Provider: "off", Model: "m", Weight: 1, Enabled: boolPtr(false)},
		modelEntry("on", "on", 1))
	ctx, _ := virtualRequest(t, "off-limited-team", "m")
	assertChain(t, plugin.plan(ctx, plugin.compiled.Load().providers["off-limited-team"], "m"), []target{
		{provider: "on", model: "m"},
	})
}

// TestEntryEnabledJSONRoundTrip pins that a disabled entry serializes its
// false flag (a plain bool would be dropped as the zero value) and an unset
// one stays out of the document.
func TestEntryEnabledJSONRoundTrip(t *testing.T) {
	off, err := json.Marshal(Entry{ID: "a", Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o", Enabled: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(off), `"enabled":false`) {
		t.Fatalf("disabled entry marshaled as %s, want enabled:false", off)
	}
	var decoded Entry
	if err := json.Unmarshal(off, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.IsEnabled() {
		t.Fatal("a decoded disabled entry must report disabled")
	}

	unset, err := json.Marshal(Entry{ID: "a", Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unset), "enabled") {
		t.Fatalf("unset entry marshaled as %s, want no enabled field", unset)
	}
	var legacy Entry
	if err := json.Unmarshal([]byte(`{"id":"a","type":"model","provider":"openai","model":"gpt-4o"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if !legacy.IsEnabled() {
		t.Fatal("an entry written before enabled existed must stay enabled")
	}
}

// TestRefreshAutoProviderMergesCatalogProposal pins the auto refresh merge: a
// surviving group keeps its id, enabled flag, weight, strategy and its
// members' edits while gaining catalog members it lacks and dropping members
// and groups the catalog no longer serves under a shared name; a manually
// added model entry and the provider's own order and strategy survive, and a
// newly shared name arrives as a new group at the end.
func TestRefreshAutoProviderMergesCatalogProposal(t *testing.T) {
	disabled := false
	existing := VirtualProvider{
		Name: "auto", Blueprint: BlueprintAuto, Strategy: StrategyOrdered,
		Entries: []Entry{
			{
				ID: "g1", Type: EntryTypeGroup, Name: "gpt-4o", Weight: 3, Strategy: StrategyWeighted, Enabled: &disabled,
				Members: []Member{
					{Provider: "openai", Model: "gpt-4o", KeyName: "main", Weight: 5, Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
					{Provider: "stale", Model: "gpt-4o-old", Weight: 1, Deployments: map[string]string{"gpt-4o": "gpt-4o-old"}},
				},
			},
			{
				ID: "g2", Type: EntryTypeGroup, Name: "gone", Weight: 1, Strategy: StrategyOrdered,
				Members: []Member{
					{Provider: "openai", Model: "gone", Weight: 1, Deployments: map[string]string{"gone": "gone"}},
					{Provider: "anthropic", Model: "gone", Weight: 1, Deployments: map[string]string{"gone": "gone"}},
				},
			},
			{ID: "manual", Type: EntryTypeModel, Provider: "openai", Model: "solo-manual", Weight: 1},
		},
	}
	refreshed := RefreshAutoProvider(existing, []CatalogModel{
		{Provider: "openai", Model: "gpt-4o"},
		{Provider: "anthropic", Model: "gpt-4o"},
		{Provider: "groq", Model: "gpt-4o"},
		{Provider: "openai", Model: "llama-3"},
		{Provider: "groq", Model: "llama-3"},
		{Provider: "anthropic", Model: "gone"},
	})

	if refreshed.Strategy != StrategyOrdered || refreshed.Blueprint != BlueprintAuto || refreshed.Name != "auto" {
		t.Fatalf("refreshed provider = %+v, want the existing strategy and blueprint kept", refreshed)
	}
	if len(refreshed.Entries) != 3 {
		t.Fatalf("refreshed entries = %+v, want merged gpt-4o, the manual model entry and new llama-3", refreshed.Entries)
	}

	group := refreshed.Entries[0]
	if group.ID != "g1" || group.Name != "gpt-4o" || group.Weight != 3 || group.Strategy != StrategyWeighted || group.IsEnabled() {
		t.Fatalf("merged group = %+v, want the existing id, weight, strategy and disabled state", group)
	}
	if len(group.Members) != 3 {
		t.Fatalf("merged members = %+v, want anthropic, groq and openai, with the stale member dropped", group.Members)
	}
	byProvider := map[string]Member{}
	for _, member := range group.Members {
		byProvider[member.Provider] = member
	}
	if member := byProvider["openai"]; member.Weight != 5 || member.KeyName != "main" {
		t.Fatalf("surviving member = %+v, want its edited weight and key pin kept", member)
	}
	if _, stale := byProvider["stale"]; stale {
		t.Fatalf("stale member survived the refresh: %+v", group.Members)
	}
	if _, added := byProvider["groq"]; !added {
		t.Fatalf("new catalog member missing after refresh: %+v", group.Members)
	}

	if manual := refreshed.Entries[1]; manual.ID != "manual" || manual.Type != EntryTypeModel {
		t.Fatalf("manual entry = %+v, want it kept in place", manual)
	}
	latest := refreshed.Entries[2]
	if latest.Type != EntryTypeGroup || latest.Name != "llama-3" || len(latest.Members) != 2 || !latest.IsEnabled() {
		t.Fatalf("new group = %+v, want a newly shared llama-3 group appended enabled", latest)
	}
}

func BenchmarkAutoProvider(b *testing.B) {
	var models []CatalogModel
	for p := range 20 {
		for m := range 50 {
			models = append(models, CatalogModel{Provider: "provider-" + string(rune('a'+p)), Model: "model-" + string(rune('a'+m%26)) + string(rune('0'+m/26))})
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = AutoProvider("auto", models)
	}
}

func BenchmarkVirtualProviderUnmatched(b *testing.B) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRequestedProvider, schemas.ModelProvider("openai"))
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "gpt-4o")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "openai", Model: "gpt-4o"}}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkVirtualProviderOrderedPlan(b *testing.B) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRequestedProvider, schemas.ModelProvider("team-chat"))
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "gpt-4o")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "team-chat", Model: "gpt-4o"}}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

// TestRequestAddressedToVirtualProviderMatchesItsCurrentFields pins that a
// request whose current provider field names a virtual provider is matched with
// its current model, even when the context still holds a different requested
// provider and model.
func TestRequestAddressedToVirtualProviderMatchesItsCurrentFields(t *testing.T) {
	plugin, err := New(testSettings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	ctx.SetValue(schemas.BifrostContextKeyRequestedProvider, schemas.ModelProvider("openai"))
	ctx.SetValue(schemas.BifrostContextKeyRequestedModel, "gpt-4o")
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{Provider: "team-chat", Model: "flash"}}
	if err := plugin.PreRequestHook(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertChain(t, chainOf(ctx, req), teamChatChain())
}

// fakeCatalogSink records the catalog calls a reload makes.
type fakeCatalogSink struct {
	models  map[schemas.ModelProvider][]string
	removed []schemas.ModelProvider
}

func (f *fakeCatalogSink) SetVirtualProviderModels(provider schemas.ModelProvider, models []string) {
	if f.models == nil {
		f.models = map[schemas.ModelProvider][]string{}
	}
	f.models[provider] = models
}

func (f *fakeCatalogSink) RemoveVirtualProvider(provider schemas.ModelProvider) {
	f.removed = append(f.removed, provider)
}

// TestReloadPublishesVirtualProviderModels pins that every reload publishes each
// virtual provider's exposed models to the catalog sink, and removes the ones
// the new settings drop.
func TestReloadPublishesVirtualProviderModels(t *testing.T) {
	sink := &fakeCatalogSink{}
	plugin, err := New(testSettings(), nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sink.models["team-chat"], []string{"deepseek-chat", "flash"}; !equalStrings(got, want) {
		t.Fatalf("published models = %v, want %v", got, want)
	}

	second := Settings{Providers: []VirtualProvider{{
		Name: "other",
		Entries: []Entry{{ID: "e1", Type: EntryTypeModel, Weight: 1, Provider: "openai", Model: "gpt-4o",
			Deployments: map[string]string{"fast": "gpt-4o-mini"}}},
	}}}
	if err := plugin.Reload(second); err != nil {
		t.Fatal(err)
	}
	if got, want := sink.models["other"], []string{"fast"}; !equalStrings(got, want) {
		t.Fatalf("published models for other = %v, want %v", got, want)
	}
	if len(sink.removed) != 1 || sink.removed[0] != "team-chat" {
		t.Fatalf("removed = %v, want [team-chat]", sink.removed)
	}
}

// TestExposedModels pins the model names a virtual provider answers to.
func TestExposedModels(t *testing.T) {
	cases := []struct {
		name string
		vp   VirtualProvider
		want []string
	}{
		{
			name: "model entry exposes its configured model",
			vp: VirtualProvider{Name: "team", Entries: []Entry{
				{Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o"},
			}},
			want: []string{"gpt-4o"},
		},
		{
			name: "deployments replace the configured model",
			vp: VirtualProvider{Name: "team", Entries: []Entry{
				{Type: EntryTypeModel, Provider: "openai", Model: "gpt-4o",
					Deployments: map[string]string{"fast": "gpt-4o-mini", "smart": "gpt-4o"}},
			}},
			want: []string{"fast", "smart"},
		},
		{
			name: "group exposes each member model, deduplicated and sorted",
			vp: VirtualProvider{Name: "team", Entries: []Entry{
				{Type: EntryTypeGroup, Name: "g", Members: []Member{
					{Provider: "a", Model: "zeta"},
					{Provider: "b", Model: "alpha"},
					{Provider: "c", Model: "alpha"},
				}},
			}},
			want: []string{"alpha", "zeta"},
		},
		{
			name: "group deployments expose their keys instead of member models",
			vp: VirtualProvider{Name: "team", Entries: []Entry{
				{Type: EntryTypeGroup, Name: "g", Deployments: map[string]string{"fast": "x"},
					Members: []Member{{Provider: "a", Model: "zeta"}}},
			}},
			want: []string{"fast"},
		},
		{
			name: "group member deployments expose their keys instead of member models",
			vp: VirtualProvider{Name: "team", Entries: []Entry{
				{Type: EntryTypeGroup, Name: "gpt-4o", Strategy: StrategyOrdered, Members: []Member{
					{Provider: "anthropic", Model: "gpt-4o-free", Deployments: map[string]string{"gpt-4o": "gpt-4o-free"}},
					{Provider: "openai", Model: "gpt-4o", Deployments: map[string]string{"gpt-4o": "gpt-4o"}},
					{Provider: "openai", Model: "plain"},
				}},
			}},
			want: []string{"gpt-4o", "plain"},
		},
		{
			name: "no entries expose nothing",
			vp:   VirtualProvider{Name: "team"},
			want: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExposedModels(tc.vp); !equalStrings(got, tc.want) {
				t.Fatalf("ExposedModels() = %v, want %v", got, tc.want)
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// BenchmarkVirtualProviderPlanKeyNames pins the key-name resolution cost when
// many members pin keys of one provider by name.
func BenchmarkVirtualProviderPlanKeyNames(b *testing.B) {
	keys := map[string]string{}
	for i := range 8 {
		keys["sub-"+string(rune('1'+i))] = "uuid-sub"
	}
	live := liveWithKeys(b, map[string]map[string]string{"opencode-go": keys})
	members := make([]Member, 0, 24)
	for i := range 24 {
		members = append(members, Member{
			Provider: "opencode-go", Model: "flash",
			KeyName: "sub-" + string(rune('1'+i%8)), Weight: 1,
		})
	}
	settings := Settings{Providers: []VirtualProvider{{
		Name: "named-team", Strategy: StrategyOrdered,
		Entries: []Entry{{
			ID: "group", Type: EntryTypeGroup, Name: "opencode", Strategy: StrategyOrdered, Members: members,
		}},
	}}}
	p, err := New(settings, live, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { schemas.UnregisterKnownProvider("named-team") })
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{}}
	b.ReportAllocs()
	for b.Loop() {
		req.ChatRequest.Provider, req.ChatRequest.Model, req.ChatRequest.Fallbacks = "named-team", "flash", nil
		if err := p.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
		ctx.ClearValue(schemas.BifrostContextKeyRoutingEngineLogs)
	}
}

func BenchmarkVirtualProviderPlan(b *testing.B) {
	p, err := New(testSettings(), nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { schemas.UnregisterKnownProvider("team-chat") })
	ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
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

// benchmarkStatefulPlan measures the full request-path cost of the stateful
// strategies, including the live-store cursor read and compare-and-swap.
func benchmarkStatefulPlan(b *testing.B, strategy string) {
	name := "bench-" + strings.ReplaceAll(strategy, "-", "")
	plugin := statefulPlugin(b, name, strategy,
		modelEntry("a", "a", 1), modelEntry("b", "b", 3), modelEntry("c", "c", 2))
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{}}
	b.ReportAllocs()
	for b.Loop() {
		req.ChatRequest.Provider, req.ChatRequest.Model, req.ChatRequest.Fallbacks = schemas.ModelProvider(name), "m", nil
		if err := plugin.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
		ctx.ClearValue(schemas.BifrostContextKeyRoutingEngineLogs)
	}
}

func BenchmarkVirtualProviderRoundRobinPlan(b *testing.B) {
	benchmarkStatefulPlan(b, StrategyRoundRobin)
}

func BenchmarkVirtualProviderWeightedRoundRobinPlan(b *testing.B) {
	benchmarkStatefulPlan(b, StrategyWeightedRoundRobin)
}
