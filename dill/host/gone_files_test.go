//go:build linux || darwin

package host_test

import (
	"errors"
	"io/fs"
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

	r.rollback = true
	if _, err := r.plan(); err == nil {
		t.Fatal("a removed file was planned with rollback")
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
