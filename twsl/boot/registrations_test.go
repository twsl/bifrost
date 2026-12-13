package boot

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fasthttp/router"
	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/providers/opencode"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/maximhq/bifrost/framework/modelcatalog"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	modelsdevpricing "github.com/twsl/bifrost/twsl-plugins/modelsdevpricing"
	opencodesession "github.com/twsl/bifrost/twsl-plugins/opencodesession"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/pluginlogs"
	authproviders "github.com/twsl/bifrost/twsl/plugins/authproviders"
	circuitbreaker "github.com/twsl/bifrost/twsl/plugins/circuitbreaker"
	cliproxyapi "github.com/twsl/bifrost/twsl/plugins/cliproxyapi"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	editionstore "github.com/twsl/bifrost/twsl/store"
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
	if len(e.plugins) != 7 {
		t.Fatalf("plugins = %+v, want rotation groups, cliproxyapi, models.dev pricing, circuit breaker, usage budget, auth providers and opencode session", e.plugins)
	}
	want := []string{
		rotation.PluginName,
		cliproxyapi.PluginName,
		modelsdevpricing.PluginName,
		circuitbreaker.PluginName,
		usagebudget.PluginName,
		authproviders.PluginName,
		opencodesession.PluginName,
	}
	for i, name := range want {
		if e.plugins[i].name != name {
			t.Fatalf("plugin %d = %s, want %s", i, e.plugins[i].name, name)
		}
	}
}

func TestPluginNamesExposesEditionPluginsAsCustom(t *testing.T) {
	names := New().PluginNames()
	want := []string{
		rotation.PluginName,
		cliproxyapi.PluginName,
		modelsdevpricing.PluginName,
		circuitbreaker.PluginName,
		usagebudget.PluginName,
		authproviders.PluginName,
		opencodesession.PluginName,
	}
	if !slices.Equal(names, want) {
		t.Fatalf("PluginNames() = %v, want %v", names, want)
	}
}

func TestRegisterRoutesInstallsPluginLogsEndpoint(t *testing.T) {
	edition := &Edition{
		logs:   pluginlogs.New(1),
		server: &bifrostServer.BifrostHTTPServer{Config: &lib.Config{}},
	}
	r := router.New()
	edition.RegisterRoutes(r)

	found := false
	for _, path := range r.List()["GET"] {
		if path == "/api/plugin-logs" {
			found = true
		}
	}
	if !found {
		t.Fatalf("GET /api/plugin-logs was not registered: %v", r.List()["GET"])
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

// TestRotationFactoryDropsShadowedVirtualProviderAtBoot pins the boot
// degrade: a stored virtual provider whose name a real provider has since
// taken is dropped (and logged) instead of failing boot, while the remaining
// virtual providers still load.
func TestRotationFactoryDropsShadowedVirtualProviderAtBoot(t *testing.T) {
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, migrations.NoopLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close(context.Background()) })
	if err := migrations.RegisterRotationGroupsTable(ctx, store.DB(), migrations.NoopLogger()); err != nil {
		t.Fatal(err)
	}
	// A real provider created under the name the stored document already uses.
	if err := store.AddProvider(ctx, "realone", configstore.ProviderConfig{}); err != nil {
		t.Fatal(err)
	}
	entry := func(id string) rotation.Entry {
		return rotation.Entry{
			ID: id, Type: rotation.EntryTypeGroup, Name: "g", Strategy: rotation.StrategyOrdered, Weight: 1,
			Members: []rotation.Member{{Provider: "openai", Model: "gpt-4o", Weight: 1}},
		}
	}
	if err := editionstore.SetRotationGroups(ctx, store, &rotation.Settings{Providers: []rotation.VirtualProvider{
		{Name: "realone", Strategy: rotation.StrategyOrdered, Entries: []rotation.Entry{entry("e1")}},
		{Name: "team", Strategy: rotation.StrategyOrdered, Entries: []rotation.Entry{entry("e2")}},
	}}); err != nil {
		t.Fatal(err)
	}
	catalog, err := modelcatalog.NewTestCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Cleanup() })
	cfg := &lib.Config{
		LiveStore:    livestoretest.New(t),
		ConfigStore:  store,
		ModelCatalog: catalog,
		PluginConfigs: []*schemas.PluginConfig{{
			Name: rotation.PluginName, Enabled: true,
		}},
	}
	plugin, err := newRotationGroups(ctx, cfg)
	if err != nil {
		t.Fatalf("shadowed virtual provider must degrade, not fail boot: %v", err)
	}
	if plugin == nil {
		t.Fatal("plugin must still load for the unshadowed virtual providers")
	}
	virtuals := catalog.VirtualProviders()
	if slices.Contains(virtuals, schemas.ModelProvider("realone")) {
		t.Fatalf("shadowed virtual provider published: %v", virtuals)
	}
	if !slices.Contains(virtuals, schemas.ModelProvider("team")) {
		t.Fatalf("unshadowed virtual provider missing: %v", virtuals)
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

func circuitBreakerSeedConfig(name string) *twsltypes.CircuitBreakerConfig {
	return &twsltypes.CircuitBreakerConfig{Policies: []twsltypes.CircuitBreakerPolicy{{
		Name:             name,
		Enabled:          true,
		PrimaryProvider:  "azure",
		PrimaryModel:     "gpt-4o-ptu",
		FallbackProvider: "azure",
		FallbackModel:    "gpt-4o-paygo",
		Condition: twsltypes.CircuitBreakerCondition{
			Operator: "OR",
			Signals: []twsltypes.CircuitBreakerSignal{
				{Source: "response_header", HeaderName: "X-Spill", HeaderValue: "true"},
			},
		},
	}}}
}

func circuitBreakerConfigWithStore(t *testing.T, store configstore.ConfigStore, seed *twsltypes.CircuitBreakerConfig) *lib.Config {
	t.Helper()
	return &lib.Config{
		LiveStore:   livestoretest.New(t),
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    circuitbreaker.PluginName,
			Enabled: true,
			Config:  seed,
		}},
	}
}

