// Package substratetest serves Substrate's environment and control APIs in-process for tests:
// each environment is a temp directory, and its processes are real processes run in it, and actor
// templates are kept as Substrate validates them.
package substratetest

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"maps"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/substrate"
	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
	"github.com/flanksource/captain/pkg/substrate/internal/ateenvv1alpha"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Server is an in-process Substrate. ate-env-api is served in cleartext, as inside the cluster,
// and the control plane over TLS with a self-signed certificate, which a client without a CA file
// accepts.
type Server struct {
	Atespaces           []string
	RefuseListTemplates error
	RefuseListWorkers   error
	PolicyBearer        string
	// RefusePolicy, when set, is the error CreateActorEgressPolicy answers with.
	RefusePolicy error
	// RefuseDelete, when set, is the error DeleteEnvironment answers with, as Substrate does when
	// it can't upload an environment's snapshot.
	RefuseDelete error
	// StreamLimit, when positive, ends every StreamProcessOutput stream after that many output
	// messages, as Substrate's router ends a long stream, so a client has to reconnect.
	StreamLimit int
	// MessageLimit, when positive, fails a StreamProcessOutput stream with ResourceExhausted on an
	// output message larger than it, as ate-env-api does on one over gRPC's 4 MiB default: the
	// guest sends everything spooled past the offset as one message.
	MessageLimit int
	// ListPageSize, when positive, caps every ListActors and ListWorkers page, so a client has to
	// page.
	ListPageSize int
	// ImageFiles are the files, by absolute path, every environment created starts with, as its
	// image and the template's mounts give them.
	ImageFiles map[string]string
	// Placement is the actor every environment created is once it first resumes: running, unless it
	// names a state, on the worker, pool and node it names.
	Placement substrate.Actor

	envAddr, controlAddr string
	root                 string

	mu       sync.Mutex
	envs     map[string]*Environment
	policies map[string]*ateapipb.EgressPolicy
	deleted  []string
	workers  []*ateapipb.Worker
	// templates are the actor templates, by atespace/name.
	templates map[string]*ateapipb.ActorTemplate
	// accessPolicies are the atespaces' access policies, by atespace.
	accessPolicies map[string]*ateapipb.AccessPolicy
}

// Environment is one environment the server created.
type Environment struct {
	ID, Atespace, Template string
	// Dir is the directory the environment's files live in and its processes run in.
	Dir string
	// Created is when the environment was created, its actor's create time.
	Created time.Time
	// actor is its actor's state, suspended until its first resume puts it where Placement says,
	// unless Place says otherwise, and the worker it is on.
	actor substrate.Actor
	// uid and version are its actor's, which UpdateActor needs as its precondition.
	uid     string
	version int64
	// workerSelector are the labels of the pools its actor may resume on, as UpdateActor sets them.
	workerSelector map[string]string
	// resumed is whether its actor ever resumed.
	resumed bool
	// suspensions counts how often its actor was suspended.
	suspensions int

	mu        sync.Mutex
	processes map[string]*process
	next      int
}

// Start serves an in-process Substrate until t ends.
func Start(t testing.TB) *Server {
	t.Helper()
	s := &Server{root: t.TempDir(), envs: map[string]*Environment{}, policies: map[string]*ateapipb.EgressPolicy{}, templates: map[string]*ateapipb.ActorTemplate{}, accessPolicies: map[string]*ateapipb.AccessPolicy{}}
	s.Atespaces = []string{"ate-env"}

	envServer := grpc.NewServer()
	ateenvv1alpha.RegisterEnvironmentServiceServer(envServer, environments{s: s})
	ateenvv1alpha.RegisterProcessServiceServer(envServer, processes{s: s})
	ateenvv1alpha.RegisterFileSystemServiceServer(envServer, files{s: s})
	s.envAddr = serve(t, envServer)

	controlServer := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{selfSigned(t)}, MinVersion: tls.VersionTLS12})))
	ateapipb.RegisterControlServer(controlServer, control{s: s})
	s.controlAddr = serve(t, controlServer)

	t.Cleanup(s.killAll)
	return s
}

// Options reach this server.
func (s *Server) Options() substrate.Options {
	return substrate.Options{EnvAPI: s.envAddr, Control: s.controlAddr}
}

// Environment returns the live environment id in atespace.
func (s *Server) Environment(atespace, id string) (*Environment, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	env, ok := s.envs[atespace+"/"+id]
	return env, ok
}

// Backdate makes the live environment id in atespace look created at created, as one a caller
// left behind long ago.
func (s *Server) Backdate(atespace, id string, created time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if env, ok := s.envs[atespace+"/"+id]; ok {
		env.Created = created
	}
}

// Place sets the state of the live environment id's actor in atespace, and the worker, pool and
// node it is on, which empty ones clear, as Substrate's scheduler does.
func (s *Server) Place(atespace, id string, actor substrate.Actor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if env, ok := s.envs[atespace+"/"+id]; ok {
		env.actor = actor
	}
}

// Suspensions is how often the actor of the live environment id in atespace was suspended.
func (s *Server) Suspensions(atespace, id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if env, ok := s.envs[atespace+"/"+id]; ok {
		return env.suspensions
	}
	return 0
}

// Policy returns the egress policy set for the actor id in atespace.
func (s *Server) Policy(atespace, id string) (*ateapipb.EgressPolicy, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	policy, ok := s.policies[atespace+"/"+id]
	return policy, ok
}

