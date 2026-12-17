// Package boot holds the edition's load-time registrations. It is the Go
// equivalent of ui/app/twsl/lib/registrations/*: everything wires itself once,
// before the server boots, through OSS seams with no-op defaults.
package boot

import (
	"context"
	"fmt"

	"github.com/fasthttp/router"
	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	bifrostServer "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	modelsdevpricing "github.com/twsl/bifrost/twsl-plugins/modelsdevpricing"
	opencodesession "github.com/twsl/bifrost/twsl-plugins/opencodesession"
	twslhandlers "github.com/twsl/bifrost/twsl/handlers"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/pluginlogs"
	authproviders "github.com/twsl/bifrost/twsl/plugins/authproviders"
	circuitbreaker "github.com/twsl/bifrost/twsl/plugins/circuitbreaker"
	cliproxyapi "github.com/twsl/bifrost/twsl/plugins/cliproxyapi"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	editionstore "github.com/twsl/bifrost/twsl/store"
	twsltypes "github.com/twsl/bifrost/twsl/types"
	"gorm.io/gorm"
)

// newOpencodeSession adapts the transport config to the plugin's explicit
// constructor. An explicit config.json entry with enabled=false skips it; an
// absent entry leaves it on.
func newOpencodeSession(_ context.Context, _ string, pluginConfig any, cfg *lib.Config) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, fmt.Errorf("%s plugin: config is required", opencodesession.PluginName)
	}
	var settings *opencodesession.Config
	if pluginConfig != nil {
		parsed, err := bifrostServer.MarshalPluginConfig[opencodesession.Config](pluginConfig)
		if err != nil {
			return nil, fmt.Errorf("invalid %s plugin config: %w", opencodesession.PluginName, err)
		}
		settings = parsed
	}
	return opencodesession.Init(settings)
}

// ssoEntryName is the config.json plugin entry holding the seed SSO document.
// SSO is served by the edition's own handler rather than a plugin, so the
// plugin loader is told to ignore the entry and boot seeds the stored row from
// its live-store record.
const ssoEntryName = "sso"

// newCircuitBreaker adapts the OSS handles to the plugin's explicit
// constructor. Its seed policies come from the circuit-breaker entry in
// config.json; a configured store owns the document after boot and seeds it
// only when the row is first created.
func newCircuitBreaker(ctx context.Context, _ string, pluginConfig any, cfg *lib.Config) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, fmt.Errorf("circuit breaker factory requires the transport config")
	}
	var seed *twsltypes.CircuitBreakerConfig
	if pluginConfig != nil {
		parsed, err := bifrostServer.MarshalPluginConfig[twsltypes.CircuitBreakerConfig](pluginConfig)
		if err != nil {
			return nil, fmt.Errorf("invalid %s plugin config: %w", circuitbreaker.PluginName, err)
		}
		seed = parsed
	}
	if seed != nil {
		if err := twsltypes.ValidateCircuitBreakerConfig(seed); err != nil {
			return nil, err
		}
	}
	if cfg.ConfigStore != nil {
		if err := migrations.RegisterCircuitBreakerTable(ctx, cfg.ConfigStore.DB(), migrations.NoopLogger()); err != nil {
			return nil, fmt.Errorf("failed to migrate circuit breaker table: %w", err)
		}
		if seed != nil {
			// The admin API owns the document after its first write: seed
			// config.json's policies only when no stored row exists yet, so
			// a boot never overwrites API-managed policies.
			exists, err := editionstore.CircuitBreakerConfigExists(ctx, cfg.ConfigStore)
			if err != nil {
				return nil, fmt.Errorf("failed to check circuit breaker policies: %w", err)
			}
			if !exists {
				if err := editionstore.Set(ctx, cfg.ConfigStore, seed); err != nil {
					return nil, fmt.Errorf("failed to sync circuit breaker policies: %w", err)
				}
			}
		}
	}
	return circuitbreaker.Init(ctx, seed, pluginlogs.Wrap(circuitbreaker.PluginName, logger), cfg.ConfigStore, cfg.LiveStore,
		circuitbreaker.LimitObservers{
			UsageBudget: usageBudgetLimit{cfg: cfg},
			Governance:  governanceLimit{cfg: cfg},
		})
}

