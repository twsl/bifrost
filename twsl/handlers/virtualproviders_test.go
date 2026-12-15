package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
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

type fakeVirtualProvidersCatalog struct {
	providers []schemas.ModelProvider
	models    map[schemas.ModelProvider][]string
	virtual   map[schemas.ModelProvider]bool
}

func (f *fakeVirtualProvidersCatalog) ConfiguredProviders() []schemas.ModelProvider {
	return f.providers
}
func (f *fakeVirtualProvidersCatalog) GetModelsForProvider(provider schemas.ModelProvider) []string {
	return f.models[provider]
}
func (f *fakeVirtualProvidersCatalog) IsVirtualProvider(provider schemas.ModelProvider) bool {
	return f.virtual[provider]
}

// sharedCatalog serves gpt-4o from two providers, one model from one only, and
// a virtual provider whose models must never be proposed as sources.
func sharedCatalog() *fakeVirtualProvidersCatalog {
	return &fakeVirtualProvidersCatalog{
		providers: []schemas.ModelProvider{"openai", "anthropic", "team-flash"},
		models: map[schemas.ModelProvider][]string{
			"openai":     {"gpt-4o", "only-openai"},
			"anthropic":  {"gpt-4o"},
			"team-flash": {"gpt-4o"},
		},
		virtual: map[schemas.ModelProvider]bool{"team-flash": true},
	}
}

func newVirtualProvidersTestHandler(t *testing.T) (*VirtualProvidersHandler, *fakeVirtualProvidersManager, configstore.ConfigStore) {
	t.Helper()
	return newVirtualProvidersTestHandlerWithCatalog(t, sharedCatalog())
}

func newVirtualProvidersTestHandlerWithCatalog(t *testing.T, catalog VirtualProvidersCatalog) (*VirtualProvidersHandler, *fakeVirtualProvidersManager, configstore.ConfigStore) {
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
	h, err := NewVirtualProvidersHandler(manager, store, catalog)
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
	_, err := NewVirtualProvidersHandler(nil, nil, nil)
	require.ErrorIs(t, err, ossHandlers.ErrMissingDependency)
	_, err = NewVirtualProvidersHandler(&fakeVirtualProvidersManager{}, nil, nil)
	require.ErrorIs(t, err, ossHandlers.ErrMissingDependency)
	// The catalog is optional: without one the handler still builds.
	_, err = NewVirtualProvidersHandler(&fakeVirtualProvidersManager{}, sharedCatalogStore(t), nil)
	require.NoError(t, err)
}

func sharedCatalogStore(t *testing.T) configstore.ConfigStore {
	t.Helper()
	_, _, store := newVirtualProvidersTestHandler(t)
	return store
}

func proposalCtx(query string) *fasthttp.RequestCtx {
	ctx := virtualProviderCtx("", "")
	for _, part := range strings.Split(query, "&") {
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		ctx.QueryArgs().Add(key, value)
	}
	return ctx
}

func TestVirtualProvidersHandlerAutoBlueprintCreateExpandsEntries(t *testing.T) {
	h, manager, _ := newVirtualProvidersTestHandler(t)
	for _, body := range []string{
		`{"name":"auto","blueprint":"auto"}`,
		`{"blueprint":"auto"}`, // no name: the blueprint proposes its own
	} {
		ctx := virtualProviderCtx(body, "")
		h.create(ctx)
		require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
		var created rotation.VirtualProvider
		require.NoError(t, json.Unmarshal(ctx.Response.Body(), &created))
		require.Equal(t, "auto", created.Name)
		require.Equal(t, rotation.BlueprintAuto, created.Blueprint)
		require.Equal(t, rotation.StrategyRoundRobin, created.Strategy)
		require.Len(t, created.Entries, 1, "only the shared gpt-4o, as one group entry")
		group := created.Entries[0]
		require.Equal(t, rotation.EntryTypeGroup, group.Type)
		require.Equal(t, "gpt-4o", group.Name)
		require.Equal(t, rotation.StrategyOrdered, group.Strategy)
		require.NotEmpty(t, group.ID)
		require.ElementsMatch(t, []string{"openai", "anthropic"}, []string{group.Members[0].Provider, group.Members[1].Provider})
		for _, member := range group.Members {
			require.Equal(t, map[string]string{"gpt-4o": "gpt-4o"}, member.Deployments)
		}
		// Clean up so the next body starts from an empty document.
		remove := virtualProviderCtx("", "auto")
		h.delete(remove)
		require.Equal(t, fasthttp.StatusOK, remove.Response.StatusCode(), string(remove.Response.Body()))
	}
	require.Len(t, manager.settings, 4)
}