// AddWorker adds worker to the workers the control plane lists.
func (s *Server) AddWorker(worker substrate.Worker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	resources := func(r substrate.Resources) *ateapipb.WorkerResources {
		return &ateapipb.WorkerResources{CpuMillicores: r.CPUMillicores, MemoryBytes: r.MemoryBytes, Actors: r.Actors}
	}
	s.workers = append(s.workers, &ateapipb.Worker{
		Metadata: &ateapipb.ResourceMetadata{Name: worker.Name}, WorkerPool: worker.Pool, NodeName: worker.Node,
		Status: &ateapipb.WorkerStatus{
			State:    ateapipb.WorkerState(ateapipb.WorkerState_value["WORKER_STATE_"+strings.ToUpper(worker.State)]),
			Capacity: resources(worker.Capacity), Allocated: resources(worker.Allocated),
		},
	})
}

// AddTemplate adds an actor template of size to atespace, as ate-env manifest template registers
// one: a guest container on its image volume, a trust bundle, and golden snapshots built under a
// golden egress policy.
func (s *Server) AddTemplate(atespace, name string, size substrate.Size) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.templates[atespace+"/"+name] = &ateapipb.ActorTemplate{
		Metadata:       &ateapipb.ResourceMetadata{Atespace: atespace, Name: name, Uid: uuid.NewString(), CreateTime: timestamppb.Now()},
		WorkerSelector: &ateapipb.Selector{MatchLabels: map[string]string{"workload": "ate-env"}},
		Containers: []*ateapipb.Container{{
			Name: "guest", Image: "localhost:5001/gavel-runner@sha256:0f40", Command: []string{"/ate/ko-app/ate-env-guest"},
			VolumeMounts: []*ateapipb.VolumeMount{{Name: "guest", MountPath: "/ate"}, {Name: "system-info", MountPath: "/run/ate/egress-trust-bundle"}},
		}},
		Volumes: []*ateapipb.Volume{
			{Name: "guest", Image: &ateapipb.ImageVolumeSource{Reference: "localhost:5001/ate-env-guest@sha256:c1d3"}},
			{Name: "system-info", SystemInfo: &ateapipb.SystemInfoVolumeSource{}},
		},
		SnapshotConfig: &ateapipb.SnapshotConfig{
			PreferredFidelity:    ateapipb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			GoldenSnapshotConfig: &ateapipb.GoldenSnapshotConfig{Mode: ateapipb.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_ENABLED},
		},
		Resources:          &ateapipb.ResourceRequirements{Limits: &ateapipb.Resources{CpuMillicores: size.CPUMillicores, MemoryBytes: size.MemoryBytes}},
		GoldenEgressPolicy: &ateapipb.EgressPolicyTemplate{},
	}
}

// SetTemplate keeps template as it is, under its metadata's atespace and name, as a template an
// operator registered with volumes AddTemplate doesn't give.
func (s *Server) SetTemplate(template *ateapipb.ActorTemplate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.templates[template.GetMetadata().GetAtespace()+"/"+template.GetMetadata().GetName()] = proto.Clone(template).(*ateapipb.ActorTemplate)
}

// Template returns the actor template name in atespace.
func (s *Server) Template(atespace, name string) (*ateapipb.ActorTemplate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	template, ok := s.templates[atespace+"/"+name]
	if !ok {
		return nil, false
	}
	return proto.Clone(template).(*ateapipb.ActorTemplate), true
}

// Deleted lists the environments deleted so far, as atespace/id.
func (s *Server) Deleted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.deleted...)
}

func serve(t testing.TB, server *grpc.Server) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the in-process substrate: %v", err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

func (s *Server) killAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, env := range s.envs {
		env.killAll()
	}
}

// guest is the environment ctx's call is routed to, by the metadata ate-env-api routes by.
func (s *Server) guest(ctx context.Context) (*Environment, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	ids, atespaces := md.Get("x-env-id"), md.Get("x-env-atespace")
	if len(ids) != 1 || len(atespaces) != 1 {
		return nil, status.Error(codes.InvalidArgument, "the call names no environment: x-env-id and x-env-atespace are required")
	}
	env, ok := s.Environment(atespaces[0], ids[0])
	if !ok {
		return nil, status.Errorf(codes.NotFound, "environment %s/%s not found", atespaces[0], ids[0])
	}
	return env, nil
}

type environments struct {
	ateenvv1alpha.UnimplementedEnvironmentServiceServer
	s *Server
}

func (e environments) DeleteEnvironment(_ context.Context, req *ateenvv1alpha.DeleteEnvironmentRequest) (*ateenvv1alpha.DeleteEnvironmentResponse, error) {
	s := e.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.RefuseDelete != nil {
		return nil, s.RefuseDelete
	}
	key := req.GetAtespace() + "/" + req.GetId()
	env, ok := s.envs[key]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "environment %s not found", key)
	}
	env.killAll()
	delete(s.envs, key)
	delete(s.policies, key)
	s.deleted = append(s.deleted, key)
	return &ateenvv1alpha.DeleteEnvironmentResponse{}, nil
}

// GetEnvironment returns a live environment.
func (e environments) GetEnvironment(_ context.Context, req *ateenvv1alpha.GetEnvironmentRequest) (*ateenvv1alpha.GetEnvironmentResponse, error) {
	s := e.s
	s.mu.Lock()
	defer s.mu.Unlock()
	key := req.GetAtespace() + "/" + req.GetId()
	env, ok := s.envs[key]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "environment %s not found", key)
	}
	return &ateenvv1alpha.GetEnvironmentResponse{Environment: &ateenvv1alpha.Environment{
		Id: env.ID, Atespace: env.Atespace, Template: &ateenvv1alpha.Template{Name: env.Template, Atespace: env.Atespace},
	}}, nil
}