// newModelsDevPricing adapts the transport config to the pricing plugin. It is
// default-on, like telemetry: an absent config.json entry enables it and only
// an explicit enabled=false turns it off. The plugin needs the config store it
// persists its overrides through and the live model catalog it prices, so it
// opts out when either is missing.
func newModelsDevPricing(ctx context.Context, _ string, pluginConfig any, cfg *lib.Config) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, nil
	}
	if cfg.ModelCatalog == nil || cfg.ConfigStore == nil {
		return nil, nil
	}
	var settings *modelsdevpricing.Config
	if pluginConfig != nil {
		parsed, err := bifrostServer.MarshalPluginConfig[modelsdevpricing.Config](pluginConfig)
		if err != nil {
			return nil, fmt.Errorf("invalid %s plugin config: %w", modelsdevpricing.PluginName, err)
		}
		settings = parsed
	}
	return modelsdevpricing.Init(ctx, settings, pluginlogs.Wrap(modelsdevpricing.PluginName, logger), cfg.ModelCatalog, cfg.ConfigStore)
}

var logger = bifrost.NewDefaultLogger(schemas.LogLevelInfo)

// PluginFactory builds one edition plugin through the server's plugin
// lifecycle (see bifrostServer.WithPluginFactories).
type PluginFactory = bifrostServer.PluginFactory

// pluginRegistration is one compiled-in edition plugin and where it runs.
type pluginRegistration struct {
	name      string
	factory   PluginFactory
	placement schemas.PluginPlacement
	order     int
}

// Edition carries the edition's compiled-in plugins into the server's
// registration seams.
type Edition struct {
	plugins       []pluginRegistration
	cliproxy      *cliproxyapi.Plugin
	authProviders *authproviders.Plugin
	usageBudget   *usagebudget.Plugin
	rotation      *rotation.Plugin
	modelsDev     *modelsdevpricing.Plugin
	server        *bifrostServer.BifrostHTTPServer
	logs          *pluginlogs.Store
}

// New builds the edition.
func New() *Edition {
	logs := pluginlogs.Default()
	if logs == nil {
		logs = pluginlogs.New(0)
		pluginlogs.Configure(logs)
	}
	e := &Edition{logs: logs}
	// Rotation groups rewrite a rotating rule's chain. It must run after the
	// OSS routing plugin (builtin) and before the TWSL health gates, which
	// filter individual members in their PreLLMHooks.
	e.register(rotation.PluginName, newRotationGroups, schemas.PluginPlacementPostBuiltin, 10)
	// CLIProxyAPI adapter: compiled in, post-builtin like telemetry. Its factory
	// skips it when there is no config store or config.json disables it.
	e.register(cliproxyapi.PluginName, func(ctx context.Context, _ string, pluginConfig any, cfg *lib.Config) (schemas.BasePlugin, error) {
		return cliproxyapi.NewWithLogger(ctx, cfg, pluginConfig, pluginlogs.Wrap(cliproxyapi.PluginName, logger))
	}, schemas.PluginPlacementPostBuiltin, 10)
	// Models.dev pricing: a background sync that writes datasheet pricing
	// overrides. Default-on; its settings come from its config.json entry, and
	// the server asks it to re-sync through the catalog-changed hook.
	e.register(modelsdevpricing.PluginName, newModelsDevPricing, schemas.PluginPlacementPostBuiltin, 10)
	// Circuit breaker: compiled in, post-builtin like the other edition plugin.
	// Its seed policies come from its config.json plugin entry.
	e.register(circuitbreaker.PluginName, newCircuitBreaker, schemas.PluginPlacementPostBuiltin, 11)
	e.register(usagebudget.PluginName, newUsageBudget, schemas.PluginPlacementPostBuiltin, 12)
	// Subscription authorization supplies credentials in PreLLMHook, so it must
	// run after routing and before the session identity hook.
	e.register(authproviders.PluginName, func(ctx context.Context, _ string, pluginConfig any, cfg *lib.Config) (schemas.BasePlugin, error) {
		return authproviders.NewWithLogger(ctx, cfg, pluginConfig, pluginlogs.Wrap(authproviders.PluginName, logger))
	}, schemas.PluginPlacementPostBuiltin, authProvidersOrder)
	// OpenCode session identity runs after routing so fallbacks to Go/Zen are
	// covered, and after the edition plugins that edit the request in place.
	e.register(opencodesession.PluginName, newOpencodeSession, schemas.PluginPlacementPostBuiltin, opencodeSessionOrder)
	return e
}

// PluginFactories returns the edition's plugin registrations for the server's
// WithPluginFactories bootstrap option.
func (e *Edition) PluginFactories() map[string]bifrostServer.PluginRegistration {
	factories := make(map[string]bifrostServer.PluginRegistration, len(e.plugins))
	for _, reg := range e.plugins {
		factories[reg.name] = bifrostServer.PluginRegistration{
			Factory:   reg.factory,
			Placement: reg.placement,
			Order:     reg.order,
		}
	}
	return factories
}

