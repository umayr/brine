//go:build integration

package integration

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// slowStop takes some seconds to stop.
const slowStop = `image = "docker.io/library/busybox:1.36"; pullPolicy = "missing"; command { "sh"; "-c"; "trap 'sleep 3; exit 0' TERM; while true; do sleep 1; done" }; environment { ["V"] = "%s" }`

// What a deploy or restart has stopped runs again, whatever ends it meanwhile:
// another service that cannot start, or SIGTERM.
func TestCutShortLeavesNothingDown(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	taken, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).Port

	for name, tc := range map[string]struct {
		args     []string
		before   string // services besides b, as Pkl
		after    string // and those the second command adds
		signal   string // the output SIGTERM is sent at, or none
		services []string
		old      bool // the first containers are the ones that run
	}{
		"another service fails": {args: []string{"up"}, services: []string{"b"},
			after: fmt.Sprintf(`["a"] { image = "docker.io/library/busybox:1.36"; restart = "no"; command { "sleep"; "1000" }; ports { ["web"] { target = 80; published = %d } } }`, port)},
		"cancelled":                {args: []string{"up"}, signal: "stopping", services: []string{"b"}},
		"cancelled, with rollback": {args: []string{"up", "--rollback"}, signal: "stopping", services: []string{"b"}, old: true},
		"cancelled, shared network": {args: []string{"up"}, signal: "stopping", services: []string{"b", "web"},
			before: `["web"] { ` + fmt.Sprintf(slowStop, "1") + `; network { service = "b" } }`},
		"restart cancelled": {args: []string{"restart"}, signal: "waiting", services: []string{"b"}, old: true},
	} {
		t.Run(name, func(t *testing.T) {
			stack := fmt.Sprintf("dill-cut-%d", time.Now().UnixNano())
			cfg := filepath.Join(t.TempDir(), "compose.pkl")
			write := func(version, more string) {
				t.Helper()
				body := fmt.Sprintf("amends %q\nname = %q; engine = %q; services {\n[\"b\"] { %s }\n%s\n%s\n}\n",
					filepath.Join(root, "dill.pkl"), stack, env.engine, fmt.Sprintf(slowStop, version), tc.before, more)
				if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("1", "")
			cleanupStack(t, bin, cfg, stack)
			runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
			id := func(service string) string {
				return runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_"+service)
			}
			ids := map[string]string{}
			for _, s := range tc.services {
				ids[s] = id(s)
			}
			if tc.args[0] == "up" {
				write("2", tc.after)
			}
			args := append([]string{"-f", cfg, "--timeout", testTimeout()}, tc.args...)
			switch tc.signal {
			case "":
				if out, err := exec.Command(bin, args...).CombinedOutput(); err == nil {
					t.Fatalf("it succeeded\n%s", out)
				}
			case "waiting": // a restart says nothing while it stops
				cmd := exec.Command(bin, args...)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Second)
				_ = cmd.Process.Signal(os.Interrupt)
				if err := cmd.Wait(); err == nil {
					t.Fatal("it succeeded")
				}
			default:
				if _, err := startAndTerminate(t, bin, tc.signal, args...); err == nil {
					t.Fatal("it succeeded")
				}
			}
			// Longer than a stop: the engine finishes one Dill has left.
			time.Sleep(4 * time.Second)
			for _, s := range tc.services {
				if state := containerState(t, env.engine, stack+"_"+s); state != "running" {
					t.Errorf("%s is %s", s, state)
				}
				if same := id(s) == ids[s]; same != tc.old {
					t.Errorf("%s has its first container: %v", s, same)
				}
			}
			if left := stackContainerNames(t, env.engine, stack); strings.Contains(left, "dill-previous") {
				t.Error(left)
			}
		})
	}
}