type control struct {
	ateapipb.UnimplementedControlServer
	s *Server
}

// CreateActor creates an environment whose actor is suspended until it is resumed, as Substrate
// creates one, from the image files every environment starts with. An actor of a template with
// external volumes is refused unless the call opts in to preview features.
func (c control) CreateActor(ctx context.Context, req *ateapipb.CreateActorRequest) (*ateapipb.Actor, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, template := req.GetActor().GetMetadata(), req.GetActor().GetActorTemplate()
	key := meta.GetAtespace() + "/" + meta.GetName()
	if _, ok := s.envs[key]; ok {
		return nil, status.Errorf(codes.AlreadyExists, "Actor %s already exists", meta.GetName())
	}
	if registered, ok := s.templates[template.GetAtespace()+"/"+template.GetName()]; ok && hasExternalVolumes(registered) && !previewAllowed(ctx) {
		return nil, status.Error(codes.InvalidArgument, "ActorTemplates with external volumes require the client to opt in to preview features")
	}
	dir := filepath.Join(s.root, meta.GetAtespace(), meta.GetName())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	env := &Environment{
		ID: meta.GetName(), Atespace: meta.GetAtespace(), Template: template.GetName(),
		Dir: dir, Created: time.Now(), actor: substrate.Actor{State: "suspended"}, uid: uuid.NewString(), version: 1,
		processes: map[string]*process{},
	}
	for name, content := range s.ImageFiles {
		path := env.path(name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
	}
	s.envs[key] = env
	return env.actorMessage(), nil
}

// UpdateActor sets an actor's worker selector, refusing an update whose UID or version isn't the
// stored actor's, as Substrate does.
func (c control) UpdateActor(_ context.Context, req *ateapipb.UpdateActorRequest) (*ateapipb.Actor, error) {
	meta := req.GetActor().GetMetadata()
	return moveActor(c, &ateapipb.ObjectRef{Atespace: meta.GetAtespace(), Name: meta.GetName()}, func(env *Environment) error {
		if meta.GetUid() != env.uid || meta.GetVersion() != env.version {
			return status.Error(codes.Aborted, "concurrent update conflict, please retry")
		}
		env.workerSelector = maps.Clone(req.GetActor().GetWorkerSelector().GetMatchLabels())
		env.version++
		return nil
	}, func(actor *ateapipb.Actor) *ateapipb.Actor { return actor })
}

// previewAllowed reports whether ctx's call opts in to Substrate's preview features.
func previewAllowed(ctx context.Context) bool {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get("ate-preview-allowed")
	return len(values) > 0 && values[0] == "true"
}

func hasExternalVolumes(template *ateapipb.ActorTemplate) bool {
	return slices.ContainsFunc(template.GetVolumes(), func(volume *ateapipb.Volume) bool { return volume.GetExternal() != nil })
}

func (c control) CreateActorEgressPolicy(_ context.Context, req *ateapipb.CreateActorEgressPolicyRequest) (*ateapipb.EgressPolicy, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.RefusePolicy != nil {
		return nil, s.RefusePolicy
	}
	actor := req.GetActor()
	s.policies[actor.GetAtespace()+"/"+actor.GetName()] = proto.Clone(req.GetEgressPolicy()).(*ateapipb.EgressPolicy)
	return req.GetEgressPolicy(), nil
}

// ListActors lists the actors of the atespace's environments, or of every environment when the
// request names no atespace, in atespace and name order, a page at a time. Every actor is running.
func (c control) ListActors(_ context.Context, req *ateapipb.ListActorsRequest) (*ateapipb.ListActorsResponse, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	var envs []*Environment
	for _, env := range s.envs {
		if req.GetAtespace() == "" || env.Atespace == req.GetAtespace() {
			envs = append(envs, env)
		}
	}
	slices.SortFunc(envs, func(a, b *Environment) int {
		return cmp.Or(strings.Compare(a.Atespace, b.Atespace), strings.Compare(a.ID, b.ID))
	})
	start, end, next, err := s.page(req.GetOptions(), len(envs))
	if err != nil {
		return nil, err
	}
	response := &ateapipb.ListActorsResponse{NextPageToken: next}
	for _, env := range envs[start:end] {
		response.Actors = append(response.Actors, env.actorMessage())
	}
	return response, nil
}

// GetActor returns the actor of a live environment.
func (c control) GetActor(_ context.Context, req *ateapipb.GetActorRequest) (*ateapipb.Actor, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := req.GetActor()
	env, ok := s.envs[ref.GetAtespace()+"/"+ref.GetName()]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "actor %s/%s not found", ref.GetAtespace(), ref.GetName())
	}
	return env.actorMessage(), nil
}

// SuspendActor suspends a live environment's actor, taking it off its worker, and counts the
// suspension; its processes and files stay as they are. A suspended actor is left as it is.
func (c control) SuspendActor(_ context.Context, req *ateapipb.SuspendActorRequest) (*ateapipb.SuspendActorResponse, error) {
	return moveActor(c, req.GetActor(), func(env *Environment) error {
		switch env.actor.State {
		case "", "running", "suspended":
		default:
			return status.Errorf(codes.FailedPrecondition, "actor %s is %s", env.ID, env.actor.State)
		}
		if env.actor.State != "suspended" {
			env.suspensions++
		}
		env.actor = substrate.Actor{State: "suspended"}
		return nil
	}, func(actor *ateapipb.Actor) *ateapipb.SuspendActorResponse {
		return &ateapipb.SuspendActorResponse{Actor: actor}
	})
}

