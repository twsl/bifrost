package store

import (
	"context"

	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

// ForgetUsageBudgetPreferences deletes the usage budget switches of a removed
// provider and of its keys in one transaction. An empty provider leaves the
// provider switch alone, as for a deleted key, and an empty key list deletes no
// key switch.
func ForgetUsageBudgetPreferences(ctx context.Context, s configstore.ConfigStore, provider string, keyIDs []string) error {
	return s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if provider != "" {
			if err := tx.Where("provider = ?", provider).Delete(&tables.UsageBudgetProviderPreference{}).Error; err != nil {
				return err
			}
		}
		if len(keyIDs) > 0 {
			if err := tx.Where("key_id IN ?", keyIDs).Delete(&tables.UsageBudgetPreference{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
