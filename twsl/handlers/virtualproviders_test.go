package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	ossHandlers "github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/valyala/fasthttp"
)

type fakeVirtualProvidersManager struct {
	settings []rotation.Settings
	err      error
	limits   map[string][]rotation.EntryLimit
}

func (m *fakeVirtualProvidersManager) Limits(*schemas.BifrostContext, []rotation.VirtualProvider) map[string][]rotation.EntryLimit {
	return m.limits
}

func (m *fakeVirtualProvidersManager) Reload(settings rotation.Settings) error {
	if m.err != nil {
		return m.err
	}
	m.settings = append(m.settings, settings)
	return nil
}

func newVirtualProvidersTestHandler(t *testing.T) (*VirtualProvidersHandler, *fakeVirtualProvidersManager, configstore.ConfigStore) {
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
	manager := &fakeVirtualProvidersManager{}
	h, err := NewVirtualProvidersHandler(manager, store)
	require.NoError(t, err)
	return h, manager, store
}

func virtualProviderCtx(body, name string) *fasthttp.RequestCtx {
	var req fasthttp.Request
	req.SetBodyString(body)
	ctx := &fasthttp.RequestCtx{}
	ctx.Init(&req, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}, nil)
	if name != "" {
		ctx.SetUserValue("name", name)
	}
	return ctx
}

const testVirtualProviderJSON = `{
	"name": "team-flash", "strategy": "ordered",
	"entries": [{
		"type": "group", "name": "opencode", "strategy": "ordered", "weight": 0.9,
		"members": [{"provider": "opencode-go", "model": "flash", "key_name": "sub-1", "weight": 1}]
	}]
}`

func TestVirtualProvidersHandlerCRUD(t *testing.T) {
	h, manager, store := newVirtualProvidersTestHandler(t)

	create := virtualProviderCtx(testVirtualProviderJSON, "")
	h.create(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))
	var created rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(create.Response.Body(), &created))
	require.Equal(t, "team-flash", created.Name)
	require.Len(t, created.Entries, 1)
	require.NotEmpty(t, created.Entries[0].ID, "validation fills entry IDs before the write")
	require.Len(t, manager.settings, 1)

	list := virtualProviderCtx("", "")
	h.list(list)
	require.Equal(t, fasthttp.StatusOK, list.Response.StatusCode())
	var listed struct {
		Providers []rotation.VirtualProvider `json:"providers"`
		Count     int                        `json:"count"`
	}
	require.NoError(t, json.Unmarshal(list.Response.Body(), &listed))
	require.Equal(t, 1, listed.Count)

	// An empty provider is valid: a freshly registered provider has no entries yet.
	updateBody := `{"name":"team-flash","strategy":"weighted","entries":[{"type":"model","weight":1,"provider":"deepseek","model":"chat"}]}`
	update := virtualProviderCtx(updateBody, "team-flash")
	h.update(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))
	var updated rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(update.Response.Body(), &updated))
	require.Equal(t, rotation.StrategyWeighted, updated.Strategy)

	remove := virtualProviderCtx("", "team-flash")
	h.delete(remove)
	require.Equal(t, fasthttp.StatusOK, remove.Response.StatusCode(), string(remove.Response.Body()))
	require.JSONEq(t, `{"status":"success"}`, string(remove.Response.Body()))
	settings, err := editionstore.GetRotationGroups(context.Background(), store)
	require.NoError(t, err)
	require.Empty(t, settings.Providers)
	require.Len(t, manager.settings, 3)
}

func TestVirtualProvidersHandlerAcceptsEmptyProvider(t *testing.T) {
	h, _, _ := newVirtualProvidersTestHandler(t)
	create := virtualProviderCtx(`{"name":"fresh"}`, "")
	h.create(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))
}

