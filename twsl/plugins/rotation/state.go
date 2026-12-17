package rotation

import (
	"context"
	"sort"
	"strings"

	"github.com/maximhq/bifrost/framework/livestore"
)

// rotationStateTable holds the node-local cursors of the stateful strategies.
// Virtual providers are config, but a cursor is runtime state the next request
// reuses, so it lives in the live store rather than on the plugin.
const rotationStateTable = "rotation-state"

// smoothCreditCap bounds accumulated credits to a multiple of the eligible
// pool's total weight, so a long run of skips cannot let one target's credit
// grow without limit.
const smoothCreditCap = 32

// rotationState is one scope's rotation state. A value is never changed after
// it is written: every pick publishes a new pointer through CompareAndSwap.
type rotationState struct {
	// last is the identity of the round-robin primary of the previous request.
	last string
	// credits holds smooth-weighted credits, ordered by target identity.
	credits []rotationCredit
}

type rotationCredit struct {
	target string
	value  float64
}

// newStateTable gives the plugin a handle on the rotation state. A build with
// no live store leaves it nil; the stateful strategies then fall back to the
// stateless ones so a request still gets a usable chain.
func newStateTable(live *livestore.Store) (*livestore.Table[string, *rotationState], error) {
	if live == nil {
		return nil, nil
	}
	return live.NewTable[string, *rotationState](context.Background(), rotationStateTable)
}

// targetKey is the stable identity of a target. Rotation state is keyed by it
// rather than by list position, so a limited or newly added target does not
// re-seat the ring or lose its credits.
func targetKey(t target) string {
	return livestore.EncodeKey(string(t.provider), t.model, t.keyID)
}

// successorIndex is the first identity strictly after last in a sorted list,
// wrapping to the head. A last that is no longer eligible is handled the same
// way as one that is, so filtering targets never rewinds the rotation.
func successorIndex(ids []string, last string) int {
	if last == "" {
		return 0
	}
	i := sort.Search(len(ids), func(i int) bool { return ids[i] > last })
	if i >= len(ids) {
		return 0
	}
	return i
}

// creditOf reads a target's settled credit. Credits are stored in identity
// order, so the search needs no map on the request path.
func creditOf(state *rotationState, target string) float64 {
	if state == nil {
		return 0
	}
	credits := state.credits
	i := sort.Search(len(credits), func(i int) bool { return credits[i].target >= target })
	if i < len(credits) && credits[i].target == target {
		return credits[i].value
	}
	return 0
}

func boundedCredit(value, cap float64) float64 {
	if value > cap {
		return cap
	}
	if value < -cap {
		return -cap
	}
	return value
}

// roundRobinPick advances the cursor and returns the position of the target to
// serve. commit is false on the pass that builds a chain after every target
// was found limited, which must not move the cursor a second time.
func (p *Plugin) roundRobinPick(scope string, ids []string, commit bool) int {
	if len(ids) == 0 {
		return 0
	}
	if !commit {
		old, _ := p.state.Get(scope)
		if old == nil {
			return 0
		}
		return successorIndex(ids, old.last)
	}
	for {
		old, _ := p.state.Get(scope)
		last := ""
		if old != nil {
			last = old.last
		}
		pick := successorIndex(ids, last)
		next := &rotationState{last: ids[pick]}
		if old != nil {
			next.credits = old.credits
		}
		if livestore.CompareAndSwap(p.state, scope, old, next) {
			return pick
		}
	}
}

// smoothWeightedPick returns the position of the target with the highest
// accumulated credit. Each eligible target earns its weight, the winner is
// debited by the pool's total weight, and the others keep their credit. With
// all-zero weights every target earns one, so the draw is uniform. commit is
// false on the pass that builds a chain after every target was found limited.
func (p *Plugin) smoothWeightedPick(scope string, ids []string, weights []float64, commit bool) int {
	if len(ids) == 0 {
		return 0
	}
	effective := make([]float64, len(weights))
	total := 0.0
	for i, weight := range weights {
		if weight > 0 {
			effective[i] = weight
			total += weight
		}
	}
	if total <= 0 {
		total = float64(len(ids))
		for i := range effective {
			effective[i] = 1
		}
	}
	cap := smoothCreditCap * total

	// draw computes the pick and the state to publish from one settled state.
	draw := func(old *rotationState) (int, *rotationState) {
		current := make([]float64, len(ids))
		for i, id := range ids {
			current[i] = boundedCredit(creditOf(old, id), cap) + effective[i]
		}
		pick := 0
		for i := 1; i < len(ids); i++ {
			if current[i] > current[pick] {
				pick = i
			}
		}
		current[pick] -= total
		// Keep the credits of targets that are temporarily out of rotation,
		// merging the two identity-sorted lists. A target that returns then
		// resumes its share instead of starting from zero.
		var settled []rotationCredit
		if old != nil {
			settled = old.credits
		}
		merged := make([]rotationCredit, 0, len(ids)+len(settled))
		i, j := 0, 0
		for i < len(ids) || j < len(settled) {
			switch {
			case j >= len(settled) || (i < len(ids) && ids[i] < settled[j].target):
				merged = append(merged, rotationCredit{target: ids[i], value: boundedCredit(current[i], cap)})
				i++
			case i >= len(ids) || settled[j].target < ids[i]:
				merged = append(merged, rotationCredit{target: settled[j].target, value: boundedCredit(settled[j].value, cap)})
				j++
			default:
				merged = append(merged, rotationCredit{target: ids[i], value: boundedCredit(current[i], cap)})
				i++
				j++
			}
		}
		next := &rotationState{credits: merged}
		if old != nil {
			next.last = old.last
		}
		return pick, next
	}

	if !commit {
		old, _ := p.state.Get(scope)
		pick, _ := draw(old)
		return pick
	}
	for {
		old, _ := p.state.Get(scope)
		pick, next := draw(old)
		if livestore.CompareAndSwap(p.state, scope, old, next) {
			return pick
		}
	}
}

// sortByIdentity puts candidates in a stable order so a stored identity means
// the same target across requests even when the configured list changes.
func sortByIdentity(indices []int, identity func(int) string) {
	sort.SliceStable(indices, func(i, j int) bool {
		return strings.Compare(identity(indices[i]), identity(indices[j])) < 0
	})
}