func TestVirtualProvidersHandlerAutoBlueprintGroupsFreeModelsFirst(t *testing.T) {
	catalog := &fakeVirtualProvidersCatalog{
		providers: []schemas.ModelProvider{"openai", "anthropic"},
		models: map[schemas.ModelProvider][]string{
			"openai":    {"gpt-4o"},
			"anthropic": {"gpt-4o-free"},
		},
	}
	h, _, _ := newVirtualProvidersTestHandlerWithCatalog(t, catalog)
	// Round-robin is the default the blueprint proposes; a strategy the
	// write names replaces it.
	ctx := virtualProviderCtx(`{"name":"auto","blueprint":"auto","strategy":"ordered"}`, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	var created rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &created))
	require.Equal(t, rotation.StrategyOrdered, created.Strategy)
	require.Len(t, created.Entries, 1)
	group := created.Entries[0]
	require.Equal(t, rotation.EntryTypeGroup, group.Type)
	require.Equal(t, "gpt-4o", group.Name)
	require.Len(t, group.Members, 2)
	require.Equal(t, "anthropic", group.Members[0].Provider, "the free variant is placed first in its group")
	require.Equal(t, map[string]string{"gpt-4o": "gpt-4o-free"}, group.Members[0].Deployments)
	require.Equal(t, "openai", group.Members[1].Provider)
	require.Equal(t, map[string]string{"gpt-4o": "gpt-4o"}, group.Members[1].Deployments)
}

func TestVirtualProvidersHandlerAutoBlueprintGroupsSuppliedFlatEntries(t *testing.T) {
	h, _, _ := newVirtualProvidersTestHandler(t)
	body := `{"name":"auto","blueprint":"auto","strategy":"ordered","entries":[` +
		`{"type":"model","provider":"anthropic","model":"gpt-4o-free","deployments":{"gpt-4o":"gpt-4o-free"}},` +
		`{"type":"model","provider":"openai","model":"gpt-4o","deployments":{"gpt-4o":"gpt-4o"}}]}`
	ctx := virtualProviderCtx(body, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	var created rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &created))
	require.Len(t, created.Entries, 1, "the flat per-provider entries fold into one group")
	group := created.Entries[0]
	require.Equal(t, rotation.EntryTypeGroup, group.Type)
	require.Equal(t, "gpt-4o", group.Name)
	require.Len(t, group.Members, 2)
	require.Equal(t, "anthropic", group.Members[0].Provider, "the free variant stays first")
	require.Equal(t, map[string]string{"gpt-4o": "gpt-4o-free"}, group.Members[0].Deployments)
}

func TestVirtualProvidersHandlerAutoBlueprintKeepsSuppliedEntries(t *testing.T) {
	h, _, _ := newVirtualProvidersTestHandler(t)
	ctx := virtualProviderCtx(`{"name":"auto","blueprint":"auto","strategy":"ordered","entries":[{"type":"model","provider":"openai","model":"gpt-4o"}]}`, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	var created rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &created))
	require.Equal(t, rotation.StrategyOrdered, created.Strategy, "supplied entries keep the caller's strategy")
	require.Len(t, created.Entries, 1)
	require.Empty(t, created.Entries[0].Deployments)
}

