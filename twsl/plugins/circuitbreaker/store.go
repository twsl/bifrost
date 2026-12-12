// Package circuitbreaker implements header-signal circuit breaking: a policy
// watches a provider+model route and redirects requests to its fallback while
// the circuit is open.
package circuitbreaker

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/maximhq/bifrost/framework/livestore"
	"github.com/twsl/bifrost/twsl/types"
)

const (
	// PluginName is the built-in plugin name used in plugin status and routing logs.
	PluginName = "circuit-breaker"
	// policiesKey is the single entry holding the policy snapshot in the live store.
	policiesKey = "policies"
	// maxRecentHeaderNames bounds the suggestions kept per provider+model route.
	maxRecentHeaderNames = 64
	// recentHeaderTTL drops routes that have not answered in a day. The entry is
	// refreshed when it is close to expiring, so an active route keeps its names.
	recentHeaderTTL = 24 * time.Hour
)

// ErrUnavailable means the plugin was not initialized in this process, so a
// management request cannot make its state follow a saved policy.
var ErrUnavailable = errors.New("circuit breaker is unavailable")

// The live store owns all runtime state: the policy snapshot is a table the
// manager writes after a config-store write, circuits are table entries keyed
// by policy name (or "<name>\0<key id>" for a sub-circuit), and recent header
// names are bounded per-route entries. None of it is kept on BifrostContext or
// in a package-level map.

// headerRouteKey identifies the provider+model whose headers were observed.
// A struct key avoids building a concatenated string on the request path.
type headerRouteKey struct {
	provider string
	model    string
}

type Store struct {
	live     *livestore.Store
	policies *livestore.Table[string, *PolicySnapshot]
	circuits *livestore.Table[string, *CircuitState]
	headers  *livestore.Table[headerRouteKey, *RecentHeaders]
}

// RecentHeaders is the bounded set of response header names a route has
// answered with lately. Names are kept, never values: values can carry
// credentials and change from request to request.
type RecentHeaders struct {
	Names []string `json:"names"`
}

// PolicySnapshot is the immutable set of policies published on every reload.
// Readers never change it.
type PolicySnapshot struct {
	Policies []types.CircuitBreakerPolicy
}

// CircuitState is the runtime state of one circuit.
type CircuitState struct {
	Status    string    `json:"status"`
	OpenedAt  time.Time `json:"opened_at"`
	Cooldown  int64     `json:"cooldown"` // nanoseconds on the wire
	ExpiresAt time.Time `json:"expires_at"`
}

// NewStore creates the plugin's live-store tables. It is called once at boot,
// before the config is loaded.
func NewStore(ctx context.Context, live *livestore.Store) (*Store, error) {
	if live == nil {
		return nil, livestore.ErrNoLiveStore
	}
	policies, err := live.NewTable[string, *PolicySnapshot](ctx, "circuit_breaker_policies")
	if err != nil {
		return nil, err
	}
	circuits, err := live.NewTable[string, *CircuitState](ctx, "circuit_breaker_circuits")
	if err != nil {
		return nil, err
	}
	headers, err := live.NewTable[headerRouteKey, *RecentHeaders](ctx, "circuit_breaker_recent_headers")
	if err != nil {
		return nil, err
	}
	return &Store{live: live, policies: policies, circuits: circuits, headers: headers}, nil
}

// SetPolicies publishes a fresh snapshot. The caller copies its policies.
func (s *Store) SetPolicies(cfg *types.CircuitBreakerConfig) {
	policies := []types.CircuitBreakerPolicy(nil)
	if cfg != nil {
		policies = append(policies, cfg.Policies...)
	}
	s.policies.Put(policiesKey, &PolicySnapshot{Policies: policies})
}

// Snapshot returns the current policy snapshot, or nil when none was loaded.
func (s *Store) Snapshot() *PolicySnapshot {
	snapshot, _ := s.policies.Get(policiesKey)
	return snapshot
}

