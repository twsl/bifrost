// Package rotation implements virtual providers: named providers that hold no
// keys of their own and instead route each request to an ordered or weighted
// list of entries. An entry is one registered provider and model, or a named
// group of such members. It runs in PreRequestHook, after routing, and rewrites
// the primary and fallback chain before session affinity and key selection see
// it.
package rotation

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

// PluginName is the config.json plugin entry that owns the virtual providers.
const PluginName = "rotation-groups"

const (
	// StrategyWeighted picks a random primary proportionally to weight, then
	// walks the rest in descending weight order, ties in list order.
	StrategyWeighted = "weighted"
	// StrategyOrdered walks the list exactly as it is stored; weights are ignored.
	StrategyOrdered = "ordered"
	// StrategyRoundRobin picks the successor of the last primary on every
	// request, so eligible targets take turns. The cursor is node-local.
	StrategyRoundRobin = "round-robin"
	// StrategyWeightedRoundRobin picks the target with the highest accumulated
	// smooth-weighted credit, proportional to weight without a random draw.
	StrategyWeightedRoundRobin = "weighted-round-robin"
	// StrategyFillFirst keeps using the first available target until a limit
	// takes it out of rotation, then moves to the next. Weights are ignored.
	StrategyFillFirst = "fill-first"
)

const (
	// EntryTypeModel is an entry that names one provider and model.
	EntryTypeModel = "model"
	// EntryTypeGroup is an entry that holds a list of members with its own strategy.
	EntryTypeGroup = "group"
)

var providerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ErrNameIsRealProvider marks a name already used by a real provider. The API
// answers a name conflict, not a malformed request.
var ErrNameIsRealProvider = errors.New("name is a real provider")

// Settings is the decoded plugin config and the stored document: the list of
// virtual providers. A document in the legacy rules shape is converted when it
// is decoded, see UnmarshalJSON.
type Settings struct {
	Providers []VirtualProvider `json:"providers"`
	// legacy marks a document decoded from the old rules shape. Those names
	// were validated only for non-emptiness, so they may contain characters a
	// new virtual provider name cannot use. They must keep loading.
	legacy bool
}

// VirtualProvider is a named provider clients call as "<name>/<model>". Its
// strategy orders its entries; an empty strategy means ordered. Blueprint
// records that the entries were proposed by a blueprint (see BlueprintAuto);
// it does not change routing, which always reads the stored entries.
type VirtualProvider struct {
	Name      string  `json:"name"`
	Strategy  string  `json:"strategy"`
	Blueprint string  `json:"blueprint,omitempty"`
	Entries   []Entry `json:"entries"`
}

// Entry is one routing target of a virtual provider. Model entries name a
// provider and model; group entries hold members ordered by their own strategy.
// Deployments, when set, restrict the entry to the requested models they name
// and map each one to the upstream model it runs. Enabled, when set to false,
// keeps the entry out of every chain: it stays configured but receives no
// requests, and the models only it served are no longer exposed.
type Entry struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"`
	Name        string            `json:"name,omitempty"`
	Weight      float64           `json:"weight"`
	Provider    string            `json:"provider,omitempty"`
	Model       string            `json:"model,omitempty"`
	KeyID       string            `json:"key_id,omitempty"`
	KeyName     string            `json:"key_name,omitempty"`
	Strategy    string            `json:"strategy,omitempty"`
	Members     []Member          `json:"members,omitempty"`
	Deployments map[string]string `json:"deployments,omitempty"`
	Enabled     *bool             `json:"enabled,omitempty"`
}

// IsEnabled reports whether the entry serves requests. An unset Enabled means
// enabled, so documents written before the field existed keep routing.
func (e Entry) IsEnabled() bool {
	return e.Enabled == nil || *e.Enabled
}