func TestVirtualProvidersHandlerAutoBlueprintUpdateWithoutEntriesRebuilds(t *testing.T) {
	catalog := sharedCatalog()
	h, _, _ := newVirtualProvidersTestHandlerWithCatalog(t, catalog)
	ctx := virtualProviderCtx(`{"name":"auto","blueprint":"auto","strategy":"ordered"}`, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))

	// A second provider starts serving a new shared model, and collection changes.
	catalog.models["openai"] = append(catalog.models["openai"], "claude-sonnet")
	catalog.models["anthropic"] = append(catalog.models["anthropic"], "claude-sonnet")

	// Rebuilding an auto provider by clearing its entries takes the strategy
	// the write names.
	update := virtualProviderCtx(`{"name":"auto","blueprint":"auto","strategy":"ordered","entries":[]}`, "auto")
	h.update(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))
	var refreshed rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(update.Response.Body(), &refreshed))
	require.Equal(t, rotation.StrategyOrdered, refreshed.Strategy)
	require.Equal(t, rotation.BlueprintAuto, refreshed.Blueprint)
	require.Len(t, refreshed.Entries, 2, "the rebuild picks up the newly shared model")
	names := []string{refreshed.Entries[0].Name, refreshed.Entries[1].Name}
	require.ElementsMatch(t, []string{"gpt-4o", "claude-sonnet"}, names)
	for _, entry := range refreshed.Entries {
		require.Equal(t, rotation.EntryTypeGroup, entry.Type)
		require.Len(t, entry.Members, 2)
	}

	// A rebuild write that names no strategy takes the proposal default
	// round-robin, not the stored strategy.
	update = virtualProviderCtx(`{"name":"auto","blueprint":"auto","entries":[]}`, "auto")
	h.update(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))
	require.NoError(t, json.Unmarshal(update.Response.Body(), &refreshed))
	require.Equal(t, rotation.StrategyRoundRobin, refreshed.Strategy)
	require.Len(t, refreshed.Entries, 2)
}

func TestVirtualProvidersHandlerAutoBlueprintFailures(t *testing.T) {
	// No shared model names: nothing to propose.
	single := &fakeVirtualProvidersCatalog{
		providers: []schemas.ModelProvider{"openai"},
		models:    map[schemas.ModelProvider][]string{"openai": {"gpt-4o"}},
	}
	h, _, _ := newVirtualProvidersTestHandlerWithCatalog(t, single)
	ctx := virtualProviderCtx(`{"name":"auto","blueprint":"auto"}`, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), string(ctx.Response.Body()))

	// No catalog at all: the blueprint cannot build entries, but a provider
	// written with its own entries still saves.
	h, _, _ = newVirtualProvidersTestHandlerWithCatalog(t, nil)
	ctx = virtualProviderCtx(`{"name":"auto","blueprint":"auto"}`, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	ctx = virtualProviderCtx(`{"name":"auto","blueprint":"auto","entries":[{"type":"model","provider":"openai","model":"gpt-4o"}]}`, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))

	// An unknown blueprint is a validation error on create.
	ctx = virtualProviderCtx(`{"name":"other","blueprint":"cheapest"}`, "")
	h.create(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), string(ctx.Response.Body()))
}

