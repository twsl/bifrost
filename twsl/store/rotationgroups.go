package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const rotationGroupsConfigRowID = 1

// RotationGroupsConfigExists reports whether the row has ever been written. An
// intentionally emptied rule set must not be re-seeded from config.json.
func RotationGroupsConfigExists(ctx context.Context, s configstore.ConfigStore) (bool, error) {
	var row tables.TableRotationGroupsConfig
	err := s.DB().WithContext(ctx).First(&row, "id = ?", rotationGroupsConfigRowID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

// GetRotationGroups reads the stored virtual-provider document. Decoding goes
// through rotation.Settings' UnmarshalJSON, so a row written in the legacy rules
// shape comes back converted. A gateway with no row yet gets an empty document,
// so a config.json seed can be written once and owned by the store afterwards.
func GetRotationGroups(ctx context.Context, s configstore.ConfigStore) (*rotation.Settings, error) {
	var row tables.TableRotationGroupsConfig
	if err := s.DB().WithContext(ctx).First(&row, "id = ?", rotationGroupsConfigRowID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &rotation.Settings{}, nil
		}
		return nil, err
	}
	settings := &rotation.Settings{}
	if row.RulesJSON != "" {
		if err := json.Unmarshal([]byte(row.RulesJSON), settings); err != nil {
			return nil, fmt.Errorf("rotation groups config: %w", err)
		}
	}
	if err := rotation.ValidateSettings(*settings); err != nil {
		return nil, err
	}
	return settings, nil
}

// SetRotationGroups replaces the stored document in one upsert.
func SetRotationGroups(ctx context.Context, s configstore.ConfigStore, settings *rotation.Settings) error {
	if err := rotation.ValidateSettings(*settings); err != nil {
		return err
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal rotation groups config: %w", err)
	}
	row := tables.TableRotationGroupsConfig{
		ID:        rotationGroupsConfigRowID,
		RulesJSON: string(data),
		UpdatedAt: time.Now().UTC(),
	}
	return s.DB().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		UpdateAll: true,
	}).Create(&row).Error
}
