package rotation

import (
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

// LimitReason names the limit that takes a target out of rotation. An empty
// reason means the target can serve.
type LimitReason string

const (
	// LimitCooldown is a provider quota or rate limit the circuit breaker is waiting out.
	LimitCooldown LimitReason = "cooldown"
	// LimitUsageBudget is a provider key whose usage budget is spent.
	LimitUsageBudget LimitReason = "usage_budget"
	// LimitGovernance is a spent gateway budget or rate limit on the provider or model.
	LimitGovernance LimitReason = "governance"
)

// Gate answers whether something has reached a limit right now. An empty keyID
// asks about the provider and model as a whole, a set one about that key on
// them. Nothing is remembered here: a target returns to the rotation as soon as
// every gate stops naming a reason.
type Gate interface {
	Limited(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) LimitReason
}

// SetGates installs the limit checks. It is called at boot, before the first
// request, and is not safe to call while requests are served.
func (p *Plugin) SetGates(gates ...Gate) { p.gates = gates }

func (p *Plugin) ask(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) LimitReason {
	for _, gate := range p.gates {
		if reason := gate.Limited(ctx, provider, model, keyID); reason != "" {
			return reason
		}
	}
	return ""
}

// limited reports why a target cannot serve. A target without a pinned key is
// limited only when every key its pool offers this request is. A caller's
// direct key is not the gateway's, so no key limit applies to it.
func (p *Plugin) limited(ctx *schemas.BifrostContext, t target) LimitReason {
	if len(p.gates) == 0 {
		return ""
	}
	if reason := p.ask(ctx, t.provider, t.model, ""); reason != "" {
		return reason
	}
	if _, direct := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key); direct {
		return ""
	}
	if t.keyID != "" {
		return p.ask(ctx, t.provider, t.model, t.keyID)
	}
	if p.live == nil {
		return ""
	}
	keys, ok := p.live.Views.ProviderKeyLists.Get(string(t.provider))
	if !ok {
		return ""
	}
	pinID, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string)
	pinName, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyName).(string)
	pinID, pinName = strings.TrimSpace(pinID), strings.TrimSpace(pinName)
	var found LimitReason
	for _, key := range *keys {
		if (key.Enabled != nil && !*key.Enabled) || (pinID != "" && key.ID != pinID) ||
			(pinID == "" && pinName != "" && key.Name != pinName) {
			continue
		}
		reason := p.ask(ctx, t.provider, t.model, key.ID)
		if reason == "" {
			return ""
		}
		found = reason
	}
	return found
}

// EntryLimit describes an entry that has targets out of rotation.
type EntryLimit struct {
	EntryID string      `json:"entry_id"`
	Limited int         `json:"limited"` // targets out of rotation
	Total   int         `json:"total"`   // 1 for a model entry, the member count for a group
	Reason  LimitReason `json:"reason"`  // of the first limited target
}

// Limits reports, per virtual provider name, the entries that are out of
// rotation in whole or in part. It answers for no particular caller, so limits
// that belong to one virtual key do not show. A target with deployments is
// limited only when every upstream model it can run is.
func (p *Plugin) Limits(ctx *schemas.BifrostContext, providers []VirtualProvider) map[string][]EntryLimit {
	out := make(map[string][]EntryLimit)
	for i := range providers {
		for j := range providers[i].Entries {
			entry := &providers[i].Entries[j]
			if !entry.IsEnabled() {
				continue
			}
			state := EntryLimit{EntryID: entry.ID}
			check := func(provider, model, keyID, keyName string, deployments map[string]string) {
				state.Total++
				reason := p.limitedOnAll(ctx, deployments, provider, model, keyID, keyName)
				if reason == "" {
					return
				}
				state.Limited++
				if state.Reason == "" {
					state.Reason = reason
				}
			}
			if entry.Type == EntryTypeModel {
				check(entry.Provider, entry.Model, entry.KeyID, entry.KeyName, entry.Deployments)
			} else {
				for _, member := range entry.Members {
					deployments := entry.Deployments
					if len(member.Deployments) > 0 {
						deployments = member.Deployments
					}
					check(member.Provider, member.Model, member.KeyID, member.KeyName, deployments)
				}
			}
			if state.Limited > 0 {
				out[providers[i].Name] = append(out[providers[i].Name], state)
			}
		}
	}
	return out
}

func (p *Plugin) limitedOnAll(ctx *schemas.BifrostContext, deployments map[string]string, provider, model, keyID, keyName string) LimitReason {
	resolved, ok := p.resolveKeyID(provider, keyID, keyName)
	if !ok {
		return ""
	}
	t := target{provider: schemas.ModelProvider(provider), model: model, keyID: resolved}
	if len(deployments) == 0 {
		return p.limited(ctx, t)
	}
	var found LimitReason
	for _, upstream := range deployments {
		t.model = upstream
		reason := p.limited(ctx, t)
		if reason == "" {
			return ""
		}
		found = reason
	}
	return found
}
