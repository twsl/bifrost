package boot

import (
	"context"
	"errors"
	"fmt"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	opencodesession "github.com/twsl/bifrost/twsl-plugins/opencodesession"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	editionstore "github.com/twsl/bifrost/twsl/store"
)

// Managers is the edition's manager set. It embeds the OSS server, so every
// manager other than plugin reload keeps the server implementation; the
// overrides rebuild a compiled-in edition plugin when the dashboard saves it,
// and drop the usage budget switches of a deleted provider or key.
type Managers struct {
	*bifrostServer.BifrostHTTPServer
	// edition is read at call time: the usage budget plugin is built after the
	// managers are created, when the server boots its plugins.
	edition *Edition
}

var _ bifrostServer.Managers = (*Managers)(nil)

// NewManagers wraps s with the edition manager set. edition supplies the
// compiled-in plugins the overrides reach; it may be built before s boots.
func NewManagers(s *bifrostServer.BifrostHTTPServer, edition *Edition) *Managers {
	return &Managers{BifrostHTTPServer: s, edition: edition}
}

// CustomPluginNames reports the compiled-in edition plugins so the plugins API
// marks them custom even though they have no config-store row or .so path.
func (m *Managers) CustomPluginNames() []string {
	if m.edition == nil {
		return nil
	}
	return m.edition.PluginNames()
}

// ReloadPlugin rebuilds the compiled-in OpenCode session plugin through its
// edition factory instead of trying to dlopen a shared object for its name.
func (m *Managers) ReloadPlugin(ctx context.Context, name string, path *string, pluginConfig any, placement *schemas.PluginPlacement, order *int) error {
	if name != opencodesession.PluginName {
		return m.BifrostHTTPServer.ReloadPlugin(ctx, name, path, pluginConfig, placement, order)
	}
	cfg := &lib.Config{PluginConfigs: []*schemas.PluginConfig{{
		Name:    name,
		Enabled: true,
		Config:  pluginConfig,
	}}}
	plugin, err := newOpencodeSession(ctx, cfg)
	if err != nil {
		return err
	}
	if plugin == nil {
		return fmt.Errorf("%s plugin was disabled by its configuration", name)
	}
	return m.SyncLoadedPlugin(ctx, name, plugin, placement, order)
}

// RemoveProvider captures the provider's key IDs before the server removes the
// provider, then drops the provider's usage budget switches and its keys' on
// every exit, whatever the removal returned. A failed cleanup is saved-not-
// applied: the provider delete is already committed.
func (m *Managers) RemoveProvider(ctx context.Context, provider schemas.ModelProvider) (err error) {
	keyIDs := m.providerKeyIDs(provider)
	defer func() {
		if cleanupErr := m.forgetUsageBudgets(ctx, string(provider), keyIDs); cleanupErr != nil {
			err = errors.Join(err, &lib.SavedNotAppliedError{Err: cleanupErr})
		}
	}()
	return m.BifrostHTTPServer.RemoveProvider(ctx, provider)
}

// OnKeyDeleted drops the deleted key's usage budget switch, then calls the
// server's key handling. A failed cleanup is saved-not-applied, since the key
// delete is already committed.
func (m *Managers) OnKeyDeleted(ctx context.Context, provider schemas.ModelProvider, keyID string) error {
	cleanupErr := m.forgetUsageBudgets(ctx, "", []string{keyID})
	err := m.BifrostHTTPServer.OnKeyDeleted(ctx, provider, keyID)
	if cleanupErr != nil {
		err = errors.Join(err, &lib.SavedNotAppliedError{Err: cleanupErr})
	}
	return err
}

// providerKeyIDs returns the IDs of the provider's keys as the live store holds
// them now, so a removal can find their switches after the records are gone.
func (m *Managers) providerKeyIDs(provider schemas.ModelProvider) []string {
	if m.BifrostHTTPServer == nil || m.Config == nil || m.Config.LiveStore == nil {
		return nil
	}
	keys, ok := m.Config.LiveStore.Views.ProviderKeyLists.Get(string(provider))
	if !ok || keys == nil {
		return nil
	}
	ids := make([]string, 0, len(*keys))
	for _, key := range *keys {
		ids = append(ids, key.ID)
	}
	return ids
}

// forgetUsageBudgets deletes the saved switches first, then drops them from
// memory, so a failed delete leaves memory as it was. Without the usage budget
// plugin or a config store there is nothing saved to delete.
func (m *Managers) forgetUsageBudgets(ctx context.Context, provider string, keyIDs []string) error {
	plugin := m.usageBudgetPlugin()
	if plugin == nil || m.BifrostHTTPServer == nil || m.Config == nil || m.Config.ConfigStore == nil {
		return nil
	}
	if err := editionstore.ForgetUsageBudgetPreferences(ctx, m.Config.ConfigStore, provider, keyIDs); err != nil {
		return fmt.Errorf("failed to delete usage budget preferences: %w", err)
	}
	if provider != "" {
		plugin.ForgetProvider(provider, keyIDs)
		return nil
	}
	for _, id := range keyIDs {
		plugin.ForgetKey(id)
	}
	return nil
}

func (m *Managers) usageBudgetPlugin() *usagebudget.Plugin {
	if m.edition == nil {
		return nil
	}
	return m.edition.usageBudget
}