func TestCircuitBreakerFactorySeedsOnlyWhenNoStoredConfig(t *testing.T) {
	ctx := context.Background()
	store := newBootConfigStore(t)

	cfg := circuitBreakerConfigWithStore(t, store, circuitBreakerSeedConfig("seed-policy"))
	if _, err := newCircuitBreaker(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	stored, err := editionstore.Get(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Policies) != 1 || stored.Policies[0].Name != "seed-policy" {
		t.Fatalf("stored policies = %+v, want the seed policy on a fresh store", stored.Policies)
	}
}

func TestCircuitBreakerFactoryLeavesStoredPoliciesAlone(t *testing.T) {
	ctx := context.Background()
	store := newBootConfigStore(t)
	if err := migrations.RegisterCircuitBreakerTable(ctx, store.DB(), migrations.NoopLogger()); err != nil {
		t.Fatal(err)
	}
	if err := editionstore.Set(ctx, store, circuitBreakerSeedConfig("admin-policy")); err != nil {
		t.Fatal(err)
	}

	cfg := circuitBreakerConfigWithStore(t, store, circuitBreakerSeedConfig("seed-policy"))
	plugin, err := newCircuitBreaker(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := editionstore.Get(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Policies) != 1 || stored.Policies[0].Name != "admin-policy" {
		t.Fatalf("stored policies = %+v, want the API-managed policy to survive the seed", stored.Policies)
	}
	breaker, ok := plugin.(*circuitbreaker.Plugin)
	if !ok {
		t.Fatalf("plugin = %T, want the circuit breaker", plugin)
	}
	snapshot := breaker.Store().Snapshot()
	if snapshot == nil || len(snapshot.Policies) != 1 || snapshot.Policies[0].Name != "admin-policy" {
		t.Fatalf("plugin policies = %+v, want the stored policy", snapshot)
	}
}

func TestOpencodeSessionFactoryDecodesPluginConfig(t *testing.T) {
	cfg := configWithPlugin(t, opencodesession.PluginName, true, map[string]any{
		"prefix":         "chat-",
		"max_anchor_len": 64,
	})
	plugin, err := newOpencodeSession(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin == nil || plugin.GetName() != opencodesession.PluginName {
		t.Fatalf("plugin = %v, want %s", plugin, opencodesession.PluginName)
	}
}

func TestOpencodeSessionFactorySkipsDisabledPlugin(t *testing.T) {
	cfg := configWithPlugin(t, opencodesession.PluginName, false, nil)
	plugin, err := newOpencodeSession(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin != nil {
		t.Fatalf("plugin = %v, want nil for a disabled config entry", plugin)
	}
}

func TestOpencodeSessionFactoryWithoutConfigEntry(t *testing.T) {
	cfg := &lib.Config{LiveStore: livestoretest.New(t)}
	plugin, err := newOpencodeSession(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin == nil || plugin.GetName() != opencodesession.PluginName {
		t.Fatalf("plugin = %v, want %s with defaults", plugin, opencodesession.PluginName)
	}
}

func TestModelsDevPricingFactorySkipsDisabledPlugin(t *testing.T) {
	cfg := configWithPlugin(t, modelsdevpricing.PluginName, false, nil)
	plugin, err := newModelsDevPricing(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin != nil {
		t.Fatalf("plugin = %v, want nil for a disabled config entry", plugin)
	}
}

func TestModelsDevPricingFactoryNeedsCatalogAndStore(t *testing.T) {
	// Default-on with no entry, but the plugin cannot run without the catalog it
	// prices and the store it persists overrides through.
	cfg := &lib.Config{LiveStore: livestoretest.New(t)}
	plugin, err := newModelsDevPricing(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plugin != nil {
		t.Fatalf("plugin = %v, want nil without a catalog and store", plugin)
	}
}

func TestOpencodeSessionPluginIsEnabledByDefaultInPluginList(t *testing.T) {
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, bifrost.NewDefaultLogger(schemas.LogLevelError))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })

	cfg := &lib.Config{
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    opencodesession.PluginName,
			Enabled: true,
			Config:  map[string]any{},
		}},
	}
	s := &bifrostServer.BifrostHTTPServer{Config: cfg}
	e := &Edition{}
	if err := e.BeforePlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	rows, err := store.GetPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var row *configstoreTables.TablePlugin
	for _, candidate := range rows {
		if candidate.Name == opencodesession.PluginName {
			row = candidate
			break
		}
	}
	if row == nil {
		t.Fatalf("plugins = %+v, want %s to be seeded", rows, opencodesession.PluginName)
	}
	if !row.Enabled {
		t.Fatal("seeded plugin row must be enabled")
	}
	if row.IsCustom || row.Path != nil {
		t.Fatal("compiled-in plugin must not look like a custom .so plugin")
	}
	if cfg.PluginConfigs[0].Enabled {
		t.Fatal("in-memory entry must be hidden from the OSS loader during boot")
	}
	e.register(opencodesession.PluginName, newOpencodeSession, schemas.PluginPlacementPostBuiltin, opencodeSessionOrder)
	if err := e.AfterPlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	if !cfg.PluginConfigs[0].Enabled {
		t.Fatal("in-memory entry must be restored after the OSS loader ran")
	}
	if !s.Config.IsPluginLoaded(opencodesession.PluginName) {
		t.Fatal("opencode-session plugin was not registered")
	}
}

func TestOpencodeSessionPluginRespectsExplicitDisable(t *testing.T) {
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, bifrost.NewDefaultLogger(schemas.LogLevelError))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	if err := store.UpsertPlugin(ctx, &configstoreTables.TablePlugin{Name: opencodesession.PluginName}); err != nil {
		t.Fatal(err)
	}
	cfg := &lib.Config{
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    opencodesession.PluginName,
			Enabled: false,
		}},
	}
	s := &bifrostServer.BifrostHTTPServer{Config: cfg}
	e := &Edition{}
	if err := e.BeforePlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	e.register(opencodesession.PluginName, newOpencodeSession, schemas.PluginPlacementPostBuiltin, opencodeSessionOrder)
	if err := e.AfterPlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	if cfg.PluginConfigs[0].Enabled {
		t.Fatal("explicitly disabled plugin was re-enabled")
	}
	if s.Config.IsPluginLoaded(opencodesession.PluginName) {
		t.Fatal("explicitly disabled plugin was registered")
	}
}

