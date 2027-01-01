package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// SpecLayerScope identifies one deterministic level in a resolved runtime profile.
type SpecLayerScope string

const (
	SpecLayerGlobal  SpecLayerScope = "global"
	SpecLayerContext SpecLayerScope = "context"
	SpecLayerSurface SpecLayerScope = "surface"
	SpecLayerUser    SpecLayerScope = "user"
)

// SpecLayerSource identifies where a trace row came from: a reusable preset,
// the task-specific profile spec, the process hosting captain, a .prompt
// document's frontmatter, or the caller's request.
type SpecLayerSource string

const (
	SpecLayerSourcePreset  SpecLayerSource = "preset"
	SpecLayerSourceProfile SpecLayerSource = "profile"
	SpecLayerSourceHost    SpecLayerSource = "host"
	SpecLayerSourcePrompt  SpecLayerSource = "prompt"
	SpecLayerSourceRequest SpecLayerSource = "request"
)

// SpecLayer is one named source of runtime defaults. A layer only ever
// supplies values: the last layer naming a field owns it, and no layer can
// restrict what a later one selects, except by a sandbox policy's $within, which
// lasts as long as later layers keep the sandbox's mode. A posture that must
// survive the whole stack is applied by its owner as the final layer, not
// attached to an earlier one as a ceiling.
type SpecLayer struct {
	ID     string          `json:"id,omitempty" yaml:"id,omitempty"`
	Source SpecLayerSource `json:"source,omitempty" yaml:"source,omitempty"`
	Name   string          `json:"name" yaml:"name"`
	Scope  SpecLayerScope  `json:"scope" yaml:"scope"`
	Spec   Spec            `json:"spec,omitempty" yaml:"spec,omitempty"`
	Order  int             `json:"order,omitempty" yaml:"order,omitempty"`
}

// ResolvedSpec is Captain's effective runtime profile plus ordered provenance.
type ResolvedSpec struct {
	Spec       Spec                       `json:"spec" yaml:"spec"`
	Trace      []SpecLayer                `json:"trace" yaml:"trace"`
	Warnings   []string                   `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	Provenance map[string]FieldProvenance `json:"provenance,omitempty" yaml:"provenance,omitempty"`
	// Access is the layer-resolved access intent and the layer that set it; see
	// ResolveAccessState. The same state rides on Spec.Permissions.AccessState.
	Access *AccessState `json:"access,omitempty" yaml:"access,omitempty"`
}

// PromptSpecLayer adapts parsed .prompt frontmatter into the normal surface layer.
func PromptSpecLayer(name string, spec Spec) SpecLayer {
	return SpecLayer{Name: name, Source: SpecLayerSourcePrompt, Scope: SpecLayerSurface, Spec: spec}
}

// HostSpecLayer adapts the defaults a process hosting captain contributes (such
// as its own executable path) into the context layer: above presets, beneath the
// prompt's frontmatter and the caller's request.
func HostSpecLayer(name string, spec Spec) SpecLayer {
	return SpecLayer{Name: name, Source: SpecLayerSourceHost, Scope: SpecLayerContext, Spec: spec}
}

// RequestSpecLayer adapts a caller's per-run overrides into the user layer, the
// last layer resolved so it wins over every authored default.
func RequestSpecLayer(name string, spec Spec) SpecLayer {
	return SpecLayer{Name: name, Source: SpecLayerSourceRequest, Scope: SpecLayerUser, Spec: spec}
}

// OrderSpecLayers sorts by explicit order, then scope, preserving selection order for ties.
func OrderSpecLayers(input ...SpecLayer) []SpecLayer {
	layers := append([]SpecLayer(nil), input...)
	slices.SortStableFunc(layers, func(left, right SpecLayer) int {
		if order := cmp.Compare(left.Order, right.Order); order != 0 {
			return order
		}
		return cmp.Compare(scopeRank(left.Scope), scopeRank(right.Scope))
	})
	return layers
}

// ComposeSpecLayers overlays raw defaults without resolving a runtime.
func ComposeSpecLayers(options ResolveSpecOptions) (ComposedSpec, error) {
	if err := ValidateSpecLayers(options.Layers...); err != nil {
		return ComposedSpec{}, err
	}
	layers := OrderSpecLayers(options.Layers...)
	resolved := ComposedSpec{Trace: make([]SpecLayer, 0, len(layers)), Provenance: map[string]FieldProvenance{}}
	for _, layer := range layers {
		merged := resolved.Spec.Merge(layer.Spec)
		resolved.recordLayer(layer, merged)
		resolved.Spec = merged
		resolved.Trace = append(resolved.Trace, cloneSpecLayer(layer))
	}

	if options.Saved != nil || options.RequireModel || options.Normalize != nil {
		if err := resolved.expandModel(); err != nil {
			return ComposedSpec{}, err
		}
	}
	if err := resolved.applyDefaults(options); err != nil {
		return ComposedSpec{}, err
	}
	if err := resolved.Spec.Budget.Validate(); err != nil {
		return ComposedSpec{}, fmt.Errorf("effective run budget: %w", err)
	}
	return resolved, nil
}

func validateSpecLayer(layer SpecLayer) error {
	if strings.TrimSpace(layer.Name) == "" {
		return fmt.Errorf("spec layer name is required")
	}
	if scopeRank(layer.Scope) < 0 {
		return fmt.Errorf("spec layer %q has invalid scope %q", layer.Name, layer.Scope)
	}
	return nil
}

func scopeRank(scope SpecLayerScope) int {
	switch scope {
	case SpecLayerGlobal:
		return 0
	case SpecLayerContext:
		return 1
	case SpecLayerSurface:
		return 2
	case SpecLayerUser:
		return 3
	default:
		return -1
	}
}

// ModelSelectorMatches reports whether an authored model selector names the
// resolved model, comparing canonical runtimes rather than spellings, for
// policy packages that match rules against the model a run used.
func ModelSelectorMatches(selector string, model Model) bool {
	selector = strings.TrimSpace(selector)
	if selector == model.Name || selector == model.ID {
		return true
	}
	actual, actualErr := ResolveModel(model)
	if actualErr != nil {
		return false
	}
	allowed, allowedErr := ResolveModel(Model{Name: selector, Mode: actual.Mode})
	return allowedErr == nil && allowed.Name == actual.Name && allowed.Mode == actual.Mode && allowed.Provider == actual.Provider
}

func cloneSpecLayer(layer SpecLayer) SpecLayer {
	layer.Spec = Spec{}.Merge(layer.Spec)
	return layer
}