// IgnoredPluginNames lists saved config entries the plugin loader must leave
// alone because the edition serves them itself rather than as plugins.
func (e *Edition) IgnoredPluginNames() []string {
	return []string{ssoEntryName}
}

const (
	authProvidersOrder   = 13
	opencodeSessionOrder = 14
)

// BeforePlugins seeds the plugin row that makes opencode-session visible in
// the dashboard's plugin list. A missing entry means enabled: an operator can
// still turn it off through config.json or the plugins API. With a config store
// the row is seeded before the plugin loader runs; the live store is refreshed
// from it so the normal plugin lifecycle loads the row.
func (e *Edition) BeforePlugins(ctx context.Context, s *bifrostServer.BifrostHTTPServer) error {
	if s.Config == nil || s.Config.ConfigStore == nil {
		return nil
	}
	rows, err := s.Config.ConfigStore.GetPlugins(ctx)
	if err != nil {
		return fmt.Errorf("failed to load plugin rows: %w", err)
	}
	found := false
	for _, row := range rows {
		if row == nil || row.Name != opencodesession.PluginName {
			continue
		}
		found = true
		break
	}
	if found {
		return nil
	}
	placement := schemas.PluginPlacementPostBuiltin
	order := opencodeSessionOrder
	row := &configstoreTables.TablePlugin{
		Name:      opencodesession.PluginName,
		Enabled:   true,
		Config:    map[string]any{},
		Version:   1,
		Placement: &placement,
		Order:     &order,
	}
	row.ConfigHash, err = configstore.GeneratePluginHash(*row)
	if err != nil {
		return fmt.Errorf("failed to hash %s plugin row: %w", opencodesession.PluginName, err)
	}
	if err := s.Config.ConfigStore.UpsertPlugin(ctx, row); err != nil {
		return fmt.Errorf("failed to seed %s plugin row: %w", opencodesession.PluginName, err)
	}
	if s.Config.LiveStore != nil {
		if err := s.Config.LiveStore.Refresh(ctx, []livestore.Ref{{Kind: livestore.KindPlugin, ID: opencodesession.PluginName}}); err != nil {
			return fmt.Errorf("failed to refresh seeded %s plugin row: %w", opencodesession.PluginName, err)
		}
	}
	return nil
}

// register adds a compiled-in plugin. Placement decides the pipeline group:
// pre_builtin only when the plugin must run before governance/routing.
func (e *Edition) register(name string, factory PluginFactory, placement schemas.PluginPlacement, order int) {
	e.plugins = append(e.plugins, pluginRegistration{name: name, factory: factory, placement: placement, order: order})
}

// TriggerCatalogChanged asks the pricing sync to run now, after an admin action
// changed the live model catalog. It is the server's catalog-changed hook; it
// does nothing when the plugin is disabled or not built.
func (e *Edition) TriggerCatalogChanged() {
	if e.modelsDev != nil {
		e.modelsDev.Trigger()
	}
}

// PluginNames lists the compiled-in edition plugins. They have no config-store
// row, so the plugin log viewer uses this list to mark their lines as custom.
func (e *Edition) PluginNames() []string {
	names := make([]string, 0, len(e.plugins))
	for _, reg := range e.plugins {
		names = append(names, reg.name)
	}
	return names
}

// AfterPlugins records the edition plugin instances the normal plugin loader
// built and installs the cross-plugin limit gates. It is passed to
// BootstrapWith(WithAfterPlugins(...)), which runs before the bifrost client
// is built.
func (e *Edition) AfterPlugins(ctx context.Context, s *bifrostServer.BifrostHTTPServer) error {
	e.server = s
	if s.Config == nil {
		return nil
	}
	if s.Config.ConfigStore != nil {
		if err := e.setupSSO(ctx, s.Config); err != nil {
			return err
		}
	}
	for _, reg := range e.plugins {
		plugin, err := s.Config.FindPluginByName(reg.name)
		if err != nil || plugin == nil {
			continue
		}
		switch typed := plugin.(type) {
		case *cliproxyapi.Plugin:
			e.cliproxy = typed
		case *authproviders.Plugin:
			e.authProviders = typed
		case *usagebudget.Plugin:
			e.usageBudget = typed
		case *rotation.Plugin:
			e.rotation = typed
		case *modelsdevpricing.Plugin:
			e.modelsDev = typed
		}
	}
	if e.rotation != nil {
		e.rotation.SetGates(rotationGates(s.Config)...)
	}
	return nil
}

