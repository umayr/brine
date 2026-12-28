package web

import (
	"testing"

	"github.com/umayr/brine/internal/engine"
)

// A restart asks first only where it takes others with it, and one that lost
// its network needs attention however it ended.
func TestSharedNetworkInThePages(t *testing.T) {
	t.Parallel()
	of := func(id, state, shares string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: id, Stack: "app", State: state, NetworkOf: shares, Labels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": id}}
	}
	list := []engine.ContainerInfo{of("vpn", "running", ""), of("indexer", "running", "vpn"), of("downloader", "running", "vpn"), of("off", "exited", "vpn")}
	if got, want := restartQuestion(list, list[0]), "Restart vpn? downloader and indexer use its network and are restarted after it."; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := restartQuestion(list, list[1]); got != "" {
		t.Errorf("asked of one that nothing shares: %q", got)
	}
	// Ended as a stop does, or running: neither is fine.
	for _, c := range []engine.ContainerInfo{{State: "exited", Status: "Exited (0) 1 minute ago"}, {State: "running"}} {
		c.CutOff = engine.CutOffDue
		if got := classifyContainer(c); got.Label != "No network" || !got.Problem() {
			t.Errorf("%s: %+v", c.State, got)
		}
		if _, level, words := containerSays(c); level != levelWrong || words != "no network" {
			t.Errorf("%s: %q %q", c.State, level, words)
		}
	}
}
