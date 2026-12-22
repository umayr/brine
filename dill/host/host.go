package host

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/secretfiles"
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
	// KeepImages is how many replaced images an Up keeps for each service, by
	// a tag of Dill's. Zero makes none and removes none: tags made before it
	// was set back to zero stay until a teardown.
	KeepImages int
	// Snapshots runs the host commands that snapshot blocks name. Nil means no
	// name is allowed.
	Snapshots SnapshotRunner
}

// Host runs operations against one engine. It is safe for concurrent use.
type Host struct {
	state    *coordination.State
	stateDir string
	kind     EngineKind
	socket   string
	pkl      ValidateOptions
	secrets  secretfiles.Root

	snapshots SnapshotRunner // nil: no host command is run
	// engines, when set, opens the engine in place of the socket. Tests only.
	engines    func(context.Context) (orchestrator.Engine, error)
	keepImages int
}

// Open checks the options and connects to the engine. The only change it
// makes on the engine is the state marker, an empty volume named
// dill-state-<hash> and labelled dill.state-marker, which names StateDir. While
// it exists, the dill CLI takes the same stack lock as [Host.Apply], and refuses
// to deploy when it cannot open StateDir, so open a Host only in a program that
// deploys on this engine: a user who cannot open StateDir loses the CLI there.
// The caller must call [Host.Close].
//
// An engine that cannot be reached or does not say which it is fails with
// [ReasonEngineUnavailable]. That includes one that does not answer within 10
// seconds, so a program that starts before its engine retries Open itself.
func Open(ctx context.Context, options Options) (*Host, error) {
	socket, isUnix := strings.CutPrefix(options.Socket, "unix://")
	paths := []string{socket, options.StateDir, options.SecretsDir, options.PklPath, options.PklCacheDir}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, &Error{Reason: ReasonInvalidRequest}
		}
	}
	if !isUnix || options.Engine != Docker && options.Engine != Podman || options.KeepImages < 0 {
		return nil, &Error{Reason: ReasonInvalidRequest}
	}
	// Opening waits briefly for another process that is creating the folder,
	// and for the engine to answer.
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
	h := &Host{snapshots: options.Snapshots, keepImages: options.KeepImages, state: state, stateDir: options.StateDir, kind: options.Engine, socket: options.Socket, secrets: secrets,
		pkl: ValidateOptions{PklPath: options.PklPath, PklCacheDir: options.PklCacheDir}}
	if _, err := h.Info(ctx); err != nil {
		state.Close()
		return nil, err
	}
	if err := h.ensureMarker(ctx); err != nil {
		state.Close()
		return nil, err
	}
	return h, nil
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
	// blocks, and the review digest includes it. It is [EngineIdentity] of what
	// the engine reports.
	//
	// For Docker it names the daemon. For Podman it identifies Podman's storage
	// and not a running engine: it survives a renamed host, a moved run root and
	// podman system reset, and two machines set up alike share it. Without a
	// daemon ID or graph root, Info fails with [ReasonEngineUnavailable].
	EngineID string
	// Actions are those [Host.Apply] runs.
	Actions []Action
	// SecretFiles reports whether this engine can run stacks with secret
	// files. Rootless and user-namespace engines cannot.
	SecretFiles bool
	// Checks reports that an Up is planned with [Plan.Checks] and applied only
	// if none fails. A Plan without checks from a host that does not report it
	// says nothing about them.
	Checks bool
	// PinnedImages reports that an Up takes [Request.Images] and that
	// [Options.KeepImages] is honoured. An ID recorded on one engine means
	// nothing on another: see EngineID.
	PinnedImages bool
	// Snapshots reports that an Up saves what a snapshot block says, and that
	// [Request.SkipSnapshots] and [Host.Snapshots] are there.
	Snapshots bool
	// HostSnapshots reports that a snapshot block may name a host command and
	// that [Options.Snapshots] runs it.
	HostSnapshots bool
	// Restore reports that an Up takes [Request.Restore] and an Up or Start
	// [Request.AcceptData].
	Restore bool
	// SnapshotRemoval reports that an Up takes [Request.RemoveSnapshots] and
	// lists [Plan.Removals].
	SnapshotRemoval bool
}
