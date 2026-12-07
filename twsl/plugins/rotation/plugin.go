package rotation

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
)

// target is one resolved member of a rotation plan.
type target struct {
	provider schemas.ModelProvider
	model    string
	keyID    string
}

// compiledRules is the immutable snapshot the request path reads. A reload
// swaps the whole pointer, so concurrent requests never see a partial edit.
type compiledRules struct {
	rules    map[string]*Rule
	wildcard *Rule
}

// Plugin rewrites the chain a matching routing rule assembles. It holds only
// an atomically swapped settings snapshot and a random source: no per-request
// or stream-sized state lives on the plugin.
type Plugin struct {
	compiled atomic.Pointer[compiledRules]
	// live resolves key_name members to the provider's current key IDs. It is
	// optional: without it, a key_name member falls back to the provider pool.
	live *livestore.Store
	// rnd returns a value in [0,1). Tests replace it to make weighted picks
	// deterministic.
	rnd func() float64
}

// New compiles settings into a plugin. A rule with model "*" applies to every
// rotating request that has no more specific rule. live may be nil when no key
// names need resolving.
func New(settings Settings, live *livestore.Store) (*Plugin, error) {
	p := &Plugin{live: live, rnd: rand.Float64}
	if err := p.Reload(settings); err != nil {
		return nil, err
	}
	return p, nil
}

// Reload validates and publishes a new settings snapshot. The manager calls it
// after a stored change commits; the request path reads the previous snapshot
// until the swap succeeds.
func (p *Plugin) Reload(settings Settings) error {
	if err := ValidateSettings(settings); err != nil {
		return err
	}
	copied := cloneSettings(settings)
	next := &compiledRules{rules: make(map[string]*Rule, len(copied.Rules))}
	for i := range copied.Rules {
		rule := &copied.Rules[i]
		if rule.Model == "*" {
			next.wildcard = rule
			continue
		}
		next.rules[rule.Model] = rule
	}
	p.compiled.Store(next)
	return nil
}

// cloneSettings keeps a reload from sharing mutable slices with its caller.
func cloneSettings(settings Settings) Settings {
	out := Settings{Rules: make([]Rule, len(settings.Rules))}
	for i, rule := range settings.Rules {
		out.Rules[i] = Rule{Model: rule.Model, Strategy: rule.Strategy, Groups: make([]Group, len(rule.Groups))}
		for j, group := range rule.Groups {
			copied := Group{
				Name: group.Name, Strategy: group.Strategy, Weight: group.Weight,
				Members: append([]Member(nil), group.Members...),
			}
			out.Rules[i].Groups[j] = copied
		}
	}
	return out
}

// GetName implements schemas.BasePlugin.
func (p *Plugin) GetName() string { return PluginName }

// Cleanup implements schemas.BasePlugin. The plugin owns no runtime resources.
func (p *Plugin) Cleanup() error { return nil }

// PreRequestHook replaces the primary and fallback chain of a request whose
// model alias has a group rule. Requests with no matching rule are untouched.
func (p *Plugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	rule := p.ruleFor(ctx, req)
	if rule == nil {
		return nil
	}
	// A rule can stand on its own as a virtual-provider alias. Marking the
	// request as rotating gives session affinity and the TWSL health gates the
	// same member-aware behaviour they apply to an OSS rotation rule.
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ordered := p.plan(rule)
	if len(ordered) == 0 {
		return nil
	}

	// Keep fallbacks the OSS rule added that the plan does not already name.
	_, _, existing := req.GetRequestFields()
	seen := make(map[target]struct{}, len(ordered))
	for _, t := range ordered {
		seen[t] = struct{}{}
	}
	fallbacks := make([]schemas.Fallback, 0, len(ordered)-1+len(existing))
	for _, t := range ordered[1:] {
		fallbacks = append(fallbacks, t.fallback())
	}
	for _, f := range existing {
		t := target{provider: f.Provider, model: f.Model, keyID: f.KeyID}
		if _, duplicate := seen[t]; duplicate {
			continue
		}
		seen[t] = struct{}{}
		fallbacks = append(fallbacks, f)
	}

	primary := ordered[0]
	req.SetProvider(primary.provider)
	req.SetModel(primary.model)
	req.SetFallbacks(fallbacks)
	// RunPreRequestHooks commits this non-reserved pin to the canonical key pin
	// after every hook has run. Fallback entries carry their own pins.
	if primary.keyID == "" {
		ctx.ClearValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID)
	} else {
		ctx.SetValue(schemas.BifrostContextKeyRoutingPinnedAPIKeyID, primary.keyID)
	}
	ctx.AppendRoutingEngineLog(schemas.RoutingEngineRoutingRule, schemas.LogLevelInfo,
		"rotation groups: "+rule.Model+" selected "+string(primary.provider)+"/"+primary.model)
	return nil
}

