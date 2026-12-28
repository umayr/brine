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

// thisHost is how the pages name Brine's own machine while its engine has not
// said what it is called. A name that may be wrong is never shown instead.
const thisHost = "this host"

var containerIDName = regexp.MustCompile(`^(?:[0-9a-f]{12}|[0-9a-f]{64})$`)

// machineNameOf is the name an engine reported, or thisHost when it reported
// nothing usable. An engine running in a container reports the container's ID,
// which names no machine.
func machineNameOf(reported string) string {
	name := strings.TrimSpace(reported)
	if name == "" || len(name) > 253 || containerIDName.MatchString(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) {
		return thisHost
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

// machineName is the name of Brine's own machine as its engine reports it.
func (h *Handler) machineName(ctx context.Context) string {
	if host, ok := h.localHost(ctx); ok {
		return host.Name
	}
	if !engine.Offers[hostDetailsReader](h.Agent.Engine()) {
		return thisHost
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
	h.machine.name, h.machine.at = thisHost, time.Now()
	if d, err := e.(hostDetailsReader).ReadHostDetails(ctx); err == nil {
		h.machine.name = machineNameOf(d.Hostname)
	}
	return h.machine.name
}

// machineIsHere is whether the engine Brine reads is on the machine Brine runs
// on, which the "here" tag says. An engine reached over the network is not.
func (h *Handler) machineIsHere() bool {
	return h.Agent.Dill().TargetIdentity().Location() != "Network endpoint"
}