// RecordHeaders remembers newly observed response header names for a route.
// The stored value is immutable: a new one is published only when a name is
// new, so repeat responses do not allocate or rewrite the entry. Observation
// is best effort — two concurrent first sightings may race, with one winning.
func (s *Store) RecordHeaders(provider, model string, headers map[string]string) {
	if len(headers) == 0 || provider == "" || model == "" {
		return
	}
	key := headerRouteKey{provider: provider, model: model}
	current, _ := s.headers.Get(key)
	names := []string(nil)
	if current != nil {
		names = current.Names
	}
	newNames := 0
	for name := range headers {
		if !hasHeaderName(names, name) {
			newNames++
		}
	}
	if newNames == 0 {
		// Keep a busy route's names alive without a write on every response.
		if expiry, ok := s.headers.Expiry(key); ok && time.Until(expiry) < recentHeaderTTL/24 {
			s.headers.PutWithTTL(key, current, recentHeaderTTL)
		}
		return
	}
	updated := make([]string, 0, len(names)+newNames)
	updated = append(updated, names...)
	for name := range headers {
		if !hasHeaderName(updated, name) {
			updated = append(updated, name)
		}
	}
	if len(updated) > maxRecentHeaderNames {
		updated = updated[len(updated)-maxRecentHeaderNames:]
	}
	s.headers.PutWithTTL(key, &RecentHeaders{Names: updated}, recentHeaderTTL)
}

// RecentHeaders returns a copy of the header names observed for a route.
func (s *Store) RecentHeaders(provider, model string) []string {
	if provider == "" || model == "" {
		return nil
	}
	entry, _ := s.headers.Get(headerRouteKey{provider: provider, model: model})
	if entry == nil {
		return nil
	}
	return append([]string(nil), entry.Names...)
}

func hasHeaderName(names []string, name string) bool {
	for _, existing := range names {
		if strings.EqualFold(existing, name) {
			return true
		}
	}
	return false
}

// circuitKey builds the key of a main circuit or a per-key sub-circuit.
func circuitKey(policyName, keyID string) string {
	if keyID == "" {
		return policyName
	}
	return policyName + "\x00" + keyID
}

// IsOpen reports whether the named circuit is open right now. Open stores
// entries with PutWithTTL, so the table expires them at cooldown end and Get
// reports them gone; the ExpiresAt check reads the stored state itself, so a
// concurrent observation cannot delete a freshly opened circuit either way.
func (s *Store) IsOpen(key string, now time.Time) bool {
	state, ok := s.circuits.Get(key)
	if !ok || state == nil {
		return false
	}
	if !now.Before(state.ExpiresAt) {
		return false
	}
	return state.Status == "open"
}

// Open opens a circuit for cooldown, replacing any previous state.
func (s *Store) Open(key string, cooldown time.Duration, now time.Time) {
	state := &CircuitState{
		Status:    "open",
		OpenedAt:  now,
		Cooldown:  int64(cooldown),
		ExpiresAt: now.Add(cooldown),
	}
	s.circuits.PutWithTTL(key, state, cooldown)
}

// State returns a snapshot of the live circuits for the admin API. Expired
// entries are left out.
func (s *Store) State() map[string]CircuitState {
	out := make(map[string]CircuitState)
	now := time.Now()
	s.circuits.Range(func(key string, state *CircuitState) bool {
		if state != nil && now.Before(state.ExpiresAt) {
			out[key] = *state
		}
		return true
	})
	return out
}

// Reset drops every circuit, used when policies are replaced wholesale.
func (s *Store) Reset() {
	s.circuits.Flush()
}

// Manager is the admin-side handle on the plugin's state. It makes memory
// follow a policy write; it never writes the config store itself.
type Manager struct {
	store *Store
}

// Store returns the plugin's live-store handles.
func (p *Plugin) Store() *Store { return p.store }

// Manager returns the admin handle on this plugin's live state.
func (p *Plugin) Manager() *Manager { return NewManager(p.store) }

// NewManager builds the manager for a plugin store.
func NewManager(store *Store) *Manager {
	return &Manager{store: store}
}

// ReloadPolicies publishes the policies read back from the config store.
func (m *Manager) ReloadPolicies(cfg *types.CircuitBreakerConfig) error {
	m.store.SetPolicies(cfg)
	m.store.Reset()
	return nil
}

// State returns the current circuit states for GET /api/circuit-breaker/state.
func (m *Manager) State() map[string]CircuitState {
	return m.store.State()
}

// RecentHeaders returns the header names recently seen for a provider+model
// route, for the policy editor's header suggestions.
func (m *Manager) RecentHeaders(provider, model string) []string {
	return m.store.RecentHeaders(provider, model)
}

// policyNameOf splits a state key into its policy name and optional key ID.
func policyNameOf(stateKey string) (string, string) {
	if i := strings.IndexByte(stateKey, 0); i >= 0 {
		return stateKey[:i], stateKey[i+1:]
	}
	return stateKey, ""
}