func TestOpencodeSessionPluginFeedsProviderHeaderResolution(t *testing.T) {
	plugin, err := newOpencodeSession(context.Background(), &lib.Config{LiveStore: livestoretest.New(t)})
	if err != nil {
		t.Fatal(err)
	}
	hook, ok := plugin.(schemas.LLMPlugin)
	if !ok {
		t.Fatalf("plugin = %T, want an LLMPlugin", plugin)
	}
	message := "first turn"
	request := func(followUp string) *schemas.BifrostRequest {
		input := []schemas.ChatMessage{{
			Role:    schemas.ChatMessageRoleUser,
			Content: &schemas.ChatMessageContent{ContentStr: &message},
		}}
		if followUp != "" {
			input = append(input, schemas.ChatMessage{
				Role:    schemas.ChatMessageRoleUser,
				Content: &schemas.ChatMessageContent{ContentStr: &followUp},
			})
		}
		return &schemas.BifrostRequest{
			RequestType: schemas.ChatCompletionRequest,
			ChatRequest: &schemas.BifrostChatRequest{
				Provider: schemas.OpencodeGo,
				Model:    "glm-5.3",
				Input:    input,
			},
		}
	}
	resolve := func(req *schemas.BifrostRequest) string {
		ctx := schemas.NewBifrostContext(context.Background(), time.Time{})
		if err := hook.PreRequestHook(ctx, req); err != nil {
			t.Fatal(err)
		}
		return opencode.ResolveOpencodeSession(ctx)
	}
	first := resolve(request(""))
	if !strings.HasPrefix(first, "ses_") {
		t.Fatalf("resolved session = %q, want a derived ses_ identity", first)
	}
	if again := resolve(request("a later turn")); again != first {
		t.Fatalf("session changed across turns: %q vs %q", first, again)
	}
}

