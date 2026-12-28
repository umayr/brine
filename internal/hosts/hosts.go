// Package hosts describes the hosts that run a Brine agent. Pages and services
// use these interfaces; the agent connection implements them.
package hosts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

var (
	// ErrNotConnected means the host has no live connection right now. It says
	// nothing about the state of the host or its containers.
	ErrNotConnected = errors.New("host is not connected")
	// ErrChecking is ErrNotConnected for a host that is connected and not used
	// yet: its agent has not described itself, or Brine has not told whether its
	// engine is Brine's own. Asking again a moment later can be answered.
	ErrChecking = fmt.Errorf("%w: still being checked", ErrNotConnected)
	// ErrNotFound means no such host is paired.
	ErrNotFound = errors.New("host not found")
)

// Host is one paired host as Brine sees it. All times are from Brine's clock.
type Host struct {
	ID   string
	Name string
	// PairedAt is when the host first connected. A host exists only from then
	// on, so there is no host that never connected.
	PairedAt time.Time
	// JoinedAt is when the host last used a join command, or zero if it has not
	// since Brine started. Only a new command changes it, not a reconnect.
	JoinedAt time.Time

	Connected bool
	// ConnectedAt is when the current connection began, or zero.
	ConnectedAt time.Time
	// LastSeen is when the agent last answered, or zero if it has not since
	// Brine started.
	LastSeen time.Time
	// RemoteAddr is where the current or last connection came from. A proxy in
	// front of Brine can make this the proxy's address.
	RemoteAddr string

	// Description is what the agent last reported, or nil if it has not since
	// Brine started. While the host is disconnected it is only the last known
	// state. Treat it as read-only.
	Description *agentapi.DescribeResponse
	DescribedAt time.Time

	// Refused says why the host was refused when it last connected, or is
	// empty. A host on the engine Brine itself uses, or whose agent runs
	// another version, is refused on every connection; its pairing is kept.
	Refused string
	// RefusedNote is Refused in a few words, for a list.
	RefusedNote string
	// Upgrade is the command that gives a host refused for its version an agent
	// of this Brine's, or empty.
	Upgrade string
	// Checking is set while Brine cannot yet tell whether the host is on its
	// own engine. The host is not used until it can.
	Checking bool
}

// RefusedError is what Client returns for a host Brine refused: the reason it
// gave, for a page to show where it would say the host is not connected. It is
// also ErrNotConnected, since there is no connection to use.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string        { return "host is refused: " + e.Reason }
func (e *RefusedError) Is(target error) bool { return target == ErrNotConnected }

// Directory lists the paired hosts and reaches the connected ones. It is safe
// for concurrent use.
type Directory interface {
	// List returns every paired host, sorted by name.
	List() []Host
	Get(id string) (Host, bool)
	// Client returns a client for the host's current connection, or
	// ErrNotConnected or ErrNotFound. Get a new one for each task: calls on a
	// client fail once its connection ends, and it never reconnects by itself.
	Client(id string) (agentapi.HostServiceClient, error)
}

// JoinRequest asks for a command that pairs a new host.
type JoinRequest struct {
	Name string
	// Access is what running the command will allow. Running it on the host is
	// the host's approval; Brine cannot raise it later.
	Access agentapi.Access
	// Engine is the container engine on that host.
	Engine agentapi.EngineKind
	// Rootless runs the agent on the Podman of the user who runs the command,
	// with its folder in that user's home. Podman only.
	Rootless bool
	// BrineURL is the address the host will use to reach Brine, such as the
	// one the owner's browser is using.
	BrineURL string
	// Console adds --allow-console to the command, which lets Brine open a shell
	// in this host's containers. It needs deploy access. Like Access, it is the
	// host's own setting: changing it means running the command again.
	Console bool
	// Replace makes the command remove the host's existing brine-agent
	// container first. Only changing a paired host sets it: a host that is paired
	// with another Brine must never be taken over by adding it. A host that is
	// already paired then keeps the name it has, and Name is for one that is not.
	Replace bool
}

// Join is a command to run on the new host. It contains a one-time secret:
// show it once, and never log, store or audit it.
type Join struct {
	Command   string
	ExpiresAt time.Time
	// CreatedAt is on the same clock as Host.JoinedAt, so a host that joined
	// since then has used this command or a later one.
	CreatedAt time.Time
}

// Pairing adds, renames and removes hosts. Callers must first check for an interactive
// owner session.
type Pairing interface {
	CreateJoin(context.Context, JoinRequest) (Join, error)
	// Rename changes what Brine calls the host. Nothing is sent to it. Whether
	// another host has the name is the caller's to check.
	Rename(ctx context.Context, id, name string) error
	// Revoke removes the host's key and ends its connection. It does not touch
	// the agent or any container on the host.
	Revoke(ctx context.Context, id string) error
}
