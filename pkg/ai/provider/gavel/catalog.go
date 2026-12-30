package gavel

import (
	"fmt"
	"slices"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
)

const gavelAgentProvider = "anthropic"

func isGavelAgent(model api.Model) bool {
	return model.Mode == api.ModeAgent && model.Provider != nil && model.Provider.Name == gavelAgentProvider
}

// Resolve resolves a requested agent model as captain does before
// running it. Fallbacks are refused, because one would move the chat onto a key
// that somebody else pays for.
func Resolve(model api.Model) (api.Model, error) {
	expanded, err := model.Expand()
	if err != nil {
		return api.Model{}, err
	}
	if err := checkOptions(expanded); err != nil {
		return api.Model{}, err
	}
	candidates, err := ai.ResolveCandidates(expanded)
	if err != nil {
		return api.Model{}, err
	}
	if len(candidates) != 1 {
		return api.Model{}, fmt.Errorf("a chat on your Claude subscription cannot have fallback models")
	}
	if !isGavelAgent(candidates[0]) {
		return api.Model{}, fmt.Errorf("expected a Claude agent model for Gavel, got %s", candidates[0].Name)
	}
	return candidates[0], nil
}

// Models projects the models available through remote Claude sessions.
func Models(status api.Availability) []ai.ModelInfo {
	var out []ai.ModelInfo
	for _, row := range ai.CatalogInfo(nil) {
		if !isGavelAgent(row.Runtime) || row.Availability.State == api.AvailabilityDisabled {
			continue
		}
		row.ID = string(api.ModeAgent) + ":" + row.Runtime.Name
		row.Configured, row.Availability, row.Default = status.IsAvailable(), status, false
		// Gavel takes neither an effort nor a file.
		row.Temperature = false
		row.CapabilitiesKnown = true
		row.Reasoning, row.SupportedEfforts, row.DefaultEffort, row.InputMediaTypes = false, nil, "", nil
		out = append(out, row)
	}
	return out
}

// Runtimes adds running as an agent to Claude's runtimes.
func Runtimes(out, all []api.RuntimeFamily, rows []ai.ModelInfo) []api.RuntimeFamily {
	if len(rows) == 0 {
		return out
	}
	for _, family := range all {
		at := slices.IndexFunc(family.Modes, func(mode api.RuntimeModeEntry) bool { return mode.Mode == string(api.ModeAgent) })
		if family.Provider != gavelAgentProvider || at < 0 {
			continue
		}
		mode := family.Modes[at]
		if mode.Disabled || mode.Availability.State == api.AvailabilityDisabled {
			continue
		}
		mode.Availability = rows[0].Availability
		mode.DefaultModel = rows[0].ID
		for _, row := range rows {
			if row.Runtime.Name == family.Modes[at].DefaultModel {
				mode.DefaultModel = row.ID
				break
			}
		}
		mode.Permissions = api.PermissionCapabilities{}
		mode.Schema = nil
		listed := slices.IndexFunc(out, func(f api.RuntimeFamily) bool { return f.Provider == family.Provider })
		if listed < 0 {
			family.Modes = []api.RuntimeModeEntry{mode}
			return append(out, family)
		}
		out[listed].Modes = append(out[listed].Modes, mode)
	}
	return out
}
