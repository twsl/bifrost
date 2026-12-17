// Package circuitbreaker watches provider response headers and reroutes a
// provider+model route to its fallback while its circuit is open.
package circuitbreaker

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/types"
)

// attemptRouteKey carries the route of the current attempt from PreLLMHook to
// PostLLMHook. It holds two small strings, never stream-sized data.
const attemptRouteKey schemas.BifrostContextKey = "bifrost-circuit-breaker-attempt-route"

const (
	defaultCooldown = 30 * time.Second
	// maxHeaderCooldown bounds a header-driven cooldown. A provider hint
	// beyond a day is not trusted to park a route, and clamping before the
	// millisecond multiplication keeps the conversion from overflowing.
	maxHeaderCooldown = 24 * time.Hour
	maxChainDepth     = 16
)

// LimitObserver answers whether one kind of budget or limit is exhausted for
// a route. An empty keyID asks about the route as a whole; a set one asks about
// that key on it. Nothing is latched here: a limit circuit follows the answer.
type LimitObserver interface {
	Limited(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) rotation.LimitReason
}

// LimitObservers supplies the two limit sources a policy can watch. The
// edition wires them lazily, so a plugin that is disabled or rebuilt is
// followed without rewiring the circuit breaker.
type LimitObservers struct {
	UsageBudget LimitObserver
	Governance  LimitObserver
}

type attemptRoute struct {
	provider string
	model    string
}

type routeKey struct {
	provider string
	model    string
}

// Plugin is the built-in circuit breaker. It holds no runtime-owned maps: the
// policy snapshot and the circuit states both live in the live store.
type Plugin struct {
	store  *Store
	logger schemas.Logger
	limits LimitObservers
}

// Init builds the plugin from explicit handles and a decoded policy document.
// The boot adapter owns the config.json plugin entry and lib.Config; this
// package only consumes the resolved config. When a store is configured it owns the document, and
// its stored value wins over the seed.
func Init(
	ctx context.Context,
	config *types.CircuitBreakerConfig,
	logger schemas.Logger,
	configStore configstore.ConfigStore,
	live *livestore.Store,
	limits LimitObservers,
) (*Plugin, error) {
	if configStore == nil && logger != nil {
		logger.Warn("circuit breaker plugin has no config store; policies come from config.json only")
	}
	store, err := NewStore(ctx, live)
	if err != nil {
		return nil, err
	}
	resolved := config
	if configStore != nil {
		stored, err := editionstore.Get(ctx, configStore)
		if err != nil {
			if logger != nil {
				logger.Warn("[circuit-breaker] hydrate from configstore failed: %v", err)
			}
		} else {
			resolved = stored
		}
	}
	store.SetPolicies(resolved)
	return &Plugin{store: store, logger: logger, limits: limits}, nil
}

// NewWithStore builds a plugin around an existing store, used by the manager
// and by tests. The manager only reads state, so it needs no limit observers.
func NewWithStore(store *Store, logger schemas.Logger) *Plugin {
	return &Plugin{store: store, logger: logger}
}

// SetLimits installs the budget and limit observers. It is called at boot and
// by tests before the first request, not while requests are served.
func (p *Plugin) SetLimits(limits LimitObservers) { p.limits = limits }

// GetName implements schemas.BasePlugin.
func (p *Plugin) GetName() string { return PluginName }

// Cleanup implements schemas.BasePlugin. The live store owns the tables and
// closes them with the process.
func (p *Plugin) Cleanup() error { return nil }

// PreRequestHook redirects a request whose primary circuit is open. It runs
// once per top-level request and its mutations are committed to the request.
// Core stamps BifrostContextKeySelectedKeyID only when its worker selects a
// key, after this hook, so a key-scoped circuit follows its shared circuit
// here (opened once every key it names has tripped); a single tripped key is
// enforced per attempt in PreLLMHook instead.
func (p *Plugin) PreRequestHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) error {
	if rotating, _ := ctx.Value(schemas.BifrostContextKeyRoutingTargetRotation).(bool); rotating {
		// Health gates each member in PreLLMHook. Keep the chain intact for session affinity.
		return nil
	}
	snapshot := p.store.Snapshot()
	if snapshot == nil || len(snapshot.Policies) == 0 {
		return nil
	}
	now := time.Now()
	provider, model, fallbacks := req.GetRequestFields()
	keyID := selectedKeyID(ctx)

	primary := attemptRoute{provider: string(provider), model: model}
	if p.follow(ctx, &primary, snapshot, keyID, now) {
		req.SetProvider(schemas.ModelProvider(primary.provider))
		req.SetModel(primary.model)
	}

	if len(fallbacks) > 0 {
		redirected := make([]schemas.Fallback, 0, len(fallbacks))
		for _, fallback := range fallbacks {
			target := attemptRoute{provider: string(fallback.Provider), model: fallback.Model}
			// A fallback uses its own keys, so a key-scoped circuit on the
			// primary route does not apply to it.
			if p.follow(ctx, &target, snapshot, "", now) {
				fallback.Provider = schemas.ModelProvider(target.provider)
				fallback.Model = target.model
			}
			redirected = append(redirected, fallback)
		}
		req.SetFallbacks(redirected)
	}
	return nil
}

