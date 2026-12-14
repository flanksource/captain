// Specs for moving an environment's actor between its states and where it resumes, against an
// in-process Substrate.
package substrate_test

import (
	"testing"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sticky environment's workspace lives on the node it first resumed on, so later resumes are
// pinned to that node's pool.
func TestPinToNodeSetsTheActorsWorkerSelector(t *testing.T) {
	server := substratetest.Start(t)
	server.Placement = substrate.Actor{Worker: "pool-node-1-0", Pool: "pool-node-1", Node: "node-1", AssignedNode: "node-1"}
	ctx := testContext(t)
	client := dial(t, server)
	_, err := client.Create(ctx, substrate.Environment{ID: "run-1"})
	require.NoError(t, err)
	placed, err := client.GetActor(ctx, "run-1")
	require.NoError(t, err)
	pin := map[string]string{"gavel.dev/node": placed.AssignedNode}

	require.NoError(t, client.PinToNode(ctx, "run-1", pin))

	pinned, err := client.GetActor(ctx, "run-1")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"gavel.dev/node": "node-1"}, pinned.WorkerSelector)
}

func TestPinToNodeRefusesNoLabels(t *testing.T) {
	server := substratetest.Start(t)
	ctx := testContext(t)
	client := dial(t, server)
	_, err := client.Create(ctx, substrate.Environment{ID: "run-1"})
	require.NoError(t, err)

	err = client.PinToNode(ctx, "run-1", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ate-env/run-1")
}
