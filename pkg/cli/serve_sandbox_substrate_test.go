// Tests serve's read-only view of a substrate backend: its settings from ~/.captain.yaml and what
// its cluster holds, read from an in-process substrate.
package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedSubstrateBackend saves a substrate backend named test-substrate that reaches envAPI and
// control, with a run variable that must never be shown.
func seedSubstrateBackend(t *testing.T, envAPI, control string) {
	t.Helper()
	seedSavedAI(t, fmt.Sprintf(`sandbox:
  backends:
    test-substrate:
      kind: substrate
      envAPI: %s
      control: %s
      template: gavel-runner
      env:
        RUN_TOKEN: do-not-show
    test-docker:
      kind: docker
`, envAPI, control))
}

func substrateBackendView(t *testing.T, backend string) (int, SubstrateBackendView) {
	t.Helper()
	w := serveSandbox(t, loopbackRequest(http.MethodGet, "/api/captain/sandbox/substrate/"+backend, ""))
	var view SubstrateBackendView
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view), w.Body.String())
	}
	return w.Code, view
}

func TestSubstrateBackendRouteShowsItsSettingsAndCluster(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", substrate.Size{CPUMillicores: 2000, MemoryBytes: 4 << 30})
	server.AddWorker(substrate.Worker{
		Name: "worker-1", Pool: "default-template-workerpool", Node: "kind-worker", State: "active",
		Capacity: substrate.Resources{CPUMillicores: 8000, MemoryBytes: 16 << 30, Actors: 10},
	})
	options := server.Options()
	options.Template = "gavel-runner"
	client, err := substrate.Dial(options)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	_, err = client.Create(t.Context(), substrate.Environment{ID: "captain-run-abc"})
	require.NoError(t, err)
	seedSubstrateBackend(t, options.EnvAPI, options.Control)

	code, view := substrateBackendView(t, "test-substrate")

	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "test-substrate", view.Name)
	assert.Empty(t, view.Error)
	assert.Equal(t, "gavel-runner", view.Settings["template"])
	assert.NotContains(t, view.Settings, "env", "a run's variables, such as its token, are never shown")
	require.NotNil(t, view.Cluster)
	assert.Equal(t, "ate-env", view.Cluster.Atespace)
	require.Len(t, view.Cluster.Templates, 1)
	assert.Equal(t, "gavel-runner", view.Cluster.Templates[0].Name)
	assert.Equal(t, int64(2000), view.Cluster.Templates[0].CPUMillicores)
	assert.Equal(t, int64(4<<30), view.Cluster.Templates[0].MemoryBytes)
	require.Len(t, view.Cluster.Environments, 1)
	assert.Equal(t, "captain-run-abc", view.Cluster.Environments[0].Name)
	assert.Equal(t, "gavel-runner", view.Cluster.Environments[0].Template)
	require.Len(t, view.Cluster.Workers, 1)
	assert.Equal(t, "worker-1", view.Cluster.Workers[0].Name)
	assert.Equal(t, "active", view.Cluster.Workers[0].State)
}

// A cluster that can't be reached, such as one whose port-forward stopped, still shows the
// backend's settings, with what went wrong.
func TestSubstrateBackendRouteShowsAnUnreachableClustersError(t *testing.T) {
	seedSubstrateBackend(t, "127.0.0.1:1", "127.0.0.1:1")

	code, view := substrateBackendView(t, "test-substrate")

	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "gavel-runner", view.Settings["template"])
	assert.Nil(t, view.Cluster)
	assert.Contains(t, view.Error, "list the actor templates of atespace ate-env")
}

func TestSubstrateBackendRouteRefusesOtherBackends(t *testing.T) {
	seedSubstrateBackend(t, "127.0.0.1:1", "127.0.0.1:1")

	notSubstrate, _ := substrateBackendView(t, "test-docker")
	unknown, _ := substrateBackendView(t, "missing")

	assert.Equal(t, http.StatusBadRequest, notSubstrate)
	assert.Equal(t, http.StatusNotFound, unknown)
}
