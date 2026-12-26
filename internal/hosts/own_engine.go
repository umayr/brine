package hosts

import (
	"context"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
)

// OwnEngine is the engine Brine's own agent serves. A paired host on it would
// give the engine two Dill markers naming different folders, which refuses
// every dill run by hand there, and two agents that lock it separately.
type OwnEngine struct {
	// ID is the engine ID Brine's own agent reports, or "" if unknown.
	ID string
	// Hostname is the engine's host name, or "".
	Hostname string
	// Container is the ID of Brine's own container, or "" when Brine does not
	// run in one.
	Container string
}

// ownVerdict is what checking a connected host against Brine's own engine
// found.
type ownVerdict int

const (
	ownOther     ownVerdict = iota // another engine: the host may be used
	ownSame                        // Brine's own engine: refused
	ownUndecided                   // could not tell yet: not used, asked again
	otherVersion                   // the agent runs another version than this Brine: refused
)

// Refusal reasons, shown on the Hosts page and logged.
const (
	refusedOwnEngine = "This host's agent runs on the container engine Brine itself uses, so it cannot be used: that engine would get two Dill markers, and two agents would lock it separately. Revoke this host, or run its agent on another engine."
	undecidedOwn     = "Checking whether this host's engine is the one Brine itself uses."
)

// checkOwnEngine decides whether the host described by joining serves Brine's
// own engine. A Docker engine ID is unique to its daemon, so equal IDs decide.
// A Podman ID comes from the storage path and user, which hosts set up alike
// share, so equal IDs only start the check: Brine's own container found
// through the joining agent decides, or without one, the same host name.
func checkOwnEngine(ctx context.Context, own OwnEngine, joining *agentapi.DescribeResponse, inspect func(context.Context, string) error) (ownVerdict, string) {
	id := joining.GetEngine().GetId()
	if own.ID == "" || id == "" || id != own.ID {
		return ownOther, ""
	}
	if joining.GetEngine().GetKind() != agentapi.EngineKind_ENGINE_KIND_PODMAN {
		return ownSame, refusedOwnEngine
	}
	if own.Container != "" {
		switch err := inspect(ctx, own.Container); {
		case err == nil:
			return ownSame, refusedOwnEngine
		case agentapi.ReasonOf(err) == agentapi.ReasonNotFound:
			return ownOther, "its Podman engine is set up like Brine's own, but Brine's container is not on it"
		default:
			return ownUndecided, undecidedOwn
		}
	}
	hostname := strings.TrimSpace(joining.GetHost().GetHostname())
	if hostname != "" && strings.EqualFold(hostname, strings.TrimSpace(own.Hostname)) {
		return ownSame, refusedOwnEngine
	}
	return ownOther, "its Podman engine is set up like Brine's own, on another host name"
}
