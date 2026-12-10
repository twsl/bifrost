package twsl

import (
	"context"
	"sync/atomic"
	"testing"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/modelcatalog"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib/libtest"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/stretchr/testify/require"
)

// modelsDevPricingPluginName is the name the models-dev-pricing plugin registers under. The
// edition test uses a fake plugin so it needs no live models.dev fetch.
const modelsDevPricingPluginName = "models-dev-pricing"

// triggerRecordingPlugin stands in for the models-dev-pricing plugin and counts the on-demand
// syncs the server asks for.
type triggerRecordingPlugin struct {
	triggers atomic.Int32
}

// GetName returns the models-dev-pricing plugin name.
func (p *triggerRecordingPlugin) GetName() string { return modelsDevPricingPluginName }

// Cleanup implements schemas.BasePlugin.
func (p *triggerRecordingPlugin) Cleanup() error { return nil }

// Trigger is the on-demand sync entrypoint the server calls.
func (p *triggerRecordingPlugin) Trigger() { p.triggers.Add(1) }

func newModelCatalog(t *testing.T) *modelcatalog.ModelCatalog {
	t.Helper()
	catalog, err := modelcatalog.NewTestCatalog(nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = catalog.Cleanup() })
	return catalog
}

// newTriggerFixtureServer returns a server holding plugin as its models-dev-pricing plugin over a
// custom provider whose list-models is disabled, so discovery never reaches the network and the
// only observable effect of each admin action is the sync trigger.
func newTriggerFixtureServer(t *testing.T, plugin schemas.BasePlugin) *bifrostServer.BifrostHTTPServer {
	t.Helper()
	cfg := libtest.FileOnly(t, &lib.Config{
		ModelCatalog: newModelCatalog(t),
	}, map[schemas.ModelProvider]configstore.ProviderConfig{
		"custom-provider": {
			CustomProviderConfig: &schemas.CustomProviderConfig{
				BaseProviderType: schemas.OpenAI,
				AllowedRequests:  &schemas.AllowedRequests{ListModels: false},
			},
		},
	}, map[schemas.ModelProvider][]schemas.Key{
		"custom-provider": {{ID: "key-1", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 1}},
	})
	if plugin != nil {
		plugins := []schemas.BasePlugin{plugin}
		cfg.BasePlugins.Store(&plugins)
	}
	return &bifrostServer.BifrostHTTPServer{Config: cfg, Client: &bifrost.Bifrost{}}
}

// TestModelCatalogChangesTriggerModelsDevPricing pins that every admin action that changes the
// live model catalog asks the models-dev-pricing plugin to re-sync at once, instead of leaving the
// new models unpriced until the background interval.
func TestModelCatalogChangesTriggerModelsDevPricing(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		act  func(t *testing.T, s *bifrostServer.BifrostHTTPServer)
	}{
		{
			name: "key added",
			act: func(t *testing.T, s *bifrostServer.BifrostHTTPServer) {
				require.NoError(t, s.OnKeyAdded(ctx, "custom-provider", schemas.Key{ID: "key-2"}))
			},
		},
		{
			name: "key updated",
			act: func(t *testing.T, s *bifrostServer.BifrostHTTPServer) {
				require.NoError(t, s.OnKeyUpdated(ctx, "custom-provider", schemas.Key{ID: "key-1"}))
			},
		},
		{
			name: "key deleted",
			act: func(t *testing.T, s *bifrostServer.BifrostHTTPServer) {
				require.NoError(t, s.OnKeyDeleted(ctx, "custom-provider", "key-1"))
			},
		},
		{
			name: "one key refreshed",
			act: func(t *testing.T, s *bifrostServer.BifrostHTTPServer) {
				require.NoError(t, s.RefreshLiveModelsForKey(ctx, "custom-provider", "key-1"))
			},
		},
		{
			name: "all keys refreshed",
			act: func(t *testing.T, s *bifrostServer.BifrostHTTPServer) {
				require.NoError(t, s.RefreshLiveModelsForAllKeys(ctx, "custom-provider"))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin := &triggerRecordingPlugin{}
			tt.act(t, newTriggerFixtureServer(t, plugin))
			require.Equal(t, int32(1), plugin.triggers.Load(), "expected exactly one models-dev-pricing sync")
		})
	}
}

// TestReloadProviderTriggersModelsDevPricing pins the provider create/update path: ReloadProvider
// refreshes model discovery, so it must ask the models-dev-pricing plugin to re-sync too.
func TestReloadProviderTriggersModelsDevPricing(t *testing.T) {
	plugin := &triggerRecordingPlugin{}
	cfg := libtest.WithProviders(t, &lib.Config{
		ModelCatalog: newModelCatalog(t),
	}, map[schemas.ModelProvider]configstore.ProviderConfig{
		"custom-provider": {
			CustomProviderConfig: &schemas.CustomProviderConfig{
				BaseProviderType: schemas.OpenAI,
				AllowedRequests:  &schemas.AllowedRequests{ListModels: false},
			},
		},
	}, map[schemas.ModelProvider][]schemas.Key{
		"custom-provider": {{ID: "key-1", Value: *schemas.NewSecretVar("sk-test"), Models: schemas.WhiteList{"*"}, Weight: 1}},
	})
	plugins := []schemas.BasePlugin{plugin}
	cfg.BasePlugins.Store(&plugins)
	server := &bifrostServer.BifrostHTTPServer{
		Ctx:    schemas.NewBifrostContext(context.Background(), schemas.NoDeadline),
		Client: &bifrost.Bifrost{},
		Config: cfg,
	}

	_, err := server.ReloadProvider(context.Background(), "custom-provider", false)
	require.NoError(t, err)
	require.Equal(t, int32(1), plugin.triggers.Load(), "expected exactly one models-dev-pricing sync")
}

// TestTriggerModelsDevPricingWithoutPluginIsNoOp pins that the trigger is safe when the plugin is
// disabled or absent, which is the default in most deployments.
func TestTriggerModelsDevPricingWithoutPluginIsNoOp(t *testing.T) {
	server := newTriggerFixtureServer(t, nil)
	require.NoError(t, server.OnKeyAdded(context.Background(), "custom-provider", schemas.Key{ID: "key-2"}))
}
