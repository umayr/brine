package orchestrator

import (
	"maps"
	"net"
	"slices"
	"strings"
	"syscall"

	"github.com/containers/podman/v5/libpod/define"
	"github.com/containers/podman/v5/pkg/bindings"
	podmansignal "github.com/containers/podman/v5/pkg/signal"
	"github.com/containers/podman/v5/pkg/specgen"
	"github.com/docker/go-units"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/umayr/brine/dill/internal/config"
)

func ulimitNames(svc *config.Service) []string {
	return slices.Sorted(maps.Keys(svc.Ulimits))
}

func dockerUlimits(svc *config.Service) []*units.Ulimit {
	var out []*units.Ulimit
	for _, name := range ulimitNames(svc) {
		u := svc.Ulimits[name]
		out = append(out, &units.Ulimit{Name: name, Soft: u.Soft, Hard: u.Hard})
	}
	return out
}

func podmanUlimits(svc *config.Service) []specs.POSIXRlimit {
	var out []specs.POSIXRlimit
	for _, name := range ulimitNames(svc) {
		u := svc.Ulimits[name]
		// -1 wraps to RLIM_INFINITY.
		out = append(out, specs.POSIXRlimit{Type: name, Soft: uint64(u.Soft), Hard: uint64(u.Hard)})
	}
	return out
}

// applyRuntimeFields sets the stop, ulimit, sysctl, terminal, shared memory and
// DNS fields on a Podman container spec.
func applyRuntimeFields(s *specgen.SpecGenerator, svc *config.Service) {
	// The number is the Linux one, whatever platform Dill runs on.
	if n, ok := config.SignalNumber(svc.StopSignal); ok {
		sig := syscall.Signal(n)
		s.StopSignal = &sig
	}
	if g := svc.StopGracePeriod; g != nil {
		seconds := uint(*g)
		s.StopTimeout = &seconds
	}
	s.Rlimits = podmanUlimits(svc)
	s.Sysctl = maps.Clone(svc.Sysctls)
	if svc.TTY {
		s.Terminal = &svc.TTY
	}
	if svc.StdinOpen {
		s.Stdin = &svc.StdinOpen
	}
	s.ShmSize = svc.ShmSize
	for _, a := range svc.NormalizedDNS() {
		s.DNSServers = append(s.DNSServers, net.ParseIP(a))
	}
	s.DNSSearch = svc.DNSSearch
	s.DNSOptions = svc.DNSOptions
}

// readRuntimeFields fills the runtime fields of live from Podman's inspect,
// which does not report sysctls.
func (p *PodmanEngine) readRuntimeFields(data *define.InspectContainerData, live *LiveConfig) {
	if c := data.Config; c != nil {
		live.StopSignal = c.StopSignal
		// Servers before 5.0 report a number, which the client library names
		// with its own platform's table. Read the number back.
		if v := bindings.ServiceVersion(p.conn); v != nil && v.Major < 5 {
			if n, err := podmansignal.ParseSignal(c.StopSignal); err == nil {
				if name, ok := config.SignalName(int(n)); ok {
					live.StopSignal = name
				}
			}
		}
		seconds := int(c.StopTimeout)
		live.StopTimeout = &seconds
		live.TTY, live.StdinOpen = c.Tty, c.OpenStdin
	}
	if h := data.HostConfig; h != nil {
		live.Ulimits = map[string]config.Ulimit{}
		for _, u := range h.Ulimits {
			live.Ulimits[strings.TrimPrefix(strings.ToLower(u.Name), "rlimit_")] = config.Ulimit{Soft: u.Soft, Hard: u.Hard}
		}
		live.ShmSize = h.ShmSize
		live.DNS = slices.Clone(h.Dns)
		live.DNSSearch = slices.Clone(h.DnsSearch)
		live.DNSOptions = slices.Clone(h.DnsOptions)
	}
}