// ResumeActor resumes a suspended environment's actor: the first time where Placement says, and
// after that on no worker in particular.
func (c control) ResumeActor(_ context.Context, req *ateapipb.ResumeActorRequest) (*ateapipb.ResumeActorResponse, error) {
	return moveActor(c, req.GetActor(), func(env *Environment) error {
		if env.actor.State != "suspended" {
			return status.Errorf(codes.FailedPrecondition, "actor %s is not suspended", env.ID)
		}
		env.actor = substrate.Actor{State: "running"}
		if !env.resumed {
			env.actor = c.s.Placement
		}
		env.resumed = true
		return nil
	}, func(actor *ateapipb.Actor) *ateapipb.ResumeActorResponse {
		return &ateapipb.ResumeActorResponse{Actor: actor, Resumed: true}
	})
}

// RevertActor returns a crashed or running environment's actor to suspended.
func (c control) RevertActor(_ context.Context, req *ateapipb.RevertActorRequest) (*ateapipb.RevertActorResponse, error) {
	return moveActor(c, req.GetActor(), func(env *Environment) error {
		if env.actor.State == "suspended" {
			return status.Errorf(codes.FailedPrecondition, "actor %s is already at its durable snapshot", env.ID)
		}
		env.actor = substrate.Actor{State: "suspended"}
		return nil
	}, func(*ateapipb.Actor) *ateapipb.RevertActorResponse { return &ateapipb.RevertActorResponse{} })
}

// moveActor applies move to the live environment ref names, answering with respond's message.
func moveActor[T any](c control, ref *ateapipb.ObjectRef, move func(*Environment) error, respond func(*ateapipb.Actor) T) (T, error) {
	var zero T
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	env, ok := s.envs[ref.GetAtespace()+"/"+ref.GetName()]
	if !ok {
		return zero, status.Errorf(codes.NotFound, "actor %s/%s not found", ref.GetAtespace(), ref.GetName())
	}
	if err := move(env); err != nil {
		return zero, err
	}
	return respond(env.actorMessage()), nil
}

// actorMessage is the environment's actor as Substrate returns it.
func (env *Environment) actorMessage() *ateapipb.Actor {
	state := ateapipb.ActorState_ACTOR_STATE_RUNNING
	if env.actor.State != "" {
		state = ateapipb.ActorState(ateapipb.ActorState_value["ACTOR_STATE_"+strings.ToUpper(env.actor.State)])
	}
	actorStatus := &ateapipb.ActorStatus{State: state, AssignedNode: env.actor.AssignedNode, LastAssignedGeneration: int32(env.actor.Generation)}
	if env.actor.Worker != "" {
		actorStatus.WorkerAssignment = &ateapipb.WorkerAssignment{
			Worker: &ateapipb.ObjectRef{Name: env.actor.Worker}, WorkerPool: env.actor.Pool, NodeName: env.actor.Node,
			WorkerPod: env.actor.WorkerPod, WorkerNamespace: env.actor.WorkerNamespace,
		}
		if env.actor.SandboxRuntime != "" {
			actorStatus.WorkerAssignment.SandboxRuntime = &ateapipb.ActorSandboxRuntime{SandboxClass: env.actor.SandboxRuntime}
		}
	}
	if env.actor.Crash != "" {
		actorStatus.Crash = &ateapipb.ActorCrash{Message: env.actor.Crash}
	}
	for _, snapshot := range env.actor.Snapshots {
		message := &ateapipb.Snapshot{Generation: int32(snapshot.Generation), Locality: snapshot.Locality}
		if snapshot.Durable {
			message.DurableSnapshot = &ateapipb.SnapshotStorage{State: ateapipb.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED}
		}
		actorStatus.Snapshots = append(actorStatus.Snapshots, message)
	}
	actor := &ateapipb.Actor{
		Metadata:      &ateapipb.ResourceMetadata{Atespace: env.Atespace, Name: env.ID, Uid: env.uid, Version: env.version, CreateTime: timestamppb.New(env.Created)},
		ActorTemplate: &ateapipb.ObjectRef{Atespace: env.Atespace, Name: env.Template},
		Status:        actorStatus,
	}
	if len(env.workerSelector) > 0 {
		actor.WorkerSelector = &ateapipb.Selector{MatchLabels: maps.Clone(env.workerSelector)}
	}
	if env.actor.SourceTag != "" {
		actor.SourceTag = &ateapipb.ObjectRef{Atespace: env.Atespace, Name: env.actor.SourceTag}
	}
	return actor
}