func newBootConfigStore(t *testing.T) configstore.ConfigStore {
	t.Helper()
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, bifrost.NewDefaultLogger(schemas.LogLevelError))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return store
}

func TestSetupSSOSeedsFromConfigEntry(t *testing.T) {
	ctx := context.Background()
	store := newBootConfigStore(t)
	cfg := &lib.Config{
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    ssoEntryName,
			Enabled: true,
			Config: map[string]any{
				"enabled":       true,
				"issuer_url":    "https://tenant.logto.app/oidc",
				"client_id":     "web-app",
				"client_secret": "secret",
				"default_role":  "member",
			},
		}},
	}
	s := &bifrostServer.BifrostHTTPServer{Config: cfg}
	e := &Edition{}
	if err := e.BeforePlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	if cfg.PluginConfigs[0].Enabled {
		t.Fatal("in-memory SSO entry must be hidden from the OSS plugin loader")
	}
	if err := e.AfterPlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	stored, err := editionstore.GetSSOConfig(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Enabled || stored.IssuerURL != "https://tenant.logto.app/oidc" || stored.ClientID != "web-app" {
		t.Fatalf("stored config = %+v, want the entry's document", stored)
	}
	if stored.AllowPasswordLogin == nil || !*stored.AllowPasswordLogin {
		t.Fatal("allow_password_login must default to true when the entry omits it")
	}
}

