// Package orchestrator is Docker and Podman behind one interface: what a
// container has, and each single change to one. It must not know the order of a
// deployment, nor change what CheckOwnership does not find to be the stack's.
// Start at Engine and LiveConfig; docker.go and podman.go implement them.
package orchestrator

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

// ErrNotFound is returned by InspectConfig when the named container does not exist.
var ErrNotFound = errors.New("container not found")

// Dill attaches the following labels to every container it manages.
// These are stable API — external tools (e.g. UIs) may rely on them.
//
//	dill.managed=true          present on every dill-managed container
//	dill.stack=<stackName>     associates the container with a named stack
//	dill.service=<name>        logical service name within the stack
//	dill.config-hash=<sha256>  desired service configuration fingerprint

// LiveConfig holds the effective configuration of a running or stopped container,
// extracted from the engine for comparison against desired state.
type LiveConfig struct {
	// Actual inspect facts, never inferred from desired config or ownership labels.
	HostConfigKnown bool
	HasDevices      bool // native host device mappings/requests/grants
	HasTmpfs        bool // explicit user tmpfs mounts, not engine-internal filesystems
	Privileged      bool
	PIDMode         string
	IPCMode         string
	UTSMode         string
	CgroupNSMode    string

	UserNSMode     string
	UIDMap, GIDMap []string
	MountsKnown    bool      // adapter exposes ordinary mount type/source/destination/RW metadata
	ID             string    // immutable engine container ID; use for mutations after ownership checks
	Created        time.Time `json:"-"` // zero when the engine gave none
	Image          string
	NameResolved   bool              `json:"-"` // Image is what the engine resolved the reference to, not the reference as written: Podman
	ImageID        string            // engine image ID the container was created from
	Env            map[string]string // KEY → value; only user-set vars
	Ports          []config.PortBinding
	Volumes        []config.VolumeMount
	RelabelKnown   bool `json:",omitempty"` // Docker only: Podman does not report Relabel of a container that ran
	// Holds are the marker files the container has under config.StorageHoldDir,
	// which are not among Volumes: each is the storage and the file in it.
	Holds []config.VolumeMount `json:"-"`
	// StartError is what the engine says of the last start of a container that
	// does not run, or empty.
	StartError string `json:"-"`
	// AddedPropagation is the targets of the binds whose propagation the engine
	// chose itself, whatever was asked.
	AddedPropagation map[string]bool `json:",omitempty"`
	RestartPolicy    string
	RestartRetries   int               // on-failure retry limit; 0 is unlimited
	UserLabels       map[string]string // excludes dill.* system labels
	SystemLabels     map[string]string // dill.* system labels
	NetworkMode      string
	NetworksKnown    bool                // adapter exposed attached-network metadata (not inferred from mode)
	Networks         []string            // sorted exact engine network names; qualified callers reject unknown/extra attachments
	Attachments      []NetworkAttachment `json:"-"` // per-network aliases sorted by network name; not part of serialized previews
	User             string
	HealthTest       []string
	ImageHealthTest  []string // the HEALTHCHECK of the image the container was created from; nil when unknown or none
	Entrypoint       []string
	Command          []string
	// ImageUser and ImageVolumes are the USER and VOLUME folders of the image
	// the container was created from, which the engine copied to the container;
	// empty when unknown or none.
	ImageUser    string   `json:"-"`
	ImageVolumes []string `json:"-"`
	// ImageEnv and ImageLabels are the variables and labels the container has
	// without a recipe asking: from its image, or from the engine itself.
	ImageEnv    map[string]string `json:"-"`
	ImageLabels map[string]string `json:"-"`
	CapAdd      []string
	Init        bool
	Cpuset      string
	Resources   config.ResourceLimits

	// Process fields, as inspected. Zero values mean unset or unknown; the plan
	// compares only the fields the desired service sets.
	ReadOnlyRootFS bool              `json:",omitempty"`
	GroupAdd       []string          `json:",omitempty"`
	Platform       string            `json:",omitempty"` // os/arch[/variant] of the image the container runs
	WorkingDir     string            `json:",omitempty"`
	ExtraHosts     []string          `json:",omitempty"` // "host:address", as configured
	LogDriver      string            `json:",omitempty"`
	LogOptions     map[string]string `json:",omitempty"` // Docker: configured log options, max-size as written
	LogSizeText    string            `json:",omitempty"` // Podman: the rounded max log size it reports
	Tmpfs          []LiveTmpfs       `json:",omitempty"` // explicit tmpfs mounts
	CapDrop        []string          `json:",omitempty"` // capability names without the CAP_ prefix
	CapDropKnown   bool              `json:",omitempty"` // CapDrop can be compared: as configured (Docker), or through CapSets (Podman)
	CapSets        *CapabilitySets   `json:",omitempty"` // Podman only: CapAdd and CapDrop are differences between these
	Devices        []string          `json:",omitempty"` // as config.Device.String
	GPUs           string            `json:",omitempty"` // as config.GPUs.String
	DevicesKnown   bool              `json:",omitempty"` // Docker only: Podman does not report what was asked for

	// AnonymousVolumes are the volume mounts, also in Volumes, that the engine
	// made without a name. VolumesUnread means it did not say which are.
	AnonymousVolumes []config.VolumeMount `json:",omitempty"`
	VolumesUnread    bool                 `json:",omitempty"`
	NoNewPrivileges  bool                 `json:",omitempty"` // no-new-privileges security option
	Hostname         string               `json:",omitempty"` // as configured; engines report the ID prefix when none was set

	// Runtime fields, as inspected. The plan compares them when the desired
	// service sets them.
	StopSignal   string                   `json:",omitempty"` // as reported; may come from the image
	StopTimeout  *int                     `json:",omitempty"` // seconds
	Ulimits      map[string]config.Ulimit `json:",omitempty"` // by lower-case name without RLIMIT_
	Sysctls      map[string]string        `json:",omitempty"`
	SysctlsKnown bool                     `json:",omitempty"` // Docker only: Podman's inspect does not report sysctls
	TTY          bool                     `json:",omitempty"`
	StdinOpen    bool                     `json:",omitempty"`
	ShmSize      int64                    `json:",omitempty"` // bytes
	DNS          []string                 `json:",omitempty"`
	DNSSearch    []string                 `json:",omitempty"`
	DNSOptions   []string                 `json:",omitempty"`

	// SecretVariables is the secret of each variable that Dill's helper sets.
	// The helper is not among Entrypoint and Volumes.
	SecretVariables map[string]string `json:",omitempty"`

	// InspectedName is authoritative SDK evidence, never the requested lookup.
	// Keep legacy serialized preview/hash representations unchanged.
	InspectedName string `json:"-"`
}