// ListWorkers lists the workers added with AddWorker, in the order they were added, a page at a
// time.
func (c control) ListWorkers(_ context.Context, req *ateapipb.ListWorkersRequest) (*ateapipb.ListWorkersResponse, error) {
	s := c.s
	if s.RefuseListWorkers != nil {
		return nil, s.RefuseListWorkers
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	start, end, next, err := s.page(req.GetOptions(), len(s.workers))
	if err != nil {
		return nil, err
	}
	response := &ateapipb.ListWorkersResponse{NextPageToken: next}
	for _, worker := range s.workers[start:end] {
		response.Workers = append(response.Workers, proto.Clone(worker).(*ateapipb.Worker))
	}
	return response, nil
}

// GetActorTemplate returns the named actor template.
func (c control) GetActorTemplate(_ context.Context, req *ateapipb.GetActorTemplateRequest) (*ateapipb.ActorTemplate, error) {
	ref := req.GetActorTemplate()
	template, ok := c.s.Template(ref.GetAtespace(), ref.GetName())
	if !ok {
		return nil, status.Errorf(codes.NotFound, "actor template %s/%s not found", ref.GetAtespace(), ref.GetName())
	}
	return template, nil
}

// CreateActorTemplate keeps the template with a new UID, refusing what Substrate refuses: a taken
// name, a size without CPU or memory, a golden egress policy without golden snapshots, a mount of
// a volume the template doesn't have, and external volumes from a call that doesn't opt in to
// preview features.
func (c control) CreateActorTemplate(ctx context.Context, req *ateapipb.CreateActorTemplateRequest) (*ateapipb.ActorTemplate, error) {
	if err := validVolumes(ctx, req.GetActorTemplate()); err != nil {
		return nil, err
	}
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	template := proto.Clone(req.GetActorTemplate()).(*ateapipb.ActorTemplate)
	key := template.GetMetadata().GetAtespace() + "/" + template.GetMetadata().GetName()
	if _, ok := s.templates[key]; ok {
		return nil, status.Errorf(codes.AlreadyExists, "actor template %s already exists", key)
	}
	if limits := template.GetResources().GetLimits(); limits.GetCpuMillicores() <= 0 || limits.GetMemoryBytes() <= 0 {
		return nil, status.Errorf(codes.InvalidArgument, "actor template %s: resources.limits needs both cpu_millicores and memory_bytes", key)
	}
	if template.GetGoldenEgressPolicy() != nil && template.GetSnapshotConfig().GetGoldenSnapshotConfig().GetMode() == ateapipb.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED {
		return nil, status.Errorf(codes.InvalidArgument, "actor template %s: golden_egress_policy may not be set when golden snapshots are disabled", key)
	}
	template.Metadata.Uid = uuid.NewString()
	template.Metadata.CreateTime = timestamppb.Now()
	s.templates[key] = template
	return proto.Clone(template).(*ateapipb.ActorTemplate), nil
}

func validVolumes(ctx context.Context, template *ateapipb.ActorTemplate) error {
	if hasExternalVolumes(template) && !previewAllowed(ctx) {
		return status.Error(codes.InvalidArgument, "actor_template.volumes: external volumes require the ExternalVolumes preview gate and the client to opt in to preview features")
	}
	volumes := map[string]bool{}
	for _, volume := range template.GetVolumes() {
		volumes[volume.GetName()] = true
	}
	for _, container := range template.GetContainers() {
		for _, mount := range container.GetVolumeMounts() {
			if !volumes[mount.GetName()] {
				return status.Errorf(codes.InvalidArgument, "container %q mounts volume %q, which the template doesn't have", container.GetName(), mount.GetName())
			}
		}
	}
	return nil
}

// ListActorTemplates lists the atespace's actor templates in name order, a page at a time.
func (c control) ListActorTemplates(_ context.Context, req *ateapipb.ListActorTemplatesRequest) (*ateapipb.ListActorTemplatesResponse, error) {
	s := c.s
	if s.RefuseListTemplates != nil {
		return nil, s.RefuseListTemplates
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var templates []*ateapipb.ActorTemplate
	for _, template := range s.templates {
		if template.GetMetadata().GetAtespace() == req.GetAtespace() {
			templates = append(templates, template)
		}
	}
	slices.SortFunc(templates, func(a, b *ateapipb.ActorTemplate) int {
		return strings.Compare(a.GetMetadata().GetName(), b.GetMetadata().GetName())
	})
	start, end, next, err := s.page(req.GetOptions(), len(templates))
	if err != nil {
		return nil, err
	}
	response := &ateapipb.ListActorTemplatesResponse{NextPageToken: next}
	for _, template := range templates[start:end] {
		response.ActorTemplates = append(response.ActorTemplates, proto.Clone(template).(*ateapipb.ActorTemplate))
	}
	return response, nil
}

// DeleteActorTemplate deletes the named actor template.
func (c control) DeleteActorTemplate(_ context.Context, req *ateapipb.DeleteActorTemplateRequest) (*ateapipb.ActorTemplate, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := req.GetActorTemplate()
	key := ref.GetAtespace() + "/" + ref.GetName()
	template, ok := s.templates[key]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "actor template %s not found", key)
	}
	delete(s.templates, key)
	return template, nil
}

// page is the range of a list of n items that options' page covers, and the token of the page
// after it: a page token is the index of the page's first item.
// AccessPolicy returns a copy of the atespace's access policy.
func (s *Server) AccessPolicy(atespace string) (*ateapipb.AccessPolicy, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	policy, ok := s.accessPolicies[atespace]
	if !ok {
		return nil, false
	}
	return proto.Clone(policy).(*ateapipb.AccessPolicy), true
}

// SetAccessPolicy gives the atespace an access policy of bindings, as an operator created it.
func (s *Server) SetAccessPolicy(atespace string, bindings []*ateapipb.Binding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accessPolicies[atespace] = &ateapipb.AccessPolicy{
		Metadata: &ateapipb.ResourceMetadata{Name: "default", Uid: uuid.NewString(), Version: 1, CreateTime: timestamppb.Now()},
		Bindings: bindings,
	}
}

