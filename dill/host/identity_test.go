package host_test

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// Other programs compute the same IDs and check themselves against this file.
// Changing a value changes which engine every stored record belongs to.
func TestEngineIdentity(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/engine_identity.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, DaemonID, GraphRoot, Want string
		Kind                            host.EngineKind
		RootlessUID                     uint32
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatal("no cases", err)
	}
	seen := map[string]bool{}
	for _, c := range cases {
		got, err := host.EngineIdentity(c.Kind, c.DaemonID, c.GraphRoot, c.RootlessUID)
		if err != nil || got != c.Want || seen[got] {
			t.Error(c.Name, got, err)
		}
		seen[got] = true
	}
	for name, c := range map[string]struct {
		kind                host.EngineKind
		daemonID, graphRoot string
		reason              host.Reason
	}{
		"no daemon ID":  {host.Docker, "", "/var/lib/docker", host.ReasonEngineUnavailable},
		"no graph root": {host.Podman, "random", "", host.ReasonEngineUnavailable},
		"unknown kind":  {"other", "id", "/root", host.ReasonInvalidRequest},
		"no kind":       {"", "id", "/root", host.ReasonInvalidRequest},
	} {
		got, err := host.EngineIdentity(c.kind, c.daemonID, c.graphRoot, 0)
		if got != "" {
			t.Error(name, got)
		}
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != c.reason {
			t.Error(name, err)
		}
	}
}
