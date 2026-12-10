package migrations

import (
	"context"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/migrator"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

// RegisterRotationGroupsTable creates the single-row virtual-provider config
// table through the OSS downstream-migration seam.
func RegisterRotationGroupsTable(ctx context.Context, db *gorm.DB, logger schemas.Logger) error {
	const name = "twsl_rotation_groups_config"
	return configstore.RunSingleMigration(ctx, nil, db, logger, &migrator.Migration{
		ID: name,
		Migrate: func(tx *gorm.DB) error {
			return tx.WithContext(ctx).AutoMigrate(&tables.TableRotationGroupsConfig{})
		},
	})
}
