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

// ErrRotationGroupsConflict is returned by SetRotationGroupsCAS when the
// stored document changed between the caller's read and write.
var ErrRotationGroupsConflict = errors.New("rotation groups changed concurrently")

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
//
// Validation fills defaults (entry IDs included) in place. When the stored
// bytes are not what the converted document marshals to — a legacy document,
// or entries that had no ID — the converted form is written back once so later
// reads are stable. The write-back is best effort: a read must not fail just
// because the store could not persist the conversion.
func GetRotationGroups(ctx context.Context, s configstore.ConfigStore) (*rotation.Settings, error) {
	settings, _, err := getRotationGroups(ctx, s)
	return settings, err
}

// GetRotationGroupsAndVersion is GetRotationGroups with the document version a
// compare-and-swap write must match.
func GetRotationGroupsAndVersion(ctx context.Context, s configstore.ConfigStore) (*rotation.Settings, int64, error) {
	return getRotationGroups(ctx, s)
}

func getRotationGroups(ctx context.Context, s configstore.ConfigStore) (*rotation.Settings, int64, error) {
	var row tables.TableRotationGroupsConfig
	if err := s.DB().WithContext(ctx).First(&row, "id = ?", rotationGroupsConfigRowID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &rotation.Settings{}, 0, nil
		}
		return nil, 0, err
	}
	settings := &rotation.Settings{}
	if row.RulesJSON != "" {
		if err := json.Unmarshal([]byte(row.RulesJSON), settings); err != nil {
			return nil, 0, fmt.Errorf("rotation groups config: %w", err)
		}
	}
	if err := rotation.ValidateSettings(*settings); err != nil {
		return nil, 0, err
	}
	if data, err := json.Marshal(settings); err == nil && string(data) != row.RulesJSON {
		_ = SetRotationGroups(ctx, s, settings)
		if refreshed, version, rerr := readRotationGroupsRow(ctx, s); rerr == nil {
			return refreshed, version, nil
		}
	}
	return settings, row.Version, nil
}

func readRotationGroupsRow(ctx context.Context, s configstore.ConfigStore) (*rotation.Settings, int64, error) {
	var row tables.TableRotationGroupsConfig
	if err := s.DB().WithContext(ctx).First(&row, "id = ?", rotationGroupsConfigRowID).Error; err != nil {
		return nil, 0, err
	}
	settings := &rotation.Settings{}
	if row.RulesJSON != "" {
		if err := json.Unmarshal([]byte(row.RulesJSON), settings); err != nil {
			return nil, 0, fmt.Errorf("rotation groups config: %w", err)
		}
	}
	if err := rotation.ValidateSettings(*settings); err != nil {
		return nil, 0, err
	}
	return settings, row.Version, nil
}

// SetRotationGroups replaces the stored document. It is a compare-and-swap
// that re-reads and retries on conflict, so concurrent writers serialize
// instead of losing updates; callers that need to detect the conflict use
// SetRotationGroupsCAS directly.
func SetRotationGroups(ctx context.Context, s configstore.ConfigStore, settings *rotation.Settings) error {
	for attempt := 0; attempt < 5; attempt++ {
		_, version, err := readRotationGroupsRow(ctx, s)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		err = SetRotationGroupsCAS(ctx, s, settings, version)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrRotationGroupsConflict) {
			return err
		}
	}
	return ErrRotationGroupsConflict
}

// SetRotationGroupsCAS replaces the document only when its stored version is
// still expectedVersion (0 when no row exists yet), bumping the version.
// A mismatch returns ErrRotationGroupsConflict and writes nothing.
func SetRotationGroupsCAS(ctx context.Context, s configstore.ConfigStore, settings *rotation.Settings, expectedVersion int64) error {
	if err := rotation.ValidateSettings(*settings); err != nil {
		return err
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal rotation groups config: %w", err)
	}
	return s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row tables.TableRotationGroupsConfig
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", rotationGroupsConfigRowID).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if expectedVersion != 0 {
				return ErrRotationGroupsConflict
			}
			return tx.Create(&tables.TableRotationGroupsConfig{
				ID:        rotationGroupsConfigRowID,
				RulesJSON: string(data),
				Version:   1,
				UpdatedAt: time.Now().UTC(),
			}).Error
		case err != nil:
			return err
		}
		if row.Version != expectedVersion {
			return ErrRotationGroupsConflict
		}
		result := tx.Model(&tables.TableRotationGroupsConfig{}).
			Where("id = ? AND version = ?", rotationGroupsConfigRowID, expectedVersion).
			Updates(map[string]any{
				"rules_json": string(data),
				"version":    expectedVersion + 1,
				"updated_at": time.Now().UTC(),
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrRotationGroupsConflict
		}
		return nil
	})
}
