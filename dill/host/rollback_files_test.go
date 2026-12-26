//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const rollbackFilesRecipe = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["web"] { image = "busybox"
    mounts {
      new BindMount { source = "./app.conf"; target = "/etc/app.conf" }
      new BindMount { source = "./conf"; target = "/etc/conf" }
    } }
} }
`

// rollbackFilesRig is a deployed stack whose project then changes one bound
// file, adds one and drops one.
func rollbackFilesRig(t *testing.T) *upRig {
	t.Helper()
	r := newUpRig(t, rollbackFilesRecipe, map[string]string{"app/app.conf": "one", "app/conf/old.conf": "old", "app/conf/same.conf": "same"})
	r.up()
	// Still Dill's file: only its mode differs from what Dill gives one.
	if err := os.Chmod(r.delivered("app.conf"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.write("app/app.conf", "two")
	r.write("app/conf/new.conf", "new")
	if err := os.Remove(filepath.Join(r.root, "app/conf/old.conf")); err != nil {
		t.Fatal(err)
	}
	r.rollback = true
	return r
}

func (r *upRig) delivered(name string) string { return filepath.Join(r.bindRoot, "app", name) }

// filesAre checks the delivered files against the first version or the second.
func (r *upRig) filesAre(version string) {
	r.t.Helper()
	want := map[string]string{"app.conf": "one", "conf/old.conf": "old", "conf/same.conf": "same", "conf/new.conf": ""}
	if version == "two" {
		want = map[string]string{"app.conf": "two", "conf/old.conf": "", "conf/same.conf": "same", "conf/new.conf": "new"}
	}
	for name, body := range want {
		data, err := os.ReadFile(r.delivered(name))
		if body == "" && !errors.Is(err, fs.ErrNotExist) || body != "" && string(data) != body {
			r.t.Errorf("%s: %q %v, want %q as of version %s", name, data, err, body, version)
		}
	}
}

// keeps reports whether Dill still holds files for a rollback of the stack.
func (r *upRig) keeps() bool {
	found, _ := filepath.Glob(filepath.Join(r.h.StateDirForTest(), "bindkept", "*", "*"))
	return len(found) > 0
}

// A changed bound file is planned with rollback, and when the new container
// fails, the previous files are back before the previous container starts.
func TestRollbackPutsTheBoundFilesBack(t *testing.T) {
	t.Parallel()
	r := rollbackFilesRig(t)
	old := r.container("web")
	plan, err := r.plan()
	if err != nil {
		t.Fatal("a changed file was refused with rollback: ", err, detailOf(err))
	}
	// Replaced, not restarted: a restart could not be put back.
	if planned(plan, "web") != host.VerbRecreate {
		t.Fatal(plan.Changes)
	}
	// The new container does not start; the previous one does.
	r.engine.refuse = func(method, path string) bool {
		return method == http.MethodPost && strings.HasSuffix(path, "/start") && !strings.Contains(path, old.id)
	}
	res, err := r.apply(plan, 0, "")
	r.engine.refuse = nil
	if err == nil || res.Outcome != host.OutcomeFailed {
		t.Fatal(res.Outcome, res.Reason, err)
	}
	r.filesAre("one")
	if info, err := os.Stat(r.delivered("app.conf")); err != nil || info.Mode().Perm() != 0o600 {
		t.Error("the mode did not come back: ", info.Mode(), err)
	}
	if got := r.container("web"); got.id != old.id || got.status != "running" || got.read != "one" {
		t.Fatalf("the previous container is not back on the previous file: %+v", got)
	}
	states := map[string]host.ResourceState{}
	for _, item := range res.Resources {
		states[string(item.Resource.Kind)+" "+filepath.Base(item.Resource.Name)] = item.State
	}
	for _, name := range []string{"file app.conf", "file new.conf", "file old.conf", "container app_web"} {
		if states[name] != host.ResourceRestored {
			t.Errorf("%s is %q in the result, want restored", name, states[name])
		}
	}
	if r.keeps() {
		t.Error("what was kept is still there after the rollback")
	}

	// Nothing is left to settle: the same update is planned again, and works.
	if plan, err = r.plan(); err != nil || planned(plan, "web") != host.VerbRecreate {
		t.Fatal(err, detailOf(err), plan.Changes)
	}
	r.up()
	r.filesAre("two")
	if got := r.container("web"); got.id == old.id || got.read != "two" {
		t.Fatalf("%+v", got)
	}
	if r.keeps() {
		t.Error("what was kept is still there after the update succeeded")
	}
}

// An update that ends where nobody can say what it did leaves the stack to a
// recover, which settles files and containers as one.
func TestRecoverSettlesTheBoundFiles(t *testing.T) {
	for _, point := range []string{"kept", "shipped"} {
		for _, choice := range []host.RecoverChoice{host.RecoverPrevious, host.RecoverCurrent} {
			t.Run(point+"/"+string(choice), func(t *testing.T) {
				r := rollbackFilesRig(t)
				old := r.container("web")
				plan, err := r.plan()
				if err != nil {
					t.Fatal(err, detailOf(err))
				}
				host.SetApplyHook(func(at string) {
					if at == point {
						panic(at)
					}
				})
				res, _ := r.apply(plan, 0, "")
				host.SetApplyHook(nil)
				if res.Outcome != host.OutcomeUnknown {
					t.Fatal("not killed: ", res.Outcome)
				}
				if point == "kept" {
					r.filesAre("one") // kept before anything was written
				} else {
					r.filesAre("two")
				}
				if _, err := r.h.Acknowledge(context.Background(), res.RequestID); err != nil {
					t.Fatal(err)
				}
				var refused *host.Error
				if _, err := r.plan(); !errors.As(err, &refused) || refused.Reason != host.ReasonUpdateInterrupted {
					t.Fatal("an Up was planned over files that are kept: ", err)
				}

				request := host.Request{Action: host.Recover, Stack: "app", Recover: choice, Timeout: r.timeout}
				review, err := r.h.Plan(context.Background(), request)
				if err != nil {
					t.Fatal(err, detailOf(err))
				}
				want := map[string]host.Verb{"app.conf": host.VerbRestore, "old.conf": host.VerbRestore, "new.conf": host.VerbRemove, "app_web": host.VerbRestart}
				if choice == host.RecoverCurrent {
					want = map[string]host.Verb{"app.conf": host.VerbKeep, "old.conf": host.VerbKeep, "new.conf": host.VerbKeep}
				}
				got := map[string]host.Verb{}
				for _, c := range review.Changes {
					got[filepath.Base(c.Resource.Name)] = c.Verb
				}
				if len(got) != len(want) {
					t.Fatal(review.Changes)
				}
				for name, verb := range want {
					if got[name] != verb {
						t.Errorf("%s: %q, want %q", name, got[name], verb)
					}
				}
				if err := r.run(request); err != nil {
					t.Fatal(err, detailOf(err))
				}
				if r.keeps() {
					t.Error("what was kept is still there after the recover")
				}
				now := r.container("web")
				if now.id != old.id || now.status != "running" {
					t.Fatalf("%+v", now)
				}
				if choice == host.RecoverPrevious {
					r.filesAre("one")
					if info, err := os.Stat(r.delivered("app.conf")); err != nil || info.Mode().Perm() != 0o600 {
						t.Error("the mode did not come back: ", info.Mode(), err)
					}
					if now.read != "one" || now.starts == old.starts {
						t.Fatalf("not started again on the previous file: %+v", now)
					}
				} else if point == "shipped" {
					r.filesAre("two")
				}
				// Either way the update can be made again, and ends as one version.
				r.up()
				r.filesAre("two")
				if got := r.container("web"); got.read != "two" {
					t.Fatalf("%+v", got)
				}
			})
		}
	}
}

// What cannot go back with the previous containers is still refused, and says
// which file and why.
func TestRollbackRefusesWhatItCannotKeep(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		r := rollbackFilesRig(t)
		if err := os.Remove(r.delivered("app.conf")); err != nil {
			t.Fatal(err)
		}
		_, err := r.plan()
		if detail := detailOf(err); !strings.HasPrefix(detail, host.RollbackChangesFile+"app/app.conf") || !strings.Contains(detail, "missing") {
			t.Fatal(err, detail)
		}
	})
	t.Run("changed by something else", func(t *testing.T) {
		r := rollbackFilesRig(t)
		if err := os.WriteFile(r.delivered("app.conf"), []byte("edited on the host"), 0o644); err != nil {
			t.Fatal(err)
		}
		var refused *host.Error
		if _, err := r.plan(); !errors.As(err, &refused) || refused.Reason != host.ReasonBindConflict || !strings.Contains(refused.Detail, "app/app.conf") {
			t.Fatal(err, detailOf(err))
		}
	})
	t.Run("too large", func(t *testing.T) {
		r := rollbackFilesRig(t)
		big := make([]byte, host.KeepMaxBytes+1)
		r.rollback = false
		r.write("app/conf/same.conf", string(big))
		r.up()
		r.write("app/conf/same.conf", "small again")
		r.rollback = true
		_, err := r.plan()
		if detail := detailOf(err); !strings.HasPrefix(detail, host.RollbackChangesFile) || !strings.Contains(detail, "MiB") {
			t.Fatal(err, detail)
		}
	})
	t.Run("changed after the review", func(t *testing.T) {
		r := rollbackFilesRig(t)
		plan, err := r.plan()
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		host.SetApplyHook(func(at string) {
			if at == "started" {
				os.WriteFile(r.delivered("app.conf"), []byte("edited on the host"), 0o600)
			}
		})
		res, err := r.apply(plan, 0, "")
		host.SetApplyHook(nil)
		if err == nil || res.Outcome != host.OutcomeFailed || r.keeps() {
			t.Fatal(res.Outcome, err, r.keeps())
		}
		// Nothing was written, and the container was not touched.
		if data, _ := os.ReadFile(r.delivered("app.conf")); string(data) != "edited on the host" {
			t.Fatalf("%q", data)
		}
		if _, err := os.Stat(r.delivered("conf/new.conf")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("a file was written although the previous content could not be kept")
		}
	})
}
