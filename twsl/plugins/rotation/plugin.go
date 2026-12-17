package rotation

import (
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/livestore"
)

// routingEngineVirtualProvider labels the virtual provider's selections in the
// routing engine log trail.
const routingEngineVirtualProvider = "virtual-provider"

// target is one resolved provider/model/key of a virtual provider's chain.
type target struct {
	provider schemas.ModelProvider
	model    string
	keyID    string
}

// compiledProviders is the immutable snapshot the request path reads. A reload
// swaps the whole pointer, so concurrent requests never see a partial edit.
// names lists the virtual provider names registered as known providers, so the
// next reload can unregister the ones it drops.
type compiledProviders struct {
	providers map[string]*VirtualProvider
	names     []string
}

// CatalogSink receives the models each virtual provider exposes, so the model
// catalog lists them beside the real providers. Reload publishes every provider's
// list and removes the ones it drops, under the plugin's reloadMu, so calls never
// interleave.
type CatalogSink interface {
	SetVirtualProviderModels(provider schemas.ModelProvider, models []string)
	RemoveVirtualProvider(provider schemas.ModelProvider)
}

// Plugin rewrites the chain a virtual provider request assembles. It holds only
// an atomically swapped settings snapshot and a random source: no per-request
// or stream-sized state lives on the plugin.
type Plugin struct {
	compiled atomic.Pointer[compiledProviders]
	// reloadMu serialises reloads so the known-provider registry follows the
	// snapshot that was published last.
	reloadMu sync.Mutex
	// live resolves key_name members to the provider's current key IDs. It is
	// optional: without it, a key_name member is dropped.
	live *livestore.Store
	// catalog receives each virtual provider's exposed models on every reload.
	// Optional: nil skips the publish.
	catalog CatalogSink
	// gates take limited targets out of the rotation. See SetGates.
	gates []Gate
	// state holds the cursors of the stateful strategies, keyed by virtual
	// provider, requested model and level. Nil when no live store was given.
	state *livestore.Table[string, *rotationState]
	// rnd returns a value in [0,1). Tests replace it to make weighted picks
	// deterministic.
	rnd func() float64
}

// New compiles settings into a plugin. live may be nil when no key names need
// resolving; catalog may be nil when the model catalog does not list virtual
// providers.
func New(settings Settings, live *livestore.Store, catalog CatalogSink) (*Plugin, error) {
	state, err := newStateTable(live)
	if err != nil {
		return nil, err
	}
	p := &Plugin{live: live, catalog: catalog, rnd: rand.Float64, state: state}
	if err := p.Reload(settings); err != nil {
		return nil, err
	}
	return p, nil
}

// Reload validates and publishes a new settings snapshot. The manager calls it
// after a stored change commits; the request path reads the previous snapshot
// until the swap succeeds. Every virtual provider name is registered as a known
// provider, so "<name>/<model>" splits; names the previous snapshot held and
// this one drops are unregistered.
func (p *Plugin) Reload(settings Settings) error {
	copied := cloneSettings(settings)
	if err := ValidateSettings(copied); err != nil {
		return err
	}
	next := &compiledProviders{
		providers: make(map[string]*VirtualProvider, len(copied.Providers)),
		names:     make([]string, 0, len(copied.Providers)),
	}
	for i := range copied.Providers {
		provider := &copied.Providers[i]
		next.providers[provider.Name] = provider
		next.names = append(next.names, provider.Name)
	}

	p.reloadMu.Lock()
	defer p.reloadMu.Unlock()
	previous := p.compiled.Swap(next)
	// A settings edit changes the candidate set and their weights, so cursors
	// from the previous document would describe a different rotation.
	if p.state != nil {
		p.state.Flush()
	}
	for _, name := range next.names {
		schemas.RegisterKnownProvider(schemas.ModelProvider(name))
		if p.catalog != nil {
			p.catalog.SetVirtualProviderModels(schemas.ModelProvider(name), ExposedModels(*next.providers[name]))
		}
	}
	if previous != nil {
		for _, name := range previous.names {
			if _, kept := next.providers[name]; !kept {
				schemas.UnregisterKnownProvider(schemas.ModelProvider(name))
				if p.catalog != nil {
					p.catalog.RemoveVirtualProvider(schemas.ModelProvider(name))
				}
			}
		}
	}
	return nil
}