// setupSSO creates the edition's SSO tables and seeds the settings row from
// the live store's "sso" plugin entry on a fresh database. An existing row is
// never overwritten: the admin API owns the document after the first boot.
func (e *Edition) setupSSO(ctx context.Context, cfg *lib.Config) error {
	if err := migrations.RegisterSSOTables(ctx, cfg.ConfigStore.DB(), migrations.NoopLogger()); err != nil {
		return fmt.Errorf("failed to migrate SSO tables: %w", err)
	}
	record, ok := cfg.LiveStore.Collections.Plugins.Get(ssoEntryName)
	if !ok || record == nil || !record.Enabled {
		return nil
	}
	var seed *twsltypes.SSOConfig
	if record.Config == nil {
		seed = &twsltypes.SSOConfig{}
	} else {
		parsed, err := bifrostServer.MarshalPluginConfig[twsltypes.SSOConfig](record.Config)
		if err != nil {
			return fmt.Errorf("invalid %s plugin config: %w", ssoEntryName, err)
		}
		seed = parsed
	}
	// The entry may omit allow_password_login; its documented default is on.
	if seed.AllowPasswordLogin == nil {
		allowed := true
		seed.AllowPasswordLogin = &allowed
	}
	if err := twsltypes.ValidateSSOConfig(seed); err != nil {
		return fmt.Errorf("config.json plugins entry %q: %w", ssoEntryName, err)
	}
	seed.EnsureIdentityNamespace()
	exists, err := editionstore.SSOConfigExists(ctx, cfg.ConfigStore)
	if err != nil {
		return fmt.Errorf("failed to read SSO config: %w", err)
	}
	if exists {
		return nil
	}
	if err := editionstore.SetSSOConfig(ctx, cfg.ConfigStore, seed); err != nil {
		return fmt.Errorf("failed to seed SSO config: %w", err)
	}
	return nil
}

// RegisterRoutes adds the edition's own routes after the OSS route table is in
// place. It is passed to BootstrapWith(WithRouteRegistrar(...)), which runs it
// after every OSS route, so a conflict here is an edition bug rather than a
// shadowed built-in.
func (e *Edition) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	if e.cliproxy != nil {
		h, err := twslhandlers.NewCliproxyAPIHandler(e.cliproxy)
		if err != nil {
			logger.Error("cliproxyapi handler not created: %v", err)
		} else {
			h.RegisterRoutes(r, middlewares...)
		}
	}
	if e.authProviders != nil {
		h, err := twslhandlers.NewAuthProvidersHandler(e.authProviders)
		if err != nil {
			logger.Error("auth-providers handler not created: %v", err)
		} else {
			h.RegisterRoutes(r, middlewares...)
		}
	}
	if e.server == nil || e.server.Config == nil {
		return
	}
	if e.usageBudget != nil {
		var db *gorm.DB
		if e.server.Config.ConfigStore != nil {
			db = e.server.Config.ConfigStore.DB()
		}
		h, err := twslhandlers.NewUsageBudgetHandler(e.usageBudget, db)
		if err != nil {
			logger.Error("usage budget handler not created: %v", err)
		} else {
			h.RegisterRoutes(r, middlewares...)
		}
	}
	if e.rotation != nil && e.server.Config.ConfigStore != nil {
		// The catalog field stays a nil interface without a model catalog, so
		// the auto blueprint refuses to build entries instead of reading a
		// nil catalog.
		var catalog twslhandlers.VirtualProvidersCatalog
		if e.server.Config.ModelCatalog != nil {
			catalog = e.server.Config.ModelCatalog
		}
		h, err := twslhandlers.NewVirtualProvidersHandler(e.rotation, e.server.Config.ConfigStore, catalog)
		if err != nil {
			logger.Error("virtual providers handler not created: %v", err)
		} else {
			h.RegisterRoutes(r, middlewares...)
		}
	}
	if sso, err := twslhandlers.NewSSOHandler(e.server.Config.ConfigStore); err != nil {
		logger.Error("SSO handler not created: %v", err)
	} else {
		sso.RegisterRoutes(r, middlewares...)
	}
	cb, err := twslhandlers.NewCircuitBreakerHandler(twslhandlers.NewManager(e.server), e.server.Config.ConfigStore)
	if err != nil {
		logger.Error("circuit breaker handler not created: %v", err)
	} else {
		cb.RegisterRoutes(r, middlewares...)
	}

	pluginLogs, err := twslhandlers.NewPluginLogsHandler(e.logs, e.PluginNames())
	if err != nil {
		logger.Error("plugin logs handler not created: %v", err)
		return
	}
	pluginLogs.RegisterRoutes(r, middlewares...)
}
