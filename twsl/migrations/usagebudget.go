package migrations

import (
	"context"

	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/migrator"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

func RegisterUsageBudgetTable(ctx context.Context, db *gorm.DB) error {
	if err := configstore.RunSingleMigration(ctx, nil, db, NoopLogger(), &migrator.Migration{
		ID: "twsl_usage_budget_preferences",
		Migrate: func(tx *gorm.DB) error {
			return tx.WithContext(ctx).AutoMigrate(&tables.UsageBudgetPreference{})
		},
	}); err != nil {
		return err
	}
	return configstore.RunSingleMigration(ctx, nil, db, NoopLogger(), &migrator.Migration{
		ID: "twsl_usage_budget_provider_preferences",
		Migrate: func(tx *gorm.DB) error {
			return tx.WithContext(ctx).AutoMigrate(&tables.UsageBudgetProviderPreference{})
		},
	})
}