// Member is one provider/model/key target inside a group entry. A KeyID pins
// one key; a KeyName resolves to a key of that provider by name. Leaving both
// empty uses the provider's eligible key pool. Deployments, when set, restrict
// the member to the requested models they name and map each one to the upstream
// model it runs; the entry's own deployments still apply when the member has
// none for the requested model.
type Member struct {
	Provider    string            `json:"provider"`
	Model       string            `json:"model"`
	KeyID       string            `json:"key_id,omitempty"`
	KeyName     string            `json:"key_name,omitempty"`
	Weight      float64           `json:"weight"`
	Deployments map[string]string `json:"deployments,omitempty"`
}

// legacyRule, legacyGroup mirror the rotation document written before virtual
// providers. They are only read, never written.
type legacyRule struct {
	Model    string        `json:"model"`
	Strategy string        `json:"strategy"`
	Groups   []legacyGroup `json:"groups"`
}

type legacyGroup struct {
	Name     string   `json:"name"`
	Strategy string   `json:"strategy"`
	Weight   float64  `json:"weight"`
	Members  []Member `json:"members"`
}

// UnmarshalJSON decodes a document in the current shape. A document with no
// providers key but a legacy rules key is converted: each rule becomes a
// virtual provider, each group a group entry, and the "*" wildcard rule is
// dropped because virtual providers have no wildcard. Groups and members are
// sorted by weight, descending and stable, so the order the legacy rule walked
// them in is kept.
func (s *Settings) UnmarshalJSON(data []byte) error {
	type plain Settings
	var wire struct {
		plain
		Rules []legacyRule `json:"rules"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Providers == nil && wire.Rules != nil {
		*s = convertLegacy(wire.Rules)
		s.legacy = true
		return nil
	}
	*s = Settings(wire.plain)
	return nil
}

func convertLegacy(rules []legacyRule) Settings {
	out := Settings{Providers: []VirtualProvider{}}
	for _, rule := range rules {
		name := strings.TrimSpace(rule.Model)
		// The wildcard has no virtual-provider equivalent, and a rule that
		// names a real provider cannot become one: both would shadow the
		// provider the gateway already serves.
		if name == "" || name == "*" || slices.Contains(schemas.StandardProviders, schemas.ModelProvider(name)) {
			continue
		}
		provider := VirtualProvider{Name: name, Strategy: rule.Strategy, Entries: []Entry{}}
		groups := slices.Clone(rule.Groups)
		slices.SortStableFunc(groups, func(a, b legacyGroup) int { return cmp.Compare(b.Weight, a.Weight) })
		for _, group := range groups {
			members := slices.Clone(group.Members)
			slices.SortStableFunc(members, func(a, b Member) int { return cmp.Compare(b.Weight, a.Weight) })
			provider.Entries = append(provider.Entries, Entry{
				Type: EntryTypeGroup, Name: group.Name, Weight: group.Weight,
				Strategy: group.Strategy, Members: members,
			})
		}
		out.Providers = append(out.Providers, provider)
	}
	return out
}

// ValidateSettings rejects documents that cannot produce a usable chain. It
// fills defaults in place: an empty strategy becomes ordered and an empty
// entry ID becomes a generated one, so the caller's copy is the validated one.
func ValidateSettings(settings Settings) error {
	names := make(map[string]struct{}, len(settings.Providers))
	for i := range settings.Providers {
		provider := &settings.Providers[i]
		if strings.TrimSpace(provider.Name) == "" {
			return fmt.Errorf("virtual provider %d: name is required", i)
		}
		if slices.Contains(schemas.StandardProviders, schemas.ModelProvider(provider.Name)) {
			return fmt.Errorf("virtual provider %q: %w", provider.Name, ErrNameIsRealProvider)
		}
		if !settings.legacy && !providerNamePattern.MatchString(provider.Name) {
			return fmt.Errorf("virtual provider %q: name may only contain letters, digits, '-' and '_'", provider.Name)
		}
		if settings.legacy && strings.ContainsAny(provider.Name, "\x00\r\n\t") {
			return fmt.Errorf("virtual provider %q: name contains a control character", provider.Name)
		}
		if _, exists := names[provider.Name]; exists {
			return fmt.Errorf("virtual provider %q: duplicate name", provider.Name)
		}
		names[provider.Name] = struct{}{}
		if err := validateStrategy(&provider.Strategy); err != nil {
			return fmt.Errorf("virtual provider %q: %w", provider.Name, err)
		}
		if err := validateBlueprint(&provider.Blueprint); err != nil {
			return fmt.Errorf("virtual provider %q: %w", provider.Name, err)
		}
		groupAutoEntries(provider)
		if err := validateEntries(provider); err != nil {
			return fmt.Errorf("virtual provider %q: %w", provider.Name, err)
		}
	}
	return nil
}

func validateStrategy(strategy *string) error {
	if *strategy == "" {
		*strategy = StrategyOrdered
	}
	// Accept the short spellings CLIProxyAPI accepts and store the canonical
	// name, so two documents that mean the same strategy compare equal.
	switch strings.ToLower(strings.TrimSpace(*strategy)) {
	case "roundrobin", "rr":
		*strategy = StrategyRoundRobin
	case "weightedroundrobin", "wrr":
		*strategy = StrategyWeightedRoundRobin
	case "fillfirst", "ff":
		*strategy = StrategyFillFirst
	}
	switch *strategy {
	case StrategyWeighted, StrategyOrdered, StrategyRoundRobin, StrategyWeightedRoundRobin, StrategyFillFirst:
		return nil
	default:
		return fmt.Errorf("strategy must be ordered, weighted, round-robin, weighted-round-robin or fill-first")
	}
}

func validateEntries(provider *VirtualProvider) error {
	ids := make(map[string]struct{}, len(provider.Entries))
	for i := range provider.Entries {
		entry := &provider.Entries[i]
		if entry.ID == "" {
			id, err := newEntryID()
			if err != nil {
				return err
			}
			entry.ID = id
		}
		if _, exists := ids[entry.ID]; exists {
			return fmt.Errorf("entry %d: duplicate id %q", i, entry.ID)
		}
		ids[entry.ID] = struct{}{}
		if err := validateEntry(entry); err != nil {
			return fmt.Errorf("entry %d: %w", i, err)
		}
	}
	return nil
}

func validateEntry(entry *Entry) error {
	if entry.Weight < 0 {
		return fmt.Errorf("weight must not be negative")
	}
	if err := validateDeployments(entry.Deployments); err != nil {
		return err
	}
	switch entry.Type {
	case EntryTypeModel:
		if entry.Provider == "" || entry.Model == "" {
			return fmt.Errorf("model entry: provider and model are required")
		}
		if len(entry.Members) > 0 {
			return fmt.Errorf("model entry: members are only allowed on group entries")
		}
		return nil
	case EntryTypeGroup:
		if entry.Name == "" {
			return fmt.Errorf("group entry: name is required")
		}
		if err := validateStrategy(&entry.Strategy); err != nil {
			return fmt.Errorf("group %q: %w", entry.Name, err)
		}
		if len(entry.Members) == 0 {
			return fmt.Errorf("group %q: at least one member is required", entry.Name)
		}
		for k, member := range entry.Members {
			if member.Provider == "" || member.Model == "" {
				return fmt.Errorf("group %q member %d: provider and model are required", entry.Name, k)
			}
			if member.Weight < 0 {
				return fmt.Errorf("group %q member %d: weight must not be negative", entry.Name, k)
			}
			if err := validateDeployments(member.Deployments); err != nil {
				return fmt.Errorf("group %q member %d: %w", entry.Name, k, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("type must be %s or %s", EntryTypeModel, EntryTypeGroup)
	}
}

func validateDeployments(deployments map[string]string) error {
	for requested, upstream := range deployments {
		if requested == "" || upstream == "" {
			return fmt.Errorf("deployments: requested and upstream model names must not be empty")
		}
	}
	return nil
}

// newEntryID returns a random 128-bit identifier in UUID text form.
func newEntryID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate entry id: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:], b[10:])
	return string(out[:]), nil
}
