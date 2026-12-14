// Specs for the actor templates of a client's atespace, against an in-process Substrate: reading,
// listing, copying one at another size and runner image without a golden snapshot, and deleting.
package substrate_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/flanksource/captain/pkg/substrate"
	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

var runnerSize = substrate.Size{CPUMillicores: 2000, MemoryBytes: 4 << 30}

func TestTemplateReadsItsSizeAndUID(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)

	template, err := dial(t, server).Template(testContext(t), "gavel-runner")
	require.NoError(t, err)
	assert.Equal(t, "gavel-runner", template.Name)
	assert.Equal(t, runnerSize, template.Size)
	assert.NotEmpty(t, template.UID)
}

func TestTemplateSaysWhichTemplateIsMissing(t *testing.T) {
	server := substratetest.Start(t)

	_, err := dial(t, server).Template(testContext(t), "gavel-runner")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "actor template ate-env/gavel-runner")
	assert.Contains(t, err.Error(), "not found")
}

func TestCopyTemplateKeepsTheSpecAtItsSizeWithoutAGoldenSnapshot(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)
	client := dial(t, server)
	ctx := testContext(t)
	size := substrate.Size{CPUMillicores: 1000, MemoryBytes: 2 << 30}

	copied, err := client.CopyTemplate(ctx, "gavel-runner", "gavel-org-1", substrate.CopyOptions{Size: size})
	require.NoError(t, err)
	assert.Equal(t, "gavel-org-1", copied.Name)
	assert.Equal(t, size, copied.Size)

	base, _ := server.Template("ate-env", "gavel-runner")
	got, ok := server.Template("ate-env", "gavel-org-1")
	require.True(t, ok)
	assert.NotEqual(t, base.GetMetadata().GetUid(), copied.UID)
	assert.True(t, proto.Equal(&ateapipb.ActorTemplate{Containers: base.GetContainers(), Volumes: base.GetVolumes(), WorkerSelector: base.GetWorkerSelector()},
		&ateapipb.ActorTemplate{Containers: got.GetContainers(), Volumes: got.GetVolumes(), WorkerSelector: got.GetWorkerSelector()}),
		"the copy runs what the template it was copied from runs")
	assert.Equal(t, base.GetSnapshotConfig().GetPreferredFidelity(), got.GetSnapshotConfig().GetPreferredFidelity())
	assert.Equal(t, ateapipb.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED, got.GetSnapshotConfig().GetGoldenSnapshotConfig().GetMode())
	assert.Nil(t, got.GetGoldenEgressPolicy(), "a template without a golden snapshot has no golden actor to give a policy")

	read, err := client.Template(ctx, "gavel-org-1")
	require.NoError(t, err)
	assert.Equal(t, copied, read)
}

// gavel copies the cluster's runner template with the runner image of its own release, so each
// release's runs execute that release's runner without the template being registered again.
func TestCopyTemplateRunsTheImageItIsGiven(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)
	const image = "ghcr.io/flanksource/gavel-runner@sha256:8c91"

	_, err := dial(t, server).CopyTemplate(testContext(t), "gavel-runner", "gavel-org-1", substrate.CopyOptions{Size: runnerSize, Image: image})
	require.NoError(t, err)

	base, _ := server.Template("ate-env", "gavel-runner")
	got, ok := server.Template("ate-env", "gavel-org-1")
	require.True(t, ok)
	require.Len(t, got.GetContainers(), 1)
	assert.Equal(t, image, got.GetContainers()[0].GetImage())
	runs := proto.Clone(base.GetContainers()[0]).(*ateapipb.Container)
	runs.Image = image
	assert.True(t, proto.Equal(runs, got.GetContainers()[0]), "only the image changes: the guest's command and mounts are the template's")
	assert.True(t, proto.Equal(&ateapipb.ActorTemplate{Volumes: base.GetVolumes(), WorkerSelector: base.GetWorkerSelector()},
		&ateapipb.ActorTemplate{Volumes: got.GetVolumes(), WorkerSelector: got.GetWorkerSelector()}))
	unchanged, _ := server.Template("ate-env", "gavel-runner")
	assert.Equal(t, base.GetContainers()[0].GetImage(), unchanged.GetContainers()[0].GetImage(), "the template copied from keeps its image")
}