// ExposedModels returns the model names a virtual provider answers to, sorted and
// deduplicated. An entry with deployments exposes its deployment keys, the
// requested names it serves; an entry without them exposes the model it
// configures, and a group exposes the deployment keys of each member that has
// deployments, the model of each member that has none.
func ExposedModels(vp VirtualProvider) []string {
	seen := make(map[string]struct{})
	add := func(model string) {
		if model != "" {
			seen[model] = struct{}{}
		}
	}
	for i := range vp.Entries {
		entry := &vp.Entries[i]
		if !entry.IsEnabled() {
			continue
		}
		if len(entry.Deployments) > 0 {
			for requested := range entry.Deployments {
				add(requested)
			}
			continue
		}
		if entry.Type == EntryTypeModel {
			add(entry.Model)
			continue
		}
		for _, member := range entry.Members {
			if len(member.Deployments) > 0 {
				for requested := range member.Deployments {
					add(requested)
				}
				continue
			}
			add(member.Model)
		}
	}
	out := make([]string, 0, len(seen))
	for model := range seen {
		out = append(out, model)
	}
	slices.Sort(out)
	return out
}

// cloneSettings keeps a reload from sharing mutable slices or maps with its
// caller.
func cloneSettings(settings Settings) Settings {
	out := Settings{Providers: make([]VirtualProvider, len(settings.Providers)), legacy: settings.legacy}
	for i, provider := range settings.Providers {
		out.Providers[i] = VirtualProvider{
			Name:      provider.Name,
			Strategy:  provider.Strategy,
			Blueprint: provider.Blueprint,
			Entries:   make([]Entry, len(provider.Entries)),
		}
		for j, entry := range provider.Entries {
			if entry.Enabled != nil {
				enabled := *entry.Enabled
				entry.Enabled = &enabled
			}
			entry.Members = slices.Clone(entry.Members)
			for k := range entry.Members {
				entry.Members[k].Deployments = cloneDeployments(entry.Members[k].Deployments)
			}
			entry.Deployments = cloneDeployments(entry.Deployments)
			out.Providers[i].Entries[j] = entry
		}
	}
	return out
}

func cloneDeployments(deployments map[string]string) map[string]string {
	if deployments == nil {
		return nil
	}
	out := make(map[string]string, len(deployments))
	for requested, upstream := range deployments {
		out[requested] = upstream
	}
	return out
}

// GetName implements schemas.BasePlugin.
func (p *Plugin) GetName() string { return PluginName }

// Cleanup implements schemas.BasePlugin. It unregisters the names Reload
// published and drops their catalog models, so a removed or disabled plugin
// leaves no provider names behind in the shared registry.
func (p *Plugin) Cleanup() error {
	p.reloadMu.Lock()
	defer p.reloadMu.Unlock()
	previous := p.compiled.Swap(&compiledProviders{providers: map[string]*VirtualProvider{}, names: []string{}})
	if p.state != nil {
		p.state.Flush()
	}
	if previous == nil {
		return nil
	}
	for _, name := range previous.names {
		schemas.UnregisterKnownProvider(schemas.ModelProvider(name))
		if p.catalog != nil {
			p.catalog.RemoveVirtualProvider(schemas.ModelProvider(name))
		}
	}
	return nil
}

