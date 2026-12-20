// Reads, lists, copies and deletes the actor templates of the client's atespace: the size each
// template's actors boot at, and copies of one at another size and runner image, with external
// volumes and a snapshot fidelity, that build no golden snapshot.
package substrate

import (
	"context"
	"errors"
	"fmt"
	"slices"

	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Size is how much CPU and memory an actor boots with, which Substrate books against a worker's
// capacity and holds the actor to.
type Size struct {
	CPUMillicores int64
	MemoryBytes   int64
}

// Template is an actor template of the client's atespace.
type Template struct {
	Name string
	// UID is new each time a template of this name is created.
	UID  string
	Size Size
}

// ErrTemplateExists refuses a copy whose name another template of the atespace has.
var ErrTemplateExists = errors.New("an actor template of that name already exists")

// Template reads the client's atespace's template name.
func (c *Client) Template(ctx context.Context, name string) (Template, error) {
	template, err := c.getTemplate(ctx, name)
	if err != nil {
		return Template{}, err
	}
	return templateOf(template), nil
}

// ListTemplates lists the templates of the client's atespace.
func (c *Client) ListTemplates(ctx context.Context) ([]Template, error) {
	request := &ateapipb.ListActorTemplatesRequest{Atespace: c.options.Atespace, Options: &ateapipb.ListOptions{PageSize: listPageSize}}
	return list(func(token string) ([]Template, string, error) {
		request.Options.PageToken = token
		page, err := c.control.ListActorTemplates(ctx, request)
		if err != nil {
			return nil, "", fmt.Errorf("list the actor templates of atespace %s: %w", c.options.Atespace, err)
		}
		templates := make([]Template, 0, len(page.GetActorTemplates()))
		for _, template := range page.GetActorTemplates() {
			templates = append(templates, templateOf(template))
		}
		return templates, page.GetNextPageToken(), nil
	})
}

// CheckTemplate verifies that the configured template is visible and returns the template count.
func (c *Client) CheckTemplate(ctx context.Context) (int, error) {
	templates, err := c.ListTemplates(ctx)
	if err != nil {
		return 0, err
	}
	names := make([]string, 0, len(templates))
	for _, template := range templates {
		if template.Name == c.options.Template {
			return len(templates), nil
		}
		names = append(names, template.Name)
	}
	return 0, fmt.Errorf("template %q is not registered in atespace %q (available: %v)", c.options.Template, c.options.Atespace, names)
}

// CopyOptions are what a copied template changes from the template it copies.
type CopyOptions struct {
	// Size is what the copy's actors boot with; both its CPU and memory are required.
	Size Size
	// Image, when set, is what the copy's containers run in place of the source's: an ate-env
	// template has one, the guest's root filesystem, so a copy runs another release's runner on
	// the same cluster settings. Empty keeps the source's image.
	Image string
	// ExternalVolumes are CSI volumes Substrate provisions for each of the copy's actors, on its
	// first resume, and deletes with it; every container mounts each of them. They need the
	// cluster's ExternalVolumes preview gate.
	ExternalVolumes []ExternalVolume
	// Fidelity is the most the copy's snapshots hold; zero keeps the source's, or is
	// FidelityVolumes when ExternalVolumes are set. At FidelityVolumes the source's durable_dir
	// volumes are dropped, so with no durable_dir a suspend uploads nothing to object storage.
	Fidelity Fidelity
}

// ExternalVolume is a CSI volume provisioned per actor from StorageClass, a cluster-scoped
// Kubernetes StorageClass whose driver Substrate calls, and mounted at MountPath.
type ExternalVolume struct {
	Name, MountPath, StorageClass string
	CapacityBytes                 int64
}

// Fidelity is the most an actor's snapshots hold, as Substrate's preferred_fidelity sets it.
type Fidelity int32

const (
	// FidelityVolumes snapshots only the template's durable_dir volumes.
	FidelityVolumes = Fidelity(ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES)
	// FidelityRootFS snapshots the root filesystem too.
	FidelityRootFS = Fidelity(ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS)
	// FidelityMemory snapshots memory too, so processes resume where they were.
	FidelityMemory = Fidelity(ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY)
)

// CopyTemplate creates template to as a copy of template from, running what it runs, changed as
// options say. The copy builds no golden snapshot, so its actors boot from its image; an actor
// asked for at once boots straight away. A name another template has is refused with
// ErrTemplateExists.
func (c *Client) CopyTemplate(ctx context.Context, from, to string, options CopyOptions) (Template, error) {
	failed := func(err error) (Template, error) {
		return Template{}, fmt.Errorf("copy actor template %s/%s to %s: %w", c.options.Atespace, from, to, err)
	}
	size := options.Size
	if size.CPUMillicores <= 0 || size.MemoryBytes <= 0 {
		return failed(fmt.Errorf("at %d millicores and %d bytes: an actor template's size needs both CPU and memory", size.CPUMillicores, size.MemoryBytes))
	}
	source, err := c.getTemplate(ctx, from)
	if err != nil {
		return failed(err)
	}
	copied := proto.Clone(source).(*ateapipb.ActorTemplate)
	copied.Metadata = &ateapipb.ResourceMetadata{Atespace: c.options.Atespace, Name: to}
	copied.Status = nil
	copied.Resources = &ateapipb.ResourceRequirements{Limits: &ateapipb.Resources{CpuMillicores: size.CPUMillicores, MemoryBytes: size.MemoryBytes}}
	if options.Image != "" {
		for _, container := range copied.Containers {
			container.Image = options.Image
		}
	}
	if err := configureSnapshots(copied, options); err != nil {
		return failed(err)
	}
	if err := addExternalVolumes(copied, options.ExternalVolumes); err != nil {
		return failed(err)
	}
	if len(options.ExternalVolumes) > 0 {
		ctx = withPreview(ctx)
	}
	created, err := c.control.CreateActorTemplate(ctx, &ateapipb.CreateActorTemplateRequest{ActorTemplate: copied})
	if status.Code(err) == codes.AlreadyExists {
		return failed(fmt.Errorf("%w: %v", ErrTemplateExists, err))
	}
	if err != nil {
		return failed(err)
	}
	return templateOf(created), nil
}

// configureSnapshots disables template's golden snapshot and sets the fidelity options ask for,
// dropping its durable_dir volumes at FidelityVolumes.
func configureSnapshots(template *ateapipb.ActorTemplate, options CopyOptions) error {
	if template.SnapshotConfig == nil {
		template.SnapshotConfig = &ateapipb.SnapshotConfig{}
	}
	template.SnapshotConfig.GoldenSnapshotConfig = &ateapipb.GoldenSnapshotConfig{Mode: ateapipb.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED}
	// Only a golden actor runs under a golden egress policy, and Substrate refuses one without it.
	template.GoldenEgressPolicy = nil
	fidelity := options.Fidelity
	if fidelity == 0 && len(options.ExternalVolumes) > 0 {
		fidelity = FidelityVolumes
	}
	if fidelity == 0 {
		return nil
	}
	template.SnapshotConfig.PreferredFidelity = ateapipb.SnapshotFidelity(fidelity)
	if fidelity == FidelityVolumes {
		return dropDurableDirs(template)
	}
	return nil
}

// dropDurableDirs removes template's durable_dir volumes, which a VOLUMES snapshot would upload.
// One a container mounts is refused: the container would lose what it keeps there.
func dropDurableDirs(template *ateapipb.ActorTemplate) error {
	durable := map[string]bool{}
	for _, volume := range template.GetVolumes() {
		if volume.GetDurableDir() != nil {
			durable[volume.GetName()] = true
		}
	}
	for _, container := range template.GetContainers() {
		for _, mount := range container.GetVolumeMounts() {
			if durable[mount.GetName()] {
				return fmt.Errorf("container %q mounts durable_dir volume %q at %s, which VOLUMES fidelity would upload to object storage on every suspend; unmount it or use another fidelity",
					container.GetName(), mount.GetName(), mount.GetMountPath())
			}
		}
	}
	template.Volumes = slices.DeleteFunc(template.Volumes, func(volume *ateapipb.Volume) bool { return durable[volume.GetName()] })
	return nil
}

// DeleteTemplate deletes the client's atespace's template name. An environment created from it
// can't be deleted through env afterwards, since env suspends an environment before deleting it
// and Substrate can't suspend an actor whose template is gone; delete a template no actor runs.
func (c *Client) DeleteTemplate(ctx context.Context, name string) error {
	ref := &ateapipb.ObjectRef{Atespace: c.options.Atespace, Name: name}
	if _, err := c.control.DeleteActorTemplate(ctx, &ateapipb.DeleteActorTemplateRequest{ActorTemplate: ref}); err != nil {
		return fmt.Errorf("delete actor template %s/%s: %w", c.options.Atespace, name, err)
	}
	return nil
}

func (c *Client) getTemplate(ctx context.Context, name string) (*ateapipb.ActorTemplate, error) {
	ref := &ateapipb.ObjectRef{Atespace: c.options.Atespace, Name: name}
	template, err := c.control.GetActorTemplate(ctx, &ateapipb.GetActorTemplateRequest{ActorTemplate: ref})
	if err != nil {
		return nil, fmt.Errorf("read actor template %s/%s: %w", c.options.Atespace, name, err)
	}
	return template, nil
}

func templateOf(template *ateapipb.ActorTemplate) Template {
	limits := template.GetResources().GetLimits()
	return Template{
		Name: template.GetMetadata().GetName(), UID: template.GetMetadata().GetUid(),
		Size: Size{CPUMillicores: limits.GetCpuMillicores(), MemoryBytes: limits.GetMemoryBytes()},
	}
}
