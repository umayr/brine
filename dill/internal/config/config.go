// Code derived from dill.pkl. To regenerate from the schema, see tools/tools.go.
//
//go:generate pkl-gen-go generate --base-path github.com/umayr/brine/dill ../../dill.pkl

// Package config is a Dill recipe in Go: it evaluates the Pkl, normalizes and
// checks the values, and hashes each service. It must not contact an engine, and
// a check here must hold for every engine. Start at Load, then DillConfig;
// ValidateRuntime and ValidateNames refuse what Pkl cannot.
package config

import "encoding/json"

type DillConfig struct {
	Volumes  map[string]VolumeDeclaration `json:"volumes,omitempty"`
	Networks []NetworkDeclaration         `json:"networks,omitempty"`
	Name     string                       `json:"name"`
	Secrets  []SecretRequirement          `json:"secrets"`
	Engine   string                       `json:"engine,omitempty"`
	Services map[string]*Service          `json:"services"`
	Jobs     map[string]*Job              `json:"jobs"`

	// Files are the secret files resolved for this configuration. Whoever may
	// deliver them sets it before an engine is touched; without it, what
	// declares secrets is refused.
	Files *SecretFiles `json:"-"`
}

type Service struct {
	DeclaredVolumes map[string]VolumeDeclaration `json:"-"`
	// DeclaredNetworks is bound from the stack-level declarations by BindNetworks.
	DeclaredNetworks map[string]NetworkDeclaration `json:"-"`
	DownHookDigest   string                        `json:"-"`
	// BaseDir is the directory of the config file that declared this service.
	// It is set programmatically after loading and is not part of the Pkl schema.
	// Relative bind-mount paths are resolved against it.
	BaseDir string `json:"-"`

	// PinnedImage is the ID of a local image to run in place of what Image names
	// now. An operation sets it; no hash or digest of the configuration holds it.
	PinnedImage string `json:"-"`

	Hooks *LifecycleHooks `json:"hooks"`
	// Snapshot is not part of the container, so no config hash holds it.
	Snapshot       *Snapshot                      `json:"snapshot,omitempty"`
	Secrets        []SecretGrant                  `json:"secrets"`
	Image          string                         `json:"image"`
	ContainerName  string                         `json:"containerName"`
	Restart        string                         `json:"restart"`
	RestartRetries *int                           `json:"restartRetries"`
	PullPolicy     string                         `json:"pullPolicy"`
	Environment    map[string]string              `json:"environment"`
	Mounts         []json.RawMessage              `json:"mounts"` // VolumeMount | BindMount | TmpfsMount objects
	Ports          []json.RawMessage              `json:"ports"`  // Port objects
	Labels         map[string]string              `json:"labels"`
	Policies       map[string]DependencyPolicy    `json:"-"`
	Conditions     map[string]DependencyCondition `json:"-"`
	DependsOn      []string                       `json:"dependsOn"`
	Command        []string                       `json:"command"`
	NetworkOwner   string                         `json:"networkOwner,omitempty"`
	NamespaceID    string                         `json:"-"` // runtime-only inspected owner ID; not part of source or hash
	CarriedVolumes []VolumeMount                  `json:"-"` // runtime-only anonymous volumes of the replaced container
	CarriedHeld    bool                           `json:"-"` // runtime-only: the replaced container still holds them, so a failed one is removed
	Holds          []VolumeMount                  `json:"-"` // runtime-only storage it must not start without; not part of the hash. See HoldStorage
	NetworkMode    string                         `json:"networkMode"`
	Networks       []NetworkAttachment            `json:"networks,omitempty"`
	HealthCheck    *HealthCheck                   `json:"healthcheck"`
	User           string                         `json:"user"`
	Init           *bool                          `json:"init"`
	CapAdd         []string                       `json:"capAdd"`
	Devices        []Device                       `json:"devices"`
	GPUs           *GPUs                          `json:"gpus"`
	Cpuset         Cpuset                         `json:"cpuset"`         // canonical engine string, decoded from a list
	MemLimit       *int64                         `json:"memLimit"`       // bytes
	MemReservation *int64                         `json:"memReservation"` // bytes
	CPUs           *float64                       `json:"cpus"`
	CPUShares      *int                           `json:"cpuShares"`
	PidsLimit      *int                           `json:"pidsLimit"`
	Entrypoint     []string                       `json:"entrypoint,omitempty"`
	Privileged     bool                           `json:"privileged,omitempty"`

	ReadOnlyRootFilesystem bool        `json:"readOnlyRootFilesystem"`
	GroupAdd               []GroupID   `json:"groupAdd"`
	Platform               string      `json:"platform"`
	WorkingDir             string      `json:"workingDir"`
	ExtraHosts             []ExtraHost `json:"extraHosts"`
	Logging                *Logging    `json:"logging"`

	CapDrop         []string `json:"capDrop"`
	NoNewPrivileges bool     `json:"noNewPrivileges"`
	PidMode         string   `json:"pidMode"` // "" or "host"

	// Hostname is the container hostname; empty lets the engine choose.
	Hostname string `json:"hostname"`

	StopSignal      string            `json:"stopSignal"`
	StopGracePeriod *GracePeriod      `json:"stopGracePeriod"`
	Ulimits         map[string]Ulimit `json:"ulimits"`
	Sysctls         map[string]string `json:"sysctls"`
	TTY             bool              `json:"tty"`
	StdinOpen       bool              `json:"stdinOpen"`
	ShmSize         *int64            `json:"shmSize"` // bytes
	DNS             []string          `json:"dns"`
	DNSSearch       []string          `json:"dnsSearch"`
	DNSOptions      []string          `json:"dnsOptions"`
}

