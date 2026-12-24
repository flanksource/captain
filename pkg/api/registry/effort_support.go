package registry

import (
	"fmt"
	"slices"
)

// ModelEfforts returns the effort tiers a runtime/model pair accepts, when the
// catalog knows the combination. ok is false for models the catalog has never
// heard of, which keeps effort validation permissive for brand-new ids.
//
// A disabled default moves to the middle enabled tier.
//
// The lookup is exact: callers pass an already-resolved id, and resolving again
// here would answer for a sibling model (see RegistryModelDef).
func ModelEfforts(p *Provider, mode RuntimeMode, model string) (supported []Effort, defaultEffort Effort, ok bool) {
	raw, def, found := catalogEfforts(p, mode, model)
	if !found {
		return nil, EffortNone, false
	}
	enabled, def := EnabledModelEfforts(raw, def)
	return enabled, def, true
}

// EnabledModelEfforts applies the same opt-outs to catalog and live model data.
func EnabledModelEfforts(raw []Effort, def Effort) ([]Effort, Effort) {
	enabled := Disabled().Efforts(slices.Clone(raw))
	if def != EffortNone && !slices.Contains(enabled, def) {
		def = middleEffort(enabled)
	}
	return enabled, def
}

// catalogEfforts is ModelEfforts without the disabled filter — the raw catalog
// truth, so ResolveEffort can tell "this model has no reasoning knob" apart from
// "every tier this model supports is disabled".
func catalogEfforts(p *Provider, mode RuntimeMode, model string) (supported []Effort, defaultEffort Effort, ok bool) {
	if p == nil {
		return nil, EffortNone, false
	}
	m, found := p.Lookup(model)
	if !found || !p.availableFor(m, mode) {
		return nil, EffortNone, false
	}
	return m.SupportedEfforts, m.DefaultEffort, true
}

// ResolveEffort returns the executable effort for a runtime/model pair. Valid
// tiers unsupported by a known model use its default or middle enabled tier;
// models without a reasoning knob use the adapter default. Unknown models retain
// the requested tier so a newer provider model is not blocked by a stale catalog.
//
// A tier the user disabled is never returned: it degrades like an unsupported
// one. Only an opt-out set that leaves nothing to fall back to is an error.
func ResolveEffort(p *Provider, mode RuntimeMode, model string, effort Effort) (Effort, error) {
	if err := effort.Validate(); err != nil {
		return EffortNone, err
	}
	if effort == EffortNone {
		return EffortNone, nil
	}
	disabled := Disabled()
	raw, def, known := catalogEfforts(p, mode, model)
	if !known {
		if !disabled.Effort(effort) {
			return effort, nil
		}
		enabled := disabled.EnabledEfforts()
		if len(enabled) == 0 {
			return EffortNone, fmt.Errorf("reasoning effort %q is disabled and no tier is left enabled; re-enable one under ai.disabled.efforts", effort)
		}
		return degradeEffort(effort, enabled), nil
	}
	if len(raw) == 0 {
		return EffortNone, nil
	}
	supported := disabled.Efforts(raw)
	if len(supported) == 0 {
		return EffortNone, fmt.Errorf("every reasoning effort supported by model %q on %s is disabled; re-enable one under ai.disabled.efforts", model, RuntimeOf(p, mode))
	}
	if slices.Contains(supported, effort) {
		return effort, nil
	}
	if p == SubQ && model == "subq-savant-latest" {
		// Savant's OpenAI compatibility aliases map to native reasoning tiers.
		alias := map[Effort]Effort{EffortMedium: EffortHigh, EffortXHigh: EffortMax}[effort]
		if slices.Contains(supported, alias) {
			return alias, nil
		}
	}
	if slices.Contains(supported, def) {
		return def, nil
	}
	return middleEffort(supported), nil
}

func middleEffort(enabled []Effort) Effort {
	ordered := AllEfforts()
	tiers := slices.DeleteFunc(ordered, func(e Effort) bool { return !slices.Contains(enabled, e) })
	if len(tiers) == 0 {
		return EffortNone
	}
	return tiers[(len(tiers)-1)/2]
}

// degradeEffort picks the closest allowed tier at or below effort, falling back
// to the lowest allowed tier when effort sits below all of them. EffortNone in,
// or nothing allowed, means EffortNone out.
func degradeEffort(effort Effort, allowed []Effort) Effort {
	if effort == EffortNone || len(allowed) == 0 {
		return EffortNone
	}
	if slices.Contains(allowed, effort) {
		return effort
	}
	ordered := AllEfforts()
	target := slices.Index(ordered, effort)
	best := EffortNone
	for _, candidate := range allowed {
		rank := slices.Index(ordered, candidate)
		if rank < 0 || rank > target {
			continue
		}
		if best == EffortNone || rank > slices.Index(ordered, best) {
			best = candidate
		}
	}
	if best != EffortNone {
		return best
	}
	lowest := allowed[0]
	for _, candidate := range allowed[1:] {
		if slices.Index(ordered, candidate) < slices.Index(ordered, lowest) {
			lowest = candidate
		}
	}
	return lowest
}
