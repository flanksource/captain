// What a substrate backend's cluster holds for it, read for a host to show: the templates of its
// atespace, the environments in it, and the workers they run on.
package substraterun

import (
	"context"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/substrate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Cluster is what a substrate backend's cluster holds: its atespace's templates, the environments
// in the atespace, and the workers environments run on.
type Cluster struct {
	Atespace          string             `json:"atespace"`
	Templates         []ClusterTemplate  `json:"templates"`
	Environments      []substrate.Actor  `json:"environments"`
	Workers           []substrate.Worker `json:"workers"`
	WorkersRestricted bool               `json:"workersRestricted,omitempty"`
}

// ClusterTemplate is a template of the atespace, and the CPU and memory its environments boot
// with.
type ClusterTemplate struct {
	Name          string `json:"name"`
	CPUMillicores int64  `json:"cpuMillicores"`
	MemoryBytes   int64  `json:"memoryBytes"`
}

// InspectBackend reads what the cluster of the backend cfg selects holds for it.
func InspectBackend(ctx context.Context, cfg api.SandboxConfig) (Cluster, error) {
	options, err := ClientOptions(cfg)
	if err != nil {
		return Cluster{}, err
	}
	client, err := substrate.Dial(options)
	if err != nil {
		return Cluster{}, err
	}
	defer func() { _ = client.Close() }()
	templates, err := client.ListTemplates(ctx)
	if err != nil {
		return Cluster{}, err
	}
	environments, err := client.ListActors(ctx, options.Atespace)
	if err != nil {
		return Cluster{}, err
	}
	workers, err := client.ListWorkers(ctx)
	if err != nil && status.Code(err) != codes.PermissionDenied {
		return Cluster{}, err
	}
	cluster := Cluster{
		Atespace: options.Atespace, Environments: environments, Workers: workers, WorkersRestricted: err != nil,
	}
	for _, template := range templates {
		cluster.Templates = append(cluster.Templates, ClusterTemplate{
			Name: template.Name, CPUMillicores: template.Size.CPUMillicores, MemoryBytes: template.Size.MemoryBytes,
		})
	}
	return cluster, nil
}
