package migrations

import (
	"context"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/migrator"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

// rotationGroupsMigrationID is deliberately versioned. The table gained the
// version column for compare-and-swap writes after the original migration was
// released; databases installed before that change recorded the old ID as
// applied, so a new ID is needed for gormigrate to re-run AutoMigrate and add
// the column without touching stored rows.
const rotationGroupsMigrationID = "twsl_rotation_groups_config_version"

// RegisterRotationGroupsTable creates the single-row virtual-provider config
// table through the OSS downstream-migration seam. AutoMigrate adds columns
// introduced after a database was installed, so bumping the migration ID above
// upgrades existing installations in place.
func RegisterRotationGroupsTable(ctx context.Context, db *gorm.DB, logger schemas.Logger) error {
	return configstore.RunSingleMigration(ctx, nil, db, logger, &migrator.Migration{
		ID: rotationGroupsMigrationID,
		Migrate: func(tx *gorm.DB) error {
			return tx.WithContext(ctx).AutoMigrate(&tables.TableRotationGroupsConfig{})
		},
	})
}
