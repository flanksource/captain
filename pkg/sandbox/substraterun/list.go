package substraterun

import (
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
)

type BackendSummary struct {
	Name     string `json:"name" pretty:"label=Name"`
	Default  bool   `json:"default" pretty:"label=Default"`
	Atespace string `json:"atespace" pretty:"label=Atespace"`
	Template string `json:"template" pretty:"label=Template"`
	EnvAPI   string `json:"envAPI" pretty:"label=Env API"`
	Control  string `json:"control" pretty:"label=Control"`
}

func ListBackends(defaults captainconfig.SandboxDefaults) ([]BackendSummary, error) {
	rows := []BackendSummary{}
	for _, name := range slices.Sorted(maps.Keys(defaults.Backends)) {
		backend, err := defaults.Resolve(name)
		if err != nil {
			return nil, err
		}
		if backend.Kind != api.SandboxSubstrate {
			continue
		}
		opts, err := ClientOptions(api.SandboxConfig{Kind: backend.Kind, Name: name, Options: backend.Options})
		if err != nil {
			return nil, err
		}
		rows = append(rows, BackendSummary{
			Name: name, Default: name == strings.TrimSpace(defaults.Default),
			Atespace: opts.Atespace, Template: opts.Template,
			EnvAPI: opts.EnvAPI, Control: opts.Control,
		})
	}
	return rows, nil
}
