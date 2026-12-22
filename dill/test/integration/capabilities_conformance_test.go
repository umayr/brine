//go:build integration

package integration

import (
	"encoding/json"
	"strings"
	"testing"
)

// Rejection of unsupported requests is in the preflight failure matrix.
func TestConformanceCapabilityDiscovery(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	out := runDill(t, true, bin, "--engine", env.engine, "caps")
	var caps struct {
		Engine      string   `json:"engine"`
		Devices     bool     `json:"devices"`
		Unpublished bool     `json:"unpublishedPorts"`
		Modes       []string `json:"networkModes"`
	}
	if err := json.Unmarshal([]byte(out), &caps); err != nil {
		t.Fatalf("discovery JSON: %v: %s", err, out)
	}
	if caps.Engine != env.engine || caps.Devices != (env.engine == "docker") || caps.Unpublished != (env.engine == "docker") {
		t.Fatalf("unexpected adapter capabilities: %s", out)
	}
	want := "host,none"
	if env.engine == "docker" {
		want = ""
	}
	if strings.Join(caps.Modes, ",") != want {
		t.Fatalf("unexpected %s modes: %s", env.engine, out)
	}
}
