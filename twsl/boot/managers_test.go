package boot

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/framework/livestore/livestoretest"
	"github.com/maximhq/bifrost/framework/livestore/registry"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

// usageBudgetManagersFixture builds the edition managers over a sqlite config
// store and a live store holding opencode-go with keys key-a and key-b. The
// provider switch is off in the database and in memory while the policy turns
// the provider on, so after a removal the provider reads on again from the
// policy. Key switches are off for key-a, key-b and key-other (a key of another
// provider, which must survive a removal).
func usageBudgetManagersFixture(t *testing.T, withClient bool) (*Managers, *bifrostServer.BifrostHTTPServer, *usagebudget.Plugin, *gorm.DB) {
	t.Helper()
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, bifrost.NewDefaultLogger(schemas.LogLevelError))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	db := store.DB()
	require.NoError(t, migrations.RegisterUsageBudgetTable(ctx, db))
	require.NoError(t, db.Create(&tables.UsageBudgetProviderPreference{Provider: "opencode-go", Enabled: false}).Error)
	for _, id := range []string{"key-a", "key-b", "key-other"} {
		require.NoError(t, db.Create(&tables.UsageBudgetPreference{KeyID: id, Enabled: false}).Error)
	}

	live := livestoretest.New(t)
	keyA := &registry.ProviderKey{Provider: schemas.OpencodeGo, Order: 1, Key: schemas.Key{ID: "key-a", Name: "alpha"}}
	keyB := &registry.ProviderKey{Provider: schemas.OpencodeGo, Order: 2, Key: schemas.Key{ID: "key-b", Name: "beta"}}
	require.NoError(t, live.LoadRecords(ctx, []livestore.Record{
		livestore.Rec(live.Collections.Providers, &registry.Provider{Name: schemas.OpencodeGo}),
		livestore.Rec(live.Collections.ProviderKeys, keyA),
		livestore.Rec(live.Collections.ProviderKeys, keyB),
	}))
	cfg := &lib.Config{LiveStore: live, ConfigStore: store}
	plugin, err := usagebudget.Init(ctx, live, nil, usagebudget.Settings{
		Providers: map[schemas.ModelProvider]usagebudget.Policy{schemas.OpencodeGo: {Enabled: true}},
	}, map[string]bool{"key-a": false, "key-b": false, "key-other": false},
		map[string]bool{"opencode-go": false}, true, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = plugin.Cleanup() })

	server := &bifrostServer.BifrostHTTPServer{Config: cfg, Ctx: schemas.NewBifrostContext(ctx, time.Time{})}
	if withClient {
		bifrostServer.SetLogger(bifrost.NewDefaultLogger(schemas.LogLevelError))
		client, err := bifrost.Init(ctx, schemas.BifrostConfig{
			Account: lib.NewBaseAccount(cfg),
			Logger:  bifrost.NewDefaultLogger(schemas.LogLevelError),
		})
		require.NoError(t, err)
		t.Cleanup(client.Shutdown)
		server.Client = client
	}
	m := NewManagers(server, &Edition{usageBudget: plugin})
	return m, server, plugin, db
}

func usageBudgetRowCount(t *testing.T, db *gorm.DB, model any, where string, args ...any) int64 {
	t.Helper()
	var count int64
	require.NoError(t, db.Model(model).Where(where, args...).Count(&count).Error)
	return count
}

func TestManagersRemoveProviderForgetsUsageBudgetPreferences(t *testing.T) {
	m, _, plugin, db := usageBudgetManagersFixture(t, true)
	before, err := plugin.Preview("key-a", schemas.OpencodeGo), error(nil)
	require.NoError(t, err)
	require.False(t, before.ProviderEnabled)

	require.NoError(t, m.RemoveProvider(t.Context(), schemas.OpencodeGo))

	require.Zero(t, usageBudgetRowCount(t, db, &tables.UsageBudgetProviderPreference{}, "provider = ?", "opencode-go"))
	require.Zero(t, usageBudgetRowCount(t, db, &tables.UsageBudgetPreference{}, "key_id IN ?", []string{"key-a", "key-b"}))
	require.Equal(t, int64(1), usageBudgetRowCount(t, db, &tables.UsageBudgetPreference{}, "key_id = ?", "key-other"))

	after := plugin.Preview("key-a", schemas.OpencodeGo)
	require.True(t, after.ProviderEnabled, "provider switch should fall back to the policy")
	require.True(t, after.Enabled, "key switch should fall back to its default")
	require.False(t, plugin.Preview("key-other", schemas.OpencodeGo).Enabled, "a key of another provider keeps its switch")
}

