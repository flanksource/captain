package cli

import (
	"context"
	"fmt"

	"github.com/flanksource/captain/pkg/ai"
	promptlib "github.com/flanksource/captain/pkg/ai/prompt"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/runtimeprofiles"
)

const renderRequestLayer = "render request"

type runtimePresetSelection struct {
	Requested         []string
	RequestedSet      bool
	Pin               []string
	PinSet            bool
	Default           []string
	DeprecatedRequest string
	DeprecatedPin     string
	// Catalog carries the config, working directory and host sources the
	// catalog is discovered from; Read and Write are always the CLI database.
	Catalog runtimeprofiles.DefaultCatalogOptions
}

func selectRuntimePresets(ctx context.Context, options runtimePresetSelection) (*runtimeprofiles.PresetResolution, []string, error) {
	resolver := runtimeprofiles.NewResolver(func(ctx context.Context) (*runtimeprofiles.Catalog, error) {
		return buildRuntimeCatalog(ctx, options.Catalog)
	})
	result, err := resolver.Layers(ctx, runtimeprofiles.ResolveOptions{
		RequestedPresets: options.Requested, RequestedPresetsSet: options.RequestedSet,
		PinnedPresets: options.Pin, PinnedPresetsSet: options.PinSet,
		DefaultPresets:   options.Default,
		RequestedProfile: options.DeprecatedRequest, PinnedProfile: options.DeprecatedPin,
	})
	if err != nil {
		return nil, nil, err
	}
	return result.Presets, result.Warnings, nil
}

// promptLayers assembles the base (preset and host), prompt and request layers.
// Captain's final resolution expands the effective model selector while
// retaining the raw trace.
func promptLayers(base []api.SpecLayer, source string, frontmatter ai.Request, user *api.Spec) ([]api.SpecLayer, error) {
	if len(frontmatter.Variables) > 0 {
		return nil, fmt.Errorf("prompt %s: frontmatter cannot set variables; declare defaults under input.default", source)
	}
	layers := append([]api.SpecLayer(nil), base...)
	layers = append(layers, api.PromptSpecLayer(source, frontmatter))
	if err := api.ValidateSpecLayers(layers...); err != nil {
		return nil, fmt.Errorf("prompt configuration: %w", err)
	}
	if user == nil {
		return layers, nil
	}
	request := *user
	if err := api.ValidateSpecLayers(api.RequestSpecLayer(renderRequestLayer, request)); err != nil {
		return nil, err
	}
	return append(layers, api.RequestSpecLayer(renderRequestLayer, request)), nil
}

// promptBase is what a prompt's frontmatter layers over: the selected runtime
// presets, then the host's context layers. It is selected once, before the
// template renders, because its Variables are template data. Required are the
// presets a caller insists on, layered after the prompt and its request.
type promptBase struct {
	Layers   []api.SpecLayer
	Required []api.SpecLayer
	Warnings []string
}

// selectPromptBase selects the presets a render resolves through and appends
// the host's layers. A literal body is not parsed: it carries no frontmatter, so
// it can pin no presets, and reading its opening "---" as YAML would let piped
// data silently redirect the run.
func selectPromptBase(ctx context.Context, content string, renderReq PromptRenderRequest, saved captainconfig.Config) (promptBase, error) {
	var pinnedPresets []string
	var pinnedPresetsSet bool
	var deprecatedPin string
	if !renderReq.Literal {
		doc, err := promptlib.Parse(content)
		if err != nil {
			return promptBase{}, err
		}
		pinnedPresets = doc.Presets
		pinnedPresetsSet = doc.PresetsSet
		deprecatedPin = doc.RuntimeProfile
	}
	presets, warnings, err := selectRuntimePresets(ctx, runtimePresetSelection{
		Requested: renderReq.Presets, RequestedSet: renderReq.Presets != nil,
		Pin: pinnedPresets, PinSet: pinnedPresetsSet,
		DeprecatedRequest: renderReq.RuntimeProfile, DeprecatedPin: deprecatedPin,
		Catalog: runtimeprofiles.DefaultCatalogOptions{Config: &saved},
	})
	if err != nil {
		return promptBase{}, err
	}
	var layers []api.SpecLayer
	if presets != nil {
		layers = append(layers, presets.Layers...)
	}
	host := promptSourcesFromContext(ctx).Layers
	if err := api.ValidateSpecLayers(host...); err != nil {
		return promptBase{}, fmt.Errorf("host layers: %w", err)
	}
	return promptBase{Layers: append(layers, host...), Warnings: warnings}, nil
}

// requestLayers are the layers whose Variables template data composes from, in
// the order the render's spec stack holds them: base, the request's own spec,
// then the required presets.
func (b promptBase) requestLayers(request *api.Spec) []api.SpecLayer {
	layers := append([]api.SpecLayer(nil), b.Layers...)
	if request != nil {
		layers = append(layers, api.RequestSpecLayer(renderRequestLayer, *request))
	}
	return append(layers, b.Required...)
}

// configFromResolved projects the runtime knobs providers read off ai.Config.
func configFromResolved(spec api.Spec) ai.Config {
	return ai.Config{Model: spec.Model, Budget: spec.Budget, NoCache: spec.NoCache, SessionID: spec.SessionID}
}

// foldSkillPolicies mirrors enabled permission skills into Memory.Skills, the
// only field the claude runtimes read for skill directories.
func foldSkillPolicies(spec *api.Spec) {
	skills := append([]string(nil), spec.Memory.Skills...)
	skills = append(skills, spec.Permissions.Skills.Enabled()...)
	if len(skills) > 0 {
		spec.Memory.Skills = dedupeStrings(skills)
	}
}
