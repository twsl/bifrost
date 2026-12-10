package boot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	circuitbreaker "github.com/twsl/bifrost/twsl/plugins/circuitbreaker"
	cliproxyapi "github.com/twsl/bifrost/twsl/plugins/cliproxyapi"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	twsltypes "github.com/twsl/bifrost/twsl/types"
)

func configWithPlugin(t *testing.T, name string, enabled bool, pluginConfig any) *lib.Config {
	t.Helper()
	return &lib.Config{
		LiveStore: livestoretest.New(t),
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    name,
			Enabled: enabled,
			Config:  pluginConfig,
		}},
	}
}

type testPlugin struct{ name string }

func (p *testPlugin) GetName() string { return p.name }
func (p *testPlugin) Cleanup() error  { return nil }

func TestAfterPluginsInstallsAndOrders(t *testing.T) {
	s := &bifrostServer.BifrostHTTPServer{Config: &lib.Config{LiveStore: livestoretest.New(t)}}
	e := &Edition{}
	e.register("edition-late", func(context.Context, *lib.Config) (schemas.BasePlugin, error) {
		return &testPlugin{name: "edition-late"}, nil
	}, schemas.PluginPlacementPostBuiltin, 20)
	e.register("edition-early", func(context.Context, *lib.Config) (schemas.BasePlugin, error) {
		return &testPlugin{name: "edition-early"}, nil
	}, schemas.PluginPlacementPreBuiltin, 10)

	if err := e.AfterPlugins(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	plugins := s.Config.BasePlugins.Load()
	if plugins == nil || len(*plugins) != 2 {
		t.Fatalf("plugins = %v, want 2", plugins)
	}
	if got := (*plugins)[0].GetName(); got != "edition-early" {
		t.Fatalf("first plugin = %s, want edition-early (pre_builtin sorts first)", got)
	}
	if got := (*plugins)[1].GetName(); got != "edition-late" {
		t.Fatalf("second plugin = %s, want edition-late", got)
	}
}

func TestAfterPluginsWithoutPluginsIsNoop(t *testing.T) {
	s := &bifrostServer.BifrostHTTPServer{Config: &lib.Config{}}
	if err := (&Edition{}).AfterPlugins(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if plugins := s.Config.BasePlugins.Load(); plugins != nil {
		t.Fatalf("plugins = %v, want nil", plugins)
	}
}

func TestNewRegistersEditionPlugins(t *testing.T) {
	e := New()
	if len(e.plugins) != 4 {
		t.Fatalf("plugins = %+v, want rotation groups, the cliproxyapi adapter, circuit breaker, and usage budget", e.plugins)
	}
	if e.plugins[0].name != rotation.PluginName {
		t.Fatalf("first plugin = %s, want %s", e.plugins[0].name, rotation.PluginName)
	}
	if e.plugins[1].name != cliproxyapi.PluginName {
		t.Fatalf("second plugin = %s, want %s", e.plugins[1].name, cliproxyapi.PluginName)
	}
	if e.plugins[2].name != circuitbreaker.PluginName {
		t.Fatalf("third plugin = %s, want %s", e.plugins[2].name, circuitbreaker.PluginName)
	}
	if e.plugins[3].name != usagebudget.PluginName {
		t.Fatalf("fourth plugin = %s, want %s", e.plugins[3].name, usagebudget.PluginName)
	}
}

func TestAfterPluginsPropagatesFactoryError(t *testing.T) {
	s := &bifrostServer.BifrostHTTPServer{Config: &lib.Config{}}
	e := &Edition{}
	e.register("broken", func(context.Context, *lib.Config) (schemas.BasePlugin, error) {
		return nil, errors.New("boom")
	}, schemas.PluginPlacementPostBuiltin, 1)
	if err := e.AfterPlugins(context.Background(), s); err == nil {
		t.Fatal("expected the factory error")
	}
}

func TestCircuitBreakerFactoryDecodesPluginConfig(t *testing.T) {
	seed := twsltypes.CircuitBreakerConfig{Policies: []twsltypes.CircuitBreakerPolicy{{
		Name:             "spillover",
		PrimaryProvider:  "azure",
		PrimaryModel:     "gpt-4o-ptu",
		FallbackProvider: "azure",
		FallbackModel:    "gpt-4o-paygo",
		Condition: twsltypes.CircuitBreakerCondition{
			Operator: "OR",
			Signals: []twsltypes.CircuitBreakerSignal{{
				Source: "response_header", HeaderName: "X-Spill", HeaderValue: "true",
			}},
		},
	}}}
	cfg := configWithPlugin(t, circuitbreaker.PluginName, true, &seed)
	plugin, err := newCircuitBreaker(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin.GetName() != circuitbreaker.PluginName {
		t.Fatalf("plugin = %s, want %s", plugin.GetName(), circuitbreaker.PluginName)
	}
}

func TestCircuitBreakerFactoryDecodesPluginConfigFromJSONShape(t *testing.T) {
	cfg := configWithPlugin(t, circuitbreaker.PluginName, true, map[string]any{
		"policies": []any{map[string]any{
			"name": "spillover", "enabled": true,
			"primary_provider": "azure", "primary_model": "gpt-4o-ptu",
			"fallback_provider": "azure", "fallback_model": "gpt-4o-paygo",
			"condition": map[string]any{
				"operator": "OR",
				"signals": []any{map[string]any{
					"source": "response_header", "header_name": "X-Spill", "header_value": "true",
				}},
			},
		}},
	})
	plugin, err := newCircuitBreaker(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin == nil || plugin.GetName() != circuitbreaker.PluginName {
		t.Fatalf("plugin = %v, want %s", plugin, circuitbreaker.PluginName)
	}
}

func TestCircuitBreakerFactoryRejectsInvalidPluginConfig(t *testing.T) {
	invalid := twsltypes.CircuitBreakerConfig{
		Policies: []twsltypes.CircuitBreakerPolicy{{
			Name: "broken", PrimaryProvider: "azure", PrimaryModel: "a", FallbackProvider: "azure", FallbackModel: "b",
			Condition: twsltypes.CircuitBreakerCondition{
				Operator: "OR",
				Signals: []twsltypes.CircuitBreakerSignal{{
					Source: "response_header", HeaderName: "X", HeaderValue: "1", HeaderContains: "1",
				}},
			},
		}},
	}
	cfg := configWithPlugin(t, circuitbreaker.PluginName, true, &invalid)
	if _, err := newCircuitBreaker(context.Background(), cfg); err == nil {
		t.Fatal("expected the invalid config.json policy to be rejected")
	}
}

func TestRotationFactoryDecodesPluginConfigFromJSONShape(t *testing.T) {
	cfg := configWithPlugin(t, rotation.PluginName, true, map[string]any{
		"providers": []any{map[string]any{
			"name": "team-flash", "strategy": "ordered",
			"entries": []any{
				map[string]any{
					"id": "e1", "type": "group", "name": "opencode", "strategy": "ordered", "weight": 0.9,
					"members": []any{map[string]any{
						"provider": "opencode-go", "model": "flash", "key_id": "sub-1", "weight": 1,
					}},
				},
				map[string]any{
					"id": "e2", "type": "group", "name": "deepseek", "strategy": "weighted", "weight": 0.1,
					"members": []any{map[string]any{
						"provider": "deepseek", "model": "deepseek-chat", "key_id": "prepaid-1", "weight": 1,
					}},
				},
			},
		}},
	})
	plugin, err := newRotationGroups(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin == nil || plugin.GetName() != rotation.PluginName {
		t.Fatalf("plugin = %v, want %s", plugin, rotation.PluginName)
	}
}

func TestRotationFactoryConvertsLegacyRulesConfig(t *testing.T) {
	cfg := configWithPlugin(t, rotation.PluginName, true, map[string]any{
		"rules": []any{map[string]any{
			"model": "team-flash", "strategy": "ordered",
			"groups": []any{map[string]any{
				"name": "opencode", "strategy": "ordered", "weight": 0.9,
				"members": []any{map[string]any{
					"provider": "opencode-go", "model": "flash", "key_id": "sub-1", "weight": 1,
				}},
			}},
		}},
	})
	plugin, err := newRotationGroups(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin == nil {
		t.Fatal("a legacy rules config must still load")
	}
}

func TestRotationFactoryRejectsInvalidPluginConfig(t *testing.T) {
	cfg := configWithPlugin(t, rotation.PluginName, true, map[string]any{
		"providers": []any{map[string]any{"name": "bad", "strategy": "random"}},
	})
	if _, err := newRotationGroups(context.Background(), cfg); err == nil {
		t.Fatal("expected the invalid strategy to fail startup")
	}
}

func TestRotationFactorySkipsDisabledAndMissingEntries(t *testing.T) {
	disabled := configWithPlugin(t, rotation.PluginName, false, nil)
	if plugin, err := newRotationGroups(context.Background(), disabled); err != nil || plugin != nil {
		t.Fatalf("disabled plugin = %v, %v; want nil, nil", plugin, err)
	}
	if plugin, err := newRotationGroups(context.Background(), &lib.Config{}); err != nil || plugin != nil {
		t.Fatalf("missing entry = %v, %v; want nil, nil", plugin, err)
	}
}

func TestCircuitBreakerFactorySkipsDisabledPlugin(t *testing.T) {
	cfg := configWithPlugin(t, circuitbreaker.PluginName, false, nil)
	plugin, err := newCircuitBreaker(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin != nil {
		t.Fatalf("plugin = %v, want nil for a disabled config entry", plugin)
	}
}

func TestCircuitBreakerFactoryWithoutConfigEntry(t *testing.T) {
	cfg := &lib.Config{LiveStore: livestoretest.New(t)}
	plugin, err := newCircuitBreaker(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin == nil || plugin.GetName() != circuitbreaker.PluginName {
		t.Fatalf("plugin = %v, want the circuit breaker with default policies", plugin)
	}
}

type limitingStore struct{ governance.GovernanceStore }

func (limitingStore) CheckProviderCandidateExclusion(_ *schemas.BifrostContext, _ schemas.Access, candidate schemas.ProviderCandidate, _ string) (governance.Decision, error) {
	if candidate.Provider == "spent" {
		return governance.DecisionBudgetExceeded, nil
	}
	return governance.DecisionAllow, nil
}

type limitingGovernance struct {
	governance.BaseGovernancePlugin
}

func (limitingGovernance) GetName() string { return governance.PluginName }
func (limitingGovernance) GetGovernanceStore() governance.GovernanceStore {
	return limitingStore{}
}

func TestRotationGatesFollowGovernanceLimits(t *testing.T) {
	cfg := &lib.Config{LiveStore: livestoretest.New(t)}
	ctx := schemas.NewBifrostContext(t.Context(), time.Time{})
	reason := func(provider schemas.ModelProvider) rotation.LimitReason {
		for _, gate := range rotationGates(cfg) {
			if got := gate.Limited(ctx, provider, "m", ""); got != "" {
				return got
			}
		}
		return ""
	}
	if got := reason("spent"); got != "" {
		t.Fatalf("no plugin loaded: reason = %q", got)
	}
	if err := cfg.ReloadPlugin(limitingGovernance{}); err != nil {
		t.Fatal(err)
	}
	if got := reason("spent"); got != rotation.LimitGovernance {
		t.Fatalf("spent provider: reason = %q", got)
	}
	if got := reason("open"); got != "" {
		t.Fatalf("open provider: reason = %q", got)
	}
}

func BenchmarkVirtualProviderPlanWithEditionGates(b *testing.B) {
	// Without a config store, rotation loads only for a config.json entry.
	cfg := &lib.Config{LiveStore: livestoretest.New(b), PluginConfigs: []*schemas.PluginConfig{{Name: rotation.PluginName, Enabled: true}}}
	e := New()
	if err := e.AfterPlugins(b.Context(), &bifrostServer.BifrostHTTPServer{Config: cfg}); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = e.usageBudget.Cleanup(); schemas.UnregisterKnownProvider("bench-team") })
	if err := e.rotation.Reload(rotation.Settings{Providers: []rotation.VirtualProvider{{
		Name: "bench-team", Strategy: rotation.StrategyWeighted,
		Entries: []rotation.Entry{
			{ID: "a", Type: rotation.EntryTypeModel, Provider: "openai", Model: "m", KeyID: "k1", Weight: 2},
			{ID: "b", Type: rotation.EntryTypeModel, Provider: "deepseek", Model: "m", KeyID: "k2", Weight: 1},
		},
	}}}); err != nil {
		b.Fatal(err)
	}
	ctx := schemas.NewBifrostContext(b.Context(), time.Time{})
	req := &schemas.BifrostRequest{ChatRequest: &schemas.BifrostChatRequest{}}
	b.ReportAllocs()
	for b.Loop() {
		req.ChatRequest.Provider, req.ChatRequest.Model, req.ChatRequest.Fallbacks = "bench-team", "m", nil
		if err := e.rotation.PreRequestHook(ctx, req); err != nil {
			b.Fatal(err)
		}
		ctx.ClearValue(schemas.BifrostContextKeyRoutingEngineLogs)
	}
}
