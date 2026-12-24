package web

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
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
	if h.agent == nil || h.agent.Engine() == nil || !engine.Offers[hostDetailsReader](h.agent.Engine()) {
		return thisHost
	}
	e := h.agent.Engine()
	if guard, ok := e.(*engine.LifecycleGuard); ok {
		e = guard.Engine
	}
	h.machine.mu.Lock()
	defer h.machine.mu.Unlock()
	if !h.machine.at.IsZero() && time.Since(h.machine.at) < localDescribeFor {
		return h.machine.name
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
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
	if h.agent == nil || h.agent.Dill() == nil {
		return true
	}
	return h.agent.Dill().TargetIdentity().Location() != "Network endpoint"
}

// pairedNames is what the pages call each paired host. Names need not be
// unique, so a name already taken, by Brine's own machine or a host paired
// earlier, gets a number.
func pairedNames(local string, paired []hosts.Host) map[string]string {
	paired = slices.Clone(paired)
	slices.SortStableFunc(paired, func(a, b hosts.Host) int { return a.PairedAt.Compare(b.PairedAt) })
	out, taken := map[string]string{}, map[string]bool{strings.ToLower(local): true}
	for _, host := range paired {
		base := host.Name
		if base == "" {
			base = host.ID
		}
		name := base
		for n := 2; taken[strings.ToLower(name)]; n++ {
			name = base + " #" + strconv.Itoa(n)
		}
		out[host.ID], taken[strings.ToLower(name)] = name, true
	}
	return out
}

// hostNames is the display name of every host, Brine's own included.
func (h *Handler) hostNames(ctx context.Context) map[string]string {
	local := h.machineName(ctx)
	var paired []hosts.Host
	if h.hosts != nil {
		paired = h.hosts.dir.List()
	}
	names := pairedNames(local, paired)
	names[hostdeploy.LocalHost] = local
	return names
}
