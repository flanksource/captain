// Specs for what a substrate holds, against an in-process Substrate: the actors of one atespace or
// of all of them, and the workers with their capacity and what actors use of it.
package substrate_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListActorsListsOneAtespaceOrEveryAtespace(t *testing.T) {
	server := substratetest.Start(t)
	server.ListPageSize = 1
	ctx := testContext(t)
	for atespace, ids := range map[string][]string{"ate-env": {"run-2", "run-1"}, "gavel": {"run-3"}} {
		client := dial(t, server, func(o *substrate.Options) { o.Atespace = atespace })
		for _, id := range ids {
			_, err := client.Create(ctx, substrate.Environment{ID: id})
			require.NoError(t, err)
		}
	}
	client := dial(t, server)
	names := func(actors []substrate.Actor) []string {
		var names []string
		for _, actor := range actors {
			names = append(names, actor.Atespace+"/"+actor.Name)
		}
		return names
	}

	inOne, err := client.ListActors(ctx, "ate-env")
	require.NoError(t, err)
	assert.Equal(t, []string{"ate-env/run-1", "ate-env/run-2"}, names(inOne))

	all, err := client.ListActors(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"ate-env/run-1", "ate-env/run-2", "gavel/run-3"}, names(all))
	assert.Equal(t, "running", all[0].State)
	assert.WithinDuration(t, time.Now(), all[0].Created, time.Minute)
}

func TestGetActorReportsWhereAnActorRunsAndWhatItWasSnapshottedAs(t *testing.T) {
	server := substratetest.Start(t)
	ctx := testContext(t)
	client := dial(t, server)
	_, err := client.Create(ctx, substrate.Environment{ID: "run-1"})
	require.NoError(t, err)
	placed := substrate.Actor{
		State: "running", Worker: "pool-a-0", Pool: "pool-a", Node: "node-1",
		AssignedNode: "node-1", WorkerPod: "worker-pool-a-0", WorkerNamespace: "ate-workers", SandboxRuntime: "gvisor",
		Generation: 3, SourceTag: "golden",
		Snapshots: []substrate.Snapshot{{Generation: 2, Locality: "node-1", Durable: true}, {Generation: 3, Locality: "node-1"}},
	}
	server.Place("ate-env", "run-1", placed)

	actor, err := client.GetActor(ctx, "run-1")
	require.NoError(t, err)
	assert.Equal(t, placed.AssignedNode, actor.AssignedNode)
	assert.Equal(t, placed.WorkerPod, actor.WorkerPod)
	assert.Equal(t, placed.WorkerNamespace, actor.WorkerNamespace)
	assert.Equal(t, placed.SandboxRuntime, actor.SandboxRuntime)
	assert.Equal(t, placed.Generation, actor.Generation)
	assert.Equal(t, placed.SourceTag, actor.SourceTag)
	assert.Equal(t, placed.Snapshots, actor.Snapshots)
}

func TestGetActorReportsWhyACrashedActorCrashed(t *testing.T) {
	server := substratetest.Start(t)
	ctx := testContext(t)
	client := dial(t, server)
	_, err := client.Create(ctx, substrate.Environment{ID: "run-1"})
	require.NoError(t, err)
	server.Place("ate-env", "run-1", substrate.Actor{State: "crashed", Crash: "the sandbox ran out of memory"})

	actor, err := client.GetActor(ctx, "run-1")
	require.NoError(t, err)
	assert.Equal(t, "crashed", actor.State)
	assert.Equal(t, "the sandbox ran out of memory", actor.Crash)
}

func TestListWorkersReportsTheirCapacityAndWhatActorsUse(t *testing.T) {
	server := substratetest.Start(t)
	server.ListPageSize = 1
	workers := []substrate.Worker{
		{
			Name: "pool-a-0", Pool: "pool-a", Node: "node-1", State: "active",
			Capacity:  substrate.Resources{CPUMillicores: 4000, MemoryBytes: 8 << 30, Actors: 10},
			Allocated: substrate.Resources{CPUMillicores: 1500, MemoryBytes: 2 << 30, Actors: 3},
		},
		{
			Name: "pool-a-1", Pool: "pool-a", Node: "node-2", State: "draining",
			Capacity: substrate.Resources{CPUMillicores: 4000, MemoryBytes: 8 << 30, Actors: 10},
		},
	}
	for _, worker := range workers {
		server.AddWorker(worker)
	}

	got, err := dial(t, server).ListWorkers(testContext(t))
	require.NoError(t, err)
	assert.Equal(t, workers, got)
}

func TestInventoryEncodesAsJSON(t *testing.T) {
	worker, err := json.Marshal(substrate.Worker{
		Name: "pool-a-0", Pool: "pool-a", Node: "node-1", State: "active",
		Capacity:  substrate.Resources{CPUMillicores: 4000, MemoryBytes: 8, Actors: 10},
		Allocated: substrate.Resources{CPUMillicores: 1500, MemoryBytes: 2, Actors: 3},
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"pool-a-0","pool":"pool-a","node":"node-1","state":"active",
		"capacity":{"cpuMillicores":4000,"memoryBytes":8,"actors":10},
		"allocated":{"cpuMillicores":1500,"memoryBytes":2,"actors":3}}`, string(worker))

	created := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	actors, err := json.Marshal([]substrate.Actor{
		{Atespace: "ate-env", Name: "run-1", Template: "gavel-runner", State: "running", Created: created},
		{Atespace: "ate-env", Name: "run-2", State: "crashed"},
	})
	require.NoError(t, err)
	assert.JSONEq(t, `[{"atespace":"ate-env","name":"run-1","template":"gavel-runner","state":"running","created":"2026-11-11T10:00:00Z"},
		{"atespace":"ate-env","name":"run-2","state":"crashed"}]`, string(actors), "a zero creation time and no template are left out")
}
