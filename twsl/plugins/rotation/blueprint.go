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
// provider prefixes and a free-variant suffix are stripped, becomes one entry
// per provider serving it. A provider created with this blueprint and no
// entries is filled from the catalog when it is written; the stored entries
// are then ordinary entries the operator can edit — strategy included, with
// round-robin only the proposed default — and an update that clears them
// rebuilds them.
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
// a name one provider serves needs no rotation. Each servable model becomes
// one model entry whose deployment maps the stripped name to the catalog
// model, so the entry answers only that name and runs the model exactly as
// the catalog lists it. Entries are ordered by stripped name; within a group
// free variants come first, then provider, then catalog model, so two
// proposals over the same catalog are identical. The proposed strategy is
// round-robin, the default a write may replace.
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
		for _, member := range members {
			provider.Entries = append(provider.Entries, Entry{
				Type:        EntryTypeModel,
				Weight:      1,
				Provider:    member.Provider,
				Model:       member.Model,
				Deployments: map[string]string{groupName: member.Model},
			})
		}
	}
	return provider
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
