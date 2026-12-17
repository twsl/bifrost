package server

import (
	"context"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
)

// RouteRegistrar adds a downstream edition's routes to the gateway router. It
// receives the management middleware chain and runs after every OSS route is
// registered, so an edition cannot shadow a built-in route. A registrar that
// returns no route for a path is a no-op; route conflicts are the registrar's
// to check against r.List().
type RouteRegistrar func(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware)

type bootstrapOptions struct {
	managers         Managers
	beforePlugins    func(context.Context, *BifrostHTTPServer) error
	afterPlugins     func(context.Context, *BifrostHTTPServer) error
	routeRegistrars  []RouteRegistrar
	sessionAdminGate handlers.SessionAdminGate
	catalogChanged   func()
	pluginFactories  map[string]PluginRegistration
	ignoredPlugins   map[string]struct{}
}

// BootstrapOption customises boot for a downstream edition. The OSS Bootstrap
// passes no options, so its behaviour is unchanged.
type BootstrapOption func(*bootstrapOptions)

// WithManagers substitutes the Managers implementation the handlers receive,
// for an edition that wraps a method to reach other nodes or its own managers.
func WithManagers(managers Managers) BootstrapOption {
	return func(opts *bootstrapOptions) { opts.managers = managers }
}

// WithBeforePlugins runs f after the config is loaded and before any plugin is
// instantiated, for an edition that must register factories or read config
// first.
func WithBeforePlugins(f func(context.Context, *BifrostHTTPServer) error) BootstrapOption {
	return func(opts *bootstrapOptions) { opts.beforePlugins = f }
}

// WithAfterPlugins runs f after every plugin is loaded and before the bifrost
// client is built.
func WithAfterPlugins(f func(context.Context, *BifrostHTTPServer) error) BootstrapOption {
	return func(opts *bootstrapOptions) { opts.afterPlugins = f }
}

// WithRouteRegistrar adds a registrar that runs after every OSS route. It may
// be given more than once; registrars run in the order they were passed.
func WithRouteRegistrar(r RouteRegistrar) BootstrapOption {
	return func(opts *bootstrapOptions) { opts.routeRegistrars = append(opts.routeRegistrars, r) }
}

// WithSessionAdminGate installs an edition's gate over dashboard sessions on
// the auth middleware: a session linked to a provisioned non-admin identity
// is refused management routes instead of acting as the local admin. Without
// it, every valid session is the password admin, as in OSS.
func WithSessionAdminGate(gate handlers.SessionAdminGate) BootstrapOption {
	return func(opts *bootstrapOptions) { opts.sessionAdminGate = gate }
}

// WithCatalogChangedHook runs hook after an admin action changed the live model
// catalog: a key was added, updated or deleted, models were refreshed for a key
// or a provider, or a provider was reloaded or removed. Downstream editions use
// it to re-sync data derived from the catalog, such as pricing overrides.
// Without it the hook is never called, as in OSS.
func WithCatalogChangedHook(hook func()) BootstrapOption {
	return func(opts *bootstrapOptions) { opts.catalogChanged = hook }
}

// WithPluginFactories registers factory-built plugins owned by a downstream
// edition. They load through the same live-store plugin records and lifecycle
// as built-in and shared-object plugins: a saved record supplies enabled,
// config and ordering, and a factory with no saved record loads once with its
// registration's default placement, order and a nil config. A factory returning
// nil opts that plugin out for this runtime. OSS registers none, so its
// behavior is unchanged.
func WithPluginFactories(factories map[string]PluginRegistration) BootstrapOption {
	return func(opts *bootstrapOptions) { opts.pluginFactories = factories }
}

// WithIgnoredPlugins keeps the plugin loader from instantiating the named saved
// plugin records. An edition uses it for config.json entries that carry its own
// settings rather than a plugin implementation. Ignored records keep whatever
// state the edition manages them with and produce no plugin status.
func WithIgnoredPlugins(names ...string) BootstrapOption {
	return func(opts *bootstrapOptions) {
		if len(names) == 0 {
			return
		}
		if opts.ignoredPlugins == nil {
			opts.ignoredPlugins = make(map[string]struct{}, len(names))
		}
		for _, name := range names {
			opts.ignoredPlugins[name] = struct{}{}
		}
	}
}

// BootstrapWith runs boot with edition options. Bootstrap remains the OSS path:
// it is BootstrapWith with no options.
func (s *BifrostHTTPServer) BootstrapWith(ctx context.Context, opts ...BootstrapOption) error {
	var options bootstrapOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	return s.bootstrap(ctx, options)
}

// registerEditionRoutes runs every registrar after the OSS route table is in
// place, with the management middleware chain.
func (s *BifrostHTTPServer) registerEditionRoutes(registrars []RouteRegistrar, middlewares ...schemas.BifrostHTTPMiddleware) {
	if len(registrars) == 0 || s.Router == nil {
		return
	}
	for _, registrar := range registrars {
		if registrar != nil {
			registrar(s.Router, middlewares...)
		}
	}
}
