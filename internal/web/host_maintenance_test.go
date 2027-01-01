package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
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
			out = slices.Sorted(maps.Keys(h.needed(r, host, read)))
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
	if got := needed("h1", "172.18.0.5"); !slices.Equal(got, []string{"brine"}) {
		t.Errorf("a paired host: %v", got)
	}
}