func TestManagersRemoveProviderReportsFailedCleanupAsSavedNotApplied(t *testing.T) {
	m, _, plugin, db := usageBudgetManagersFixture(t, true)
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:usage_budget_provider_delete", func(tx *gorm.DB) {
		if tx.Statement.Table == (tables.UsageBudgetProviderPreference{}).TableName() {
			_ = tx.AddError(errors.New("delete unavailable"))
		}
	}))

	err := m.RemoveProvider(t.Context(), schemas.OpencodeGo)
	var saved *lib.SavedNotAppliedError
	require.True(t, errors.As(err, &saved), "got %v", err)
	require.True(t, lib.IsSavedNotApplied(err))
	require.Equal(t, int64(1), usageBudgetRowCount(t, db, &tables.UsageBudgetProviderPreference{}, "provider = ?", "opencode-go"))
	require.False(t, plugin.Preview("key-a", schemas.OpencodeGo).Enabled, "memory keeps the switch when its delete failed")
}

func TestManagersOnKeyDeletedForgetsKeyPreference(t *testing.T) {
	m, _, plugin, db := usageBudgetManagersFixture(t, false)
	// The provider is on, so a key's own switch decides its state.
	plugin.SetProviderPreference(string(schemas.OpencodeGo), true)
	require.False(t, plugin.Preview("key-a", schemas.OpencodeGo).Enabled)

	// Without a model catalog the server's key handling reports that it is
	// missing; the preference cleanup still runs first.
	err := m.OnKeyDeleted(t.Context(), schemas.OpencodeGo, "key-a")
	require.ErrorContains(t, err, "model catalog not found")
	require.Zero(t, usageBudgetRowCount(t, db, &tables.UsageBudgetPreference{}, "key_id = ?", "key-a"))
	require.Equal(t, int64(1), usageBudgetRowCount(t, db, &tables.UsageBudgetPreference{}, "key_id = ?", "key-b"))
	require.True(t, plugin.Preview("key-a", schemas.OpencodeGo).Enabled, "the key's switch is gone from memory")
}

func TestManagersOnKeyDeletedReportsFailedCleanupAsSavedNotApplied(t *testing.T) {
	m, _, plugin, db := usageBudgetManagersFixture(t, false)
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:usage_budget_key_delete", func(tx *gorm.DB) {
		if tx.Statement.Table == (tables.UsageBudgetPreference{}).TableName() {
			_ = tx.AddError(errors.New("delete unavailable"))
		}
	}))

	err := m.OnKeyDeleted(t.Context(), schemas.OpencodeGo, "key-a")
	require.True(t, lib.IsSavedNotApplied(err), "got %v", err)
	require.Equal(t, int64(1), usageBudgetRowCount(t, db, &tables.UsageBudgetPreference{}, "key_id = ?", "key-a"))
	require.False(t, plugin.Preview("key-a", schemas.OpencodeGo).Enabled, "memory keeps the switch when its delete failed")
}

func TestManagersWithoutUsageBudgetPluginOnlyCallsThrough(t *testing.T) {
	s := &bifrostServer.BifrostHTTPServer{Config: &lib.Config{LiveStore: livestoretest.Loaded(t)}}
	m := NewManagers(s, &Edition{})
	err := m.OnKeyDeleted(t.Context(), schemas.OpencodeGo, "key-a")
	require.ErrorContains(t, err, "model catalog not found")
	require.False(t, lib.IsSavedNotApplied(err))
}

func TestManagersCustomPluginNamesComeFromTheEdition(t *testing.T) {
	edition := &Edition{}
	edition.register("edition-plugin", nil, schemas.PluginPlacementPostBuiltin, 1)
	m := NewManagers(&bifrostServer.BifrostHTTPServer{}, edition)
	require.Equal(t, []string{"edition-plugin"}, m.CustomPluginNames())
	require.Nil(t, NewManagers(&bifrostServer.BifrostHTTPServer{}, nil).CustomPluginNames())
}
