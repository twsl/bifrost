package server

import (
	"context"
	"fmt"
	"sync"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

// PluginFactory builds a plugin that is compiled into this binary. Downstream
// editions register factories at init time; the OSS build registers none.
type PluginFactory func(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error)

type pluginFactoryEntry struct {
	factory   PluginFactory
	placement schemas.PluginPlacement
	order     int
}

var (
	pluginFactoriesMu sync.RWMutex
	pluginFactories   = map[string]pluginFactoryEntry{}
)

// RegisterPluginFactory makes name available to built-in plugin loading.
// Registration must happen before BifrostHTTPServer.Bootstrap.
func RegisterPluginFactory(name string, f PluginFactory, placement schemas.PluginPlacement, order int) error {
	if name == "" || f == nil {
		return fmt.Errorf("plugin factory requires a name and a factory")
	}
	pluginFactoriesMu.Lock()
	defer pluginFactoriesMu.Unlock()
	if _, exists := pluginFactories[name]; exists {
		return fmt.Errorf("plugin factory %q already registered", name)
	}
	pluginFactories[name] = pluginFactoryEntry{factory: f, placement: placement, order: order}
	return nil
}

func lookupPluginFactory(name string) (pluginFactoryEntry, bool) {
	pluginFactoriesMu.RLock()
	defer pluginFactoriesMu.RUnlock()
	entry, ok := pluginFactories[name]
	return entry, ok
}

func allPluginFactories() map[string]pluginFactoryEntry {
	pluginFactoriesMu.RLock()
	defer pluginFactoriesMu.RUnlock()
	out := make(map[string]pluginFactoryEntry, len(pluginFactories))
	for name, entry := range pluginFactories {
		out[name] = entry
	}
	return out
}
