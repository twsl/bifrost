package server

import (
	"context"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/logstore"
	"github.com/maximhq/bifrost/plugins/telemetry"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib/libtest"
	"github.com/stretchr/testify/require"
)

// TestTelemetryPluginTakesVirtualKeyLabelsFromStoredConfig pins that the stored
// virtual_key_labels_enabled reaches the plugin, and that without it the labels stay off.
func TestTelemetryPluginTakesVirtualKeyLabelsFromStoredConfig(t *testing.T) {
	if logger == nil {
		SetLogger(bifrost.NewNoOpLogger())
	}
	config := libtest.WithSettings(t, &lib.Config{}, libtest.Settings{Client: &configstore.ClientConfig{}})
	for _, tc := range []struct {
		stored map[string]any
		want   bool
	}{
		{map[string]any{}, false},
		{map[string]any{"virtual_key_labels_enabled": false}, false},
		{map[string]any{"virtual_key_labels_enabled": true}, true},
	} {
		loaded, err := loadBuiltinPlugin(context.Background(), telemetry.PluginName, tc.stored, config)
		if err != nil {
			t.Fatalf("loadBuiltinPlugin(%v): %v", tc.stored, err)
		}
		p := loaded.(*telemetry.PrometheusPlugin)
		ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
		ctx.SetValue(schemas.BifrostContextKeyGovernanceVirtualKeyID, "vk-1")
		resp := &schemas.BifrostMCPResponse{ExtraFields: schemas.BifrostMCPResponseExtraFields{
			MCPRequestType: schemas.MCPRequestTypeChatToolCall, ClientName: "ctx7", ToolName: "query-docs", Latency: 250,
		}}
		if _, _, err := p.PostMCPHook(ctx, resp, nil); err != nil {
			t.Fatalf("PostMCPHook: %v", err)
		}
		mfs, err := p.GetRegistry().Gather()
		if err != nil {
			t.Fatalf("Gather: %v", err)
		}
		got, found, series := "", false, 0
		for _, mf := range mfs {
			if mf.GetName() != "bifrost_mcp_client_operation_duration_seconds" {
				continue
			}
			series = len(mf.GetMetric())
			for _, l := range mf.GetMetric()[0].GetLabel() {
				if l.GetName() == "virtual_key_id" {
					got, found = l.GetValue(), true
				}
			}
		}
		if series != 1 {
			t.Fatalf("stored %v: the tool call left %d duration series, want 1", tc.stored, series)
		}
		if found != tc.want || (tc.want && got != "vk-1") {
			t.Errorf("stored %v: virtual_key_id label present=%t value=%q, want present=%t", tc.stored, found, got, tc.want)
		}
		_ = p.Cleanup()
	}
}

