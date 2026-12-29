package core

import (
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestSavedAsRunning(t *testing.T) {
	stopped, running := &config.Snapshot{}, &config.Snapshot{SaveWhile: "running"}
	for _, test := range []struct {
		state, policy string
		stop, while   bool
	}{
		{"running", "no", true, true},
		{"restarting", "always", true, false}, // it writes unless it is stopped
		{"stopped", "always", true, false},    // Podman, about to restart it
		{"stopped", "no", false, false},
		{"exited", "always", false, false},
		{"paused", "always", false, false},
		{"created", "no", false, false},
	} {
		if got := SavedAsRunning(stopped, test.state, test.policy); got != test.stop {
			t.Errorf("%s %s: stopped for its save %v", test.state, test.policy, got)
		}
		if got := SavedAsRunning(running, test.state, test.policy); got != test.while {
			t.Errorf("%s %s: saved while running %v", test.state, test.policy, got)
		}
	}
}
