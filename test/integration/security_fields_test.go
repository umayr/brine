//go:build integration

package integration

import (
	"encoding/json"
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
      capAdd { "NET_ADMIN" }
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
	if bnd := f.status(t, "CapBnd"); strings.TrimLeft(bnd, "0") != "1000" {
		t.Fatalf("CapBnd = %q, want only NET_ADMIN (0x1000)", bnd)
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
	if out := plan(); !strings.Contains(out, `"capDrop"`) {
		t.Fatalf("expected capDrop drift: %s", out)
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

// A container that keeps Dill's labels, config hash included, but was recreated
// by hand with other capabilities shows field drift on both engines.
func TestDillCapabilityHostDrift(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-capdrift-%d", env.engine, time.Now().UnixNano())}
	cleanupStack(t, bin, f.cfg, f.stack)
	name := f.stack + "_app"
	inspect := func(format string) string {
		return runEngine(t, env.engine, "inspect", "--format", format, name)
	}

	for _, tc := range []struct {
		body          string
		same, changed []string // engine flags equivalent to body, and not
		field         string
	}{
		{`capDrop { "CHOWN" }`, []string{"--cap-drop", "CHOWN"}, []string{"--cap-drop", "KILL"}, "capDrop"},
		{`capDrop { "CHOWN" }`, []string{"--cap-drop", "CHOWN"}, nil, "capDrop"},
		{`capDrop { "ALL" }; capAdd { "CHOWN"; "NET_ADMIN" }`,
			[]string{"--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "NET_ADMIN"},
			[]string{"--cap-drop", "ALL", "--cap-add", "NET_ADMIN"}, "capAdd"},
	} {
		f.write(t, tc.body)
		runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
		assertNoopPlan(t, bin, f.cfg, 1)
		if env.engine == "podman" { // the source of the adapter's unit test payloads
			t.Logf("%s: %s", tc.body, inspect(`{"BoundingCaps":{{json .BoundingCaps}},"CapAdd":{{json .HostConfig.CapAdd}},"CapDrop":{{json .HostConfig.CapDrop}}}`))
		}

		var labels map[string]string
		if err := json.Unmarshal([]byte(inspect("{{json .Config.Labels}}")), &labels); err != nil {
			t.Fatal(err)
		}
		recreate := func(flags []string) string {
			runEngine(t, env.engine, "rm", "-f", name)
			args := []string{"run", "-d", "--name", name, "--network", f.stack, "--network-alias", "app"}
			for k, v := range labels {
				args = append(args, "--label", k+"="+v)
			}
			args = append(append(args, flags...), "--stop-timeout", "1", "docker.io/library/busybox:1.36", "sleep", "300")
			runEngine(t, env.engine, args...)
			return runDill(t, false, bin, "-f", f.cfg, "plan", "--format", "json")
		}
		if out := recreate(tc.same); strings.Contains(out, `"capDrop"`) || strings.Contains(out, `"capAdd"`) {
			t.Fatalf("%s: equivalent container reports capability drift: %s", tc.body, out)
		}
		out := recreate(tc.changed)
		if !strings.Contains(out, `"`+tc.field+`"`) || strings.Contains(out, `"config_hash"`) {
			t.Fatalf("%s: expected only inspected %s drift for %v: %s", tc.body, tc.field, tc.changed, out)
		}
		runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
		assertNoopPlan(t, bin, f.cfg, 1)
	}
}
