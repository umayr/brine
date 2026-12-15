//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A diamond wider than the start limit starts prerequisite-first and stops
// dependent-first, for the full stack and for a named subset. The limit itself
// is covered by unit tests; engine timestamps cannot prove it.
func TestDillRealEngineDiamondOrder(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dill-diamond-%s-%d", env.engine, time.Now().UnixNano())
	cfg := filepath.Join(t.TempDir(), "compose.pkl")

	middle := []string{"m1", "m2", "m3", "m4", "m5", "m6"}
	var services strings.Builder
	add := func(name string, deps ...string) {
		fmt.Fprintf(&services, "[%q] { image = \"docker.io/library/busybox:1.36\"; command = List(\"sh\", \"-c\", \"trap 'exit 0' TERM; while true; do sleep 1; done\"); dependsOn {", name)
		for _, dep := range deps {
			fmt.Fprintf(&services, " new Dependency { service = %q };", dep)
		}
		services.WriteString(" } }\n")
	}
	add("base")
	for _, name := range middle {
		add(name, "base")
	}
	add("top", middle...)
	body := fmt.Sprintf("amends %q\nconfig { name = %q; engine = %q; services {\n%s} }\n", filepath.Join(root, "dill.pkl"), stack, env.engine, services.String())
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupStack(t, bin, cfg, stack)

	at := func(service, field string) time.Time {
		var value time.Time
		out := runEngine(t, env.engine, "inspect", "--format", "{{json .State."+field+"}}", stack+"_"+service)
		if err := json.Unmarshal([]byte(out), &value); err != nil {
			t.Fatalf("%s %s %q: %v", service, field, out, err)
		}
		return value
	}
	before := func(field, first, second string) {
		t.Helper()
		if !at(first, field).Before(at(second, field)) {
			t.Fatalf("%s: %s is not before %s", field, first, second)
		}
	}

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	for _, name := range middle {
		before("StartedAt", "base", name)
		before("StartedAt", name, "top")
	}

	// Argument order must not matter, and unnamed services keep running.
	runDill(t, true, bin, "-f", cfg, "stop", "base", "m1", "top")
	before("FinishedAt", "top", "m1")
	before("FinishedAt", "m1", "base")
	if got := containerState(t, env.engine, stack+"_m2"); got != "running" {
		t.Fatalf("unselected m2 state = %q", got)
	}

	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	runDill(t, true, bin, "-f", cfg, "stop")
	for _, name := range middle {
		before("FinishedAt", "top", name)
		before("FinishedAt", name, "base")
	}
}