func (c control) GetAtespace(_ context.Context, req *ateapipb.GetAtespaceRequest) (*ateapipb.Atespace, error) {
	name := req.GetAtespace().GetName()
	if !slices.Contains(c.s.Atespaces, name) {
		return nil, status.Error(codes.NotFound, "atespace does not exist")
	}
	return &ateapipb.Atespace{Metadata: &ateapipb.ResourceMetadata{Name: name}}, nil
}

func (c control) ListAtespaces(_ context.Context, req *ateapipb.ListAtespacesRequest) (*ateapipb.ListAtespacesResponse, error) {
	start, end, next, err := c.s.page(req.GetOptions(), len(c.s.Atespaces))
	if err != nil {
		return nil, err
	}
	page := &ateapipb.ListAtespacesResponse{NextPageToken: next}
	for _, name := range c.s.Atespaces[start:end] {
		page.Atespaces = append(page.Atespaces, &ateapipb.Atespace{Metadata: &ateapipb.ResourceMetadata{Name: name}})
	}
	return page, nil
}

// SetRoleMembers uses the empty scope for the global policy.
func (s *Server) SetRoleMembers(scope string, roles map[string][]string) {
	var bindings []*ateapipb.Binding
	for role, members := range roles {
		bindings = append(bindings, &ateapipb.Binding{Role: role, Members: members})
	}
	s.SetAccessPolicy(scope, bindings)
}

func (c control) GetGlobalAccessPolicy(ctx context.Context, req *ateapipb.GetGlobalAccessPolicyRequest) (*ateapipb.AccessPolicy, error) {
	return c.GetAtespaceAccessPolicy(ctx, &ateapipb.GetAtespaceAccessPolicyRequest{Name: req.GetName()})
}

// GetAtespaceAccessPolicy returns the atespace's policy, which is always named default.
func (c control) GetAtespaceAccessPolicy(ctx context.Context, req *ateapipb.GetAtespaceAccessPolicyRequest) (*ateapipb.AccessPolicy, error) {
	if required := c.s.PolicyBearer; required != "" && !slices.Contains(metadata.ValueFromIncomingContext(ctx, "authorization"), "Bearer "+required) {
		return nil, status.Error(codes.PermissionDenied, "cannot read policy")
	}
	if req.GetName() != "default" {
		return nil, status.Errorf(codes.InvalidArgument, "access policy name must be default, not %q", req.GetName())
	}
	atespace := req.GetAtespace().GetName()
	policy, ok := c.s.AccessPolicy(atespace)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "access policy of atespace %s not found", atespace)
	}
	return policy, nil
}

// CreateAtespaceAccessPolicy keeps the atespace's first policy, at version 1.
func (c control) CreateAtespaceAccessPolicy(_ context.Context, req *ateapipb.CreateAtespaceAccessPolicyRequest) (*ateapipb.AccessPolicy, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	atespace := req.GetAtespace().GetName()
	if _, ok := s.accessPolicies[atespace]; ok {
		return nil, status.Errorf(codes.AlreadyExists, "access policy of atespace %s already exists", atespace)
	}
	policy := proto.Clone(req.GetAccessPolicy()).(*ateapipb.AccessPolicy)
	if policy.GetMetadata().GetName() != "default" {
		return nil, status.Errorf(codes.InvalidArgument, "access policy name must be default, not %q", policy.GetMetadata().GetName())
	}
	policy.Metadata.Uid, policy.Metadata.Version, policy.Metadata.CreateTime = uuid.NewString(), 1, timestamppb.Now()
	s.accessPolicies[atespace] = policy
	return proto.Clone(policy).(*ateapipb.AccessPolicy), nil
}

// UpdateAtespaceAccessPolicy replaces the atespace's policy, refusing an update whose UID and
// version aren't the policy's current ones, as Substrate's preconditions do.
func (c control) UpdateAtespaceAccessPolicy(_ context.Context, req *ateapipb.UpdateAtespaceAccessPolicyRequest) (*ateapipb.AccessPolicy, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	atespace := req.GetAtespace().GetName()
	current, ok := s.accessPolicies[atespace]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "access policy of atespace %s not found", atespace)
	}
	policy := proto.Clone(req.GetAccessPolicy()).(*ateapipb.AccessPolicy)
	if policy.GetMetadata().GetUid() != current.GetMetadata().GetUid() || policy.GetMetadata().GetVersion() != current.GetMetadata().GetVersion() {
		return nil, status.Errorf(codes.Aborted, "access policy of atespace %s changed since it was read", atespace)
	}
	policy.Metadata.Version++
	policy.Metadata.CreateTime, policy.Metadata.UpdateTime = current.GetMetadata().GetCreateTime(), timestamppb.Now()
	s.accessPolicies[atespace] = policy
	return proto.Clone(policy).(*ateapipb.AccessPolicy), nil
}

func (s *Server) page(options *ateapipb.ListOptions, n int) (start, end int, next string, err error) {
	if token := options.GetPageToken(); token != "" {
		if start, err = strconv.Atoi(token); err != nil || start < 0 || start > n {
			return 0, 0, "", status.Errorf(codes.InvalidArgument, "page token %q", token)
		}
	}
	end = n
	if size := int(options.GetPageSize()); size > 0 && start+size < end {
		end = start + size
	}
	if s.ListPageSize > 0 && start+s.ListPageSize < end {
		end = start + s.ListPageSize
	}
	if end < n {
		next = strconv.Itoa(end)
	}
	return start, end, next, nil
}

