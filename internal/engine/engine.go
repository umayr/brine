package engine

import (
	"context"
	"io"
	"time"
)

// ContainerInfo holds runtime information about a container.
type ContainerInfo struct {
	HealthStatus     *string           `json:"health_status,omitempty"`
	HealthConfigured *bool             `json:"health_configured,omitempty"`
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Image            string            `json:"image"`
	State            string            `json:"state"`  // running, restarting, exited, paused, created; see settleState
	Status           string            `json:"status"` // "Up 2 hours", "Exited (0) 3 minutes ago"
	Ports            []string          `json:"ports"`
	Labels           map[string]string `json:"labels"`
	Stack            string            `json:"stack"` // dill.stack label value, empty if not managed
	// Service is the dill.service label's value, set where the containers of one
	// stack are listed.
	Service string `json:"service,omitempty"`
	// Killed says why one that ended with exit code 137 was killed: KilledByStop
	// or KilledByMemory. Empty when nothing explains it or it was not read.
	Killed string `json:"killed,omitempty"`
	// RestartCount is the engine's restart counter. Nil means unknown (not
	// read, unavailable, or a target that does not report it), never zero.
	RestartCount *uint64             `json:"restart_count,omitempty"`
	Networks     []NetworkAttachment `json:"-"` // nil when unavailable
	Mounts       []MountAttachment   `json:"-"` // nil when unavailable
	Created      time.Time           `json:"-"` // zero when unavailable
	// ImageID is the full ID of the image the container was made from.
	ImageID string `json:"-"`
	// ImageMounts are the images mounted into it, each as the engine names it:
	// an ID, or the name it was given.
	ImageMounts []string `json:"-"`
	// WritesStorage says that it can write to storage that outlives it, as the
	// list of containers tells. See writesStorage.
	WritesStorage bool `json:"-"`
	// StopGrace is how long it may take to stop, zero when it does not say: the
	// engine then gives it 10 seconds.
	StopGrace time.Duration `json:"-"`
	// Self is set for a paired host's own agent, and on Brine's own machine for
	// the container Brine runs in. Neither can stop or restart itself.
	Self bool `json:"-"`
	// NetworkOf is the ID of the container whose network this one shares, empty
	// for one with a network of its own or when that was not read.
	NetworkOf string `json:"-"`
	// CutOff says that it has lost that network: CutOffOwnerDown or CutOffDue,
	// or empty. It is down because it was started while the other did not run,
	// or runs in what the other has left.
	CutOff string `json:"-"`
	// HoldsStorage says that it does not start while storage it needs is missing.
	HoldsStorage bool `json:"-"`
	// WaitsForStorage is set by Brine for one that is down because of it.
	WaitsForStorage bool `json:"-"`
	// MemoryLimit is the container's memory limit in bytes, 0 for none. Nil
	// means unknown, never none.
	MemoryLimit *int64 `json:"-"`
}

// Unlimited is a running container that is known to have no memory limit.
func (c ContainerInfo) Unlimited() bool {
	return c.State == "running" && c.MemoryLimit != nil && *c.MemoryLimit == 0
}

type NetworkAttachment struct {
	Name, IPv4, IPv6 string
}

type MountAttachment struct {
	Destination, Type, Volume string
	Writable                  bool
	// Source is the path on the engine's host, empty when not reported.
	Source string
}

// ImageInfo holds information about a local image.
type ImageInfo struct {
	ID string `json:"id"`
	// FullID is the whole image ID; ID is shortened for display.
	FullID  string    `json:"-"`
	Tags    []string  `json:"tags"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created"`
	// Version is the image's org.opencontainers.image.version label, or empty.
	Version string `json:"version,omitempty"`
}

// Engine defines the interface brine uses to interact with a container runtime.
// The local implementation talks to Docker; future remote agents implement the
// same interface over an HTTP transport.
type Engine interface {
	// ListContainers returns all containers (running and stopped).
	ListContainers(ctx context.Context) ([]ContainerInfo, error)

	// InspectContainer returns details for a single container by ID or name.
	InspectContainer(ctx context.Context, id string) (*ContainerInfo, error)

	// StartContainer starts a stopped container.
	StartContainer(ctx context.Context, id string) error

	// StopContainer stops a running container.
	StopContainer(ctx context.Context, id string) error

	// RestartContainer restarts a container.
	RestartContainer(ctx context.Context, id string) error

	// ContainerLogs returns a reader for the container's log output.
	// The caller is responsible for closing the reader.
	// If follow is true, the stream stays open until ctx is cancelled.
	// tail=0 means all logs; tail>0 returns only the last N lines.
	ContainerLogs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error)

	// ListImages returns all locally available images.
	ListImages(ctx context.Context) ([]ImageInfo, error)

	// PullImage pulls an image from its registry, streaming progress to the returned reader.
	// The caller must close the reader to release resources.
	PullImage(ctx context.Context, ref string) (io.ReadCloser, error)

	// RemoveImage removes a local image. If force is true, running containers
	// referencing the image are also stopped and removed.
	RemoveImage(ctx context.Context, id string, force bool) error

	// Close releases any resources held by the engine client.
	Close() error
}

// LogOptions choose what TimedLogReader reads of a container's log.
type LogOptions struct {
	Follow bool
	// Tail is the number of last lines; 0 means all, which only a read with
	// Since may ask of a paired host.
	Tail         int
	Since, Until time.Time
}

// TimedLogReader reads a log with the engine's own time before every line, as
// RFC 3339 and a space. The caller closes the reader.
type TimedLogReader interface {
	ReadTimedLogs(ctx context.Context, id string, o LogOptions) (io.ReadCloser, error)
}

// Offers reports whether e has the optional interface T. LifecycleGuard
// forwards every one of them, so what matters is the engine behind it.
func Offers[T any](e Engine) bool {
	_, ok := As[T](e)
	return ok
}

// As is e as the optional interface T, looked for under a LifecycleGuard.
func As[T any](e Engine) (T, bool) {
	if guard, ok := e.(*LifecycleGuard); ok && guard != nil {
		e = guard.Engine
	}
	v, ok := e.(T)
	return v, ok
}