// TestLoggingPluginConfigTakesCaptureClientIPFromLogsStore pins that every load of the logging plugin, a reload from the
// stored plugin config included, follows logs_store.capture_client_ip rather than whatever the plugin config carries.
func TestLoggingPluginConfigTakesCaptureClientIPFromLogsStore(t *testing.T) {
	for _, capture := range []bool{true, false} {
		bifrostConfig := &lib.Config{LogsStoreConfig: &logstore.Config{CaptureClientIP: capture}}
		// A stored plugin config, as a reload decodes it: no capture_client_ip, or a stale one.
		for _, stored := range []map[string]any{{}, {"capture_client_ip": !capture}} {
			got, err := loggingPluginConfig(stored, bifrostConfig)
			if err != nil {
				t.Fatalf("loggingPluginConfig(%v): %v", stored, err)
			}
			if got.CaptureClientIP != capture {
				t.Errorf("logs_store capture=%t, stored %v: CaptureClientIP = %t, want %t", capture, stored, got.CaptureClientIP, capture)
			}
		}
	}
	got, err := loggingPluginConfig(map[string]any{"capture_client_ip": true}, &lib.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got.CaptureClientIP {
		t.Error("without a logs_store config, capture stays off")
	}
}

// TestGovernanceLogTimestampPrecisionFollowsTheLogsStore pins that governance compares charges
// with resets at ClickHouse's millisecond timestamps only when a ClickHouse logs store is open.
func TestGovernanceLogTimestampPrecisionFollowsTheLogsStore(t *testing.T) {
	open := struct{ logstore.LogStore }{}
	for _, tc := range []struct {
		name   string
		config *lib.Config
		want   time.Duration
	}{
		{"clickhouse", &lib.Config{LogsStore: open, LogsStoreConfig: &logstore.Config{Type: logstore.LogStoreTypeClickHouse}}, time.Millisecond},
		{"postgres", &lib.Config{LogsStore: open, LogsStoreConfig: &logstore.Config{Type: logstore.LogStoreTypePostgres}}, 0},
		{"clickhouse not open", &lib.Config{LogsStoreConfig: &logstore.Config{Type: logstore.LogStoreTypeClickHouse}}, 0},
		{"no logs store", &lib.Config{}, 0},
	} {
		if got := GovernanceLogTimestampPrecision(tc.config); got != tc.want {
			t.Errorf("%s: precision = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestSavedPluginsKeepTheOrderTheyWereSavedIn checks that boot meets custom plugins in the order
// they were saved, not by name, so plugins with the same placement and order run in that order.
func TestSavedPluginsKeepTheOrderTheyWereSavedIn(t *testing.T) {
	ctx := context.Background()
	cfg := libtest.Config(t, nil, nil)
	for _, name := range []string{"zeta", "alpha", "mid"} {
		require.NoError(t, cfg.ConfigStore.CreatePlugin(ctx, &configstoreTables.TablePlugin{Name: name, Enabled: true}))
	}
	require.NoError(t, cfg.LiveStore.RefreshKind(ctx, livestore.KindPlugin))
	var names []string
	for _, p := range (&BifrostHTTPServer{Config: cfg}).SavedPlugins() {
		names = append(names, p.Name)
	}
	require.Equal(t, []string{"zeta", "alpha", "mid"}, names)
}

// TestPluginFactoriesLoadThroughTheLiveStore checks that an edition factory
// participates in the normal plugin lifecycle: a factory with no saved record
// loads once with its default order and a nil config, a saved record supplies
// the config and ordering, disabled records are skipped, and ignored names are
// left to the edition.
func TestPluginFactoriesLoadThroughTheLiveStore(t *testing.T) {
	SetLogger(bifrost.NewNoOpLogger())
	ctx := context.Background()

	t.Run("default factory loads with its registration order", func(t *testing.T) {
		cfg := libtest.Config(t, nil, nil)
		var gotName string
		var gotConfig any
		s := &BifrostHTTPServer{
			Ctx:    schemas.NewBifrostContext(ctx, schemas.NoDeadline),
			Config: cfg,
			pluginFactories: map[string]PluginRegistration{
				"edition-late": {
					Factory: func(_ context.Context, name string, config any, bifrostConfig *lib.Config) (schemas.BasePlugin, error) {
						gotName, gotConfig = name, config
						return loadedStubPlugin{name: name}, nil
					},
					Placement: schemas.PluginPlacementPostBuiltin,
					Order:     30,
				},
				"edition-early": {
					Factory: func(_ context.Context, name string, _ any, _ *lib.Config) (schemas.BasePlugin, error) {
						return loadedStubPlugin{name: name}, nil
					},
					Placement: schemas.PluginPlacementPreBuiltin,
					Order:     10,
				},
			},
		}
		require.NoError(t, s.loadCustomPlugins(ctx))
		require.Equal(t, "edition-late", gotName)
		require.Nil(t, gotConfig, "an absent record supplies a nil config")
		require.True(t, cfg.IsPluginLoaded("edition-late"))
		require.True(t, cfg.IsPluginLoaded("edition-early"))
		order := cfg.GetPluginOrder()
		require.Less(t, indexOfString(order, "edition-early"), indexOfString(order, "edition-late"))
	})

	t.Run("saved record supplies config and placement", func(t *testing.T) {
		cfg := libtest.Config(t, nil, nil)
		require.NoError(t, cfg.ConfigStore.CreatePlugin(ctx, &configstoreTables.TablePlugin{
			Name:      "cfg-plugin",
			Enabled:   true,
			Config:    map[string]any{"token": "stored"},
			Placement: schemas.Ptr(schemas.PluginPlacementPreBuiltin),
			Order:     schemas.Ptr(4),
		}))
		require.NoError(t, cfg.LiveStore.RefreshKind(ctx, livestore.KindPlugin))
		var gotConfig any
		s := &BifrostHTTPServer{
			Ctx:    schemas.NewBifrostContext(ctx, schemas.NoDeadline),
			Config: cfg,
			pluginFactories: map[string]PluginRegistration{
				"cfg-plugin": {
					Factory: func(_ context.Context, name string, config any, _ *lib.Config) (schemas.BasePlugin, error) {
						gotConfig = config
						return loadedStubPlugin{name: name}, nil
					},
					Placement: schemas.PluginPlacementPostBuiltin,
					Order:     20,
				},
			},
		}
		require.NoError(t, s.loadCustomPlugins(ctx))
		require.Equal(t, map[string]any{"token": "stored"}, gotConfig)
		require.True(t, cfg.IsPluginLoaded("cfg-plugin"))
	})

	t.Run("disabled and ignored records do not invoke a factory", func(t *testing.T) {
		cfg := libtest.Config(t, nil, nil)
		require.NoError(t, cfg.ConfigStore.CreatePlugin(ctx, &configstoreTables.TablePlugin{Name: "disabled-plugin", Enabled: false}))
		require.NoError(t, cfg.ConfigStore.CreatePlugin(ctx, &configstoreTables.TablePlugin{Name: "ignored-entry", Enabled: true}))
		require.NoError(t, cfg.LiveStore.RefreshKind(ctx, livestore.KindPlugin))
		calls := map[string]int{}
		factory := func(_ context.Context, name string, _ any, _ *lib.Config) (schemas.BasePlugin, error) {
			calls[name]++
			return loadedStubPlugin{name: name}, nil
		}
		s := &BifrostHTTPServer{
			Ctx:    schemas.NewBifrostContext(ctx, schemas.NoDeadline),
			Config: cfg,
			pluginFactories: map[string]PluginRegistration{
				"disabled-plugin": {Factory: factory, Placement: schemas.PluginPlacementPostBuiltin},
				"ignored-entry":   {Factory: factory, Placement: schemas.PluginPlacementPostBuiltin},
			},
			ignoredPlugins: map[string]struct{}{"ignored-entry": {}},
		}
		require.NoError(t, s.loadCustomPlugins(ctx))
		require.Zero(t, calls["disabled-plugin"])
		require.Zero(t, calls["ignored-entry"])
		require.False(t, cfg.IsPluginLoaded("disabled-plugin"))
		require.False(t, cfg.IsPluginLoaded("ignored-entry"))
		_, hasIgnoredStatus := cfg.GetPluginStatusByName("ignored-entry")
		require.False(t, hasIgnoredStatus)
	})

	t.Run("nil factory opts out and error marks error status", func(t *testing.T) {
		cfg := libtest.Config(t, nil, nil)
		s := &BifrostHTTPServer{
			Ctx:    schemas.NewBifrostContext(ctx, schemas.NoDeadline),
			Config: cfg,
			pluginFactories: map[string]PluginRegistration{
				"opt-out": {Factory: func(context.Context, string, any, *lib.Config) (schemas.BasePlugin, error) { return nil, nil }},
				"failing": {Factory: func(context.Context, string, any, *lib.Config) (schemas.BasePlugin, error) {
					return nil, context.Canceled
				}},
			},
		}
		require.NoError(t, s.loadCustomPlugins(ctx))
		require.False(t, cfg.IsPluginLoaded("opt-out"))
		status, ok := cfg.GetPluginStatusByName("failing")
		require.True(t, ok)
		require.Equal(t, schemas.PluginStatusError, status.Status)
	})
}

func indexOfString(values []string, want string) int {
	for i, v := range values {
		if v == want {
			return i
		}
	}
	return -1
}
