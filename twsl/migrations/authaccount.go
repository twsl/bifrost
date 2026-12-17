package migrations

import (
	"context"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/migrator"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

// RegisterAuthAccountTable creates the edition table that holds managed
// subscription credentials. Like the SSO tables, it uses the OSS single
// migration seam so a second node never rewrites the schema concurrently.
func RegisterAuthAccountTable(ctx context.Context, db *gorm.DB, logger schemas.Logger) error {
	const name = "twsl_auth_accounts"
	return configstore.RunSingleMigration(ctx, nil, db, logger, &migrator.Migration{
		ID: name,
		Migrate: func(tx *gorm.DB) error {
			return tx.WithContext(ctx).AutoMigrate(&tables.TableAuthAccount{}, &tables.TableAuthPending{})
		},
	})
}