func TestSetupSSOSeedsOAuth2DocumentWithoutIssuer(t *testing.T) {
	ctx := context.Background()
	store := newBootConfigStore(t)
	cfg := &lib.Config{
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    ssoEntryName,
			Enabled: true,
			Config: map[string]any{
				"enabled":           true,
				"protocol":          "oauth2",
				"authorization_url": "https://github.com/login/oauth/authorize",
				"token_url":         "https://github.com/login/oauth/access_token",
				"userinfo_url":      "https://api.github.com/user",
				"client_id":         "web-app",
				"client_secret":     "secret",
				"claims":            map[string]any{"subject": "id", "username": "login"},
			},
		}},
	}
	s := &bifrostServer.BifrostHTTPServer{Config: cfg}
	e := &Edition{}
	if err := e.BeforePlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := e.AfterPlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	stored, err := editionstore.GetSSOConfig(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EffectiveProtocol() != twsltypes.SSOProtocolOAuth2 {
		t.Fatalf("protocol = %q, want oauth2", stored.Protocol)
	}
	if stored.AuthorizationURL != "https://github.com/login/oauth/authorize" || stored.UserInfoURL != "https://api.github.com/user" {
		t.Fatalf("stored endpoints = %+v, want the entry's endpoints", stored)
	}
	if stored.IssuerURL != "" {
		t.Fatalf("issuer_url = %q, want none for an OAuth 2.0 document", stored.IssuerURL)
	}
	if got := stored.IdentityIssuer(); got != "https://github.com" {
		t.Fatalf("identity issuer = %q, want https://github.com", got)
	}
}

func TestSetupSSOLeavesAnAdminDocumentAlone(t *testing.T) {
	ctx := context.Background()
	store := newBootConfigStore(t)
	if err := migrations.RegisterSSOTables(ctx, store.DB(), migrations.NoopLogger()); err != nil {
		t.Fatal(err)
	}
	existing := &twsltypes.SSOConfig{
		Enabled:      true,
		IssuerURL:    "https://existing.example/oidc",
		ClientID:     "existing",
		ClientSecret: "secret",
	}
	if err := editionstore.SetSSOConfig(ctx, store, existing); err != nil {
		t.Fatal(err)
	}
	cfg := &lib.Config{
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    ssoEntryName,
			Enabled: true,
			Config: map[string]any{
				"enabled":       true,
				"issuer_url":    "https://seed.example/oidc",
				"client_id":     "seed",
				"client_secret": "secret",
			},
		}},
	}
	e := &Edition{}
	s := &bifrostServer.BifrostHTTPServer{Config: cfg}
	if err := e.BeforePlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := e.AfterPlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	stored, err := editionstore.GetSSOConfig(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if stored.IssuerURL != "https://existing.example/oidc" || stored.ClientID != "existing" {
		t.Fatalf("stored config = %+v, want the existing admin document", stored)
	}
}

func TestSetupSSOSkipsADisabledEntry(t *testing.T) {
	ctx := context.Background()
	store := newBootConfigStore(t)
	cfg := &lib.Config{
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    ssoEntryName,
			Enabled: false,
			Config: map[string]any{
				"enabled":       true,
				"issuer_url":    "https://tenant.logto.app/oidc",
				"client_id":     "web-app",
				"client_secret": "secret",
			},
		}},
	}
	e := &Edition{}
	s := &bifrostServer.BifrostHTTPServer{Config: cfg}
	if err := e.BeforePlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := e.AfterPlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	exists, err := editionstore.SSOConfigExists(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("a disabled entry must not seed a document")
	}
}

func TestSetupSSORejectsAnInvalidEntry(t *testing.T) {
	ctx := context.Background()
	store := newBootConfigStore(t)
	cfg := &lib.Config{
		ConfigStore: store,
		PluginConfigs: []*schemas.PluginConfig{{
			Name:    ssoEntryName,
			Enabled: true,
			Config:  map[string]any{"enabled": true},
		}},
	}
	e := &Edition{}
	s := &bifrostServer.BifrostHTTPServer{Config: cfg}
	if err := e.BeforePlugins(ctx, s); err != nil {
		t.Fatal(err)
	}
	err := e.AfterPlugins(ctx, s)
	if err == nil || !strings.Contains(err.Error(), ssoEntryName) {
		t.Fatalf("err = %v, want an error naming the %s entry", err, ssoEntryName)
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
