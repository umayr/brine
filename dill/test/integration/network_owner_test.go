//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNetworkOwnerRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dillnet%d", time.Now().UnixNano())
	file := filepath.Join(t.TempDir(), "compose.pkl")
	cleanupStack(t, bin, file, stack)
	write := func(duration string) {
		t.Helper()
		body := fmt.Sprintf("amends %q\nname = %q; engine = %q; services {\n[\"vpn\"] { image = \"docker.io/library/busybox:1.36\"; restart = \"no\"; containerName = \"%s-vpn-owner\"; command { \"sh\"; \"-c\"; \"trap 'exit 0' TERM; while true; do sleep 1; done # %s\" } }\n[\"web\"] { image = \"docker.io/library/busybox:1.36\"; restart = \"no\"; network { service = \"vpn\" }; command { \"sh\"; \"-c\"; \"trap 'exit 0' TERM; while true; do sleep 1; done\" } }\n[\"worker\"] { image = \"docker.io/library/busybox:1.36\"; restart = \"no\"; network { service = \"vpn\" }; command { \"sh\"; \"-c\"; \"trap 'exit 0' TERM; while true; do sleep 1; done\" } }\n[\"independent\"] { image = \"docker.io/library/busybox:1.36\"; restart = \"no\"; command { \"sh\"; \"-c\"; \"trap 'exit 0' TERM; while true; do sleep 1; done\" } }\n}\n", filepath.Join(root, "dill.pkl"), stack, env.engine, stack, duration)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	up := func(names ...string) (string, error) {
		args := append([]string{"-f", file, "--timeout", testTimeout(), "up"}, names...)
		out, err := exec.Command(bin, args...).CombinedOutput()
		return string(out), err
	}
	container := func(service string) string {
		if service == "vpn" {
			return stack + "-vpn-owner"
		}
		return stack + "_" + service
	}
	inspect := func(service, format string) string {
		return runEngine(t, env.engine, "inspect", "--format", format, container(service))
	}
	write("300")
	if out, err := up(); err != nil {
		t.Fatalf("initial up: %v %s", err, out)
	}
	ids := map[string]string{}
	for _, service := range []string{"vpn", "web", "worker", "independent"} {
		ids[service] = inspect(service, "{{.Id}}")
	}
	inode := func(service string) string {
		out := runEngine(t, env.engine, "exec", container(service), "readlink", "/proc/self/ns/net")
		return strings.TrimSpace(out)
	}
	old := inode("vpn")
	for _, service := range []string{"web", "worker"} {
		if got := inode(service); got != old {
			t.Fatalf("%s net namespace %s != owner %s", service, got, old)
		}
	}
	if out, err := up(); err != nil {
		t.Fatalf("second up: %v %s", err, out)
	}
	for n, id := range ids {
		if inspect(n, "{{.Id}}") != id {
			t.Fatalf("unchanged namespace participant %q recreated", n)
		}
	}
	write("301")
	if out, err := up("vpn"); err == nil || !strings.Contains(out, "unselected service") {
		t.Fatalf("subset should be refused: %v %s", err, out)
	}
	for service, id := range ids {
		if got := inspect(service, "{{.Id}}"); got != id {
			t.Fatalf("subset mutated %s: %s != %s", service, got, id)
		}
	}
	if out, err := up(); err != nil {
		t.Fatalf("full replacement: %v %s", err, out)
	}
	newOwner := inode("vpn")
	// Once every old participant has gone, Linux may reuse its namespace
	// inode. Compare concurrent namespaces and the engine's immutable binding,
	// not inode numbers across destruction.
	newID := inspect("vpn", "{{.Id}}")
	for _, name := range []string{"web", "worker"} {
		if mode := inspect(name, "{{.HostConfig.NetworkMode}}"); mode != "container:"+newID {
			t.Fatalf("%s bound to %q, not replacement %s", name, mode, newID)
		}
	}
	for _, service := range []string{"vpn", "web", "worker"} {
		if inspect(service, "{{.Id}}") == ids[service] {
			t.Fatalf("%s was not recreated", service)
		}
		if got := inode(service); got != newOwner {
			t.Fatalf("%s net namespace %s != new owner %s", service, got, newOwner)
		}
	}
	if got := inspect("independent", "{{.Id}}"); got != ids["independent"] {
		t.Fatalf("independent service replaced: %s", got)
	}
	runDillDown(t, env.engine, stack, bin, "-f", file, "down")
}
