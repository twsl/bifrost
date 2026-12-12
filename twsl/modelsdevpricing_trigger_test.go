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

func newModelCatalog(t *testing.T) *modelcatalog.ModelCatalog {
	t.Helper()
	catalog, err := modelcatalog.NewTestCatalog(nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = catalog.Cleanup() })
	return catalog
}

// newTriggerFixtureServer returns a server whose catalog-changed hook is the
// edition's pricing-sync trigger, over a custom provider whose list-models is
// disabled, so discovery never reaches the network and the only observable
// effect of each admin action is the trigger.
func newTriggerFixtureServer(t *testing.T, hook func()) *bifrostServer.BifrostHTTPServer {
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
	return &bifrostServer.BifrostHTTPServer{Config: cfg, Client: &bifrost.Bifrost{}, CatalogChangedHook: hook}
}

// TestModelCatalogChangesRunTheCatalogChangedHook pins that every admin action
// that changes the live model catalog runs the edition's catalog-changed hook,
// so the pricing sync runs at once instead of leaving new models unpriced until
// the background interval.
func TestModelCatalogChangesRunTheCatalogChangedHook(t *testing.T) {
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
			var calls atomic.Int32
			tt.act(t, newTriggerFixtureServer(t, func() { calls.Add(1) }))
			require.Equal(t, int32(1), calls.Load(), "expected exactly one catalog-changed hook")
		})
	}
}

// TestReloadProviderRunsTheCatalogChangedHook pins the provider create/update
// path: ReloadProvider refreshes model discovery, so it runs the hook too.
func TestReloadProviderRunsTheCatalogChangedHook(t *testing.T) {
	var calls atomic.Int32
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
	server := &bifrostServer.BifrostHTTPServer{
		Ctx:                schemas.NewBifrostContext(context.Background(), schemas.NoDeadline),
		Client:             &bifrost.Bifrost{},
		Config:             cfg,
		CatalogChangedHook: func() { calls.Add(1) },
	}

	_, err := server.ReloadProvider(context.Background(), "custom-provider", false)
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load(), "expected exactly one catalog-changed hook")
}

// TestCatalogChangedHookWithoutHookIsNoOp pins that the catalog-changed notify
// is safe when no edition installed a hook, which is the OSS default.
func TestCatalogChangedHookWithoutHookIsNoOp(t *testing.T) {
	server := newTriggerFixtureServer(t, nil)
	require.NoError(t, server.OnKeyAdded(context.Background(), "custom-provider", schemas.Key{ID: "key-2"}))
}
