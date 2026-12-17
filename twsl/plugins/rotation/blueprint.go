package rotation

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

func errUnknownBlueprint(blueprint string) error {
	return fmt.Errorf("blueprint %q must be %q or empty", blueprint, BlueprintAuto)
}

// BlueprintAuto is the blueprint that builds a virtual provider from the model
// catalog: every model name served by more than one provider, once known
// provider prefixes and a free-variant suffix are stripped, becomes one group
// entry named by that stripped name, holding one member per provider serving
// it. A provider created with this blueprint and no entries is filled from the
// catalog when it is written; the stored entries are then ordinary entries the
// operator can edit — strategy included, with round-robin only the proposed
// default — and an update that clears them rebuilds them. A stored provider
// whose entries are still the flat per-provider model entries an earlier
// proposal wrote is regrouped into the same group entries on validation, so
// it presents and routes as its proposal does now.
const BlueprintAuto = "auto"

// DefaultAutoProviderName is the name a proposed auto provider takes when the
// caller does not choose one.
const DefaultAutoProviderName = "auto"

// CatalogModel is one model a configured provider serves, as the model
// catalog lists it for that provider.
type CatalogModel struct {
	Provider string
	Model    string
}

// AutoProvider builds the virtual provider the auto blueprint proposes from
// catalog models. Models are grouped by their stripped name: a leading known
// provider prefix is removed while one is present and a "-free" or ":free"
// suffix is dropped, so "gpt-4o", "openai/gpt-4o" and "gpt-4o-free" land in
// one group. Only groups served by at least two providers are proposed, since
// a name one provider serves needs no rotation. Each group becomes one ordered
// group entry named by its stripped name, holding one member per serving
// model; each member's deployment maps the stripped name to the catalog model,
// so the group answers only that name and runs each model exactly as the
// catalog lists it. Entries are ordered by stripped name; within a group free
// variants come first, then provider, then catalog model, so two proposals
// over the same catalog are identical, and the group's ordered strategy keeps
// the free variants ahead of the paid models of the same name. The proposed
// provider strategy is round-robin, the default a write may replace; it orders
// the entries, while a group's own order serves its members.
func AutoProvider(name string, models []CatalogModel) VirtualProvider {
	if strings.TrimSpace(name) == "" {
		name = DefaultAutoProviderName
	}
	groups := make(map[string]map[CatalogModel]struct{})
	providersOf := make(map[string]map[string]struct{})
	for _, model := range models {
		if model.Provider == "" || model.Model == "" {
			continue
		}
		bare := StrippedModelName(model.Model)
		if groups[bare] == nil {
			groups[bare] = make(map[CatalogModel]struct{})
			providersOf[bare] = make(map[string]struct{})
		}
		groups[bare][model] = struct{}{}
		providersOf[bare][model.Provider] = struct{}{}
	}
	bare := make([]string, 0, len(groups))
	for name := range groups {
		if len(providersOf[name]) >= 2 {
			bare = append(bare, name)
		}
	}
	slices.Sort(bare)

	provider := VirtualProvider{Name: name, Blueprint: BlueprintAuto, Strategy: StrategyRoundRobin, Entries: []Entry{}}
	for _, groupName := range bare {
		members := make([]CatalogModel, 0, len(groups[groupName]))
		for model := range groups[groupName] {
			members = append(members, model)
		}
		slices.SortFunc(members, func(a, b CatalogModel) int {
			// Free variants are placed before the paid models of the same
			// name, so they are tried first when the provider walks its
			// entries in list order.
			if af, bf := isFreeModel(a.Model), isFreeModel(b.Model); af != bf {
				if af {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(a.Provider, b.Provider); c != 0 {
				return c
			}
			return cmp.Compare(a.Model, b.Model)
		})
		groupMembers := make([]Member, 0, len(members))
		for _, member := range members {
			groupMembers = append(groupMembers, Member{
				Provider:    member.Provider,
				Model:       member.Model,
				Weight:      1,
				Deployments: map[string]string{groupName: member.Model},
			})
		}
		provider.Entries = append(provider.Entries, Entry{
			Type:     EntryTypeGroup,
			Name:     groupName,
			Weight:   1,
			Strategy: StrategyOrdered,
			Members:  groupMembers,
		})
	}
	return provider
}

// RefreshAutoProvider rebuilds an auto provider's group entries from the
// current catalog models, the way AutoProvider proposes them, and merges the
// proposal into the stored provider. Existing entries keep their place in the
// list, so an operator's order survives, and a surviving group keeps its id,
// enabled flag, weight, strategy and entry deployments; its members come from
// the proposal, with a surviving member keeping its weight, key pin and
// deployments. A group or member the catalog no longer serves under a shared
// name is dropped, a newly shared name is appended as a new group, and a
// model entry — which the proposal never produces — is kept as written. The
// provider's name, strategy and blueprint are the existing ones.
func RefreshAutoProvider(existing VirtualProvider, models []CatalogModel) VirtualProvider {
	proposed := AutoProvider(existing.Name, models)
	proposedByName := make(map[string]int, len(proposed.Entries))
	for i := range proposed.Entries {
		if proposed.Entries[i].Type == EntryTypeGroup {
			proposedByName[proposed.Entries[i].Name] = i
		}
	}

	blueprint := existing.Blueprint
	if blueprint == "" {
		blueprint = proposed.Blueprint
	}
	refreshed := VirtualProvider{
		Name:      existing.Name,
		Strategy:  existing.Strategy,
		Blueprint: blueprint,
		Entries:   make([]Entry, 0, len(proposed.Entries)+len(existing.Entries)),
	}
	consumed := make(map[int]struct{}, len(proposed.Entries))
	for _, entry := range existing.Entries {
		if entry.Type != EntryTypeGroup {
			refreshed.Entries = append(refreshed.Entries, entry)
			continue
		}
		index, ok := proposedByName[entry.Name]
		if !ok {
			continue
		}
		if _, taken := consumed[index]; taken {
			continue
		}
		consumed[index] = struct{}{}
		refreshed.Entries = append(refreshed.Entries, mergeAutoGroup(entry, proposed.Entries[index]))
	}
	for i := range proposed.Entries {
		if _, taken := consumed[i]; !taken {
			refreshed.Entries = append(refreshed.Entries, proposed.Entries[i])
		}
	}
	return refreshed
}

// mergeAutoGroup lays a catalog member list over the stored group: the
// proposal decides which members exist and their order, the stored group
// decides everything an operator edited on the group and on its surviving
// members.
func mergeAutoGroup(existing, proposed Entry) Entry {
	merged := proposed
	merged.ID = existing.ID
	merged.Enabled = existing.Enabled
	merged.Weight = existing.Weight
	if existing.Strategy != "" {
		merged.Strategy = existing.Strategy
	}
	if len(existing.Deployments) > 0 {
		merged.Deployments = cloneDeployments(existing.Deployments)
	}

	// Existing members by provider and model, in list order, so a member an
	// operator pinned to a key still matches a proposal member that names no
	// key.
	pool := make(map[string][]int, len(existing.Members))
	for i, member := range existing.Members {
		key := member.Provider + "\x00" + member.Model
		pool[key] = append(pool[key], i)
	}
	members := make([]Member, len(proposed.Members))
	for i, member := range proposed.Members {
		key := member.Provider + "\x00" + member.Model
		if queue := pool[key]; len(queue) > 0 {
			kept := existing.Members[queue[0]]
			pool[key] = queue[1:]
			member.Weight = kept.Weight
			member.KeyID = kept.KeyID
			member.KeyName = kept.KeyName
			if len(kept.Deployments) > 0 {
				member.Deployments = cloneDeployments(kept.Deployments)
			}
		}
		members[i] = member
	}
	merged.Members = members
	return merged
}

// groupAutoEntries folds a run of consecutive model entries that each answer
// one requested name into a single ordered group entry of that name, the
// shape AutoProvider proposes today. It runs only for the auto blueprint, so
// a provider written by hand keeps the entries it was written with. A run of
// one keeps its model entry, entries answering zero or several names stay as
// they are, and the member order is the entry order, so the free variants an
// earlier proposal placed first stay first.
func groupAutoEntries(provider *VirtualProvider) {
	if provider.Blueprint != BlueprintAuto {
		return
	}
	grouped := make([]Entry, 0, len(provider.Entries))
	for i := 0; i < len(provider.Entries); {
		entry := provider.Entries[i]
		requested, groupable := soleDeployment(entry)
		if !groupable {
			grouped = append(grouped, entry)
			i++
			continue
		}
		run := []Entry{entry}
		for i+len(run) < len(provider.Entries) {
			next := provider.Entries[i+len(run)]
			if name, ok := soleDeployment(next); !ok || name != requested {
				break
			}
			run = append(run, next)
		}
		if len(run) == 1 {
			grouped = append(grouped, entry)
			i++
			continue
		}
		members := make([]Member, 0, len(run))
		for _, flat := range run {
			members = append(members, Member{
				Provider:    flat.Provider,
				Model:       flat.Model,
				KeyID:       flat.KeyID,
				KeyName:     flat.KeyName,
				Weight:      flat.Weight,
				Deployments: flat.Deployments,
			})
		}
		grouped = append(grouped, Entry{
			ID:       entry.ID,
			Type:     EntryTypeGroup,
			Name:     requested,
			Weight:   entry.Weight,
			Strategy: StrategyOrdered,
			Members:  members,
			Enabled:  entry.Enabled,
		})
		i += len(run)
	}
	provider.Entries = grouped
}

// soleDeployment returns the one requested name a model entry answers when it
// answers exactly one.
func soleDeployment(entry Entry) (string, bool) {
	if entry.Type != EntryTypeModel || len(entry.Deployments) != 1 {
		return "", false
	}
	for requested := range entry.Deployments {
		return requested, true
	}
	return "", false
}

// StrippedModelName removes leading known-provider prefixes from a catalog
// model name, one at a time, and drops a trailing free-variant suffix, so
// "openrouter/openai/gpt-4o", "gpt-4o" and "gpt-4o-free" group together while
// a name whose first segment is not a known provider, such as
// "meta-llama/Llama-3.1-8B", is kept whole.
func StrippedModelName(model string) string {
	for {
		_, rest := schemas.ParseModelString(model, "")
		if rest != model {
			model = rest
			continue
		}
		if n := freeSuffixLen(model); n > 0 {
			model = model[:len(model)-n]
			continue
		}
		return model
	}
}

// freeSuffixes are the catalog spellings of a free variant of a model.
var freeSuffixes = []string{"-free", ":free"}

// freeSuffixLen returns the length of the free-variant suffix model ends
// with, or 0 when it has none. A name that is only the suffix is not a free
// variant of anything.
func freeSuffixLen(model string) int {
	lowered := strings.ToLower(model)
	for _, suffix := range freeSuffixes {
		if len(model) > len(suffix) && strings.HasSuffix(lowered, suffix) {
			return len(suffix)
		}
	}
	return 0
}

// isFreeModel reports whether a catalog model is a free variant of its
// stripped name.
func isFreeModel(model string) bool {
	return freeSuffixLen(model) > 0
}

// validateBlueprint normalizes the blueprint spellings the auto blueprint
// accepts and rejects any other blueprint.
func validateBlueprint(blueprint *string) error {
	switch strings.ToLower(strings.TrimSpace(*blueprint)) {
	case "":
		return nil
	case BlueprintAuto:
		*blueprint = BlueprintAuto
		return nil
	default:
		return errUnknownBlueprint(*blueprint)
	}
}
