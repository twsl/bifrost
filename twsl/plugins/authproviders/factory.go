package authproviders

import (
	"context"
	"fmt"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl/migrations"
)

// New matches boot's PluginFactory signature. The plugin needs a config store
// (credentials) and a live store (this process's copy), so it opts out when
// either is missing. An explicit config.json entry with enabled=false also
// skips it; an absent entry leaves it on.
func New(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error) {
	return NewWithLogger(ctx, cfg, bifrost.NewDefaultLogger(schemas.LogLevelInfo))
}

// NewWithLogger is the edition seam that passes the plugin-log viewer's logger.
func NewWithLogger(ctx context.Context, cfg *lib.Config, logger schemas.Logger) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, fmt.Errorf("%s plugin: config is required", PluginName)
	}
	var settings any
	for _, entry := range cfg.PluginConfigs {
		if entry == nil || entry.Name != PluginName {
			continue
		}
		if !entry.Enabled {
			return nil, nil
		}
		settings = entry.Config
		break
	}
	if cfg.ConfigStore == nil || cfg.LiveStore == nil {
		return nil, nil
	}
	if err := migrations.RegisterAuthAccountTable(ctx, cfg.ConfigStore.DB(), logger); err != nil {
		return nil, fmt.Errorf("failed to migrate %s tables: %w", PluginName, err)
	}
	var config *Config
	if settings != nil {
		parsed, err := bifrostServer.MarshalPluginConfig[Config](settings)
		if err != nil {
			return nil, fmt.Errorf("invalid %s plugin config: %w", PluginName, err)
		}
		config = parsed
	}
	engine, err := NewEngine(ctx, DefaultEndpoints(), cfg.LiveStore)
	if err != nil {
		return nil, fmt.Errorf("failed to build %s engine: %w", PluginName, err)
	}
	return Init(ctx, config, logger, cfg.ConfigStore, cfg.LiveStore, engine)
}