// CapabilitySets are a Podman container's capability bounding set and the
// engine's default set. Podman reports CapAdd and CapDrop as the differences
// between the two, not as requested.
type CapabilitySets struct {
	Bounding, Default []string
}

// LiveTmpfs is an inspected tmpfs mount.
type LiveTmpfs struct {
	Target  string
	Options config.TmpfsOptions
}

// ContainerStatus holds runtime information about a running or stopped container.
type ContainerStatus struct {
	Name   string   `json:"name"`   // container name (without leading /)
	ID     string   `json:"id"`     // short ID (12 chars)
	State  string   `json:"state"`  // "running", "exited", "paused", ...
	Status string   `json:"status"` // human-readable, e.g. "Up 2 hours"
	Image  string   `json:"image"`  // image name
	Ports  []string `json:"ports"`  // e.g. ["0.0.0.0:8080->80/tcp"]
	// StartedAt changes each time the container starts. It is only for telling
	// whether it stayed up, and is not part of any output.
	StartedAt string `json:"-"`
}

// StackStatus summarises a Dill-managed stack discovered from container labels.
type StackStatus struct {
	Name       string `json:"name"`
	Engine     string `json:"engine"`
	Containers int    `json:"containers"`
	Running    int    `json:"running"`
	Stopped    int    `json:"stopped"`
}

// LogOptions controls container log retrieval.
type LogOptions struct {
	Follow     bool
	Tail       int
	Since      string
	Timestamps bool
}

