package cliproxyapi

import (
	"context"
	"fmt"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
)

// New builds the adapter from the handles the edition server already owns. It
// matches the server's PluginFactory signature so the edition registers it as
// a compiled-in plugin through the normal live-store plugin lifecycle.
//
// A config store is required for every route, so a gateway without one skips
// the adapter entirely.
func New(ctx context.Context, cfg *lib.Config, pluginConfig any) (schemas.BasePlugin, error) {
	return NewWithLogger(ctx, cfg, pluginConfig, bifrost.NewDefaultLogger(schemas.LogLevelInfo))
}

// NewWithLogger is the edition seam that lets boot hand the adapter a logger
// which also records its lines for the plugin log viewer.
func NewWithLogger(_ context.Context, cfg *lib.Config, pluginConfig any, logger schemas.Logger) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, fmt.Errorf("%s plugin: config is required", PluginName)
	}
	if cfg.ConfigStore == nil {
		return nil, nil
	}
	// The adapter has no operator-supplied settings, so an absent entry (or an
	// entry with no config object) uses the empty config rather than failing boot.
	var config *Config
	if pluginConfig != nil {
		var err error
		config, err = server.MarshalPluginConfig[Config](pluginConfig)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal %s plugin config: %w", PluginName, err)
		}
	}
	return Init(config, logger, cfg.ConfigStore, cfg.ModelCatalog)
}