// follow walks a chain of open circuits until it reaches a closed one. A chain
// that leads back to a route it already passed stops at the last new target.
func (p *Plugin) follow(ctx *schemas.BifrostContext, route *attemptRoute, snapshot *PolicySnapshot, keyID string, now time.Time) bool {
	var visited map[routeKey]struct{}
	changed := false
	for depth := 0; depth < maxChainDepth; depth++ {
		var policy *types.CircuitBreakerPolicy
		for _, candidate := range enabledPolicies(snapshot, route.provider, route.model) {
			if p.circuitOpen(ctx, candidate, keyID, now) {
				policy = candidate
				break
			}
		}
		// No open policy ends the walk. A fallbackless policy also ends it
		// without rewriting the route: the attempt is refused in PreLLMHook
		// with fallbacks allowed, so a virtual provider's next target (or the
		// caller's own fallback) serves instead.
		if policy == nil || policy.FallbackProvider == "" || policy.FallbackModel == "" {
			return changed
		}
		if visited == nil {
			visited = make(map[routeKey]struct{}, 2)
		}
		key := routeKey{provider: route.provider, model: route.model}
		if _, ok := visited[key]; ok {
			return changed
		}
		visited[key] = struct{}{}
		route.provider = policy.FallbackProvider
		route.model = policy.FallbackModel
		changed = true
		keyID = ""
	}
	return changed
}

// PreLLMHook records the route of this attempt so the post-hook can tell a
// primary response from a fallback one. It also enforces latched circuits
// for the attempt: core stamps BifrostContextKeySelectedKeyID in its worker
// (executeRequestWithRetries) when it selects a key, which is after these
// hooks have run, so a key-scoped circuit cannot wait for that stamp. It is
// enforced against the keys this attempt can actually use — a direct or
// pinned key, the provider key pool narrowed through
// BifrostContextKeyGovernanceIncludeOnlyKeys (the key selection the worker
// then performs), or a SelectedKeyID a caller already stamped. When no
// candidate remains, the attempt short-circuits with fallbacks allowed, so
// core tries the configured fallbacks.
func (p *Plugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	provider, model, _ := req.GetRequestFields()
	route := attemptRoute{provider: string(provider), model: model}
	if rotating, _ := ctx.Value(schemas.BifrostContextKeyRoutingTargetRotation).(bool); rotating {
		if p.rotationTargetCoolingDown(ctx, route, time.Now()) {
			ctx.ClearValue(attemptRouteKey)
			status := 503
			message := fmt.Sprintf("Rotation target %s/%s is cooling down", provider, model)
			schemas.AppendToContextList(ctx, schemas.BifrostContextKeyRoutingEnginesUsed, schemas.RoutingEngineCircuitBreaker)
			ctx.AppendRoutingEngineLog(schemas.RoutingEngineCircuitBreaker, schemas.LogLevelInfo, message)
			return req, &schemas.LLMPluginShortCircuit{Error: &schemas.BifrostError{
				IsBifrostError: true, StatusCode: &status, AllowFallbacks: schemas.Ptr(true), Error: &schemas.ErrorField{Message: message},
			}}, nil
		}
	} else if p.latchedCircuitBlocksAttempt(ctx, route, time.Now()) {
		ctx.ClearValue(attemptRouteKey)
		status := 503
		message := fmt.Sprintf("Circuit breaker for %s/%s is open", provider, model)
		schemas.AppendToContextList(ctx, schemas.BifrostContextKeyRoutingEnginesUsed, schemas.RoutingEngineCircuitBreaker)
		ctx.AppendRoutingEngineLog(schemas.RoutingEngineCircuitBreaker, schemas.LogLevelInfo, message)
		return req, &schemas.LLMPluginShortCircuit{Error: &schemas.BifrostError{
			IsBifrostError: true, StatusCode: &status, AllowFallbacks: schemas.Ptr(true), Error: &schemas.ErrorField{Message: message},
		}}, nil
	}
	ctx.SetValue(attemptRouteKey, route)
	return req, nil, nil
}

