package host

import (
	"context"
	"errors"
)

// ErrNotImplemented is returned by every operation of this API-only version.
var ErrNotImplemented = errors.New("dill host: not implemented")

// APIVersion names the contract of this package. It changes when a caller
// written for the previous version could misread a result.
const APIVersion = "dill.host/1"

// EngineKind is a supported container engine.
type EngineKind string

const (
	Docker EngineKind = "docker"
	Podman EngineKind = "podman"
)

// Options locates everything a [Host] uses. All fields are required, and none
// has a default.
type Options struct {
	Engine EngineKind
	// Socket is the engine's local endpoint, as unix:///absolute/path.
	Socket string
	// StateDir holds the locks, the journal and the digest key. It must be an
	// existing absolute directory, owned by the running user, with mode 0700.
	StateDir string
	// SecretsDir is the absolute root of target secret files. The engine must
	// see it at the same path.
	SecretsDir string
	// PklPath is the absolute path of the Pkl executable.
	PklPath string
	// PklCacheDir is the absolute directory Pkl keeps downloaded packages in.
	PklCacheDir string
}

// Host runs operations against one engine. It is safe for concurrent use.
type Host struct{}

// Open checks the options and connects to the engine. It changes nothing on
// the engine. The caller must call [Host.Close].
func Open(ctx context.Context, options Options) (*Host, error) {
	return nil, ErrNotImplemented
}

// Close releases the engine connection. It does not cancel operations: cancel
// their contexts and wait for Apply to return first.
func (h *Host) Close() error { return ErrNotImplemented }

// Info is what a Host can do. Callers check it instead of guessing from how an
// operation fails.
type Info struct {
	API     string     // APIVersion
	Version string     // Dill module version this program was built with
	Engine  EngineKind // as opened
	// EngineID is the ID the engine reports for itself.
	EngineID string
	Actions  []Action
	// SecretFiles reports whether this engine can run stacks with secret
	// files. Rootless and user-namespace engines cannot.
	SecretFiles bool
}

// Info reports the version and what this host supports.
func (h *Host) Info(ctx context.Context) (Info, error) { return Info{}, ErrNotImplemented }