var workspaceVolumes = []substrate.ExternalVolume{
	{Name: "workspace", MountPath: "/workspace", StorageClass: "gavel-workspace", CapacityBytes: 20 << 30},
	{Name: "cache", MountPath: "/home/runner/.cache", StorageClass: "gavel-cache", CapacityBytes: 50 << 30},
}

// withDurableDir adds a durable_dir volume to atespace's template name, mounted by its guest at
// mountPath, or by no container when mountPath is empty.
func withDurableDir(t *testing.T, server *substratetest.Server, name, volume, mountPath string) {
	t.Helper()
	template, ok := server.Template("ate-env", name)
	require.True(t, ok)
	template.Volumes = append(template.Volumes, &ateapipb.Volume{Name: volume, DurableDir: &ateapipb.DurableDirVolumeSource{}})
	if mountPath != "" {
		guest := template.Containers[0]
		guest.VolumeMounts = append(guest.VolumeMounts, &ateapipb.VolumeMount{Name: volume, MountPath: mountPath})
	}
	server.SetTemplate(template)
}

// Substrate actors get their workspace from external volumes gavel serves, and at VOLUMES fidelity
// with no durable_dir their suspend uploads nothing to object storage.
func TestCopyTemplateMountsExternalVolumesAtVolumesFidelity(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)
	withDurableDir(t, server, "gavel-runner", "scratch", "")
	base, _ := server.Template("ate-env", "gavel-runner")

	_, err := dial(t, server).CopyTemplate(testContext(t), "gavel-runner", "gavel-org-1",
		substrate.CopyOptions{Size: runnerSize, ExternalVolumes: workspaceVolumes})
	require.NoError(t, err)

	got, ok := server.Template("ate-env", "gavel-org-1")
	require.True(t, ok)
	want := []*ateapipb.Volume{base.GetVolumes()[0], base.GetVolumes()[1],
		{Name: "workspace", External: &ateapipb.ExternalVolumeSource{Template: &ateapipb.ExternalVolumeTemplate{CapacityBytes: 20 << 30, StorageClassName: "gavel-workspace"}}},
		{Name: "cache", External: &ateapipb.ExternalVolumeSource{Template: &ateapipb.ExternalVolumeTemplate{CapacityBytes: 50 << 30, StorageClassName: "gavel-cache"}}},
	}
	assert.True(t, proto.Equal(&ateapipb.ActorTemplate{Volumes: want}, &ateapipb.ActorTemplate{Volumes: got.GetVolumes()}),
		"the unmounted durable_dir is dropped and the external volumes are added: %v", got.GetVolumes())
	mounts := append(slices.Clone(base.GetContainers()[0].GetVolumeMounts()),
		&ateapipb.VolumeMount{Name: "workspace", MountPath: "/workspace"}, &ateapipb.VolumeMount{Name: "cache", MountPath: "/home/runner/.cache"})
	assert.True(t, proto.Equal(&ateapipb.Container{VolumeMounts: mounts}, &ateapipb.Container{VolumeMounts: got.GetContainers()[0].GetVolumeMounts()}))
	assert.Equal(t, ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES, got.GetSnapshotConfig().GetPreferredFidelity())
	assert.Equal(t, ateapipb.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED, got.GetSnapshotConfig().GetGoldenSnapshotConfig().GetMode())
}

func TestCopyTemplateRefusesToDropAMountedDurableDir(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)
	withDurableDir(t, server, "gavel-runner", "home", "/home/agent")

	_, err := dial(t, server).CopyTemplate(testContext(t), "gavel-runner", "gavel-org-1",
		substrate.CopyOptions{Size: runnerSize, ExternalVolumes: workspaceVolumes})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `container "guest" mounts durable_dir volume "home" at /home/agent`)
	_, ok := server.Template("ate-env", "gavel-org-1")
	assert.False(t, ok)
}