// latchedCircuitBlocksAttempt reports whether a latched circuit blocks this
// attempt, narrowing the eligible key pool in place when a healthy key
// remains. Limit-source circuits are not latched here: they follow their
// gate in PreRequestHook and in Limited.
func (p *Plugin) latchedCircuitBlocksAttempt(ctx *schemas.BifrostContext, route attemptRoute, now time.Time) bool {
	snapshot := p.store.Snapshot()
	if snapshot == nil || len(snapshot.Policies) == 0 {
		return false
	}
	policies := enabledPolicies(snapshot, route.provider, route.model)
	if len(policies) == 0 {
		return false
	}
	for _, policy := range policies {
		if p.store.IsOpen(circuitKey(policy.Name, ""), now) {
			return true
		}
	}
	keyScoped := make([]*types.CircuitBreakerPolicy, 0, len(policies))
	for _, policy := range policies {
		if len(policy.PrimaryKeyIDs) > 0 {
			keyScoped = append(keyScoped, policy)
		}
	}
	if len(keyScoped) == 0 {
		return false
	}
	if direct, ok := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key); ok {
		return direct.ID != "" && anyStoredCircuitOpen(p, keyScoped, direct.ID, now)
	}
	pinID, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string)
	pinName, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyName).(string)
	pinID, pinName = strings.TrimSpace(pinID), strings.TrimSpace(pinName)
	if p.store.live != nil {
		if keys, ok := p.store.live.Views.ProviderKeyLists.Get(route.provider); ok && keys != nil {
			allowed, restricted := ctx.Value(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys).([]string)
			eligible := func(key schemas.Key) bool {
				if key.Enabled != nil && !*key.Enabled {
					return false
				}
				if restricted && !contains(allowed, key.ID) {
					return false
				}
				if pinID != "" {
					return pinID == key.ID
				}
				return pinName == "" || pinName == key.Name
			}
			eligibleCount := 0
			var filtered []string
			for i, key := range *keys {
				if !eligible(key) {
					continue
				}
				eligibleCount++
				if anyStoredCircuitOpen(p, keyScoped, key.ID, now) {
					if filtered == nil {
						filtered = make([]string, 0, eligibleCount-1)
						for _, previous := range (*keys)[:i] {
							if eligible(previous) {
								filtered = append(filtered, previous.ID)
							}
						}
					}
					continue
				}
				if filtered != nil {
					filtered = append(filtered, key.ID)
				}
			}
			if eligibleCount > 0 {
				if filtered == nil {
					return false
				}
				if len(filtered) == 0 {
					return true
				}
				ctx.SetValue(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys, filtered)
				return false
			}
		}
	}
	id := pinID
	if id == "" {
		// A SelectedKeyID from a previous attempt names that attempt's key,
		// so only a primary attempt may fall back to a stamp already present.
		if fallbackIndex, _ := ctx.Value(schemas.BifrostContextKeyFallbackIndex).(int); fallbackIndex == 0 {
			id = selectedKeyID(ctx)
		}
	}
	return id != "" && anyStoredCircuitOpen(p, keyScoped, id, now)
}

// anyStoredCircuitOpen reports whether any of the policies holds back keyID
// through a latched circuit.
func anyStoredCircuitOpen(p *Plugin, policies []*types.CircuitBreakerPolicy, keyID string, now time.Time) bool {
	for _, policy := range policies {
		if p.storedCircuitOpen(policy, keyID, now) {
			return true
		}
	}
	return false
}

// rotationCircuitKey identifies an automatic cooldown independently of named policies.
func rotationCircuitKey(route attemptRoute, keyID string) string {
	return "rotation\x00" + route.provider + "\x00" + route.model + "\x00" + keyID
}

// rotationKeyCircuitKey cools one key of a provider for every model it serves.
// A quota or rejected credential applies to the account behind the key, so a
// sibling model of the same group must not be tried while it is cooling.
func rotationKeyCircuitKey(provider, keyID string) string {
	return "rotation\x00" + provider + "\x00\x00" + keyID
}