// process is one process started in an environment, with its output spooled.
type process struct {
	id      string
	command []string
	cmd     *exec.Cmd
	// stdin is the process's stdin, nil unless it was started with stdin.
	stdin io.WriteCloser

	mu       sync.Mutex
	stdout   []byte
	stderr   []byte
	exited   bool
	exitCode int
	started  time.Time
	finished time.Time
}

type spool struct {
	p      *process
	stderr bool
}

func (w spool) Write(b []byte) (int, error) {
	w.p.mu.Lock()
	defer w.p.mu.Unlock()
	if w.stderr {
		w.p.stderr = append(w.p.stderr, b...)
	} else {
		w.p.stdout = append(w.p.stdout, b...)
	}
	return len(b), nil
}

func (p *process) resource() *ateenvv1alpha.Process {
	p.mu.Lock()
	defer p.mu.Unlock()
	resource := &ateenvv1alpha.Process{ProcessId: p.id, Command: p.command, State: ateenvv1alpha.ProcessState_PROCESS_STATE_RUNNING, StartedAt: timestamppb.New(p.started)}
	if p.cmd.Process != nil {
		resource.Pid = int32(p.cmd.Process.Pid) //nolint:gosec // a PID fits
	}
	if p.exited {
		resource.State = ateenvv1alpha.ProcessState_PROCESS_STATE_EXITED
		resource.ExitCode = int32(p.exitCode) //nolint:gosec // an exit status fits
		resource.FinishedAt = timestamppb.New(p.finished)
	}
	return resource
}

func (p *process) kill(signal syscall.Signal) {
	if p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, signal)
	}
}

func (env *Environment) killAll() {
	env.mu.Lock()
	defer env.mu.Unlock()
	for _, p := range env.processes {
		p.kill(syscall.SIGKILL)
	}
}

func (env *Environment) process(id string) (*process, error) {
	env.mu.Lock()
	defer env.mu.Unlock()
	p, ok := env.processes[id]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "process %s not found", id)
	}
	return p, nil
}

// path is where the guest path name lives: under the environment's directory, relative to it
// when it isn't absolute. The environment's processes run here with the directory as their home,
// so a path one of them names, such as one under its home, is already under it.
func (env *Environment) path(name string) string {
	clean := filepath.Clean("/" + name)
	if strings.HasPrefix(clean, env.Dir+string(filepath.Separator)) {
		return clean
	}
	return filepath.Join(env.Dir, clean)
}

type processes struct {
	ateenvv1alpha.UnimplementedProcessServiceServer
	s *Server
}

func (ps processes) StartProcess(ctx context.Context, req *ateenvv1alpha.StartProcessRequest) (*ateenvv1alpha.Process, error) {
	env, err := ps.s.guest(ctx)
	if err != nil {
		return nil, err
	}
	if len(req.GetCommand()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "the process has no command")
	}
	env.mu.Lock()
	env.next++
	id := "process-" + strconv.Itoa(env.next)
	env.mu.Unlock()

	cmd := exec.Command(req.GetCommand()[0], req.GetCommand()[1:]...) //nolint:gosec // the test's own command
	cmd.Dir = env.path(req.GetCwd())
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + env.Dir}
	for key, value := range req.GetEnv() {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p := &process{id: id, command: req.GetCommand(), cmd: cmd, started: time.Now()}
	cmd.Stdout, cmd.Stderr = spool{p: p}, spool{p: p, stderr: true}
	if req.GetStdin() {
		if p.stdin, err = cmd.StdinPipe(); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "start %v: %v", req.GetCommand(), err)
	}
	env.mu.Lock()
	env.processes[id] = p
	env.mu.Unlock()
	if timeout := req.GetTimeout().AsDuration(); timeout > 0 {
		time.AfterFunc(timeout, func() { p.kill(syscall.SIGKILL) })
	}
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.exited, p.finished = true, time.Now()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit) && exit.Sys().(syscall.WaitStatus).Signaled():
			p.exitCode = 128 + int(exit.Sys().(syscall.WaitStatus).Signal())
		case errors.As(err, &exit):
			p.exitCode = exit.ExitCode()
		case err != nil:
			p.exitCode = -1
		}
	}()
	return p.resource(), nil
}

func (ps processes) GetProcess(ctx context.Context, req *ateenvv1alpha.GetProcessRequest) (*ateenvv1alpha.Process, error) {
	env, err := ps.s.guest(ctx)
	if err != nil {
		return nil, err
	}
	p, err := env.process(req.GetProcessId())
	if err != nil {
		return nil, err
	}
	return p.resource(), nil
}

