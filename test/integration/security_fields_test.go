//go:build integration

package integration

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f processFixture) status(t *testing.T, field string) string {
	t.Helper()
	return f.exec(t, fmt.Sprintf("grep '^%s:' /proc/self/status | cut -f2", field))
}

func TestDillSecurityFields(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-security-%d", env.engine, time.Now().UnixNano())}
	cleanupStack(t, bin, f.cfg, f.stack)
	plan := func() string { return runDill(t, false, bin, "-f", f.cfg, "plan", "--format", "json") }

	// Drop everything, add one capability back, and forbid privilege gain.
	f.write(t, `
      capDrop { "ALL" }
      capAdd { "NET_BIND_SERVICE" }
      noNewPrivileges = true`)
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	inspect := func(format string) string {
		return runEngine(t, env.engine, "inspect", "--format", format, f.stack+"_app")
	}
	// Docker reports the request as given. Podman expands "ALL" into the list of
	// default capabilities it dropped, so the runtime check below is the evidence.
	if drop := inspect("{{json .HostConfig.CapDrop}}"); env.engine == "docker" && !strings.Contains(drop, "ALL") {
		t.Fatalf("CapDrop = %s", drop)
	}
	if opts := inspect("{{json .HostConfig.SecurityOpt}}"); !strings.Contains(opts, "no-new-privileges") {
		t.Fatalf("SecurityOpt = %s", opts)
	}
	// Runtime evidence from inside the container, not only inspect.
	if bnd := f.status(t, "CapBnd"); strings.TrimLeft(bnd, "0") != "400" {
		t.Fatalf("CapBnd = %q, want only NET_BIND_SERVICE (0x400)", bnd)
	}
	if nnp := f.status(t, "NoNewPrivs"); nnp != "1" {
		t.Fatalf("NoNewPrivs = %q", nnp)
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Changing capDrop shows in the plan and replaces the container.
	first := f.containerID(t)
	f.write(t, `
      capDrop { "NET_RAW"; "MKNOD" }
      noNewPrivileges = true`)
	// Podman's inspect cannot be compared with capDrop, so only the config hash shows it there.
	wantDrift := `"capDrop"`
	if env.engine == "podman" {
		wantDrift = `"config_hash"`
	}
	if out := plan(); !strings.Contains(out, wantDrift) {
		t.Fatalf("expected %s drift: %s", wantDrift, out)
	}
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	second := f.containerID(t)
	if second == first || (env.engine == "docker" && !strings.Contains(inspect("{{json .HostConfig.CapDrop}}"), "NET_RAW")) {
		t.Fatalf("capDrop change not applied: %s -> %s", first, second)
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Changing noNewPrivileges shows in the plan and replaces the container.
	f.write(t, `capDrop { "NET_RAW"; "MKNOD" }`)
	if out := plan(); !strings.Contains(out, `"noNewPrivileges"`) {
		t.Fatalf("expected noNewPrivileges drift: %s", out)
	}
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	third := f.containerID(t)
	if third == second || f.status(t, "NoNewPrivs") != "0" {
		t.Fatalf("noNewPrivileges change not applied: %s -> %s", second, third)
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Host PID namespace needs --allow-privileged: without it nothing changes.
	f.write(t, `
      capDrop { "NET_RAW"; "MKNOD" }
      pidMode = "host"`)
	if out := plan(); !strings.Contains(out, `"pidMode"`) {
		t.Fatalf("expected pidMode drift: %s", out)
	}
	out, err := exec.Command(bin, "-f", f.cfg, "--timeout", testTimeout(), "up").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "--allow-privileged") || !strings.Contains(string(out), "pidMode") {
		t.Fatalf("host pidMode accepted without authorization: %v\n%s", err, out)
	}
	if f.containerID(t) != third {
		t.Fatal("denied deployment replaced the container")
	}

	// Removing every field replaces the container once and settles.
	f.write(t, "")
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	if f.containerID(t) == third || strings.Contains(inspect("{{json .HostConfig.CapDrop}}"), "NET_RAW") {
		t.Fatal("fields not removed")
	}
	assertNoopPlan(t, bin, f.cfg, 1)
}
