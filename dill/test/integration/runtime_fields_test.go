//go:build integration

package integration

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The stop, ulimit, sysctl, terminal, shared memory and DNS fields take effect
// in the container, do not drift while unchanged, and show in plan when changed.
func TestDillRuntimeFields(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-runtime-%d", env.engine, time.Now().UnixNano())}
	cleanupStack(t, bin, f.cfg, f.stack)

	// The process ignores its stop signal, so a stop lasts the whole grace period.
	fields := func(signal string, grace, nofile int, somaxconn string, shm int, domain string) string {
		return fmt.Sprintf(`
      entrypoint = List("sh", "-c", "trap 'echo got-stop-signal' USR1; echo ready; while true; do sleep 1; done")
      stopSignal = "%s"
      stopGracePeriod = %d.s
      ulimits { ["nofile"] = new Ulimit { soft = %d; hard = 2048 }; ["core"] = 0 }
      sysctls { ["net.core.somaxconn"] = "%s"; ["kernel.shm_rmid_forced"] = "1" }
      tty = true
      stdinOpen = true
      shmSize = %d.mib
      dns { "192.0.2.53" }
      dnsSearch { "%s" }
      dnsOptions { "ndots:2" }`, signal, grace, nofile, somaxconn, shm, domain)
	}
	up := func() {
		t.Helper()
		runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	}
	plan := func() string {
		t.Helper()
		return runDill(t, false, bin, "-f", f.cfg, "plan")
	}
	unchanged := func() {
		t.Helper()
		id := f.containerID(t)
		if out := plan(); !strings.Contains(out, "0 to create, 0 to recreate") {
			t.Fatalf("unchanged configuration drifted:\n%s", out)
		}
		up()
		if got := f.containerID(t); got != id {
			t.Fatalf("unchanged configuration replaced the container: %s -> %s", id, got)
		}
	}
	inside := func(script, want string) {
		t.Helper()
		if got := strings.TrimSpace(f.exec(t, script)); got != want {
			t.Errorf("%s = %q, want %q", script, got, want)
		}
	}

	f.write(t, fields("SIGUSR1", 3, 1024, "1234", 32, "example.test"))
	up()
	inside("ulimit -Sn; ulimit -Hn; ulimit -c", "1024\n2048\n0")
	inside("cat /proc/sys/net/core/somaxconn /proc/sys/kernel/shm_rmid_forced", "1234\n1")
	inside("df -k /dev/shm | awk 'NR==2 {print $2}'", "32768")
	inside("grep -c -e '^search .*example.test' -e '^options .*ndots:2' /etc/resolv.conf", "2")
	inside("readlink /proc/1/fd/0 | grep -c -e pts -e console", "1")
	unchanged()

	// A changed definition is reported field by field. Podman does not report
	// sysctls: there the change is in the configuration hash alone, which the
	// text leaves out beside the other fields, and the up below still applies it.
	f.write(t, fields("SIGUSR1", 4, 1000, "4321", 16, "other.test"))
	out := plan()
	want := []string{"stopGracePeriod", "ulimits.nofile", "shmSize", "dnsSearch"}
	if env.engine == "docker" {
		want = append(want, "sysctls.net.core.somaxconn")
	}
	if strings.Contains(out, "config_hash") {
		t.Errorf("plan shows the raw hashes beside other fields:\n%s", out)
	}
	for _, field := range want {
		if !strings.Contains(out, field) {
			t.Errorf("plan does not show %s:\n%s", field, out)
		}
	}
	up()
	inside("ulimit -Sn; cat /proc/sys/net/core/somaxconn", "1000\n4321")
	unchanged()

	// Stopping sends the configured signal and waits the configured period.
	start := time.Now()
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "stop")
	if elapsed := time.Since(start); elapsed < 4*time.Second {
		t.Errorf("stop took %s, want at least the 4s grace period", elapsed)
	}
	// Logs of a terminal container are one raw stream.
	if out := runDill(t, true, bin, "-f", f.cfg, "logs", "app"); !strings.Contains(out, "ready") || !strings.Contains(out, "got-stop-signal") {
		t.Errorf("logs = %q", out)
	}

	// Removing the fields replaces the container, and the result is stable.
	f.write(t, "")
	up()
	// The default size differs between engines.
	if got := strings.TrimSpace(f.exec(t, "df -k /dev/shm | awk 'NR==2 {print $2}'")); got == "16384" {
		t.Errorf("/dev/shm kept the removed size: %s KiB", got)
	}
	unchanged()
}