func TestCopyTemplateRefusesAMountPathSubstrateRefuses(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)
	client := dial(t, server)

	for mountPath, why := range map[string]string{
		"workspace":       "clean absolute",
		"/workspace/":     "clean absolute",
		"/work/../space":  "clean absolute",
		"/proc/workspace": "/dev/pts, /proc, /sys",
		"/ate/workspace":  "nest under or over",
	} {
		volumes := []substrate.ExternalVolume{{Name: "workspace", MountPath: mountPath, StorageClass: "gavel-workspace", CapacityBytes: 1 << 30}}
		_, err := client.CopyTemplate(testContext(t), "gavel-runner", "gavel-org-1", substrate.CopyOptions{Size: runnerSize, ExternalVolumes: volumes})
		require.Error(t, err, mountPath)
		assert.Contains(t, err.Error(), mountPath)
		assert.Contains(t, err.Error(), why, mountPath)
	}
}

func TestCopyTemplateRefusesANameAlreadyTaken(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)
	server.AddTemplate("ate-env", "gavel-org-1", runnerSize)

	_, err := dial(t, server).CopyTemplate(testContext(t), "gavel-runner", "gavel-org-1", substrate.CopyOptions{Size: runnerSize})
	require.ErrorIs(t, err, substrate.ErrTemplateExists)
	assert.Contains(t, err.Error(), "copy actor template ate-env/gavel-runner to gavel-org-1")
}

func TestCopyTemplateSaysWhichTemplateIsMissing(t *testing.T) {
	server := substratetest.Start(t)

	_, err := dial(t, server).CopyTemplate(testContext(t), "gavel-runner", "gavel-org-1", substrate.CopyOptions{Size: runnerSize})
	require.Error(t, err)
	assert.False(t, errors.Is(err, substrate.ErrTemplateExists))
	assert.Contains(t, err.Error(), "actor template ate-env/gavel-runner")
	assert.Contains(t, err.Error(), "not found")
}

func TestCopyTemplateRefusesASizeWithoutCPUOrMemory(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-runner", runnerSize)
	client := dial(t, server)

	for _, size := range []substrate.Size{{MemoryBytes: 2 << 30}, {CPUMillicores: 1000}} {
		_, err := client.CopyTemplate(testContext(t), "gavel-runner", "gavel-org-1", substrate.CopyOptions{Size: size})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "an actor template's size needs both CPU and memory")
	}
	_, ok := server.Template("ate-env", "gavel-org-1")
	assert.False(t, ok)
}

func TestListTemplatesListsTheClientsAtespaceByName(t *testing.T) {
	server := substratetest.Start(t)
	server.ListPageSize = 1
	server.AddTemplate("ate-env", "gavel-org-2", runnerSize)
	server.AddTemplate("ate-env", "gavel-org-1", runnerSize)
	server.AddTemplate("other", "gavel-org-3", runnerSize)

	templates, err := dial(t, server).ListTemplates(testContext(t))
	require.NoError(t, err)
	var names []string
	for _, template := range templates {
		names = append(names, template.Name)
		assert.Equal(t, runnerSize, template.Size)
	}
	assert.Equal(t, []string{"gavel-org-1", "gavel-org-2"}, names)
}

func TestDeleteTemplateDeletesItAndSaysWhichIsMissing(t *testing.T) {
	server := substratetest.Start(t)
	server.AddTemplate("ate-env", "gavel-org-1", runnerSize)
	client := dial(t, server)
	ctx := testContext(t)

	require.NoError(t, client.DeleteTemplate(ctx, "gavel-org-1"))
	_, ok := server.Template("ate-env", "gavel-org-1")
	assert.False(t, ok)

	err := client.DeleteTemplate(ctx, "gavel-org-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "delete actor template ate-env/gavel-org-1")
	assert.Contains(t, err.Error(), "not found")
}

func TestListActorsNamesTheTemplateEachActorRuns(t *testing.T) {
	server := substratetest.Start(t)
	ctx := testContext(t)
	for id, template := range map[string]string{"run-1": "gavel-org-1", "run-2": "gavel-org-2"} {
		_, err := dial(t, server, func(o *substrate.Options) { o.Template = template }).Create(ctx, substrate.Environment{ID: id})
		require.NoError(t, err)
	}

	actors, err := dial(t, server).ListActors(ctx, "ate-env")
	require.NoError(t, err)
	require.Len(t, actors, 2)
	assert.Equal(t, "gavel-org-1", actors[0].Template)
	assert.Equal(t, "gavel-org-2", actors[1].Template)
}
