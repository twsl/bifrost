package boot

import (
	"context"
	"errors"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	circuitbreaker "github.com/twsl/bifrost/twsl/plugins/circuitbreaker"
	cliproxyapi "github.com/twsl/bifrost/twsl/plugins/cliproxyapi"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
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
		"rules": []any{map[string]any{
			"model": "team-flash", "strategy": "ordered",
			"groups": []any{
				map[string]any{
					"name": "opencode", "strategy": "ordered", "weight": 0.9,
					"members": []any{map[string]any{
						"provider": "opencode-go", "model": "flash", "key_id": "sub-1", "weight": 1,
					}},
				},
				map[string]any{
					"name": "deepseek", "strategy": "weighted", "weight": 0.1,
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

func TestRotationFactoryRejectsInvalidPluginConfig(t *testing.T) {
	cfg := configWithPlugin(t, rotation.PluginName, true, map[string]any{
		"rules": []any{map[string]any{"model": "bad", "strategy": "random", "groups": []any{}}},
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