// Engine is all that Dill does with Docker or Podman. A function that needs
// little asks for one of the smaller interfaces instead.
// Requests must honor their operation context, not the engine initialization
// context: failure cleanup can use a fresh context after deployment cancellation.
type Engine interface {
	ImageKeeper
	JobEngine
	StateMarkerEngine
	SnapshotMarkerEngine
	MoveEngine

	// Identity is what tells engines apart: a daemon's ID, or where its storage
	// is and, for a rootless one, the user it runs as.
	Identity(context.Context) (daemonID, graphRoot string, rootlessUID uint32, err error)

	// HostFacts is what the host's defaults and the disk check need to know.
	HostFacts(context.Context) (HostFacts, error)

	// PullImage pulls the named image from its registry, writing download
	// progress to w. Implementations write one line per progress update.
	PullImage(ctx context.Context, image string, o PullOptions, w io.Writer) error

	// ImageExists reports whether the image is already present locally, and is of
	// the platform ("linux/arm64") if one is named.
	ImageExists(ctx context.Context, image, platform string) (bool, error)

	// LocalImageID returns the ID of the locally available image, or "" when
	// the image is not present locally or is of another platform than the one
	// named. It never pulls.
	LocalImageID(ctx context.Context, image, platform string) (string, error)

	// ImageHealthTest returns the HEALTHCHECK test of a local image, or nil when
	// the image defines none. It never pulls.
	ImageHealthTest(ctx context.Context, image string) ([]string, error)

	// StartService creates and starts the container for svc.
	// stackName is used as the dill.stack label value for later teardown scoping.
	// Returns the container ID on success.
	StartService(ctx context.Context, name string, svc *config.Service, stackName string, o StartOptions) (string, error)

	// ProbeService creates, without starting, a throwaway container with svc's
	// mounts, devices, image and options and no network, then removes it with its
	// anonymous volumes. It creates and fills no named volume: a missing one
	// is stood in for by an anonymous volume. A rejected create returns a
	// *ProbeError, and a mount without the storage marker it expects a
	// *StorageError.
	ProbeService(ctx context.Context, name string, svc *config.Service, stackName string, o StartOptions) error

	// RemoveProbes removes probe containers an earlier run of the stack left.
	RemoveProbes(ctx context.Context, stackName string) error

	// StopService stops the running container identified by name or ID.
	StopService(ctx context.Context, name string) error

	// Exec runs command in the running container with this ID, as user or else
	// as the container's own, and waits until it ends or ctx is over. No engine
	// can stop a command, so one that is not waited for may go on.
	Exec(ctx context.Context, id string, command []string, user string) (ExecResult, error)

	// StartExisting starts a previously stopped container by name or ID.
	StartExisting(ctx context.Context, name string) error

	// RemoveService removes the stopped container identified by name or ID.
	RemoveService(ctx context.Context, name string) error

	// RenameContainer gives the container with this ID another name.
	RenameContainer(ctx context.Context, id, name string) error

	// IsReady looks up a container by name or ID and reports whether it is usable.
	// If hasHealthCheck is true, the container must reach "healthy" status;
	// otherwise running state is sufficient.
	IsReady(ctx context.Context, name string, hasHealthCheck bool) (bool, error)

	// ServiceStatus returns runtime status information for the named container.
	ServiceStatus(ctx context.Context, name string) (*ContainerStatus, error)

	// Logs streams container output to w. If Follow is true, it blocks until
	// the context is cancelled. Tail limits output to the last N lines (0 = all).
	Logs(ctx context.Context, name string, opts LogOptions, w io.Writer) error

	// InspectConfig returns the live configuration of the named container.
	// Returns ErrNotFound (unwrappable via errors.Is) when the container does not exist.
	InspectConfig(ctx context.Context, name string) (*LiveConfig, error)

	// NetworkConsumers lists every container that uses another's network.
	NetworkConsumers(context.Context) ([]NetworkConsumer, error)

	// ListStack returns the names of all containers bearing both
	// dill.managed=true and dill.stack=stackName labels.
	ListStack(ctx context.Context, stackName string) ([]string, error)

	// ListStacks returns all Dill-managed stacks visible to this engine.
	ListStacks(ctx context.Context) ([]StackStatus, error)

	// EnsureNetwork creates a bridge network with the given name if it does
	// not already exist. Idempotent.
	EnsureNetwork(ctx context.Context, name string) error

	// RemoveImage removes a local image by name or ID. Removed by name, only
	// that name goes while other names keep the image; by ID, the image goes
	// with every name it has. Force lets the call remove a name while others
	// remain, and so is meant for a name. It never removes a container: one
	// that uses the image keeps it, and the call returns ErrImageKept.
	RemoveImage(ctx context.Context, image string, force bool) error

	// EnsureVolume creates a stack-owned volume with dill labels if it does
	// not exist. Existing volumes are left untouched and treated as shared.
	EnsureVolume(ctx context.Context, name, stackName string) error

	// ListStackVolumes returns the volumes labelled as owned by the stack.
	ListStackVolumes(ctx context.Context, stackName string) ([]string, error)

	// ListStackNetworks names the networks Dill manages for the stack: its own
	// and the declared ones.
	ListStackNetworks(ctx context.Context, stackName string) ([]string, error)

	// InspectNetwork returns nil, nil when the network does not exist.
	InspectNetwork(ctx context.Context, name string) (*NetworkInfo, error)

	// CheckNetworkAttachments and the checks below refuse, before any change,
	// what this engine cannot do with a service.
	CheckNetworkAttachments(service string, attachments int) error
	CheckNetworkAddressing(ctx context.Context, service string, nets []config.ResolvedNetwork) error
	CheckDevices(ctx context.Context, service string, devices []config.Device) error

	// PlanVolume and PlanNetwork say what a deployment would do with a declared
	// one. A missing external one, or a foreign managed one, is an error.
	PlanVolume(ctx context.Context, name, stackName string, v config.VolumeDeclaration) (string, error)
	PlanNetwork(ctx context.Context, stackName string, r config.ResolvedNetwork) (string, error)

	// EnsureAddressedNetworks creates the networks among nets that declare a
	// driver or subnets.
	EnsureAddressedNetworks(ctx context.Context, stackName string, nets []config.ResolvedNetwork) error

	// ImageCommands reads what a local image runs, for a container with secret variables.
	ImageCommands

	// SecretFilesSupported returns ErrSecretFilesUnsupported when the engine
	// cannot mount secret files.
	SecretFilesSupported(context.Context) error

	// StartsUnlessStopped reports whether the engine starts a container with
	// restart policy unless-stopped after a reboot.
	StartsUnlessStopped(context.Context) (bool, error)

	// ImageUser returns the user a local image runs as.
	ImageUser(ctx context.Context, image string) (string, error)

	// ListPublishedPorts lists the host ports of running containers.
	ListPublishedPorts(context.Context) ([]PublishedPort, error)
	// ListComposeContainers lists every container of a Compose project.
	ListComposeContainers(ctx context.Context, project string) ([]ProjectContainer, error)

	// ListHostContainers lists every container, whoever made it.
	ListHostContainers(context.Context) ([]HostContainer, error)
	// SetRestartPolicy changes when the engine starts the container with this
	// ID by itself; "" and "no" are never.
	SetRestartPolicy(ctx context.Context, id, policy string, retries int) error
	// StopWithin stops a container, killing it after limit.
	StopWithin(ctx context.Context, id string, limit time.Duration) error

	// HostIdentity is the hostname and kernel release of the engine's machine.
	HostIdentity(context.Context) (hostname, kernel string, err error)
	// EngineName is "docker" or "podman", and CLIEndpoint where its command
	// reaches this engine.
	EngineName() string
	CLIEndpoint() string
	// DiagnosticVersion is the engine's version, or "unknown".
	DiagnosticVersion(context.Context) string

	// Close releases any resources held by the engine client.
	Close() error
}

var (
	_ Engine = (*DockerEngine)(nil)
	_ Engine = (*PodmanEngine)(nil)
)