// PreLLMHook implements schemas.LLMPlugin. Group selection happens once, in
// PreRequestHook; per-attempt health gating belongs to the TWSL plugins.
func (p *Plugin) PreLLMHook(_ *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

// PostLLMHook implements schemas.LLMPlugin.
func (p *Plugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

// ruleFor resolves the alias the caller requested. PreRequestHook runs after
// routing, so the request's own model may already have been rewritten.
func (p *Plugin) ruleFor(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) *Rule {
	alias, _ := ctx.Value(schemas.BifrostContextKeyRequestedModel).(string)
	if alias == "" {
		_, alias, _ = req.GetRequestFields()
	}
	compiled := p.compiled.Load()
	if compiled == nil {
		return nil
	}
	if rule, ok := compiled.rules[alias]; ok {
		return rule
	}
	return compiled.wildcard
}

// plan flattens a rule into one ordered chain: groups are selected first, then
// members within each group. Every member is a real provider/model/key target,
// so session affinity and core fallbacks keep working unchanged.
func (p *Plugin) plan(rule *Rule) []target {
	groups := append([]Group(nil), rule.Groups...)
	slices.SortStableFunc(groups, func(a, b Group) int {
		return cmp.Or(cmp.Compare(b.Weight, a.Weight), strings.Compare(a.Name, b.Name))
	})
	if rule.Strategy == StrategyWeighted && len(groups) > 1 {
		moveFront(groups, p.weightedIndex(len(groups), func(i int) float64 { return groups[i].Weight }))
	}

	out := make([]target, 0, len(groups))
	for _, group := range groups {
		members := append([]Member(nil), group.Members...)
		slices.SortStableFunc(members, func(a, b Member) int {
			return cmp.Or(cmp.Compare(b.Weight, a.Weight), strings.Compare(a.Provider, b.Provider),
				strings.Compare(a.Model, b.Model), strings.Compare(a.KeyID, b.KeyID))
		})
		if group.Strategy == StrategyWeighted && len(members) > 1 {
			moveFront(members, p.weightedIndex(len(members), func(i int) float64 { return members[i].Weight }))
		}
		for _, member := range members {
			keyID, resolved := p.resolveKeyID(member)
			if !resolved {
				// A named key that no longer exists must not silently widen to
				// the provider's whole pool: skip the stale member instead.
				continue
			}
			out = append(out, target{
				provider: schemas.ModelProvider(member.Provider),
				model:    member.Model,
				keyID:    keyID,
			})
		}
	}
	return out
}

// weightedIndex picks one index proportionally to its weight. All-zero weights
// pick uniformly. Negative weights are rejected at config validation.
func (p *Plugin) weightedIndex(n int, weight func(int) float64) int {
	total := 0.0
	for i := 0; i < n; i++ {
		total += weight(i)
	}
	if total <= 0 {
		return int(p.rnd() * float64(n))
	}
	draw := p.rnd() * total
	for i := 0; i < n; i++ {
		draw -= weight(i)
		if draw < 0 {
			return i
		}
	}
	return n - 1
}

// moveFront moves the element at index to the front, shifting earlier ones.
func moveFront[T any](items []T, index int) {
	if index <= 0 || index >= len(items) {
		return
	}
	picked := items[index]
	copy(items[1:index+1], items[:index])
	items[0] = picked
}

// resolveKeyID turns a configured key name into the provider key's current ID.
// Names are resolved on every plan so keys added later are picked up without a
// restart. A name that cannot be resolved returns false, which drops the member
// instead of letting a typo route through the provider's entire key pool.
func (p *Plugin) resolveKeyID(member Member) (string, bool) {
	if member.KeyID != "" || member.KeyName == "" {
		return member.KeyID, true
	}
	if p.live == nil {
		return "", false
	}
	keys, ok := p.live.Views.ProviderKeyLists.Get(member.Provider)
	if !ok {
		return "", false
	}
	for _, key := range *keys {
		if key.Name == member.KeyName {
			return key.ID, true
		}
	}
	return "", false
}

func (t target) fallback() schemas.Fallback {
	return schemas.Fallback{Provider: t.provider, Model: t.model, KeyID: t.keyID}
}
