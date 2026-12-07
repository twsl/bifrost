// Package rotation implements nested weighted/ordered rotation groups as a
// virtual-provider alias. It runs in PreRequestHook, after routing, and rewrites
// the primary and fallback chain before session affinity and key selection see
// it. A group rule needs no OSS routing rule; when one is present its extra
// fallbacks are kept behind the group plan.
package rotation

import "fmt"

// PluginName is the config.json plugin entry that owns the rotation groups.
const PluginName = "rotation-groups"

const (
	// StrategyWeighted picks a random primary proportionally to weight, then
	// walks the rest in descending weight order.
	StrategyWeighted = "weighted"
	// StrategyOrdered always walks members in descending weight order.
	StrategyOrdered = "ordered"
)

// Settings is the decoded plugin config. Rules are matched by the model alias
// the caller requested, before routing rewrote it.
type Settings struct {
	Rules []Rule `json:"rules"`
}

// Rule is one rotation plan for a model alias. Strategy selects groups
// relative to one another; each group picks its own member strategy.
type Rule struct {
	Model    string  `json:"model"`
	Strategy string  `json:"strategy"`
	Groups   []Group `json:"groups"`
}

// Group is a named set of members with its own selection strategy. Weight is
// used when the owning rule is weighted; otherwise it only fixes group order.
type Group struct {
	Name     string   `json:"name"`
	Strategy string   `json:"strategy"`
	Weight   float64  `json:"weight"`
	Members  []Member `json:"members"`
}

// Member is one provider/model/key entry. A KeyID pins one key; a KeyName
// resolves to a key of that provider by name. Leaving both empty uses the
// provider's eligible key pool.
type Member struct {
	Provider string  `json:"provider"`
	Model    string  `json:"model"`
	KeyID    string  `json:"key_id,omitempty"`
	KeyName  string  `json:"key_name,omitempty"`
	Weight   float64 `json:"weight"`
}

// ValidateSettings rejects plans that cannot produce a usable chain. An empty
// strategy defaults to ordered so a config that omits it stays deterministic.
func ValidateSettings(settings Settings) error {
	models := make(map[string]struct{}, len(settings.Rules))
	for i := range settings.Rules {
		rule := &settings.Rules[i]
		if rule.Model == "" {
			return fmt.Errorf("rotation rule %d: model is required", i)
		}
		if _, exists := models[rule.Model]; exists {
			return fmt.Errorf("rotation rule %d: duplicate model %q", i, rule.Model)
		}
		models[rule.Model] = struct{}{}
		if rule.Strategy == "" {
			rule.Strategy = StrategyOrdered
		}
		if rule.Strategy != StrategyWeighted && rule.Strategy != StrategyOrdered {
			return fmt.Errorf("rotation rule %q: strategy must be weighted or ordered", rule.Model)
		}
		if len(rule.Groups) == 0 {
			return fmt.Errorf("rotation rule %q: at least one group is required", rule.Model)
		}
		for j := range rule.Groups {
			group := &rule.Groups[j]
			if group.Name == "" {
				return fmt.Errorf("rotation rule %q group %d: name is required", rule.Model, j)
			}
			if group.Weight < 0 {
				return fmt.Errorf("rotation rule %q group %q: weight must not be negative", rule.Model, group.Name)
			}
			if group.Strategy == "" {
				group.Strategy = StrategyOrdered
			}
			if group.Strategy != StrategyWeighted && group.Strategy != StrategyOrdered {
				return fmt.Errorf("rotation rule %q group %q: strategy must be weighted or ordered", rule.Model, group.Name)
			}
			if len(group.Members) == 0 {
				return fmt.Errorf("rotation rule %q group %q: at least one member is required", rule.Model, group.Name)
			}
			for k, member := range group.Members {
				if member.Provider == "" || member.Model == "" {
					return fmt.Errorf("rotation rule %q group %q member %d: provider and model are required", rule.Model, group.Name, k)
				}
				if member.Weight < 0 {
					return fmt.Errorf("rotation rule %q group %q member %d: weight must not be negative", rule.Model, group.Name, k)
				}
			}
		}
	}
	return nil
}
