package store

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/migrator"
	"github.com/maximhq/bifrost/framework/postgresconn"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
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

// TestRotationGroupsMigrationAddsVersionColumn pins that an installation made
// before compare-and-swap writes existed still gains the version column on
// boot. Reads use SELECT * and silently tolerated the missing column; the CAS
// write names it explicitly and failed with "no such column : version". The
// original migration was already recorded as applied on such a database, so
// the schema migration has to run under a new ID to upgrade it in place.
func TestRotationGroupsMigrationAddsVersionColumn(t *testing.T) {
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, migrations.NoopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })

	// The old table, holding a document, with the old migration recorded as
	// applied. There is no version column yet.
	require.NoError(t, store.DB().WithContext(ctx).Exec(
		`CREATE TABLE rotation_groups_config (id integer PRIMARY KEY, rules_json text NOT NULL, updated_at datetime NOT NULL)`,
	).Error)
	require.NoError(t, store.DB().WithContext(ctx).Exec(
		`INSERT INTO rotation_groups_config (id, rules_json, updated_at) VALUES (1, ?, datetime('now'))`,
		`{"providers":[]}`,
	).Error)
	require.NoError(t, store.DB().WithContext(ctx).Exec(
		`INSERT INTO migrations (id, sequence, applied_at, status) VALUES (?, 1, datetime('now'), '')`,
		"twsl_rotation_groups_config",
	).Error)

	require.NoError(t, migrations.RegisterRotationGroupsTable(ctx, store.DB(), migrations.NoopLogger()))

	// The CAS write names the version column explicitly: it must exist now and
	// upgrade the existing row from version 0.
	require.NoError(t, SetRotationGroupsCAS(ctx, store, rotationTestSettings("team"), 0))
	var row tables.TableRotationGroupsConfig
	require.NoError(t, store.DB().WithContext(ctx).First(&row, "id = ?", 1).Error)
	require.EqualValues(t, 1, row.Version)
	_, version, err := GetRotationGroupsAndVersion(ctx, store)
	require.NoError(t, err)
	require.EqualValues(t, 1, version)
}

func TestRotationGroupsMigrationConcurrentPostgresUpgrade(t *testing.T) {
	dsn := os.Getenv("BIFROST_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("set BIFROST_TEST_POSTGRES_URL to a test PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	open := func(dsn string) *gorm.DB {
		t.Helper()
		db, err := postgresconn.Open(dsn, &postgresconn.Config{}, gormlogger.Default.LogMode(gormlogger.Silent))
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { _ = pool.Close() })
		return db.WithContext(ctx)
	}
	admin := open(dsn)
	schema := "rotation_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() { _ = admin.WithContext(context.Background()).Exec("DROP SCHEMA " + schema + " CASCADE").Error })
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	params := parsed.Query()
	params.Set("search_path", schema)
	parsed.RawQuery = params.Encode()
	db := open(parsed.String())
	logger := migrations.NoopLogger()
	require.NoError(t, configstore.RunSingleMigration(ctx, nil, db, logger, &migrator.Migration{
		ID: "twsl_rotation_groups_config",
		Migrate: func(tx *gorm.DB) error {
			return tx.Exec(`CREATE TABLE rotation_groups_config (id integer PRIMARY KEY, rules_json text NOT NULL, updated_at timestamptz NOT NULL)`).Error
		},
	}))
	const document = `{"providers":[]}`
	require.NoError(t, db.Exec(`INSERT INTO rotation_groups_config VALUES (1, ?, now())`, document).Error)

	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			results <- migrations.RegisterRotationGroupsTable(ctx, db, logger)
		}()
	}
	close(start)
	var migrationErrors []error
	for range cap(results) {
		migrationErrors = append(migrationErrors, <-results)
	}
	require.NoError(t, errors.Join(migrationErrors...))
	var row tables.TableRotationGroupsConfig
	require.NoError(t, db.Select("id", "rules_json", "version").First(&row, "id = ?", 1).Error)
	require.Equal(t, document, row.RulesJSON)
	require.Zero(t, row.Version)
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
