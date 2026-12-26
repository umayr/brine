//go:build linux || darwin

package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

type shipRig struct {
	t        *testing.T
	h        *host.Host
	root     string
	bindRoot string
}

const shipRecipe = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["web"] { image = "busybox"
    mounts { new BindMount { source = "./conf/app.conf"; target = "/etc/app.conf" } new BindMount { source = "./data"; target = "/data" } new BindMount { source = "/srv/abs"; target = "/abs" } } }
  ["db"] { image = "busybox"
    mounts { new BindMount { source = "./sql"; target = "/sql" } } }
} }
`

func newShipRig(t *testing.T, files map[string]string) *shipRig {
	t.Helper()
	pkl := pklOptions(t)
	options := engineOptions(t, host.Docker, newFakeEngine(t).Socket)
	options.PklPath = pkl.PklPath
	h, err := host.Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	schema, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"dill.pkl": string(schema), "app/main.pkl": shipRecipe}
	for name, body := range files {
		all[name] = body
	}
	root, err := filepath.EvalSymlinks(project(t, all))
	if err != nil {
		t.Fatal(err)
	}
	bindRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &shipRig{t: t, h: h, root: root, bindRoot: bindRoot}
}

func (r *shipRig) request() host.Request {
	return host.Request{Action: host.Up, Stack: "app", Recipe: &host.Recipe{Root: r.root, Entrypoint: "app/main.pkl", BindRoot: r.bindRoot, ShipBinds: true}}
}

func (r *shipRig) ship(apply bool) ([]host.Change, map[string]string, error) {
	return r.h.Ship(context.Background(), r.request(), apply)
}

func (r *shipRig) write(base, rel, body string) {
	r.t.Helper()
	p := filepath.Join(base, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *shipRig) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(r.bindRoot, "app", rel))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func verbs(changes []host.Change) map[string]host.Verb {
	out := map[string]host.Verb{}
	for _, c := range changes {
		out[string(c.Resource.Kind)+":"+c.Resource.Name] = c.Verb
	}
	return out
}

func wantVerbs(t *testing.T, got []host.Change, want map[string]host.Verb) {
	t.Helper()
	g := verbs(got)
	if len(g) != len(want) {
		t.Errorf("changes %v, want %v", g, want)
		return
	}
	for k, v := range want {
		if g[k] != v {
			t.Errorf("changes %v, want %v", g, want)
			return
		}
	}
}

func shipReason(t *testing.T, err error) (host.Reason, string) {
	t.Helper()
	var failure *host.Error
	if !errors.As(err, &failure) {
		t.Fatalf("not a host error: %v", err)
	}
	return failure.Reason, failure.Detail
}

// Files and folders are shipped, data folders are made, and a second run does
// nothing.
func TestShipBindsFirstRunAndRepeat(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "listen 80\n", "app/sql/a.sql": "A", "app/sql/sub/b.sql": "B"})
	changes, restart, err := r.ship(true)
	if err != nil {
		t.Fatal(err)
	}
	wantVerbs(t, changes, map[string]host.Verb{
		"file:app/conf/app.conf": host.VerbCreate, "file:app/sql/a.sql": host.VerbCreate, "file:app/sql/sub/b.sql": host.VerbCreate,
		"folder:app/data": host.VerbCreate,
	})
	if len(restart) != 0 {
		t.Errorf("a first run restarts %v", restart)
	}
	if r.read("conf/app.conf") != "listen 80\n" || r.read("sql/sub/b.sql") != "B" {
		t.Error("files not shipped")
	}
	if fi, err := os.Stat(filepath.Join(r.bindRoot, "app", "data")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Errorf("data folder: %v %v", fi, err)
	}
	if fi, _ := os.Stat(filepath.Join(r.bindRoot, "app", "conf", "app.conf")); fi.Mode().Perm()&0o022 != 0 {
		t.Errorf("mode %v is writable by others", fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(r.bindRoot, "abs")); err == nil {
		t.Error("an absolute bind was shipped")
	}
	changes, restart, err = r.ship(true)
	if err != nil {
		t.Fatal(err)
	}
	wantVerbs(t, changes, map[string]host.Verb{
		"file:app/conf/app.conf": host.VerbNone, "file:app/sql/a.sql": host.VerbNone, "file:app/sql/sub/b.sql": host.VerbNone,
	})
	if len(restart) != 0 {
		t.Errorf("unchanged files restart %v", restart)
	}
}

// A file Dill wrote is updated and its services restart; one changed since is a
// conflict that changes nothing; data in a data folder is left alone.
func TestShipBindsUpdateAndConflict(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "v1", "app/sql/a.sql": "A"})
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	r.write(r.bindRoot, "app/data/keep.db", "rows")
	r.write(r.root, "app/conf/app.conf", "v2")
	changes, restart, err := r.ship(true)
	if err != nil {
		t.Fatal(err)
	}
	wantVerbs(t, changes, map[string]host.Verb{"file:app/conf/app.conf": host.VerbUpdate, "file:app/sql/a.sql": host.VerbNone})
	if len(restart) != 1 || restart["web"] != "bound file changed" {
		t.Errorf("restart %v, want web only", restart)
	}
	if r.read("conf/app.conf") != "v2" || r.read("data/keep.db") != "rows" {
		t.Error("update or data wrong")
	}
	// Edited on the host since: refused, nothing changes.
	r.write(r.bindRoot, "app/conf/app.conf", "hand edit")
	r.write(r.root, "app/conf/app.conf", "v3")
	r.write(r.root, "app/sql/a.sql", "A2")
	_, _, err = r.ship(true)
	reason, detail := shipReason(t, err)
	if reason != host.ReasonBindConflict || !strings.Contains(detail, "app/conf/app.conf") || !strings.Contains(detail, "Move or delete") || strings.Contains(detail, r.bindRoot) || strings.Contains(detail, "hand edit") {
		t.Errorf("%s: %s", reason, detail)
	}
	if r.read("conf/app.conf") != "hand edit" || r.read("sql/a.sql") != "A" {
		t.Error("a refused request changed files")
	}
}

// A file that was there before Dill, with other content, is a conflict; the
// same content is adopted without a write.
func TestShipBindsForeignFile(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "mine", "app/sql/a.sql": "A"})
	r.write(r.bindRoot, "app/conf/app.conf", "theirs")
	_, _, err := r.ship(false)
	if reason, _ := shipReason(t, err); reason != host.ReasonBindConflict {
		t.Fatal(err)
	}
	r.write(r.bindRoot, "app/conf/app.conf", "mine")
	changes, restart, err := r.ship(true)
	if err != nil {
		t.Fatal(err)
	}
	if verbs(changes)["file:app/conf/app.conf"] != host.VerbNone || len(restart) != 0 {
		t.Errorf("%v %v", changes, restart)
	}
	// Adopted: a later update is allowed.
	r.write(r.root, "app/conf/app.conf", "next")
	if _, _, err := r.ship(true); err != nil || r.read("conf/app.conf") != "next" {
		t.Fatal(err, r.read("conf/app.conf"))
	}
}

// Links and wrong kinds are refused, and nothing leaves BindRoot.
func TestShipBindsRefusesLinksAndKinds(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "x", "app/sql/a.sql": "A"})
	// A link in BindRoot where a file goes.
	if err := os.MkdirAll(filepath.Join(r.bindRoot, "app", "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(r.bindRoot, "app", "conf", "app.conf")); err != nil {
		t.Fatal(err)
	}
	_, _, err := r.ship(true)
	if reason, _ := shipReason(t, err); reason != host.ReasonBindConflict {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "target")); err == nil {
		t.Fatal("wrote through a link")
	}
	// A link along the path.
	os.Remove(filepath.Join(r.bindRoot, "app", "conf", "app.conf"))
	os.Remove(filepath.Join(r.bindRoot, "app", "conf"))
	if err := os.Symlink(outside, filepath.Join(r.bindRoot, "app", "conf")); err != nil {
		t.Fatal(err)
	}
	if _, _, err = r.ship(true); err == nil {
		t.Fatal("a link along the path was followed")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("wrote outside BindRoot")
	}
	os.Remove(filepath.Join(r.bindRoot, "app", "conf"))
	// A folder where a file goes.
	if err := os.MkdirAll(filepath.Join(r.bindRoot, "app", "conf", "app.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err = r.ship(true); err == nil {
		t.Fatal("a folder in place of a file")
	} else if reason, _ := shipReason(t, err); reason != host.ReasonBindConflict {
		t.Fatal(reason)
	}
	// A link in the project.
	r2 := newShipRig(t, map[string]string{"app/sql/a.sql": "A"})
	if err := os.Symlink("/etc/hostname", filepath.Join(r2.root, "app", "conf-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r2.root, "app", "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(r2.root, "app", "conf", "app.conf")); err != nil {
		t.Fatal(err)
	}
	_, _, err = r2.ship(false)
	if reason, _ := shipReason(t, err); reason != host.ReasonInvalidConfig {
		t.Fatal(err)
	}
}

// Content never reaches text, and a request without BindRoot or for another
// action refuses ShipBinds.
func TestShipBindsRequestChecks(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "super-secret-token", "app/sql/a.sql": "A"})
	req := r.request()
	req.Recipe.BindRoot = ""
	if _, err := r.h.Plan(context.Background(), req); err == nil {
		t.Error("ShipBinds without BindRoot")
	} else if reason, _ := shipReason(t, err); reason != host.ReasonInvalidRequest {
		t.Error(reason)
	}
	req = r.request()
	req.Action = host.Down
	if _, err := r.h.Plan(context.Background(), req); err == nil {
		t.Error("ShipBinds on down")
	}
	r.write(r.bindRoot, "app/conf/app.conf", "other-secret-value")
	_, _, err := r.ship(false)
	if _, detail := shipReason(t, err); strings.Contains(detail, "token") || strings.Contains(detail, "other-secret") {
		t.Errorf("content in text: %s", detail)
	}
}

// A crash after the record was written and before the file was renamed leaves
// nothing that looks foreign: the old file still matches.
func TestShipBindsStateIsPrivate(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "super-secret-token", "app/sql/a.sql": "A"})
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	found := false
	filepath.WalkDir(r.h.StateDirForTest(), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), "super-secret-token") {
				t.Errorf("content in %s", p)
			}
			if strings.Contains(p, "bindfiles") {
				found = true
				if fi, _ := d.Info(); fi.Mode().Perm() != 0o600 {
					t.Errorf("record mode %v", fi.Mode())
				}
			}
		}
		return nil
	})
	if !found {
		t.Error("no record of shipped files")
	}
}

// A file that changes after the plan, before its write, is left as it was, and
// the answer does not claim that nothing was changed.
func TestShipBindsFileChangedBetweenPlanAndWrite(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "v1", "app/sql/a.sql": "A"})
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	r.write(r.root, "app/conf/app.conf", "v2")
	r.write(r.root, "app/sql/a.sql", "A2")
	_, _, err := r.h.ShipBetween(context.Background(), r.request(), true, func() { r.write(r.bindRoot, "app/conf/app.conf", "hand edit") })
	reason, detail := shipReason(t, err)
	if reason != host.ReasonBindConflict || !strings.Contains(detail, "app/conf/app.conf") || !strings.Contains(detail, "changed while the deploy ran") || !strings.Contains(detail, "earlier files may have been written") || strings.Contains(detail, "nothing was changed") {
		t.Errorf("%s: %s", reason, detail)
	}
	if r.read("conf/app.conf") != "hand edit" {
		t.Error("the changed file was overwritten")
	}
}

// A write that finished before its record did leaves the file Dill's: the next
// run, with new content, updates it instead of calling it foreign.
func TestShipBindsRecognisesAFileWhoseRecordWasLost(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "v1", "app/sql/a.sql": "A"})
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	ledgers, _ := filepath.Glob(filepath.Join(r.h.StateDirForTest(), "bindfiles", "*.json"))
	if len(ledgers) != 1 {
		t.Fatalf("ledgers %v", ledgers)
	}
	before, err := os.ReadFile(ledgers[0])
	if err != nil {
		t.Fatal(err)
	}
	r.write(r.root, "app/conf/app.conf", "v2")
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(ledgers[0])
	if err != nil {
		t.Fatal(err)
	}
	// The crash: the file is v2, and the record is as it was before, with v2 only
	// as the digest about to be written.
	var was, now struct {
		Version int
		Stack   string
		Files   map[string]map[string]string
	}
	if json.Unmarshal(before, &was) != nil || json.Unmarshal(after, &now) != nil {
		t.Fatal("record is not JSON")
	}
	entry := was.Files["app/conf/app.conf"]
	entry["pending"] = now.Files["app/conf/app.conf"]["sum"]
	lost, _ := json.Marshal(was)
	if err := os.WriteFile(ledgers[0], lost, 0o600); err != nil {
		t.Fatal(err)
	}
	r.write(r.root, "app/conf/app.conf", "v3")
	changes, restart, err := r.ship(true)
	if err != nil {
		t.Fatal(err, shipDetail(err))
	}
	if verbs(changes)["file:app/conf/app.conf"] != host.VerbUpdate || restart["web"] == "" || r.read("conf/app.conf") != "v3" {
		t.Errorf("%v %v %q", changes, restart, r.read("conf/app.conf"))
	}
	// Without the pending digest the same file is foreign.
	delete(entry, "pending")
	entry["sum"] = "other"
	foreign, _ := json.Marshal(was)
	if err := os.WriteFile(ledgers[0], foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	r.write(r.root, "app/conf/app.conf", "v4")
	if _, _, err := r.ship(false); err == nil {
		t.Error("a file that does not match the record was updated")
	}
}

func shipDetail(err error) string {
	var failure *host.Error
	if errors.As(err, &failure) {
		return failure.Detail
	}
	return ""
}