func (p *Plugin) rotationTargetCoolingDown(ctx *schemas.BifrostContext, route attemptRoute, now time.Time) bool {
	policies := enabledPolicies(p.store.Snapshot(), route.provider, route.model)
	if p.store.IsOpen(rotationCircuitKey(route, ""), now) {
		return true
	}
	for _, policy := range policies {
		if len(policy.PrimaryKeyIDs) == 0 && p.circuitOpen(ctx, policy, "", now) {
			return true
		}
	}
	if _, direct := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key); direct {
		return false
	}
	cooling := func(id string) bool {
		if p.store.IsOpen(rotationCircuitKey(route, id), now) ||
			p.store.IsOpen(rotationKeyCircuitKey(route.provider, id), now) {
			return true
		}
		for _, policy := range policies {
			if p.circuitOpen(ctx, policy, id, now) {
				return true
			}
		}
		return false
	}
	pin, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string)
	if pin = strings.TrimSpace(pin); pin != "" {
		return cooling(pin)
	}
	keys, ok := p.store.live.Views.ProviderKeyLists.Get(route.provider)
	if !ok {
		return false
	}
	name, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyName).(string)
	name = strings.TrimSpace(name)
	allowed, restricted := ctx.Value(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys).([]string)
	eligible := make([]string, 0, len(*keys))
	removed := false
	for _, key := range *keys {
		if (name != "" && key.Name != name) || (restricted && !contains(allowed, key.ID)) {
			continue
		}
		if cooling(key.ID) {
			removed = true
			continue
		}
		eligible = append(eligible, key.ID)
	}
	if !removed {
		return false
	}
	if len(eligible) == 0 {
		return true
	}
	ctx.SetValue(schemas.BifrostContextKeyGovernanceIncludeOnlyKeys, eligible)
	return false
}

// Limited implements rotation.Gate: a virtual provider leaves a target out of
// its rotation while this plugin would refuse it. An empty keyID asks about the
// route as a whole.
func (p *Plugin) Limited(ctx *schemas.BifrostContext, provider schemas.ModelProvider, model, keyID string) rotation.LimitReason {
	route := attemptRoute{provider: string(provider), model: model}
	now := time.Now()
	policies := enabledPolicies(p.store.Snapshot(), route.provider, model)
	for _, policy := range policies {
		if reason := p.limitReason(ctx, policy, keyID); reason != "" {
			return reason
		}
	}
	open := p.store.IsOpen(rotationCircuitKey(route, keyID), now)
	if keyID != "" {
		open = open || p.store.IsOpen(rotationKeyCircuitKey(route.provider, keyID), now)
	}
	// A route circuit holds back every key, and a key-scoped policy also has
	// a route circuit once all its keys have tripped. Check both unconditionally:
	// the stored state already narrows a key-scoped policy to the named keys.
	if !open {
		open = anyStoredCircuitOpen(p, policies, keyID, now)
	}
	if open {
		return rotation.LimitCooldown
	}
	return ""
}

func (p *Plugin) observeRotationCooldowns(ctx *schemas.BifrostContext, route attemptRoute, headers map[string]string) {
	if _, direct := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key); direct {
		return
	}
	attempts, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord)
	now := time.Now()
	servedKey := ""
	if len(attempts) > 0 && attempts[len(attempts)-1].FailReason == nil {
		servedKey = attempts[len(attempts)-1].KeyID
	}
	for _, attempt := range attempts {
		if servedKey != "" && attempt.KeyID == servedKey {
			continue
		}
		switch attempt.FailureClass {
		case schemas.FailureClassQuota, schemas.FailureClassRateLimit, schemas.FailureClassTimeout:
			cooldown := rotationRetryCooldown(attempt.RetryAfter)
			p.store.Open(rotationCircuitKey(route, attempt.KeyID), cooldown, now)
			if attempt.FailureClass.CoversAllModels() {
				p.store.Open(rotationKeyCircuitKey(route.provider, attempt.KeyID), cooldown, now)
			}
		}
	}
	// A response can report an already-exhausted request or token window
	// while still serving the request. Park the key whose response carried
	// the headers until the latest such window resets, so the next request
	// advances instead of being refused.
	if reset, ok := exhaustedWindowReset(headers, now); ok {
		keyID := ""
		if len(attempts) > 0 {
			keyID = attempts[len(attempts)-1].KeyID
		}
		cooldown := reset.Sub(now)
		if cooldown > maxHeaderCooldown {
			cooldown = maxHeaderCooldown
		}
		key := rotationCircuitKey(route, keyID)
		if state, exists := p.store.circuits.Get(key); !exists || state == nil || !state.ExpiresAt.After(now.Add(cooldown)) {
			p.store.Open(key, cooldown, now)
		}
	}
}

