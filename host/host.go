package host

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/umayr/dill/internal/coordination"
	"github.com/umayr/dill/internal/secretfiles"
)

// ErrNotImplemented is returned by operations this version does not have yet.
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
type Host struct {
	state   *coordination.State
	secrets secretfiles.Root
	pkl     ValidateOptions
}

// Open checks the options and connects to the engine. It changes nothing on
// the engine. The caller must call [Host.Close].
//
// This version opens the state folder only and does not contact the engine.
func Open(ctx context.Context, options Options) (*Host, error) {
	socket, isUnix := strings.CutPrefix(options.Socket, "unix://")
	paths := []string{socket, options.StateDir, options.SecretsDir, options.PklPath, options.PklCacheDir}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, &Error{Reason: ReasonInvalidRequest}
		}
	}
	if !isUnix || options.Engine != Docker && options.Engine != Podman {
		return nil, &Error{Reason: ReasonInvalidRequest}
	}
	// Opening waits briefly for another process that is creating the folder.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	secrets, err := secretfiles.NewRoot(options.SecretsDir)
	if err != nil {
		return nil, &Error{Reason: ReasonInvalidRequest}
	}
	state, err := coordination.Open(ctx, options.StateDir)
	if err != nil {
		return nil, journalError(err)
	}
	return &Host{state: state, secrets: secrets, pkl: ValidateOptions{PklPath: options.PklPath, PklCacheDir: options.PklCacheDir}}, nil
}

// Close releases the state folder. It does not cancel operations: cancel their
// contexts and wait for Apply to return first.
func (h *Host) Close() error { return h.state.Close() }

// Info is what a Host can do. Callers check it instead of guessing from how an
// operation fails.
type Info struct {
	API     string     // APIVersion
	Version string     // Dill module version this program was built with
	Engine  EngineKind // as opened
	// EngineID tells engines apart. It decides which stack an unknown outcome
	// blocks, and the review digest includes it.
	//
	// For Docker it is the daemon's ID. Podman reports no stable ID, so it is
	// derived by Dill from Podman's storage, the graph root and rootless user
	// ID, and identifies that storage rather than a running engine. It survives
	// a renamed host, a moved run root and podman system reset, and two machines
	// set up alike share it. Without a graph root, Info fails with
	// [ReasonEngineUnavailable].
	EngineID string
	Actions  []Action
	// SecretFiles reports whether this engine can run stacks with secret
	// files. Rootless and user-namespace engines cannot.
	SecretFiles bool
}

// Info reports the version and what this host supports.
func (h *Host) Info(ctx context.Context) (Info, error) { return Info{}, ErrNotImplemented }
