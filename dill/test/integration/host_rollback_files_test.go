//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// An Up with Rollback that changes a bound file puts the previous file back
// with the previous container when the new one fails its health check, and a
// recover does the same after a killed one. Data the containers wrote stays.
func TestHostRollbackBoundFile(t *testing.T) {
	f := newApplyFixture(t)
	bindRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Each start notes the file it read in the data folder.
	f.recipe(map[string]string{"web": `image = "` + applyImage + `"; pullPolicy = "missing"
  command = List("sh", "-c", "cat /etc/app.conf >> /data/log; trap 'exit 0' TERM; while true; do sleep 1; done")
  healthcheck { test = new ExecTest { argv { "grep"; "-q"; "good"; "/etc/app.conf" } }; interval = 1.s; timeout = 5.s; retries = 2 }
  mounts { new BindMount { source = "./app.conf"; target = "/etc/app.conf"; readOnly = true } new BindMount { source = "./data"; target = "/data" } }`})
	project := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.root, "app.conf"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	delivered := filepath.Join(bindRoot, "app.conf")
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	r := f.request()
	r.Recipe.BindRoot, r.Recipe.ShipBinds, r.Rollback = bindRoot, true, true
	container := func() string {
		return runEngine(t, f.env, "inspect", "--format", "{{.Id}} {{.State.Running}}", f.stack+"_web")
	}
	inside := func() string { return runEngine(t, f.env, "exec", f.stack+"_web", "cat", "/etc/app.conf") }

	project("good one\n")
	if res, err := f.apply(r, f.plan(r)); err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	first := container()
	// Still Dill's file, with an owner and a mode of its own.
	owner := -1
	if os.Geteuid() == 0 {
		owner = 12345
		if err := os.Chown(delivered, owner, owner); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(delivered, 0o640); err != nil {
		t.Fatal(err)
	}
	previous := func(what string) {
		t.Helper()
		if got := read(delivered); got != "good one\n" {
			t.Fatalf("%s: the file is %q", what, got)
		}
		info, err := os.Stat(delivered)
		if err != nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("%s: mode %v %v", what, info.Mode(), err)
		}
		if st := info.Sys().(*syscall.Stat_t); owner >= 0 && (int(st.Uid) != owner || int(st.Gid) != owner) {
			t.Fatalf("%s: owner %d:%d", what, st.Uid, st.Gid)
		}
		if got := container(); got != first {
			t.Fatalf("%s: container %s, was %s", what, got, first)
		}
		if got := inside(); got != "good one" {
			t.Fatalf("%s: the container reads %q", what, got)
		}
	}

	// The new version fails its health check.
	project("bad two\n")
	reviewed := f.plan(r)
	var recreate, update bool
	for _, c := range reviewed.Changes {
		recreate = recreate || c.Resource.Kind == host.Container && c.Verb == host.VerbRecreate
		update = update || c.Resource.Kind == host.File && c.Verb == host.VerbUpdate
	}
	if !recreate || !update {
		t.Fatalf("plan: %+v", reviewed.Changes)
	}
	res, err := f.apply(r, reviewed)
	if reasonOf(t, err) != host.ReasonUnhealthy || res.Outcome != host.OutcomeFailed {
		t.Fatal("unhealthy:", err, failureDetail(err), res)
	}
	previous("after the failed update")
	for _, item := range res.Resources {
		if (item.Resource.Kind == host.File || item.Resource.Kind == host.Container) && item.State != host.ResourceRestored {
			t.Fatalf("%s %s is %s: %s", item.Resource.Kind, item.Resource.Name, item.State, item.Detail)
		}
	}
	// What both versions wrote is there, and the old container read the old
	// file when it started again.
	if got := read(filepath.Join(bindRoot, "data", "log")); got != "good one\nbad two\ngood one\n" {
		t.Fatalf("data: %q", got)
	}

	// The same update, killed once the files are written.
	host.InjectApplyHook(func(point string) {
		if point == "shipped" {
			panic(point)
		}
	})
	res, _ = f.apply(r, f.plan(r))
	host.InjectApplyHook(nil)
	if res.Outcome != host.OutcomeUnknown || read(delivered) != "bad two\n" {
		t.Fatal("not killed after the files:", res.Outcome, read(delivered))
	}
	if _, err := f.h.Acknowledge(f.ctx, res.RequestID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.Plan(f.ctx, r); reasonOf(t, err) != host.ReasonUpdateInterrupted {
		t.Fatal("planned over kept files:", err)
	}
	back := host.Request{Action: host.Recover, Stack: f.stack, Recover: host.RecoverPrevious, Timeout: r.Timeout}
	if res, err := f.apply(back, f.plan(back)); err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	previous("after the recover")
	if got := read(filepath.Join(bindRoot, "data", "log")); got != "good one\nbad two\ngood one\ngood one\n" {
		t.Fatalf("data: %q", got)
	}

	// A version that works replaces both.
	project("good three\n")
	if res, err := f.apply(r, f.plan(r)); err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	if got := container(); strings.Fields(got)[0] == strings.Fields(first)[0] || read(delivered) != "good three\n" || inside() != "good three" {
		t.Fatal("after the good update:", got, read(delivered), inside())
	}
	for _, c := range f.plan(r).Changes {
		if c.Verb != host.VerbNone {
			t.Fatalf("an unchanged stack plans %s %s", c.Verb, c.Resource.Name)
		}
	}
}
