package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/webhooks"
)

// Brine leaves the stack it runs in, the one whose network it shares, the one
// its engine address names and the proxy a request came through. On a paired
// host only its agent's own counts.
func TestWhatBrineNeedsIsLeft(t *testing.T) {
	t.Parallel()
	at := func(id, ip string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: id, Name: id, State: "running", Networks: []engine.NetworkAttachment{{Name: "front", IPv4: ip}}}
	}
	own := engine.ContainerInfo{ID: "own", Name: "brine", State: "running", Self: true, NetworkOf: "vpn"}
	socket := engine.ContainerInfo{ID: "sock", Name: "x-1", State: "running", Labels: map[string]string{"dill.service": "socket-proxy"}}
	list := []engine.ContainerInfo{at("caddy", "172.18.0.5"), at("web", "172.18.0.6"), socket, at("vpn", "172.19.0.2"), own}
	read := map[string][]engine.ContainerInfo{"brine": {own}, "proxy": {list[0]}, "web": {list[1]}, "engine": {socket}, "tunnel": {list[3]}}
	h := &Handler{Deps: Deps{EngineAddress: "tcp://socket-proxy:2375", Agent: agent.NewLocalAgent(hosttest.NewEngine("d", list...), nil)}}

	needed := func(host, peer string) []string {
		var out []string
		next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			found, lost, err := h.needed(r, host, read)
			if err != nil {
				out = []string{err.Error()}
				return
			}
			out = slices.Sorted(maps.Keys(found))
			if lost {
				out = append(out, "no proxy")
			}
		})
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = peer + ":1234"
		auth.TrustProxies([]netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}, next).ServeHTTP(httptest.NewRecorder(), r)
		return out
	}
	if got := needed(hostdeploy.LocalHost, "172.18.0.5"); !slices.Equal(got, []string{"brine", "engine", "proxy", "tunnel"}) {
		t.Errorf("through the proxy: %v", got)
	}
	// One that is not a trusted proxy is nobody Brine needs.
	if got := needed(hostdeploy.LocalHost, "172.19.0.2"); !slices.Equal(got, []string{"brine", "engine", "tunnel"}) {
		t.Errorf("without a proxy: %v", got)
	}
	// On a paired host the agent's container shares a network too.
	if got := needed("h1", "172.18.0.5"); !slices.Equal(got, []string{"brine", "tunnel"}) {
		t.Errorf("a paired host: %v", got)
	}

	// A proxy that none of the containers is: one on the host's network, say.
	if got := needed(hostdeploy.LocalHost, "172.18.0.9"); !slices.Equal(got, []string{"brine", "engine", "tunnel", "no proxy"}) {
		t.Errorf("a proxy that is not found: %v", got)
	}
	// A proxy in another container's network has that container's address, also
	// where that one belongs to no stack.
	gateway := at("gateway", "172.18.0.9")
	h.Agent = agent.NewLocalAgent(hosttest.NewEngine("d", append(list, gateway)...), nil)
	read["front"], read[""] = []engine.ContainerInfo{{ID: "inner", Name: "inner", State: "running", NetworkOf: "gateway"}}, []engine.ContainerInfo{gateway}
	if got := needed(hostdeploy.LocalHost, "172.18.0.9"); !slices.Equal(got, []string{"brine", "engine", "front", "tunnel"}) {
		t.Errorf("a proxy in another's network: %v", got)
	}

	// A container that has to be looked at and cannot be is not "not the proxy".
	unread := []string{errUnread.Error()}
	read["web"] = []engine.ContainerInfo{{ID: "vanished", Name: "web-1", State: "running"}}
	if got := needed(hostdeploy.LocalHost, "172.18.0.5"); !slices.Equal(got, unread) {
		t.Errorf("a container that cannot be inspected: %v", got)
	}
}

// What acts by itself on a stack stopped for maintenance says so where it says
// why it did nothing.
func TestMaintenanceSaysWhyNothingWasDone(t *testing.T) {
	t.Parallel()
	if got := routineReason(webhooks.ReasonMaintenance); got != "stopped for maintenance" {
		t.Errorf("a routine: %q", got)
	}
	auto := autoStatus{deploys.AutoDeployStatus{State: "maintenance"}}
	if auto.Label() != "Stopped for maintenance" || auto.Tone() != "info" {
		t.Errorf("Git auto-deploy: %q, %q", auto.Label(), auto.Tone())
	}
}

// Dismiss asks first while there are stacks to forget, and not to clear a report.
func TestDismissAsksWhileStacksAreListed(t *testing.T) {
	t.Parallel()
	bar := maintenanceBar{Host: "h1", May: true, Stopped: 3, At: time.Now()}
	out := renderPart(t, "ui/host-maintenance", bar)
	if !strings.Contains(out, `data-confirm="Forget which 3 stacks to bring back? They stay stopped."`) || !strings.Contains(out, "ui-alert-under") ||
		strings.Index(out, "host-maintenance-dismiss") < strings.Index(out, "host-bring-back") {
		t.Error(out)
	}
	bar.Stopped, bar.Report, bar.Short = 0, "Not stopped", []leftStack{{"web", "disk full"}}
	if out = renderPart(t, "ui/host-maintenance", bar); strings.Contains(out, "data-confirm") || !strings.Contains(out, "host-maintenance-dismiss") {
		t.Error(out)
	}
}

// The confirmation says where the proxy it came through is not among what it
// would leave running, and nothing otherwise.
func TestStopAllSaysThatTheProxyWasNotFound(t *testing.T) {
	t.Parallel()
	data := struct {
		Host, CSRF, Problem string
		stopPlan
	}{Host: "local"}
	if out := renderPart(t, "ui/host-stop-all", data); strings.Contains(out, "proxy") {
		t.Error(out)
	}
	data.NoProxy = true
	if out := renderPart(t, "ui/host-stop-all", data); !strings.Contains(out, "data-no-proxy") || !strings.Contains(out, "proxy was not found here") {
		t.Error(out)
	}
}
