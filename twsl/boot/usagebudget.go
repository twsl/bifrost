package boot

import (
	"context"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	"github.com/twsl/bifrost/twsl/tables"
)

func newUsageBudget(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error) {
	var settings usagebudget.Settings
	for _, entry := range cfg.PluginConfigs {
		if entry == nil || entry.Name != usagebudget.PluginName {
			continue
		}
		if !entry.Enabled {
			return nil, nil
		}
		if entry.Config != nil {
			parsed, err := server.MarshalPluginConfig[usagebudget.Settings](entry.Config)
			if err != nil {
				return nil, err
			}
			settings = *parsed
		}
		if err := usagebudget.ValidateSettings(settings); err != nil {
			return nil, err
		}
		preferences := make(map[string]bool)
		if cfg.ConfigStore != nil {
			db := cfg.ConfigStore.DB()
			if err := migrations.RegisterUsageBudgetTable(ctx, db); err != nil {
				return nil, err
			}
			var rows []tables.UsageBudgetPreference
			if err := db.WithContext(ctx).Find(&rows).Error; err != nil {
				return nil, err
			}
			for _, row := range rows {
				preferences[row.KeyID] = row.Enabled
			}
		}
		return usagebudget.Init(ctx, cfg.LiveStore, settings, preferences, cfg.ConfigStore != nil, cfg.ModelCatalog)
	}
	return nil, nil
}
