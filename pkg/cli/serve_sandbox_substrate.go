// HTTP view of a substrate backend, read-only: its settings in ~/.captain.yaml and what its cluster
// holds for it, its templates, environments and workers.
package cli

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/sandbox/substraterun"
)

// SubstrateBackendView is a substrate backend as the Sandboxes page shows it: its settings, and its
// cluster, or why the cluster couldn't be read.
type SubstrateBackendView struct {
	Name     string                `json:"name"`
	Settings map[string]any        `json:"settings"`
	Cluster  *substraterun.Cluster `json:"cluster,omitempty"`
	Error    string                `json:"error,omitempty"`
}

// substrateInspectTimeout bounds reading a backend's cluster, so a port-forward that hangs
// doesn't hang the page.
const substrateInspectTimeout = 15 * time.Second

func registerSubstrateHandlers(mux *http.ServeMux) {
	mux.Handle("GET /api/captain/sandbox/substrate/{backend}", handleSubstrateBackend())
}

func handleSubstrateBackend() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saved, err := loadSavedConfig()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		name := strings.TrimSpace(r.PathValue("backend"))
		backend, ok := saved.Sandbox.Backends[name]
		if !ok {
			http.Error(w, "no sandbox backend "+name+" in ~/.captain.yaml", http.StatusNotFound)
			return
		}
		if kind, _ := api.ParseSandboxKind(backend.Kind); kind != api.SandboxSubstrate {
			http.Error(w, "sandbox backend "+name+" is a "+backend.Kind+" backend, not a substrate one", http.StatusBadRequest)
			return
		}
		settings := maps.Clone(backend.Options)
		// A run's own variables, such as a host's run token, are never shown.
		delete(settings, "env")
		view := SubstrateBackendView{Name: name, Settings: settings}
		ctx, cancel := context.WithTimeout(r.Context(), substrateInspectTimeout)
		defer cancel()
		cluster, err := substraterun.InspectBackend(ctx, api.SandboxConfig{Kind: api.SandboxSubstrate, Name: name, Options: backend.Options})
		if err != nil {
			view.Error = err.Error()
		} else {
			view.Cluster = &cluster
		}
		writeServeJSON(w, http.StatusOK, view)
	})
}
