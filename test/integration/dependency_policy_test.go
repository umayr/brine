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

func TestDependencyPolicyRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dillpolicy%d", time.Now().UnixNano())
	file := filepath.Join(t.TempDir(), "compose.pkl")
	cleanupStack(t, bin, file, stack)
	write := func(services string) {
		t.Helper()
		body := fmt.Sprintf("amends %q\nconfig { name = %q; engine = %q; services {\n%s\n} }\n", filepath.Join(root, "dill.pkl"), stack, env.engine, services)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func(s, field string) string {
		return runEngine(t, env.engine, "inspect", "--format", field, stack+"_"+s)
	}
	up := func(names ...string) (string, error) {
		args := append([]string{"-f", file, "--timeout", testTimeout(), "up"}, names...)
		out, err := exec.Command(bin, args...).CombinedOutput()
		return string(out), err
	}
	const image = `image = "docker.io/library/busybox:1.36"; `
	write(`["job"] { ` + image + `command = List("sh", "-c", "exit 3") }
 ["optional"] { ` + image + `command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); dependsOn { new Dependency {service="job"; condition="completed"; required=false} } }
 ["hard"] { ` + image + `command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); dependsOn { new Dependency {service="job"; condition="completed"} } }`)
	if out, err := up(); err == nil || !strings.Contains(out, "partial deployment") {
		t.Fatalf("expected partial: %v %s", err, out)
	}
	if got := inspect("optional", "{{.State.Running}}"); got != "true" {
		t.Fatalf("optional consumer not running: %s", got)
	}
	if _, err := runEngineRaw(t, env.engine, "inspect", stack+"_hard"); err == nil {
		t.Fatal("blocked consumer created")
	}
	runDillDown(t, env.engine, stack, bin, "-f", file, "down")
	replacement := func(duration string) {
		write(`["owner"] { ` + image + `command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done # ` + duration + `") }
 ["keep"] { ` + image + `command=List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); dependsOn { new Dependency {service="owner"; condition="started"; onReplace="restart"} } }
 ["renew"] { ` + image + `command=List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); dependsOn { new Dependency {service="owner"; condition="started"; onReplace="recreate"} } }`)
	}
	replacement("301")
	if out, err := up(); err != nil {
		t.Fatalf("initial: %v %s", err, out)
	}
	owner, keep, renew, start := inspect("owner", "{{.Id}}"), inspect("keep", "{{.Id}}"), inspect("renew", "{{.Id}}"), inspect("keep", "{{.State.StartedAt}}")
	replacement("302")
	if out, err := up("owner"); err == nil || !strings.Contains(out, "unselected service") || inspect("owner", "{{.Id}}") != owner {
		t.Fatalf("subset not refused before mutation: %v %s", err, out)
	}
	out := runDill(t, false, bin, "-f", file, "plan")
	if !strings.Contains(out, "dependency owner replacement") {
		t.Fatalf("missing reason: %s", out)
	}
	if out, err := up(); err != nil {
		t.Fatalf("replace: %v %s", err, out)
	}
	if inspect("owner", "{{.Id}}") == owner || inspect("renew", "{{.Id}}") == renew || inspect("keep", "{{.Id}}") != keep || inspect("keep", "{{.State.StartedAt}}") == start {
		t.Fatal("wrong replacement or restart identity")
	}
}
