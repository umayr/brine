//go:build integration

package integration

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDillBindPropagationAndHostname checks the engines accept and report a
// bind propagation and a hostname, that the container really sees them, and
// that changing either is a plan diff that replaces the container.
func TestDillBindPropagationAndHostname(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-propagation-%d", env.engine, time.Now().UnixNano())}
	cleanupStack(t, bin, f.cfg, f.stack)
	src := t.TempDir()
	plan := func() string { return runDill(t, false, bin, "-f", f.cfg, "plan", "--format", "json") }
	up := func() { runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up") }
	inspect := func(format string) string {
		return runEngine(t, env.engine, "inspect", "--format", format, f.stack+"_app")
	}
	body := func(propagation, hostname string) string {
		var b strings.Builder
		if hostname != "" {
			fmt.Fprintf(&b, "      hostname = %q\n", hostname)
		}
		p := ""
		if propagation != "" {
			p = fmt.Sprintf("; propagation = %q", propagation)
		}
		fmt.Fprintf(&b, "      mounts { new BindMount { source = %q; target = \"/data\"%s } }", src, p)
		return b.String()
	}

	// rslave is accepted when the host source is on a shared mount, as the CI
	// runners' temp directories are.
	f.write(t, body("rslave", "dill-it-host"))
	up()
	if got := inspect(`{{range .Mounts}}{{.Propagation}}{{end}}`); got != "rslave" {
		t.Fatalf("inspect propagation = %q, want rslave", got)
	}
	if got := inspect(`{{.Config.Hostname}}`); got != "dill-it-host" {
		t.Fatalf("inspect hostname = %q", got)
	}
	if got := f.exec(t, "hostname"); got != "dill-it-host" {
		t.Fatalf("hostname inside the container = %q", got)
	}
	// A slave mount shows its master in the container's mountinfo.
	if got := f.exec(t, `grep ' /data ' /proc/self/mountinfo | grep -c master:`); got != "1" {
		t.Fatalf("/data is not a slave mount in the container: %q", got)
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Changing the propagation shows in the plan and replaces the container.
	first := f.containerID(t)
	f.write(t, body("private", "dill-it-host"))
	if out := plan(); !strings.Contains(out, `volume./data`) || !strings.Contains(out, ":private") {
		t.Fatalf("expected a propagation diff: %s", out)
	}
	up()
	if second := f.containerID(t); second == first {
		t.Fatal("propagation change did not replace the container")
	}
	if got := inspect(`{{range .Mounts}}{{.Propagation}}{{end}}`); got != "private" {
		t.Fatalf("inspect propagation = %q, want private", got)
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Changing the hostname shows in the plan and replaces the container.
	second := f.containerID(t)
	f.write(t, body("private", "dill-it-other"))
	if out := plan(); !strings.Contains(out, `"hostname"`) {
		t.Fatalf("expected a hostname diff: %s", out)
	}
	up()
	if third := f.containerID(t); third == second || f.exec(t, "hostname") != "dill-it-other" {
		t.Fatal("hostname change not applied")
	}
	assertNoopPlan(t, bin, f.cfg, 1)

	// Unset both: the engine default (rprivate, ID hostname) is not drift.
	third := f.containerID(t)
	f.write(t, body("", ""))
	up()
	if f.containerID(t) == third {
		t.Fatal("removing the fields did not replace the container")
	}
	if got := inspect(`{{range .Mounts}}{{.Propagation}}{{end}}`); got != "rprivate" && got != "" {
		t.Fatalf("default propagation reads back as %q", got)
	}
	assertNoopPlan(t, bin, f.cfg, 1)
}
