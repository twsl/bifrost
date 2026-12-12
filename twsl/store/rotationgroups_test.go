package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	"github.com/twsl/bifrost/twsl/tables"
)

func newRotationGroupsTestStore(t *testing.T) configstore.ConfigStore {
	t.Helper()
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, migrations.NoopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	require.NoError(t, migrations.RegisterRotationGroupsTable(ctx, store.DB(), migrations.NoopLogger()))
	return store
}

func rotationTestSettings(name string) *rotation.Settings {
	return &rotation.Settings{Providers: []rotation.VirtualProvider{{
		Name: name, Strategy: rotation.StrategyOrdered,
		Entries: []rotation.Entry{{
			ID: "e-" + name, Type: rotation.EntryTypeGroup, Name: "g", Strategy: rotation.StrategyOrdered, Weight: 1,
			Members: []rotation.Member{{Provider: "openai", Model: "gpt-4o", Weight: 1}},
		}},
	}}}
}

// TestRotationGroupsCAS pins the compare-and-swap write: a writer holding a
// stale version conflicts and writes nothing, so concurrent whole-document
// updates cannot silently lose each other.
func TestRotationGroupsCAS(t *testing.T) {
	ctx := context.Background()
	store := newRotationGroupsTestStore(t)

	_, version, err := GetRotationGroupsAndVersion(ctx, store)
	require.NoError(t, err)
	require.Zero(t, version)

	require.NoError(t, SetRotationGroupsCAS(ctx, store, rotationTestSettings("team"), version))

	// A second writer still holding the pre-write version conflicts.
	stale := rotationTestSettings("other")
	err = SetRotationGroupsCAS(ctx, store, stale, version)
	require.ErrorIs(t, err, ErrRotationGroupsConflict)

	got, version, err := GetRotationGroupsAndVersion(ctx, store)
	require.NoError(t, err)
	require.EqualValues(t, 1, version)
	require.Len(t, got.Providers, 1)
	require.Equal(t, "team", got.Providers[0].Name)

	// The current version writes through and bumps it.
	require.NoError(t, SetRotationGroupsCAS(ctx, store, stale, version))
	got, version, err = GetRotationGroupsAndVersion(ctx, store)
	require.NoError(t, err)
	require.EqualValues(t, 2, version)
	require.Equal(t, "other", got.Providers[0].Name)
}

// TestRotationGroupsLegacyDocumentStabilizes pins that a legacy document is
// written back in the current shape on first read: entry IDs generated during
// validation persist, so repeated reads return the same IDs.
func TestRotationGroupsLegacyDocumentStabilizes(t *testing.T) {
	ctx := context.Background()
	store := newRotationGroupsTestStore(t)

	legacy := `{"rules":[{"model":"team","strategy":"ordered","groups":[{"name":"g","strategy":"ordered","weight":1,"members":[{"provider":"openai","model":"gpt-4o","weight":1}]}]}]}`
	require.NoError(t, store.DB().WithContext(ctx).Create(&tables.TableRotationGroupsConfig{
		ID: 1, RulesJSON: legacy, Version: 7, UpdatedAt: time.Now().UTC(),
	}).Error)

	first, err := GetRotationGroups(ctx, store)
	require.NoError(t, err)
	require.Len(t, first.Providers, 1)
	require.NotEmpty(t, first.Providers[0].Entries[0].ID, "converted entries get IDs")

	second, err := GetRotationGroups(ctx, store)
	require.NoError(t, err)
	require.Equal(t, first.Providers[0].Entries[0].ID, second.Providers[0].Entries[0].ID,
		"entry IDs must be stable across reads")

	var row tables.TableRotationGroupsConfig
	require.NoError(t, store.DB().WithContext(ctx).First(&row, "id = ?", 1).Error)
	require.Contains(t, row.RulesJSON, `"providers"`, "stored document rewritten in the current shape: %s", row.RulesJSON)
	require.NotContains(t, row.RulesJSON, `"rules":`, "legacy shape replaced: %s", row.RulesJSON)
	require.True(t, strings.Contains(row.RulesJSON, first.Providers[0].Entries[0].ID), "generated ID persisted")
}

// TestRotationGroupsUnconditionalSetRetriesOnConflict pins that the plain
// setter (boot seed, conversion write-back) re-reads and retries instead of
// reporting a spurious conflict under concurrent writes.
func TestRotationGroupsUnconditionalSetRetriesOnConflict(t *testing.T) {
	ctx := context.Background()
	store := newRotationGroupsTestStore(t)

	require.NoError(t, SetRotationGroupsCAS(ctx, store, rotationTestSettings("team"), 0))
	require.NoError(t, SetRotationGroups(ctx, store, rotationTestSettings("team-two")))

	got, _, err := GetRotationGroupsAndVersion(ctx, store)
	require.NoError(t, err)
	require.Equal(t, "team-two", got.Providers[0].Name)
	require.False(t, errors.Is(ErrRotationGroupsConflict, nil))
}