func TestVirtualProvidersHandlerRejectsConflictsAndInvalidProviders(t *testing.T) {
	h, _, store := newVirtualProvidersTestHandler(t)
	first := virtualProviderCtx(testVirtualProviderJSON, "")
	h.create(first)
	require.Equal(t, fasthttp.StatusOK, first.Response.StatusCode())

	duplicate := virtualProviderCtx(testVirtualProviderJSON, "")
	h.create(duplicate)
	require.Equal(t, fasthttp.StatusConflict, duplicate.Response.StatusCode(), string(duplicate.Response.Body()))

	standard := virtualProviderCtx(`{"name":"openai"}`, "")
	h.create(standard)
	require.Equal(t, fasthttp.StatusConflict, standard.Response.StatusCode(), string(standard.Response.Body()))

	require.NoError(t, store.AddProvider(context.Background(), "my-provider", configstore.ProviderConfig{}))
	configured := virtualProviderCtx(`{"name":"my-provider"}`, "")
	h.create(configured)
	require.Equal(t, fasthttp.StatusConflict, configured.Response.StatusCode(), string(configured.Response.Body()))

	invalidName := virtualProviderCtx(`{"name":"bad/name"}`, "")
	h.create(invalidName)
	require.Equal(t, fasthttp.StatusBadRequest, invalidName.Response.StatusCode(), string(invalidName.Response.Body()))

	invalidEntry := virtualProviderCtx(`{"name":"bad","entries":[{"type":"group","name":"g","weight":1,"members":[]}]}`, "")
	h.create(invalidEntry)
	require.Equal(t, fasthttp.StatusBadRequest, invalidEntry.Response.StatusCode(), string(invalidEntry.Response.Body()))

	missing := virtualProviderCtx(testVirtualProviderJSON, "does-not-exist")
	h.update(missing)
	require.Equal(t, fasthttp.StatusNotFound, missing.Response.StatusCode(), string(missing.Response.Body()))

	renamed := virtualProviderCtx(`{"name":"other"}`, "team-flash")
	h.update(renamed)
	require.Equal(t, fasthttp.StatusBadRequest, renamed.Response.StatusCode(), string(renamed.Response.Body()))

	deleteMissing := virtualProviderCtx("", "does-not-exist")
	h.delete(deleteMissing)
	require.Equal(t, fasthttp.StatusNotFound, deleteMissing.Response.StatusCode(), string(deleteMissing.Response.Body()))
}

func TestVirtualProvidersHandlerListsLegacyDocument(t *testing.T) {
	h, _, store := newVirtualProvidersTestHandler(t)
	require.NoError(t, store.DB().Exec(
		"INSERT INTO rotation_groups_config (id, rules_json, updated_at) VALUES (1, ?, datetime('now'))",
		`{"rules":[{"model":"team-flash","strategy":"ordered","groups":[{"name":"opencode","strategy":"ordered","weight":1,"members":[{"provider":"opencode-go","model":"flash","key_name":"sub-1","weight":1}]}]}]}`,
	).Error)
	list := virtualProviderCtx("", "")
	h.list(list)
	require.Equal(t, fasthttp.StatusOK, list.Response.StatusCode(), string(list.Response.Body()))
	var listed struct {
		Providers []rotation.VirtualProvider `json:"providers"`
	}
	require.NoError(t, json.Unmarshal(list.Response.Body(), &listed))
	require.Len(t, listed.Providers, 1)
	require.Equal(t, "team-flash", listed.Providers[0].Name)
	require.Equal(t, rotation.EntryTypeGroup, listed.Providers[0].Entries[0].Type)
}

func TestVirtualProvidersHandlerReloadFailureIsSavedNotApplied(t *testing.T) {
	h, manager, _ := newVirtualProvidersTestHandler(t)
	manager.err = errors.New("reload failed")
	ctx := virtualProviderCtx(testVirtualProviderJSON, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusInternalServerError, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.Contains(t, string(ctx.Response.Body()), ossHandlers.SavedNotAppliedCode)
}

func TestVirtualProvidersHandlerReadBackFailureIsSavedNotApplied(t *testing.T) {
	h, _, store := newVirtualProvidersTestHandler(t)
	// A row this version cannot decode makes the post-write read-back fail.
	require.NoError(t, store.DB().Exec(
		"INSERT INTO rotation_groups_config (id, rules_json, updated_at) VALUES (1, ?, datetime('now'))",
		`{"providers":`,
	).Error)
	ctx := virtualProviderCtx("", "")
	_, ok := h.saved(ctx, "Virtual provider created")
	require.False(t, ok)
	require.Equal(t, fasthttp.StatusInternalServerError, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.Contains(t, string(ctx.Response.Body()), ossHandlers.SavedNotAppliedCode)
}

func TestVirtualProvidersHandlerRequiresDependencies(t *testing.T) {
	_, err := NewVirtualProvidersHandler(nil, nil)
	require.ErrorIs(t, err, ossHandlers.ErrMissingDependency)
	_, err = NewVirtualProvidersHandler(&fakeVirtualProvidersManager{}, nil)
	require.ErrorIs(t, err, ossHandlers.ErrMissingDependency)
}