// PreRequestHook replaces the primary and fallback chain of a request addressed
// to a virtual provider. Requests to any other provider are untouched.
func (p *Plugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	provider, requested := p.match(ctx, req)
	if provider == nil {
		return nil
	}
	// A virtual provider is a rotation plan: marking the request as rotating
	// gives session affinity and the circuit breaker the member-aware behaviour
	// they apply to any other rotation.
	ctx.SetValue(schemas.BifrostContextKeyRoutingTargetRotation, true)
	ordered := p.plan(ctx, provider, requested)
	if len(ordered) == 0 {
		// Nothing rotates: a matched-but-unservable request must not carry
		// rotating semantics into session affinity or the circuit breaker.
		ctx.ClearValue(schemas.BifrostContextKeyRoutingTargetRotation)
		return nil
	}

	// Keep fallbacks the OSS routing added that the plan does not already name.
	// The dedupe set is built only when there are existing fallbacks to dedupe
	// against; the common path (rotation alone) allocates no map.
	_, _, existing := req.GetRequestFields()
	fallbacks := make([]schemas.Fallback, 0, len(ordered)-1+len(existing))
	for _, t := range ordered[1:] {
		fallbacks = append(fallbacks, t.fallback())
	}
	if len(existing) > 0 {
		seen := make(map[target]struct{}, len(ordered)+len(existing))
		for _, t := range ordered {
			seen[t] = struct{}{}
		}
		for _, f := range existing {
			t := target{provider: f.Provider, model: f.Model, keyID: f.KeyID}
			if _, duplicate := seen[t]; duplicate {
				continue
			}
			seen[t] = struct{}{}
			fallbacks = append(fallbacks, f)
		}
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
	ctx.AppendRoutingEngineLog(routingEngineVirtualProvider, schemas.LogLevelInfo,
		"virtual provider: "+provider.Name+" selected "+string(primary.provider)+"/"+primary.model)
	return nil
}

// PreLLMHook implements schemas.LLMPlugin. Selection happens once, in
// PreRequestHook; per-attempt health gating belongs to the circuit breaker.
func (p *Plugin) PreLLMHook(_ *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	return req, nil, nil
}

// PostLLMHook implements schemas.LLMPlugin.
func (p *Plugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

// match resolves the virtual provider a request addresses and the model the
// caller asked it for. A request whose requested provider is a virtual provider
// name addresses it with the rest of the model; a bare model that equals a name
// addresses it with an empty model. Both values are the caller's own, read
// before routing rewrote them.
func (p *Plugin) match(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*VirtualProvider, string) {
	compiled := p.compiled.Load()
	if compiled == nil || len(compiled.providers) == 0 {
		return nil, ""
	}
	// A request already addressed to a virtual provider, by its current provider
	// field, is matched with its current model.
	if reqProvider, reqModel, _ := req.GetRequestFields(); reqProvider != "" {
		if vp := compiled.providers[string(reqProvider)]; vp != nil {
			return vp, reqModel
		}
	}
	provider, model := requestedFields(ctx, req)
	if provider == "" {
		return compiled.providers[model], ""
	}
	return compiled.providers[string(provider)], model
}

// requestedFields reads the caller's provider and model from the context, and
// falls back to the request's own fields when the context holds neither.
func requestedFields(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (schemas.ModelProvider, string) {
	provider, providerSet := ctx.Value(schemas.BifrostContextKeyRequestedProvider).(schemas.ModelProvider)
	model, modelSet := ctx.Value(schemas.BifrostContextKeyRequestedModel).(string)
	if providerSet && modelSet {
		return provider, model
	}
	reqProvider, reqModel, _ := req.GetRequestFields()
	if !providerSet {
		provider = reqProvider
	}
	if !modelSet {
		model = reqModel
	}
	return provider, model
}

// plan flattens a virtual provider into one ordered chain. Targets that have
// reached a limit are left out before any ordering, so a weighted draw splits
// their share over the others in proportion to weight. A group keeps its own
// weight while one member can serve. When every target is limited the whole
// chain is kept, so each limit is enforced and reported by the plugin that
// owns it.
func (p *Plugin) plan(ctx *schemas.BifrostContext, provider *VirtualProvider, requested string) []target {
	out, skipped := p.chain(ctx, provider, requested, true, true)
	if len(out) == 0 && skipped {
		// Every target is limited: keep the full chain so each limit is
		// enforced by its owner, but do not advance a cursor twice.
		out, _ = p.chain(ctx, provider, requested, false, false)
	}
	return out
}

// chain builds the ordered chain. The provider strategy orders its entries;
// each group entry then expands into its members in the group's own order.
// Every member is a real provider/model/key target, so session affinity and
// core fallbacks keep working unchanged. skipped reports that a limit left a
// target out.
func (p *Plugin) chain(ctx *schemas.BifrostContext, provider *VirtualProvider, requested string, skipLimited, commit bool) (out []target, skipped bool) {
	// The members of entry i that can serve are candidates[spans[i][0]:spans[i][1]].
	size := 0
	for i := range provider.Entries {
		size += max(1, len(provider.Entries[i].Members))
	}
	candidates := make([]candidate, 0, size)
	spans := make([][2]int, len(provider.Entries))
	eligible := make([]int, 0, len(provider.Entries))
	add := func(providerName, model, keyID, keyName string, weight float64) {
		// A key name that cannot be resolved drops the target: it must not
		// silently widen to the provider's whole key pool.
		resolved, ok := p.resolveKeyID(providerName, keyID, keyName)
		if !ok {
			return
		}
		t := target{provider: schemas.ModelProvider(providerName), model: model, keyID: resolved}
		if skipLimited {
			if reason := p.limited(ctx, t); reason != "" {
				skipped = true
				ctx.AppendRoutingEngineLog(routingEngineVirtualProvider, schemas.LogLevelInfo,
					"virtual provider: "+provider.Name+" skips "+providerName+"/"+model+", limit reached ("+string(reason)+")")
				return
			}
		}
		candidates = append(candidates, candidate{target: t, weight: weight})
	}
	for i := range provider.Entries {
		entry := &provider.Entries[i]
		if !entry.IsEnabled() {
			continue
		}
		if !servesRequested(entry, requested) {
			continue
		}
		start := len(candidates)
		if entry.Type == EntryTypeModel {
			add(entry.Provider, upstreamModel(entry.Model, entry.Deployments, requested), entry.KeyID, entry.KeyName, entry.Weight)
		} else {
			for k := range entry.Members {
				member := &entry.Members[k]
				if !memberServes(member, requested) {
					continue
				}
				add(member.Provider, memberUpstreamModel(member, entry, requested), member.KeyID, member.KeyName, member.Weight)
			}
		}
		if len(candidates) > start {
			spans[i] = [2]int{start, len(candidates)}
			eligible = append(eligible, i)
		}
	}

	entries := p.order(eligible, provider.Strategy,
		func(i int) float64 { return provider.Entries[i].Weight },
		func(i int) string { return livestore.EncodeKey("entry", provider.Entries[i].ID) },
		livestore.EncodeKey(provider.Name, requested, "entries"), commit)
	out = make([]target, 0, len(candidates))
	for _, i := range entries {
		start, end := spans[i][0], spans[i][1]
		// A model entry holds one candidate and has no strategy of its own.
		members := p.order(indexRange(end-start), provider.Entries[i].Strategy,
			func(k int) float64 { return candidates[start+k].weight },
			func(k int) string { return targetKey(candidates[start+k].target) },
			livestore.EncodeKey(provider.Name, requested, "group", provider.Entries[i].ID), commit)
		for _, k := range members {
			out = append(out, candidates[start+k].target)
		}
	}
	return out, skipped
}

// candidate is one resolved target and its weight within its entry.
type candidate struct {
	target target
	weight float64
}

// servesRequested reports whether an entry can answer the requested model. An
// entry with deployments serves only the requested models it names; one without
// serves any request.
func servesRequested(entry *Entry, requested string) bool {
	if len(entry.Deployments) == 0 {
		return true
	}
	_, ok := entry.Deployments[requested]
	return ok
}

// upstreamModel returns the model a target runs. A deployment mapping replaces
// the configured model; without one the configured model stands.
func upstreamModel(configured string, deployments map[string]string, requested string) string {
	if len(deployments) == 0 {
		return configured
	}
	return deployments[requested]
}

// memberServes reports whether a group member can answer the requested model.
// A member with deployments serves only the requested models it names; one
// without serves any request the entry serves.
func memberServes(member *Member, requested string) bool {
	if len(member.Deployments) == 0 {
		return true
	}
	_, ok := member.Deployments[requested]
	return ok
}

// memberUpstreamModel returns the model a group member runs for a request: its
// own deployment mapping when it names the requested model, otherwise the
// entry's mapping, otherwise the member's configured model.
func memberUpstreamModel(member *Member, entry *Entry, requested string) string {
	if upstream, ok := member.Deployments[requested]; ok {
		return upstream
	}
	return upstreamModel(member.Model, entry.Deployments, requested)
}

// order returns the indices in the order a strategy serves them. The input
// slice is reordered in place. Ordered and fill-first keep the list order;
// round-robin and weighted-round-robin sort by stable target identity so their
// state survives a change in the configured order, then move the picked
// target to the front. commit is false for the pass that keeps an all-limited
// chain, so that pass cannot advance a cursor.
func (p *Plugin) order(indices []int, strategy string, weight func(int) float64, identity func(int) string, scope string, commit bool) []int {
	switch strategy {
	case StrategyRoundRobin:
		if p.state == nil || len(indices) < 2 {
			return indices
		}
		sortByIdentity(indices, identity)
		ids := make([]string, len(indices))
		for i, index := range indices {
			ids[i] = identity(index)
		}
		moveFront(indices, p.roundRobinPick(scope, ids, commit))
		return indices
	case StrategyWeightedRoundRobin:
		if p.state == nil || len(indices) < 2 {
			return p.weightedOrder(indices, weight)
		}
		sortByIdentity(indices, identity)
		ids := make([]string, len(indices))
		weights := make([]float64, len(indices))
		for i, index := range indices {
			ids[i] = identity(index)
			weights[i] = weight(index)
		}
		moveFront(indices, p.smoothWeightedPick(scope, ids, weights, commit))
		return indices
	case StrategyWeighted:
		return p.weightedOrder(indices, weight)
	default:
		return indices
	}
}

// weightedOrder sorts by weight, highest first with ties in list order, then
// draws the primary proportionally to weight and moves it to the front.
func (p *Plugin) weightedOrder(indices []int, weight func(int) float64) []int {
	if len(indices) < 2 {
		return indices
	}
	slices.SortStableFunc(indices, func(a, b int) int {
		wa, wb := weight(a), weight(b)
		switch {
		case wa > wb:
			return -1
		case wa < wb:
			return 1
		}
		return 0
	})
	moveFront(indices, p.weightedIndex(len(indices), func(i int) float64 { return weight(indices[i]) }))
	return indices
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

// indexRange returns 0..n-1.
func indexRange(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

// resolveKeyID turns a pinned key ID or a key name into the provider key's
// current ID. A key ID is used as given. A key name is resolved on every plan so
// keys added later are picked up without a restart. Neither set means the
// provider's pool, which resolves to an empty pin. A name that cannot be
// resolved returns false.
func (p *Plugin) resolveKeyID(provider, keyID, keyName string) (string, bool) {
	if keyID != "" || keyName == "" {
		return keyID, true
	}
	if p.live == nil {
		return "", false
	}
	keys, ok := p.live.Views.ProviderKeyLists.Get(provider)
	if !ok {
		return "", false
	}
	for _, key := range *keys {
		if key.Name == keyName {
			return key.ID, true
		}
	}
	return "", false
}

func (t target) fallback() schemas.Fallback {
	return schemas.Fallback{Provider: t.provider, Model: t.model, KeyID: t.keyID}
}
