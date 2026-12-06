package migrations

import (
	"context"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/migrator"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

// RegisterSSOTables creates the edition's SSO settings, users, session links
// and in-flight authorization requests. It uses the OSS RunSingleMigration
// seam, like the circuit breaker document.
func RegisterSSOTables(ctx context.Context, db *gorm.DB, logger schemas.Logger) error {
	const name = "twsl_sso"
	return configstore.RunSingleMigration(ctx, nil, db, logger, &migrator.Migration{
		ID: name,
		Migrate: func(tx *gorm.DB) error {
			return tx.WithContext(ctx).AutoMigrate(
				&tables.TableSSOConfig{},
				&tables.TableSSOUser{},
				&tables.TableSSOSession{},
				&tables.TableSSOAuthState{},
			)
		},
	})
}
