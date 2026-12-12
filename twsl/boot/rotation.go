package boot

import (
	"context"
	"fmt"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	server "github.com/maximhq/bifrost/transports/v2/bifrost-http/server"
	"github.com/twsl/bifrost/twsl/migrations"
	circuitbreaker "github.com/twsl/bifrost/twsl/plugins/circuitbreaker"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	editionstore "github.com/twsl/bifrost/twsl/store"
)

// newRotationGroups adapts the edition config to the rotation plugin. Virtual
// providers are edition-only settings: config.json seeds the stored document, and the
// config-store row owns it after the first boot, like the other edition
// config entities.
func newRotationGroups(ctx context.Context, cfg *lib.Config) (schemas.BasePlugin, error) {
	if cfg == nil {
		return nil, fmt.Errorf("rotation groups factory requires the transport config")
	}
	var seed *rotation.Settings
	for _, entry := range cfg.PluginConfigs {
		if entry == nil || entry.Name != rotation.PluginName {
			continue
		}
		if !entry.Enabled {
			return nil, nil
		}
		parsed := &rotation.Settings{}
		if entry.Config != nil {
			var err error
			parsed, err = server.MarshalPluginConfig[rotation.Settings](entry.Config)
			if err != nil {
				return nil, fmt.Errorf("invalid %s plugin config: %w", rotation.PluginName, err)
			}
		}
		seed = parsed
		if err := rotation.ValidateSettings(*seed); err != nil {
			return nil, err
		}
		break
	}
	if cfg.ConfigStore != nil {
		if err := migrations.RegisterRotationGroupsTable(ctx, cfg.ConfigStore.DB(), migrations.NoopLogger()); err != nil {
			return nil, fmt.Errorf("failed to migrate rotation groups table: %w", err)
		}
		stored, err := editionstore.GetRotationGroups(ctx, cfg.ConfigStore)
		if err != nil {
			return nil, fmt.Errorf("failed to read rotation groups: %w", err)
		}
		exists, err := editionstore.RotationGroupsConfigExists(ctx, cfg.ConfigStore)
		if err != nil {
			return nil, fmt.Errorf("failed to check rotation groups row: %w", err)
		}
		if seed != nil && !exists {
			if err := editionstore.SetRotationGroups(ctx, cfg.ConfigStore, seed); err != nil {
				return nil, fmt.Errorf("failed to seed rotation groups: %w", err)
			}
			stored = seed
		}
		seed = stored
	}
	// A virtual provider must never take the name of a configured provider:
	// the dashboard API checks this on writes, and config.json seeds need the
	// same guard so a stored document cannot shadow a real provider either.
	// A shadowed entry (a real provider created after the virtual one, which
	// the providers API now also refuses) is dropped with an error log rather
	// than failing boot: the remaining virtual providers keep working, and
	// the operator resolves the clash by renaming one side.
	if cfg.ConfigStore != nil && seed != nil {
		configured, err := cfg.ConfigStore.GetProvidersConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to read provider names: %w", err)
		}
		kept := seed.Providers[:0]
		for _, provider := range seed.Providers {
			shadowed := false
			for name := range configured {
				if strings.EqualFold(string(name), provider.Name) {
					shadowed = true
					break
				}
			}
			if shadowed {
				logger.Error("virtual provider %q: name is a configured provider; dropping it at boot", provider.Name)
				continue
			}
			kept = append(kept, provider)
		}
		seed.Providers = kept
	}
	if seed == nil {
		if cfg.ConfigStore == nil {
			// No entry and no store: the feature is off and the request path
			// stays untouched.
			return nil, nil
		}
		// With a store, the dashboard owns the rules. Build an empty plugin so
		// the management API can install the first virtual provider.
		seed = &rotation.Settings{}
	}
	// The model catalog lists the virtual providers' models. Without one, the
	// plugin skips the publish, so the interface stays nil rather than holding a nil catalog.
	var catalog rotation.CatalogSink
	if cfg.ModelCatalog != nil {
		catalog = cfg.ModelCatalog
	}
	return rotation.New(*seed, cfg.LiveStore, catalog)
}

// rotationGates lists the plugins that know about limits. Each is looked up on
// every question, so one that is disabled or rebuilt is followed without
// rewiring the rotation plugin.
func rotationGates(cfg *lib.Config) []rotation.Gate {
	return []rotation.Gate{
		pluginGate{cfg: cfg, name: circuitbreaker.PluginName},
		pluginGate{cfg: cfg, name: usagebudget.PluginName},
		governanceGate{cfg: cfg},
	}
}

type pluginGate struct {
	cfg  *lib.Config
	name string
}

// Limited implements rotation.Gate. A plugin that is not loaded limits nothing.
func (g pluginGate) Limited(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) rotation.LimitReason {
	gate, err := lib.FindPluginAs[rotation.Gate](g.cfg, g.name)
	if err != nil {
		return ""
	}
	return gate.Limited(ctx, provider, model, keyID)
}

// governanceGate asks the governance store the question its own load balancing
// asks: has this provider and model room under the provider's, the model's and
// the caller's provider budgets and rate limits.
type governanceGate struct{ cfg *lib.Config }

// Limited implements rotation.Gate. Governance limits do not belong to a key.
func (g governanceGate) Limited(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) rotation.LimitReason {
	if keyID != "" {
		return ""
	}
	plugin, err := lib.FindPluginAs[governance.BaseGovernancePlugin](g.cfg, governance.PluginName)
	if err != nil {
		return ""
	}
	var access schemas.Access
	// Only a request carries a grant; the dashboard asks without a caller.
	if ctx.Grant() != nil {
		if access, err = plugin.ResolveAccess(ctx); err != nil {
			return ""
		}
	}
	candidate := schemas.ProviderCandidate{Provider: string(provider)}
	decision, err := plugin.GetGovernanceStore().CheckProviderCandidateExclusion(ctx, access, candidate, model)
	if err != nil || decision != governance.DecisionAllow {
		return rotation.LimitGovernance
	}
	return ""
}

// usageBudgetLimit answers the usage budget gate for circuit breaker limit
// signals. Looking the plugin up on each question follows a rebuild or disable.
type usageBudgetLimit struct{ cfg *lib.Config }

func (l usageBudgetLimit) Limited(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) rotation.LimitReason {
	return pluginGate{cfg: l.cfg, name: usagebudget.PluginName}.Limited(ctx, provider, model, keyID)
}

// governanceLimit answers the governance gate for circuit breaker limit
// signals. Governance limits belong to the route, never to a key.
type governanceLimit struct{ cfg *lib.Config }

func (l governanceLimit) Limited(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) rotation.LimitReason {
	return governanceGate{cfg: l.cfg}.Limited(ctx, provider, model, keyID)
}