func (ps processes) StreamProcessOutput(req *ateenvv1alpha.StreamProcessOutputRequest, stream grpc.ServerStreamingServer[ateenvv1alpha.ProcessOutput]) error {
	env, err := ps.s.guest(stream.Context())
	if err != nil {
		return err
	}
	p, err := env.process(req.GetProcessId())
	if err != nil {
		return err
	}
	stdout, stderr := req.GetStdoutOffset(), req.GetStderrOffset()
	sent := 0
	for {
		p.mu.Lock()
		out, errOut, exited := tail(p.stdout, stdout), tail(p.stderr, stderr), p.exited
		p.mu.Unlock()
		for _, message := range []*ateenvv1alpha.ProcessOutput{
			{Output: &ateenvv1alpha.ProcessOutput_Stdout{Stdout: out}},
			{Output: &ateenvv1alpha.ProcessOutput_Stderr{Stderr: errOut}},
		} {
			if len(message.GetStdout())+len(message.GetStderr()) == 0 {
				continue
			}
			if ps.s.StreamLimit > 0 && sent >= ps.s.StreamLimit {
				return nil
			}
			if size := proto.Size(message); ps.s.MessageLimit > 0 && size > ps.s.MessageLimit {
				return status.Errorf(codes.ResourceExhausted, "grpc: received message larger than max (%d vs. %d)", size, ps.s.MessageLimit)
			}
			if err := stream.Send(message); err != nil {
				return err
			}
			sent++
		}
		stdout += int64(len(out))
		stderr += int64(len(errOut))
		if exited && len(out) == 0 && len(errOut) == 0 {
			return stream.Send(&ateenvv1alpha.ProcessOutput{Output: &ateenvv1alpha.ProcessOutput_Exit{Exit: p.resource()}})
		}
		if !req.GetFollow() && len(out) == 0 && len(errOut) == 0 {
			return nil
		}
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func tail(spooled []byte, offset int64) []byte {
	if offset >= int64(len(spooled)) {
		return nil
	}
	return append([]byte(nil), spooled[offset:]...)
}

func (ps processes) WriteProcessInput(stream grpc.ClientStreamingServer[ateenvv1alpha.WriteProcessInputRequest, ateenvv1alpha.WriteProcessInputResponse]) error {
	env, err := ps.s.guest(stream.Context())
	if err != nil {
		return err
	}
	var p *process
	var written int64
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			return stream.SendAndClose(&ateenvv1alpha.WriteProcessInputResponse{BytesWritten: written})
		}
		if err != nil {
			return err
		}
		if p == nil {
			if p, err = env.process(req.GetProcessId()); err != nil {
				return err
			}
			if p.stdin == nil {
				return status.Errorf(codes.FailedPrecondition, "process %s was started without stdin", p.id)
			}
		}
		n, err := p.stdin.Write(req.GetData())
		written += int64(n)
		if err != nil {
			return status.Errorf(codes.FailedPrecondition, "process %s: %v", p.id, err)
		}
		if req.GetClose() {
			if err := p.stdin.Close(); err != nil {
				return status.Errorf(codes.FailedPrecondition, "process %s: %v", p.id, err)
			}
		}
	}
}

func (ps processes) SignalProcess(ctx context.Context, req *ateenvv1alpha.SignalProcessRequest) (*ateenvv1alpha.Process, error) {
	env, err := ps.s.guest(ctx)
	if err != nil {
		return nil, err
	}
	p, err := env.process(req.GetProcessId())
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	exited := p.exited
	p.mu.Unlock()
	if exited {
		return nil, status.Errorf(codes.FailedPrecondition, "process %s has exited", p.id)
	}
	p.kill(syscall.Signal(req.GetSignal()))
	return p.resource(), nil
}

type files struct {
	ateenvv1alpha.UnimplementedFileSystemServiceServer
	s *Server
}

func (f files) ReadFile(req *ateenvv1alpha.ReadFileRequest, stream grpc.ServerStreamingServer[ateenvv1alpha.ReadFileResponse]) error {
	env, err := f.s.guest(stream.Context())
	if err != nil {
		return err
	}
	file, err := os.Open(env.path(req.GetPath()))
	if errors.Is(err, os.ErrNotExist) {
		return status.Errorf(codes.NotFound, "file %s not found", req.GetPath())
	}
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	defer file.Close()
	chunk := make([]byte, 32*1024)
	for {
		n, err := file.Read(chunk)
		if n > 0 {
			if err := stream.Send(&ateenvv1alpha.ReadFileResponse{Chunk: append([]byte(nil), chunk[:n]...)}); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return status.Error(codes.Internal, err.Error())
		}
	}
}

func (f files) WriteFile(stream grpc.ClientStreamingServer[ateenvv1alpha.WriteFileRequest, ateenvv1alpha.WriteFileResponse]) error {
	env, err := f.s.guest(stream.Context())
	if err != nil {
		return err
	}
	var file *os.File
	var written int64
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			if file == nil {
				return status.Error(codes.InvalidArgument, "WriteFile received no message")
			}
			if err := file.Close(); err != nil {
				return status.Error(codes.Internal, err.Error())
			}
			file = nil
			return stream.SendAndClose(&ateenvv1alpha.WriteFileResponse{BytesWritten: written})
		}
		if err != nil {
			return err
		}
		if file == nil {
			if req.GetPath() == "" {
				return status.Error(codes.InvalidArgument, "the first WriteFile message names no path")
			}
			path := env.path(req.GetPath())
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return status.Error(codes.Internal, err.Error())
			}
			mode := os.FileMode(req.GetMode())
			if mode == 0 {
				mode = 0o644
			}
			if file, err = os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode); err != nil {
				return status.Error(codes.Internal, err.Error())
			}
		}
		n, err := file.Write(req.GetChunk())
		written += int64(n)
		if err != nil {
			return status.Error(codes.Internal, err.Error())
		}
	}
}

// selfSigned is a certificate for 127.0.0.1, which the control plane serves.
func selfSigned(t testing.TB) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the in-process substrate's key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "substratetest"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("sign the in-process substrate's certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
