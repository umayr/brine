//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// ownerStack is a stack whose services can use one another's network, and the
// order in which the engine says its containers were removed.
type ownerStack struct {
	t                            *testing.T
	engine, stack, root, bin, fi string
}

func newOwnerStack(t *testing.T) *ownerStack {
	env := integrationEnv(t)
	root := repoRoot(t)
	s := &ownerStack{t: t, engine: env.engine, root: root, bin: dillBinary(t, root),
		stack: fmt.Sprintf("dillowner%d", time.Now().UnixNano()), fi: filepath.Join(t.TempDir(), "compose.pkl")}
	cleanupStack(t, s.bin, s.fi, s.stack)
	return s
}

// write makes the recipe. Each service is its name and what it sets beside the
// image and the command.
func (s *ownerStack) write(services ...[2]string) {
	s.t.Helper()
	body := fmt.Sprintf("amends %q\nconfig { name = %q; engine = %q; services {\n", filepath.Join(s.root, "dill.pkl"), s.stack, s.engine)
	for _, svc := range services {
		body += fmt.Sprintf("[%q] { image = \"docker.io/library/busybox:1.36\"; command = List(\"sh\", \"-c\", \"trap 'exit 0' TERM; while true; do sleep 1; done\"); %s }\n", svc[0], svc[1])
	}
	if err := os.WriteFile(s.fi, []byte(body+"} }\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *ownerStack) dill(args ...string) (string, error) {
	out, err := exec.Command(s.bin, append([]string{"-f", s.fi}, args...)...).CombinedOutput()
	s.t.Logf("dill %s: %v\n%s", strings.Join(args, " "), err, out)
	return string(out), err
}

func (s *ownerStack) id(service string) string {
	s.t.Helper()
	return runEngine(s.t, s.engine, "inspect", "--format", "{{.Id}}", s.stack+"_"+service)
}

func (s *ownerStack) has(service string) bool {
	s.t.Helper()
	return slices.Contains(strings.Fields(stackContainerNames(s.t, s.engine, s.stack)), s.stack+"_"+service)
}

// removed lists the services whose containers were removed since then, in the
// order the engine removed them.
func (s *ownerStack) removed(since time.Time) []string {
	s.t.Helper()
	event, format := "event=destroy", "{{.Actor.Attributes.name}}"
	args := []string{"events", "--since", since.Format(time.RFC3339Nano), "--until", time.Now().Format(time.RFC3339Nano)}
	if s.engine == "podman" {
		event, format = "event=remove", "{{.Name}}"
		args = append(args, "--stream=false")
	}
	args = append(args, "--filter", "type=container", "--filter", event, "--filter", "label=dill.stack="+s.stack, "--format", format)
	var out []string
	for _, name := range strings.Fields(runEngine(s.t, s.engine, args...)) {
		if service, ok := strings.CutPrefix(name, s.stack+"_"); ok {
			out = append(out, service)
		}
	}
	return out
}

// before requires that the engine removed the consumer, and then the owner.
func (s *ownerStack) before(since time.Time, consumer, owner string) {
	s.t.Helper()
	got := s.removed(since)
	c, o := slices.Index(got, consumer), slices.Index(got, owner)
	if c < 0 || o < 0 || c > o {
		s.t.Fatalf("removed %v, want %s before %s", got, consumer, owner)
	}
}

func TestNetworkOwnerPrunedRealEngine(t *testing.T) {
	s := newOwnerStack(t)
	s.write([2]string{"vpn", ""}, [2]string{"web", `networkOwner = "vpn"`})
	if _, err := s.dill("--timeout", testTimeout(), "up"); err != nil {
		t.Fatal(err)
	}
	old := s.id("web")
	s.write([2]string{"web", ""})
	since := time.Now()
	if _, err := s.dill("--timeout", testTimeout(), "up", "--prune"); err != nil {
		t.Fatal(err)
	}
	s.before(since, "web", "vpn")
	if s.has("vpn") || s.id("web") == old {
		t.Fatalf("the owner is left, or its consumer was not replaced: %s", stackContainerNames(t, s.engine, s.stack))
	}
	if links := runEngine(t, s.engine, "exec", s.stack+"_web", "ls", "/sys/class/net"); links == "lo" {
		t.Fatal("web has no network")
	}
}

// The recipe no longer names web, which still runs on vpn's network. It has an
// edge, so it orders the removal.
func TestNetworkOwnerUndeclaredRemovedRealEngine(t *testing.T) {
	s := newOwnerStack(t)
	db, vpn := [2]string{"db", ""}, [2]string{"vpn", `dependsOn { new Dependency { service = "db" } }`}
	up := func() {
		t.Helper()
		s.write(db, vpn, [2]string{"web", `networkOwner = "vpn"`})
		if _, err := s.dill("--timeout", testTimeout(), "up"); err != nil {
			t.Fatal(err)
		}
		s.write(db, vpn)
	}

	up()
	// A container that is not the stack's stops the down before it changes
	// anything.
	foreign := s.stack + "-foreign"
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(s.engine), "rm", "-f", foreign).Run() })
	runEngine(t, s.engine, "run", "-d", "--name", foreign, "--network", "container:"+s.stack+"_vpn", "docker.io/library/busybox:1.36", "sleep", "600")
	ids := []string{s.id("db"), s.id("vpn"), s.id("web")}
	out, err := s.dill("down")
	if err == nil || !strings.Contains(out, foreign) || !strings.Contains(out, "does not belong") {
		t.Fatalf("down with a foreign consumer: %v %s", err, out)
	}
	for i, service := range []string{"db", "vpn", "web"} {
		if s.id(service) != ids[i] || containerState(t, s.engine, s.stack+"_"+service) != "running" {
			t.Fatalf("a refused down changed %s", service)
		}
	}
	runEngine(t, s.engine, "rm", "-f", foreign)

	out, err = s.dill("--dry-run", "down")
	web, owner, last := strings.Index(out, s.stack+"_web"), strings.Index(out, s.stack+"_vpn"), strings.Index(out, s.stack+"_db")
	if err != nil || web < 0 || owner < web || last < owner {
		t.Fatalf("dry run does not list web, vpn, db: %v %s", err, out)
	}

	since := time.Now()
	if _, err := s.dill("down"); err != nil {
		t.Fatal(err)
	}
	s.before(since, "web", "vpn")
	s.before(since, "vpn", "db")

	// rm leaves web, which runs, so it keeps the stopped owner too.
	up()
	runEngine(t, s.engine, "stop", s.stack+"_vpn")
	out, err = s.dill("rm", "--yes")
	if err == nil || !strings.Contains(out, `retaining prerequisite "vpn"`) || !s.has("vpn") || !s.has("web") {
		t.Fatalf("rm did not keep the owner of a running consumer: %v %s", err, stackContainerNames(t, s.engine, s.stack))
	}
	runEngine(t, s.engine, "stop", s.stack+"_web")
	runEngine(t, s.engine, "stop", s.stack+"_db")
	since = time.Now()
	if _, err := s.dill("rm", "--yes"); err != nil {
		t.Fatal(err)
	}
	s.before(since, "web", "vpn")
	s.before(since, "vpn", "db")
}