// rotationRetryCooldown converts a provider retry hint (milliseconds) into a
// cooldown, clamped before the conversion so a huge hint cannot overflow the
// duration or park the route for years.
func rotationRetryCooldown(retryAfterMs int64) time.Duration {
	if retryAfterMs <= 0 {
		return defaultCooldown
	}
	if retryAfterMs >= int64(maxHeaderCooldown/time.Millisecond) {
		return maxHeaderCooldown
	}
	return time.Duration(retryAfterMs) * time.Millisecond
}

// PostLLMHook evaluates provider response headers against the matched policy
// and opens the circuit when the condition fires. Streams are observed at completion or on failure.
func (p *Plugin) PostLLMHook(ctx *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	rotating, _ := ctx.Value(schemas.BifrostContextKeyRoutingTargetRotation).(bool)
	snapshot := p.store.Snapshot()
	hasPolicies := snapshot != nil && len(snapshot.Policies) > 0
	if !rotating && !hasPolicies {
		return resp, bifrostErr, nil
	}
	attempt, _ := ctx.Value(attemptRouteKey).(attemptRoute)
	if attempt.model == "" {
		return resp, bifrostErr, nil
	}
	if resp != nil && bifrostErr == nil {
		if fields := resp.GetExtraFields(); fields != nil && bifrost.IsStreamRequestType(fields.RequestType) && !bifrost.IsFinalChunk(ctx) {
			return resp, bifrostErr, nil
		}
	}
	headers, _ := ctx.Value(schemas.BifrostContextKeyProviderResponseHeaders).(map[string]string)
	if len(headers) == 0 && resp != nil {
		if fields := resp.GetExtraFields(); fields != nil {
			headers = fields.ProviderResponseHeaders
		}
	}
	if rotating {
		p.observeRotationCooldowns(ctx, attempt, headers)
	}
	if !hasPolicies {
		return resp, bifrostErr, nil
	}

	if rotating && bifrostErr != nil && len(headers) == 0 {
		attempts, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord)
		if len(attempts) == 0 {
			// A later plugin can reject the attempt before it reaches the provider.
			return resp, bifrostErr, nil
		}
	}
	// Observed names are offered to the policy editor for this route. Recording
	// happens for every route once any policy exists, so a new policy can see
	// what the model has been answering with.
	p.store.RecordHeaders(attempt.provider, attempt.model, headers)

	now := time.Now()
	status := responseStatus(resp, bifrostErr)
	keyID := selectedKeyID(ctx)
	for _, policy := range enabledPolicies(snapshot, attempt.provider, attempt.model) {
		if !conditionMatches(&policy.Condition, headers, status) {
			continue
		}
		// A limit source is not latched: its own gate holds the circuit open until
		// capacity returns. It only takes part in the latch when an AND condition
		// needs it to be reached at the same time as the response signals.
		if hasLimitSignal(&policy.Condition) && strings.EqualFold(strings.TrimSpace(policy.Condition.Operator), "AND") &&
			p.limitReason(ctx, policy, keyID) == "" {
			continue
		}
		cooldown := cooldownFor(policy, headers, now)
		if len(policy.PrimaryKeyIDs) == 0 {
			p.store.Open(circuitKey(policy.Name, ""), cooldown, now)
			continue
		}
		// Signals from keys outside a key-scoped policy leave its circuits alone.
		if keyID == "" || !contains(policy.PrimaryKeyIDs, keyID) {
			continue
		}
		p.store.Open(circuitKey(policy.Name, keyID), cooldown, now)
		allTripped := true
		for _, id := range policy.PrimaryKeyIDs {
			if !p.store.IsOpen(circuitKey(policy.Name, id), now) {
				allTripped = false
				break
			}
		}
		if allTripped {
			p.store.Open(circuitKey(policy.Name, ""), cooldown, now)
		}
	}
	return resp, bifrostErr, nil
}

