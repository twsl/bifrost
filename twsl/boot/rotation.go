package boot

import (
	"context"
	"fmt"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	server "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	editionstore "github.com/twsl/bifrost/twsl/store"
)

// newRotationGroups adapts the edition config to the rotation plugin. Rules are
// edition-only settings: config.json seeds the stored document, and the
// config-store row owns it after the first boot, like the other edition
// config entities.
func newRotationGroups(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, fmt.Errorf("rotation groups factory requires the transport config")
	}
	var seed *rotation.Settings
	for _, entry := range cfg.PluginConfigs {
		if entry == nil || entry.Name != rotation.PluginName {
			continue
		}
		if !entry.Enabled {
			return nil, nil
		}
		parsed := &rotation.Settings{}
		if entry.Config != nil {
			var err error
			parsed, err = server.MarshalPluginConfig[rotation.Settings](entry.Config)
			if err != nil {
				return nil, fmt.Errorf("invalid %s plugin config: %w", rotation.PluginName, err)
			}
		}
		seed = parsed
		if err := rotation.ValidateSettings(*seed); err != nil {
			return nil, err
		}
		break
	}
	if cfg.ConfigStore != nil {
		if err := migrations.RegisterRotationGroupsTable(ctx, cfg.ConfigStore.DB(), migrations.NoopLogger()); err != nil {
			return nil, fmt.Errorf("failed to migrate rotation groups table: %w", err)
		}
		stored, err := editionstore.GetRotationGroups(ctx, cfg.ConfigStore)
		if err != nil {
			return nil, fmt.Errorf("failed to read rotation groups: %w", err)
		}
		exists, err := editionstore.RotationGroupsConfigExists(ctx, cfg.ConfigStore)
		if err != nil {
			return nil, fmt.Errorf("failed to check rotation groups row: %w", err)
		}
		if seed != nil && !exists {
			if err := editionstore.SetRotationGroups(ctx, cfg.ConfigStore, seed); err != nil {
				return nil, fmt.Errorf("failed to seed rotation groups: %w", err)
			}
			stored = seed
		}
		seed = stored
	}
	if seed == nil {
		if cfg.ConfigStore == nil {
			// No entry and no store: the feature is off and the request path
			// stays untouched.
			return nil, nil
		}
		// With a store, the dashboard owns the rules. Build an empty plugin so
		// the management API can install the first virtual provider.
		seed = &rotation.Settings{}
	}
	return rotation.New(*seed, cfg.LiveStore)
}
