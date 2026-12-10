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
// has the boot.PluginFactory signature so the edition registers it as a
// compiled-in plugin without touching the OSS plugin switch.
//
// A config store is required for every route, so a gateway without one skips
// the adapter entirely. An explicit config.json entry with enabled=false also
// skips it; an absent entry leaves it on.
func New(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error) {
	return NewWithLogger(ctx, cfg, bifrost.NewDefaultLogger(schemas.LogLevelInfo))
}

// NewWithLogger is the edition seam that lets boot hand the adapter a logger
// which also records its lines for the plugin log viewer.
func NewWithLogger(_ context.Context, cfg *lib.Config, logger schemas.Logger) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, fmt.Errorf("%s plugin: config is required", PluginName)
	}
	var configValue any
	for _, entry := range cfg.PluginConfigs {
		if entry == nil || entry.Name != PluginName {
			continue
		}
		if !entry.Enabled {
			return nil, nil
		}
		configValue = entry.Config
	}
	if cfg.ConfigStore == nil {
		return nil, nil
	}
	// The adapter has no operator-supplied settings, so an absent entry (or an
	// entry with no config object) uses the empty config rather than failing boot.
	var pluginConfig *Config
	if configValue != nil {
		var err error
		pluginConfig, err = server.MarshalPluginConfig[Config](configValue)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal %s plugin config: %w", PluginName, err)
		}
	}
	return Init(pluginConfig, logger, cfg.ConfigStore, cfg.ModelCatalog)
}