var (
	_ schemas.LLMPlugin = (*Plugin)(nil)
	_ rotation.Gate     = (*Plugin)(nil)
)

// enabledPolicies lists every enabled policy configured for one
// provider/model route, in stored order. A route may carry several policies
// (one per signal family, for example), and each is evaluated on its own.
func enabledPolicies(snapshot *PolicySnapshot, provider, model string) []*types.CircuitBreakerPolicy {
	if snapshot == nil {
		return nil
	}
	var out []*types.CircuitBreakerPolicy
	for i := range snapshot.Policies {
		policy := &snapshot.Policies[i]
		if policy.Enabled && policy.PrimaryProvider == provider && policy.PrimaryModel == model {
			out = append(out, policy)
		}
	}
	return out
}

func selectedKeyID(ctx *schemas.BifrostContext) string {
	id, _ := ctx.Value(schemas.BifrostContextKeySelectedKeyID).(string)
	return id
}

// storedCircuitOpen reports whether a latched circuit holds back this request.
// A key-scoped policy also holds back every key once all its keys have
// tripped and its shared circuit is open, whatever key this request carries.
func (p *Plugin) storedCircuitOpen(policy *types.CircuitBreakerPolicy, keyID string, now time.Time) bool {
	if len(policy.PrimaryKeyIDs) == 0 {
		return p.store.IsOpen(circuitKey(policy.Name, ""), now)
	}
	if p.store.IsOpen(circuitKey(policy.Name, ""), now) {
		return true
	}
	if keyID != "" && contains(policy.PrimaryKeyIDs, keyID) {
		return p.store.IsOpen(circuitKey(policy.Name, keyID), now)
	}
	return false
}

// circuitOpen reports whether a policy's circuit holds back this request. A
// budget or limit source adds no timed state: the circuit follows the gate.
func (p *Plugin) circuitOpen(ctx *schemas.BifrostContext, policy *types.CircuitBreakerPolicy, keyID string, now time.Time) bool {
	return p.storedCircuitOpen(policy, keyID, now) || p.limitReason(ctx, policy, keyID) != ""
}

func hasLimitSignal(condition *types.CircuitBreakerCondition) bool {
	if condition == nil {
		return false
	}
	for i := range condition.Signals {
		if types.IsCircuitBreakerLimitSource(condition.Signals[i].Source) {
			return true
		}
	}
	return false
}

// limitReason returns the reason of a limit source currently reached, or an
// empty reason when none is. OR needs one reached source, AND needs all.
func (p *Plugin) limitReason(ctx *schemas.BifrostContext, policy *types.CircuitBreakerPolicy, keyID string) rotation.LimitReason {
	if policy == nil || ctx == nil || !hasLimitSignal(&policy.Condition) {
		return ""
	}
	or := !strings.EqualFold(strings.TrimSpace(policy.Condition.Operator), "AND")
	found := rotation.LimitReason("")
	for i := range policy.Condition.Signals {
		signal := &policy.Condition.Signals[i]
		if !types.IsCircuitBreakerLimitSource(signal.Source) {
			continue
		}
		reason := p.limitSourceReached(ctx, signal.Source, policy, keyID)
		if or {
			if reason != "" {
				return reason
			}
			continue
		}
		if reason == "" {
			return ""
		}
		if found == "" {
			found = reason
		}
	}
	return found
}

// limitSourceReached asks one observer whether its limit is exhausted for the
// policy's primary route. A route-level answer applies to every key. A
// key-scoped policy opens only when every key it names is exhausted, and a
// route-level policy waits for every eligible key of the route; disabled or
// non-pinned keys are never candidates.
func (p *Plugin) limitSourceReached(ctx *schemas.BifrostContext, source string, policy *types.CircuitBreakerPolicy, keyID string) rotation.LimitReason {
	var observer LimitObserver
	var expected rotation.LimitReason
	switch source {
	case types.CircuitBreakerSourceUsageBudget:
		observer, expected = p.limits.UsageBudget, rotation.LimitUsageBudget
	case types.CircuitBreakerSourceGovernanceLimit:
		observer, expected = p.limits.Governance, rotation.LimitGovernance
	default:
		return ""
	}
	if observer == nil {
		return ""
	}
	provider := schemas.ModelProvider(policy.PrimaryProvider)
	model := policy.PrimaryModel
	if observer.Limited(ctx, provider, model, "") == expected {
		return expected
	}
	if _, direct := ctx.Value(schemas.BifrostContextKeyDirectKey).(schemas.Key); direct {
		return ""
	}
	if keyID != "" && len(policy.PrimaryKeyIDs) > 0 && !contains(policy.PrimaryKeyIDs, keyID) {
		return ""
	}
	ids := p.limitKeyIDs(ctx, policy, keyID)
	if len(ids) == 0 {
		return ""
	}
	for _, id := range ids {
		if observer.Limited(ctx, provider, model, id) != expected {
			return ""
		}
	}
	return expected
}