// Port mirrors the Pkl Port class.
type Port struct {
	Target    int     `json:"target"`
	Published *int    `json:"published"`
	Protocol  string  `json:"protocol"`
	HostIP    *string `json:"hostIp"`
}

// Mount is the union of the Pkl VolumeMount, BindMount and TmpfsMount classes,
// discriminated by Type. Volume is set only for volume mounts and Source only
// for bind mounts.
type Mount struct {
	Type     string  `json:"type"`
	Volume   *string `json:"volume,omitempty"`
	Source   *string `json:"source,omitempty"`
	Target   string  `json:"target"`
	ReadOnly bool    `json:"readOnly,omitempty"`

	// Bind mounts only; empty is the engine default (rprivate).
	Propagation string `json:"propagation,omitempty"`

	// Bind mounts only: "shared" or "private", or empty to leave the label.
	Relabel string `json:"relabel,omitempty"`

	// Bind mounts only; a volume declares it in DillConfig.volumes.
	Expect *StorageMarker `json:"expect,omitempty"`

	// Relative bind mounts only: who owns the folder Dill creates for it.
	Owner *FolderOwner `json:"owner,omitempty"`

	// Tmpfs mounts only. Size is in bytes; Mode is the permission value; a nil
	// flag is the schema default (true).
	Size   *int64 `json:"size,omitempty"`
	Mode   *int   `json:"mode,omitempty"`
	Noexec *bool  `json:"noexec,omitempty"`
	Nosuid *bool  `json:"nosuid,omitempty"`
	Nodev  *bool  `json:"nodev,omitempty"`
}

// FolderOwner mirrors the Pkl FolderOwner class.
type FolderOwner struct {
	UID int `json:"uid"`
	GID int `json:"gid"`
}

// HealthCheck mirrors the Pkl HealthCheck class.
// Duration fields (Interval, Timeout, StartPeriod) are kept as raw JSON because
// Pkl serializes Duration values as objects; callers should inspect and convert.
type HealthCheck struct {
	Test        json.RawMessage  `json:"test"` // engine list form, rendered from ExecTest | ShellTest | NoTest
	Interval    *json.RawMessage `json:"interval"`
	Timeout     *json.RawMessage `json:"timeout"`
	Retries     *int             `json:"retries"`
	StartPeriod *json.RawMessage `json:"startPeriod"`
}

// SecretRequirement declares a logical, value-free secret reference.
type SecretRequirement struct {
	Name string `json:"name"`
}

// SecretGrant describes the container-facing file and numeric permissions.
type SecretGrant struct {
	Name   string `json:"name"`
	Target string `json:"target"`
	UID    int64  `json:"uid"`
	GID    int64  `json:"gid"`
	Mode   int64  `json:"mode"`
	// Variable is the environment variable that also gets the file's content, if any.
	// Omitted from digests when unset so that they stay as they are.
	Variable string `json:"variable,omitempty"`
}
