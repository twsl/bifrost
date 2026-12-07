package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"

	"github.com/maximhq/bifrost/framework/configstore"
	ossHandlers "github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/valyala/fasthttp"
)

type fakeRotationGroupsManager struct {
	settings []rotation.Settings
	err      error
}

func (m *fakeRotationGroupsManager) Reload(settings rotation.Settings) error {
	if m.err != nil {
		return m.err
	}
	m.settings = append(m.settings, settings)
	return nil
}

func newRotationGroupsTestHandler(t *testing.T) (*RotationGroupsHandler, *fakeRotationGroupsManager, configstore.ConfigStore) {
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
	manager := &fakeRotationGroupsManager{}
	h, err := NewRotationGroupsHandler(manager, store)
	require.NoError(t, err)
	return h, manager, store
}

func rotationCtx(body, model string) *fasthttp.RequestCtx {
	var req fasthttp.Request
	req.SetBodyString(body)
	ctx := &fasthttp.RequestCtx{}
	ctx.Init(&req, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}, nil)
	if model != "" {
		ctx.SetUserValue("model", model)
	}
	return ctx
}

const testRotationRuleJSON = `{
	"model": "team-flash", "strategy": "ordered",
	"groups": [{
		"name": "opencode", "strategy": "ordered", "weight": 0.9,
		"members": [{"provider": "opencode-go", "model": "flash", "key_name": "sub-1", "weight": 1}]
	}]
}`

func TestRotationGroupsHandlerCRUD(t *testing.T) {
	h, manager, store := newRotationGroupsTestHandler(t)

	create := rotationCtx(testRotationRuleJSON, "")
	h.create(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))
	var created rotation.Rule
	require.NoError(t, json.Unmarshal(create.Response.Body(), &created))
	require.Equal(t, "team-flash", created.Model)
	require.Len(t, manager.settings, 1)

	list := rotationCtx("", "")
	h.list(list)
	var listed struct {
		Rules []rotation.Rule `json:"rules"`
		Count int             `json:"count"`
	}
	require.NoError(t, json.Unmarshal(list.Response.Body(), &listed))
	require.Equal(t, 1, listed.Count)

	updateBody := `{"model":"team-flash","strategy":"weighted","groups":[{"name":"deepseek","strategy":"weighted","weight":1,"members":[{"provider":"deepseek","model":"chat","weight":1}]}]}`
	update := rotationCtx(updateBody, "team-flash")
	h.update(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))

	remove := rotationCtx("", "team-flash")
	h.delete(remove)
	require.Equal(t, fasthttp.StatusOK, remove.Response.StatusCode(), string(remove.Response.Body()))
	settings, err := editionstore.GetRotationGroups(context.Background(), store)
	require.NoError(t, err)
	require.Empty(t, settings.Rules)
	require.Len(t, manager.settings, 3)
}

func TestRotationGroupsHandlerRejectsDuplicatesAndInvalidRules(t *testing.T) {
	h, _, _ := newRotationGroupsTestHandler(t)
	first := rotationCtx(testRotationRuleJSON, "")
	h.create(first)
	require.Equal(t, fasthttp.StatusOK, first.Response.StatusCode())

	duplicate := rotationCtx(testRotationRuleJSON, "")
	h.create(duplicate)
	require.Equal(t, fasthttp.StatusConflict, duplicate.Response.StatusCode(), string(duplicate.Response.Body()))

	invalid := rotationCtx(`{"model":"bad","strategy":"weighted","groups":[]}`, "")
	h.create(invalid)
	require.Equal(t, fasthttp.StatusBadRequest, invalid.Response.StatusCode(), string(invalid.Response.Body()))

	missing := rotationCtx(testRotationRuleJSON, "does-not-exist")
	h.update(missing)
	require.Equal(t, fasthttp.StatusNotFound, missing.Response.StatusCode(), string(missing.Response.Body()))
}

func TestRotationGroupsHandlerReloadFailureIsSavedNotApplied(t *testing.T) {
	h, manager, _ := newRotationGroupsTestHandler(t)
	manager.err = errors.New("reload failed")
	ctx := rotationCtx(testRotationRuleJSON, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusInternalServerError, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.Contains(t, string(ctx.Response.Body()), ossHandlers.SavedNotAppliedCode)
}

func TestRotationGroupsHandlerReadBackFailureIsSavedNotApplied(t *testing.T) {
	h, _, store := newRotationGroupsTestHandler(t)
	// A row this version cannot decode makes the post-write read-back fail.
	require.NoError(t, store.DB().Exec(
		"INSERT INTO rotation_groups_config (id, rules_json, updated_at) VALUES (1, ?, datetime('now'))",
		`{"rules":`,
	).Error)
	ctx := rotationCtx(testRotationRuleJSON, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusInternalServerError, ctx.Response.StatusCode(), string(ctx.Response.Body()))
}

func TestRotationGroupsHandlerRequiresDependencies(t *testing.T) {
	_, err := NewRotationGroupsHandler(nil, nil)
	require.ErrorIs(t, err, ossHandlers.ErrMissingDependency)
	_, err = NewRotationGroupsHandler(&fakeRotationGroupsManager{}, nil)
	require.ErrorIs(t, err, ossHandlers.ErrMissingDependency)
}

var _ = tables.TableRotationGroupsConfig{}
