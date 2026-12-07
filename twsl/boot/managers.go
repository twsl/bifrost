package boot

import (
	"context"
	"fmt"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	opencodesession "github.com/twsl/bifrost/twsl-plugins/opencodesession"
)

// Managers is the edition's manager set. It embeds the OSS server, so every
// manager other than plugin reload keeps the server implementation; the one
// override rebuilds a compiled-in edition plugin when the dashboard saves it.
type Managers struct {
	*bifrostServer.BifrostHTTPServer
}

var _ bifrostServer.Managers = (*Managers)(nil)

// NewManagers wraps s with the edition manager set.
func NewManagers(s *bifrostServer.BifrostHTTPServer) *Managers {
	return &Managers{BifrostHTTPServer: s}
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
