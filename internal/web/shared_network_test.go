package web

import (
	"testing"

	"github.com/umayr/brine/internal/engine"
)

// A restart asks first only where it takes others with it.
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
}