func TestVirtualProvidersHandlerProposal(t *testing.T) {
	h, manager, store := newVirtualProvidersTestHandler(t)

	ctx := proposalCtx("blueprint=auto")
	h.proposal(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	var proposed rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &proposed))
	require.Equal(t, rotation.DefaultAutoProviderName, proposed.Name)
	require.Equal(t, rotation.StrategyRoundRobin, proposed.Strategy)
	require.Len(t, proposed.Entries, 1, "the shared gpt-4o as one group entry")
	require.Equal(t, rotation.EntryTypeGroup, proposed.Entries[0].Type)
	require.Len(t, proposed.Entries[0].Members, 2)
	// A proposal writes nothing and reloads nothing.
	require.Empty(t, manager.settings)
	settings, err := editionstore.GetRotationGroups(context.Background(), store)
	require.NoError(t, err)
	require.Empty(t, settings.Providers)

	ctx = proposalCtx("blueprint=auto&name=mine")
	h.proposal(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &proposed))
	require.Equal(t, "mine", proposed.Name)

	ctx = proposalCtx("blueprint=cheapest")
	h.proposal(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), string(ctx.Response.Body()))

	h, _, _ = newVirtualProvidersTestHandlerWithCatalog(t, nil)
	ctx = proposalCtx("blueprint=auto")
	h.proposal(ctx)
	require.Equal(t, fasthttp.StatusNotImplemented, ctx.Response.StatusCode(), string(ctx.Response.Body()))
}

func TestVirtualProvidersHandlerRefreshModelsRebuildsAutoProvider(t *testing.T) {
	catalog := sharedCatalog()
	h, manager, store := newVirtualProvidersTestHandlerWithCatalog(t, catalog)

	// The stored auto provider carries an edited, disabled gpt-4o group.
	body := `{"name":"auto","blueprint":"auto","strategy":"ordered","entries":[` +
		`{"id":"g1","type":"group","name":"gpt-4o","weight":3,"strategy":"weighted","enabled":false,"members":[` +
		`{"provider":"openai","model":"gpt-4o","key_name":"main","weight":5,"deployments":{"gpt-4o":"gpt-4o"}},` +
		`{"provider":"anthropic","model":"gpt-4o","weight":1,"deployments":{"gpt-4o":"gpt-4o"}}]}]}`
	create := virtualProviderCtx(body, "")
	h.create(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))

	// The catalog moves on: groq starts serving gpt-4o, and two providers now
	// share llama-3 under its stripped name.
	catalog.providers = append(catalog.providers, "groq")
	catalog.models["groq"] = []string{"gpt-4o", "llama-3"}
	catalog.models["openai"] = append(catalog.models["openai"], "llama-3")
	catalog.models["anthropic"] = append(catalog.models["anthropic"], "llama-3")

	ctx := virtualProviderCtx("", "auto")
	h.refreshModels(ctx)
	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))
	var refreshed rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &refreshed))
	require.Equal(t, rotation.StrategyOrdered, refreshed.Strategy, "the stored strategy survives a refresh")
	require.Len(t, refreshed.Entries, 2, "the merged gpt-4o group and the newly shared llama-3 group")

	group := refreshed.Entries[0]
	require.Equal(t, "g1", group.ID)
	require.Equal(t, "gpt-4o", group.Name)
	require.NotNil(t, group.Enabled)
	require.False(t, *group.Enabled, "a disabled entry stays disabled across a refresh")
	require.Equal(t, float64(3), group.Weight)
	require.Equal(t, rotation.StrategyWeighted, group.Strategy)
	require.Len(t, group.Members, 3, "the catalog's groq member joins the group")
	byProvider := map[string]rotation.Member{}
	for _, member := range group.Members {
		byProvider[member.Provider] = member
	}
	require.Contains(t, byProvider, "groq")
	require.Equal(t, float64(5), byProvider["openai"].Weight, "a surviving member keeps its edited weight")
	require.Equal(t, "main", byProvider["openai"].KeyName, "a surviving member keeps its key pin")

	latest := refreshed.Entries[1]
	require.Equal(t, rotation.EntryTypeGroup, latest.Type)
	require.Equal(t, "llama-3", latest.Name)
	require.Len(t, latest.Members, 3)
	require.True(t, latest.IsEnabled())

	// The refresh is stored and reloaded like any other write.
	settings, err := editionstore.GetRotationGroups(context.Background(), store)
	require.NoError(t, err)
	require.Len(t, settings.Providers, 1)
	require.Len(t, settings.Providers[0].Entries, 2)
	require.False(t, settings.Providers[0].Entries[0].IsEnabled())
	require.Len(t, manager.settings, 2, "create and refresh each reload once")
}

