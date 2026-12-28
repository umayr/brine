package web

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/umayr/brine/internal/engine"
)

var containerIDName = regexp.MustCompile(`^(?:[0-9a-f]{12}|[0-9a-f]{64})$`)

// machineNameOf is the name an engine reported, or "" when it reported nothing
// usable. An engine running in a container reports the container's ID, which
// names no machine.
func machineNameOf(reported string) string {
	name := strings.TrimSpace(reported)
	if len(name) > 253 || containerIDName.MatchString(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) {
		return ""
	}
	return name
}

type hostDetailsReader interface {
	ReadHostDetails(context.Context) (engine.HostDetails, error)
}

// machineCache holds the engine's own name, for when Brine's agent does not run.
type machineCache struct {
	mu   sync.Mutex
	name string
	at   time.Time
}

// machineName is the name of Brine's own host: the saved one, and until there is
// one, what its engine calls the machine, saved then.
func (h *Handler) machineName(ctx context.Context) string {
	if name := h.ownName.saved(); name != "" {
		return name
	}
	// Asking the agent saves what it says.
	if host, ok := h.localHost(ctx); ok {
		return host.Name
	}
	return h.ownName.first(h.engineMachine(ctx))
}

// engineMachine is the name of the machine as the engine reports it, or "".
func (h *Handler) engineMachine(ctx context.Context) string {
	if !engine.Offers[hostDetailsReader](h.Agent.Engine()) {
		return ""
	}
	e := h.Agent.Engine()
	if guard, ok := e.(*engine.LifecycleGuard); ok {
		e = guard.Engine
	}
	h.machine.mu.Lock()
	defer h.machine.mu.Unlock()
	if !h.machine.at.IsZero() && time.Since(h.machine.at) < localDescribeFor {
		return h.machine.name
	}
	// Kept for others too, so a reader that leaves does not make it a failure.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	h.machine.name, h.machine.at = "", time.Now()
	if d, err := e.(hostDetailsReader).ReadHostDetails(ctx); err == nil {
		h.machine.name = machineNameOf(d.Hostname)
	}
	return h.machine.name
}

// machineIsHere is whether the engine Brine reads is on the machine Brine runs
// on. An engine reached over the network is not.
func (h *Handler) machineIsHere() bool {
	return h.Agent.Dill().TargetIdentity().Location() != "Network endpoint"
}

// marksHere is whether the "here" tag is put on Brine's own host: where there
// are other hosts to tell it from.
func (h *Handler) marksHere() bool {
	return len(h.pairedHosts()) > 0 && h.machineIsHere()
}
