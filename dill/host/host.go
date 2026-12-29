package host

import (
	"cmp"
	"context"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

// EngineKind is a supported container engine.
type EngineKind string

const (
	Docker EngineKind = "docker"
	Podman EngineKind = "podman"
)

// Options locates everything a [Host] uses. All fields are required, and none
// has a default, but where a field says otherwise.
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
	// KeepImages is how many replaced images an Up keeps for each service, by
	// a tag of Dill's. Zero makes none and removes none: tags made before it
	// was set back to zero stay until a teardown.
	KeepImages int
	// MoveImage names a local image with GNU tar and findutils, which copies
	// data when a stack moves, and with this version of dill, which reads it for
	// [Host.ListFiles]. Its error says why there is none. Unset, this Host does
	// neither.
	MoveImage func(context.Context) (string, error) `json:"-"`
	// NetworkRange is where a network gets its addresses from when the engine
	// has none of its own left, as [ParseNetworkRange] reads it. Empty is
	// [DefaultNetworkRange].
	NetworkRange string
	// Own is the ID of the container this program runs in, if it does. It is
	// never taken over, and neither is one of its image.
	Own string `json:",omitempty"`
}

// DefaultNetworkRange is used when no other network range is set.
const DefaultNetworkRange = orchestrator.DefaultNetworkRange

// ParseNetworkRange reads a range to take networks' addresses from: a private
// IPv4 range from /8 to /24.
func ParseNetworkRange(s string) (netip.Prefix, error) {
	return orchestrator.ParseNetworkRange(s)
}

// RangeError says why no range of the network range gave a network. Nothing was
// made.
type RangeError = orchestrator.RangeError

// CreateInRange makes a network that nobody gave a subnet, as a deploy does:
// create is first asked, with the zero prefix, to leave the range to the engine,
// and only when the engine has none left with a free one of block, which is
// [DefaultNetworkRange] when not set. taken lists the subnets of the engine's
// networks. picked is the range used, or zero when the engine chose.
func CreateInRange(block netip.Prefix, taken func() ([]netip.Prefix, error), create func(netip.Prefix) error) (picked netip.Prefix, err error) {
	return orchestrator.CreateInRange(block, taken, create)
}

// Host runs operations against one engine. It is safe for concurrent use.
type Host struct {
	state    *coordination.State
	stateDir string
	own      string // Options.Own
	kind     EngineKind
	socket   string
	pkl      ValidateOptions
	secrets  secretfiles.Root

	// engines, when set, opens the engine in place of the socket. Tests only.
	engines    func(context.Context) (orchestrator.Engine, error)
	keepImages int
	moveImage  func(context.Context) (string, error)

	live    sync.Map // request ID to *applyRun, while it runs
	written writtenOutput

	runs       runSignal              // told when a run of a job starts or is stopped
	engineSeen atomic.Pointer[string] // the last ID the engine gave

	networkRange netip.Prefix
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
	paths := []string{socket, options.StateDir, options.SecretsDir, options.PklPath}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, &Error{Reason: ReasonInvalidRequest}
		}
	}
	if !isUnix || options.Engine != Docker && options.Engine != Podman || options.KeepImages < 0 {
		return nil, &Error{Reason: ReasonInvalidRequest}
	}
	networkRange, err := ParseNetworkRange(cmp.Or(options.NetworkRange, DefaultNetworkRange))
	if err != nil {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: err.Error()}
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
	h := &Host{networkRange: networkRange, keepImages: options.KeepImages, moveImage: options.MoveImage, state: state, stateDir: options.StateDir, kind: options.Engine, socket: options.Socket, secrets: secrets,
		pkl: ValidateOptions{PklPath: options.PklPath}}
	if _, err := h.Info(ctx); err != nil {
		state.Close()
		return nil, err
	}
	if err := h.ensureMarker(ctx); err != nil {
		state.Close()
		return nil, err
	}
	if h.moveImage != nil {
		h.sweepHelpers(ctx)
	}
	return h, nil
}

// Close releases the state folder. It does not cancel operations: cancel their
// contexts and wait for Apply to return first.
func (h *Host) Close() error { return h.state.Close() }

// Info is the engine a Host is on, and what that engine cannot do.
type Info struct {
	Engine EngineKind // as opened
	// EngineID tells engines apart. It decides which stack an unknown outcome
	// blocks, and the review digest includes it. It is [EngineIdentity] of what
	// the engine reports.
	//
	// For Docker it names the daemon. For Podman it identifies Podman's storage
	// and not a running engine: it survives a renamed host, a moved run root and
	// podman system reset, and two machines set up alike share it. Without a
	// daemon ID or graph root, Info fails with [ReasonEngineUnavailable].
	EngineID string
	// SecretFiles reports whether this engine can run stacks with secret
	// files. Rootless and user-namespace engines cannot.
	SecretFiles bool
}