func TestVirtualProvidersHandlerRefreshModelsRejectsNonAutoAndMissing(t *testing.T) {
	h, _, _ := newVirtualProvidersTestHandler(t)
	create := virtualProviderCtx(testVirtualProviderJSON, "")
	h.create(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))

	manual := virtualProviderCtx("", "team-flash")
	h.refreshModels(manual)
	require.Equal(t, fasthttp.StatusBadRequest, manual.Response.StatusCode(), string(manual.Response.Body()))

	missing := virtualProviderCtx("", "does-not-exist")
	h.refreshModels(missing)
	require.Equal(t, fasthttp.StatusNotFound, missing.Response.StatusCode(), string(missing.Response.Body()))

	noCatalog, _, _ := newVirtualProvidersTestHandlerWithCatalog(t, nil)
	ctx := virtualProviderCtx("", "team-flash")
	noCatalog.refreshModels(ctx)
	require.Equal(t, fasthttp.StatusNotImplemented, ctx.Response.StatusCode(), string(ctx.Response.Body()))
}

func TestVirtualProvidersHandlerRefreshModelsKeepsEntriesWhenProposalEmpty(t *testing.T) {
	// No model name is shared between two providers, so a refresh has nothing
	// to propose and must fail without dropping the stored entries.
	catalog := &fakeVirtualProvidersCatalog{
		providers: []schemas.ModelProvider{"openai", "anthropic"},
		models: map[schemas.ModelProvider][]string{
			"openai":    {"gpt-4o"},
			"anthropic": {"claude-sonnet"},
		},
	}
	h, manager, store := newVirtualProvidersTestHandlerWithCatalog(t, catalog)
	body := `{"name":"auto","blueprint":"auto","strategy":"ordered","entries":[` +
		`{"id":"g1","type":"group","name":"gpt-4o","weight":1,"strategy":"ordered","members":[` +
		`{"provider":"openai","model":"gpt-4o","weight":1}]}]}`
	create := virtualProviderCtx(body, "")
	h.create(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))

	ctx := virtualProviderCtx("", "auto")
	h.refreshModels(ctx)
	require.Equal(t, fasthttp.StatusBadRequest, ctx.Response.StatusCode(), string(ctx.Response.Body()))

	settings, err := editionstore.GetRotationGroups(context.Background(), store)
	require.NoError(t, err)
	require.Len(t, settings.Providers, 1)
	require.Len(t, settings.Providers[0].Entries, 1, "the stored entry survives a failed refresh")
	require.Equal(t, "g1", settings.Providers[0].Entries[0].ID)
	require.Len(t, manager.settings, 1, "only the create reloads")
}

func TestVirtualProvidersHandlerUpdateRebuildsAutoBlueprint(t *testing.T) {
	h, _, _ := newVirtualProvidersTestHandler(t)
	create := virtualProviderCtx(`{"name":"shared","strategy":"ordered","entries":[{"type":"model","provider":"openai","model":"only-openai"}]}`, "")
	h.create(create)
	require.Equal(t, fasthttp.StatusOK, create.Response.StatusCode(), string(create.Response.Body()))

	update := virtualProviderCtx(`{"name":"shared","blueprint":"auto","entries":[]}`, "shared")
	h.update(update)
	require.Equal(t, fasthttp.StatusOK, update.Response.StatusCode(), string(update.Response.Body()))
	var updated rotation.VirtualProvider
	require.NoError(t, json.Unmarshal(update.Response.Body(), &updated))
	require.Equal(t, rotation.BlueprintAuto, updated.Blueprint)
	require.Equal(t, rotation.StrategyRoundRobin, updated.Strategy)
	require.Len(t, updated.Entries, 1)
	require.Equal(t, rotation.EntryTypeGroup, updated.Entries[0].Type)
	require.Len(t, updated.Entries[0].Members, 2)
}