// limitKeyIDs lists the keys a limit source must see exhausted before it can
// open the circuit. A caller's direct key and a key pin narrow the candidates
// the same way the rotation plugin's own gate does.
func (p *Plugin) limitKeyIDs(ctx *schemas.BifrostContext, policy *types.CircuitBreakerPolicy, keyID string) []string {
	if len(policy.PrimaryKeyIDs) > 0 {
		return policy.PrimaryKeyIDs
	}
	if keyID != "" {
		return []string{keyID}
	}
	if p.store.live == nil {
		return nil
	}
	keys, ok := p.store.live.Views.ProviderKeyLists.Get(policy.PrimaryProvider)
	if !ok || keys == nil {
		return nil
	}
	pinID, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyID).(string)
	pinName, _ := ctx.Value(schemas.BifrostContextKeyAPIKeyName).(string)
	pinID, pinName = strings.TrimSpace(pinID), strings.TrimSpace(pinName)
	out := make([]string, 0, len(*keys))
	for _, key := range *keys {
		if (key.Enabled != nil && !*key.Enabled) || (pinID != "" && key.ID != pinID) ||
			(pinID == "" && pinName != "" && key.Name != pinName) {
			continue
		}
		out = append(out, key.ID)
	}
	return out
}

func contains(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func headerValue(headers map[string]string, name string) (string, bool) {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value, true
		}
	}
	return "", false
}

// responseStatus is the HTTP status the provider answered with. A failed
// attempt carries it on the Bifrost error; a successful attempt is a 200. A
// status of zero means no HTTP response was observed.
func responseStatus(resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) int {
	if bifrostErr != nil && bifrostErr.StatusCode != nil {
		return *bifrostErr.StatusCode
	}
	if resp != nil {
		if resp.PassthroughResponse != nil && resp.PassthroughResponse.StatusCode > 0 {
			return resp.PassthroughResponse.StatusCode
		}
		return 200
	}
	return 0
}

// conditionMatches evaluates the response signals of a condition. Budget and
// limit sources have no response fields: they are evaluated live against their
// gates, so they are not part of a latched circuit here.
func conditionMatches(condition *types.CircuitBreakerCondition, headers map[string]string, status int) bool {
	if condition == nil {
		return false
	}
	or := !strings.EqualFold(strings.TrimSpace(condition.Operator), "AND")
	responseSignals := 0
	for i := range condition.Signals {
		signal := &condition.Signals[i]
		if types.IsCircuitBreakerLimitSource(signal.Source) {
			continue
		}
		responseSignals++
		matched := signalMatches(signal, headers, status)
		if or && matched {
			return true
		}
		if !or && !matched {
			return false
		}
	}
	return responseSignals > 0 && !or
}

func signalMatches(signal *types.CircuitBreakerSignal, headers map[string]string, status int) bool {
	if types.IsCircuitBreakerLimitSource(signal.Source) {
		return false
	}
	if signal.Source == types.CircuitBreakerSourceStatus {
		if status == 0 {
			return false
		}
		if signal.StatusCode != 0 {
			return status == signal.StatusCode
		}
		return (signal.StatusMin == 0 || status >= signal.StatusMin) && (signal.StatusMax == 0 || status <= signal.StatusMax)
	}
	value, present := headerValue(headers, signal.HeaderName)
	switch {
	case signal.HeaderValue != "":
		return present && strings.EqualFold(value, signal.HeaderValue)
	case signal.HeaderContains != "":
		return present && strings.Contains(strings.ToLower(value), strings.ToLower(signal.HeaderContains))
	default:
		return present
	}
}

