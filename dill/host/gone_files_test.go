//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const goneFilesRecipe = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["web"] { image = "busybox"
    mounts {
      new BindMount { source = "./conf"; target = "/etc/conf" }
      new BindMount { source = "./named.conf"; target = "/etc/named.conf" }
    } }
} }
`

// A delivered file that left the project is removed from a bound folder when it
// is still as Dill wrote it, and otherwise only named.
func TestFilesGoneFromTheProject(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, goneFilesRecipe, map[string]string{
		"app/conf/keep.conf": "k", "app/conf/old.conf": "o", "app/conf/edited.conf": "e", "app/named.conf": "n",
	})
	r.up()
	delivered := func(name string) string { return filepath.Join(r.bindRoot, "app", name) }
	if err := os.WriteFile(delivered("conf/edited.conf"), []byte("edited on the host"), 0o644); err != nil {
		t.Fatal(err)
	}
	// What Dill never delivered is not its to name or remove.
	if err := os.WriteFile(delivered("conf/data"), []byte("d"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"conf/old.conf", "conf/edited.conf", "named.conf"} {
		if err := os.Remove(filepath.Join(r.root, "app", name)); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	verbs := map[string]host.Verb{}
	for _, c := range plan.Changes {
		if c.Resource.Kind == host.File {
			verbs[filepath.Base(c.Resource.Name)] = c.Verb
			if c.Verb == host.VerbKeep && c.Detail == "" {
				t.Error("no word why it stays: ", c.Resource.Name)
			}
		}
	}
	want := map[string]host.Verb{"keep.conf": host.VerbNone, "old.conf": host.VerbRemove, "edited.conf": host.VerbKeep, "named.conf": host.VerbKeep}
	for name, verb := range want {
		if verbs[name] != verb {
			t.Errorf("%s: %q, want %q", name, verbs[name], verb)
		}
	}
	if len(verbs) != len(want) || planned(plan, "web") != host.VerbRestart {
		t.Fatal(verbs, plan.Changes)
	}

	// With rollback the service is replaced, so that it can be put back with
	// the file.
	r.rollback = true
	if plan, err := r.plan(); err != nil || planned(plan, "web") != host.VerbRecreate {
		t.Fatal("a removed file with rollback: ", err, plan.Changes)
	}
	r.rollback = false

	r.up()
	if _, err := os.Stat(delivered("conf/old.conf")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the file stayed: ", err)
	}
	for _, name := range []string{"conf/keep.conf", "conf/edited.conf", "conf/data", "named.conf"} {
		if _, err := os.Stat(delivered(name)); err != nil {
			t.Fatal(err)
		}
	}
	// What was removed is forgotten.
	if plan, err = r.plan(); err != nil {
		t.Fatal(err, detailOf(err))
	}
	for _, c := range plan.Changes {
		if c.Verb == host.VerbRemove {
			t.Fatal(c)
		}
	}
}

const twoFoldersRecipe = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["web"] { image = "busybox"
    mounts { new BindMount { source = "./web"; target = "/etc/web" } } }
  ["worker"] { image = "busybox"
    mounts {
      new BindMount { source = "./worker"; target = "/etc/worker" }
      new BindMount { source = "./web/shared.conf"; target = "/etc/shared.conf" }
    } }
} }
`

// An Up of some services says nothing of a file it has no say over.
func TestFilesGoneFromTheProjectOfAChosenService(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, twoFoldersRecipe, map[string]string{
		"app/web/keep.conf": "k", "app/web/old.conf": "o", "app/web/shared.conf": "s",
		"app/worker/keep.conf": "k", "app/worker/old.conf": "o",
	})
	r.up()
	for _, name := range []string{"web/old.conf", "web/shared.conf", "worker/old.conf"} {
		if err := os.Remove(filepath.Join(r.root, "app", name)); err != nil {
			t.Fatal(err)
		}
	}
	request := r.request()
	request.Services = []string{"web"}
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	gone := map[string]host.Verb{}
	for _, c := range plan.Changes {
		if c.Resource.Kind == host.File && c.Verb != host.VerbNone {
			gone[filepath.Base(filepath.Dir(c.Resource.Name))+"/"+filepath.Base(c.Resource.Name)] = c.Verb
		}
	}
	// The shared file stays: the other service binds it by name.
	if want := (map[string]host.Verb{"web/old.conf": host.VerbRemove, "web/shared.conf": host.VerbKeep}); !maps.Equal(gone, want) {
		t.Fatal(gone)
	}
}
