package llm

import "slices"

// Effort is the unified reasoning effort scale (OpenRouter's enum). Agents
// store these values; each provider maps or clamps them.
type Effort string

// Effort levels, weakest to strongest. The empty Effort means "not set".
const (
	EffortNone    Effort = "none"
	EffortMinimal Effort = "minimal"
	EffortLow     Effort = "low"
	EffortMedium  Effort = "medium"
	EffortHigh    Effort = "high"
	EffortXHigh   Effort = "xhigh"
	EffortMax     Effort = "max"
)

var effortScale = []Effort{EffortNone, EffortMinimal, EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}

// Valid reports whether e is a member of the scale.
func (e Effort) Valid() bool {
	return slices.Contains(effortScale, e)
}

func (e Effort) rank() int {
	return slices.Index(effortScale, e)
}

// Enabled reports whether e asks for reasoning at all.
func (e Effort) Enabled() bool {
	return e != "" && e != EffortNone
}

// ResolveEffort returns the effective effort for a request: the agent's
// choice clamped to what the model supports, falling back to the catalog
// default when unset.
//
// A "none" request against a model that cannot disable reasoning clamps to
// the weakest supported level. Other unsupported values go to the nearest
// supported level, preferring non-"none" members (ties round up), so a
// positive request only lands on "none" when the model supports nothing else.
func (m *ModelInfo) ResolveEffort(requested Effort) Effort {
	effort := requested
	if effort == "" {
		effort = m.ReasoningEffort
	}
	if effort == "" || len(m.ReasoningLevels) == 0 {
		return effort
	}
	if slices.Contains(m.ReasoningLevels, effort) {
		return effort
	}
	var candidates []Effort
	for _, lv := range m.ReasoningLevels {
		if lv != EffortNone {
			candidates = append(candidates, lv)
		}
	}
	if effort == EffortNone || len(candidates) == 0 {
		return slices.MinFunc(m.ReasoningLevels, func(a, b Effort) int { return a.rank() - b.rank() })
	}
	target := effort.rank()
	best := candidates[0]
	for _, lv := range candidates[1:] {
		d, bd := abs(lv.rank()-target), abs(best.rank()-target)
		if d < bd || (d == bd && lv.rank() > best.rank()) {
			best = lv
		}
	}
	return best
}

// gradedEffort reports whether the model offers several reasoning levels
// rather than a bare on/off switch.
func (m *ModelInfo) gradedEffort() bool {
	n := 0
	for _, lv := range m.ReasoningLevels {
		if lv.Enabled() {
			n++
		}
	}
	return n > 1
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