// rateLimitWindowHeaders pairs each rate-limit family's remaining header with
// its reset header, in the spellings providers answer with.
var rateLimitWindowHeaders = []struct{ remaining, reset string }{
	{"x-ratelimit-remaining-requests", "x-ratelimit-reset-requests"},
	{"x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens"},
	{"x-ratelimit-remaining", "x-ratelimit-reset"},
	{"anthropic-ratelimit-requests-remaining", "anthropic-ratelimit-requests-reset"},
	{"anthropic-ratelimit-tokens-remaining", "anthropic-ratelimit-tokens-reset"},
}

// clampHintCooldown bounds a provider hint, so a huge value can neither
// overflow a duration conversion nor park the route for years.
func clampHintCooldown(cooldown time.Duration) time.Duration {
	if cooldown > maxHeaderCooldown {
		return maxHeaderCooldown
	}
	return cooldown
}

// clampHintMs converts a millisecond hint to a cooldown, bounding the count
// before the multiplication.
func clampHintMs(ms float64) time.Duration {
	if ms >= float64(maxHeaderCooldown/time.Millisecond) {
		return maxHeaderCooldown
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// parseResetTime reads a reset header value: Unix seconds, an RFC 3339 time,
// or a duration such as "120ms" or "1m30s" anchored at now. A bare number is
// Unix seconds, matching the usage-budget plugin's reading of the same
// headers.
func parseResetTime(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds > 0 {
		return time.Unix(seconds, 0).UTC(), true
	}
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return at.UTC(), true
	}
	if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
		return now.Add(duration).UTC(), true
	}
	return time.Time{}, false
}

// latestResetHeader returns the latest future reset among the rate-limit
// reset headers present, when requireExhausted is false. With it set, only
// windows reporting zero remaining count.
func latestResetHeader(headers map[string]string, now time.Time, requireExhausted bool) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, family := range rateLimitWindowHeaders {
		if requireExhausted {
			remaining, ok := headerValue(headers, family.remaining)
			if !ok {
				continue
			}
			count, err := strconv.ParseFloat(strings.TrimSpace(remaining), 64)
			if err != nil || count != 0 {
				continue
			}
		}
		value, ok := headerValue(headers, family.reset)
		if !ok {
			continue
		}
		at, parsed := parseResetTime(value, now)
		if parsed && at.After(now) && at.After(latest) {
			latest, found = at, true
		}
	}
	return latest, found
}

// exhaustedWindowReset reports when the latest already-exhausted rate-limit
// window in the headers refills.
func exhaustedWindowReset(headers map[string]string, now time.Time) (time.Time, bool) {
	return latestResetHeader(headers, now, true)
}

// cooldownFor reads the wait a provider asked for on this response: the
// policy's named cooldown header (milliseconds, a Go duration, or an RFC 3339
// reset time), then the common retry hints (retry-after-ms, Retry-After in seconds
// or as an HTTP date), then the rate-limit window resets. It falls back to
// the policy's default. Every hint is clamped to maxHeaderCooldown before it
// becomes a duration.
func cooldownFor(policy *types.CircuitBreakerPolicy, headers map[string]string, now time.Time) time.Duration {
	if policy.CooldownHeader != "" {
		if value, ok := headerValue(headers, policy.CooldownHeader); ok {
			value = strings.TrimSpace(value)
			if ms, err := strconv.ParseFloat(value, 64); err == nil && ms > 0 && !math.IsNaN(ms) && !math.IsInf(ms, 0) {
				return clampHintMs(ms)
			}
			if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
				return clampHintCooldown(duration)
			}
			if at, parsed := parseResetTime(value, now); parsed && at.After(now) {
				return clampHintCooldown(at.Sub(now))
			}
		}
	}
	if value, ok := headerValue(headers, "retry-after-ms"); ok {
		if ms, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil && ms > 0 && !math.IsNaN(ms) && !math.IsInf(ms, 0) {
			return clampHintMs(ms)
		}
	}
	if value, ok := headerValue(headers, "Retry-After"); ok {
		value = strings.TrimSpace(value)
		if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds > 0 && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) {
			return clampHintMs(seconds * float64(time.Second/time.Millisecond))
		}
		if at, err := http.ParseTime(value); err == nil && at.After(now) {
			return clampHintCooldown(at.Sub(now))
		}
	}
	if at, ok := latestResetHeader(headers, now, false); ok {
		return clampHintCooldown(at.Sub(now))
	}
	if policy.DefaultCooldown.Duration > 0 {
		return policy.DefaultCooldown.Duration
	}
	return defaultCooldown
}
