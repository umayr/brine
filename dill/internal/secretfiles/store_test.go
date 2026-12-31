package secretfiles

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"golang.org/x/sys/unix"
)

const sentinel = "SENTINEL-secret-file-value"

// testRoot returns a root that does not exist yet and a grant the test user can
// satisfy without privileges.
func testRoot(t *testing.T) (Root, Grant) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// BSD gives new files the directory's group, which may not be ours.
	if err := os.Chown(base, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatal(err)
	}
	root, err := NewRoot(filepath.Join(base, "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	return root, Grant{UID: int64(os.Geteuid()), GID: int64(os.Getegid()), Mode: 0400}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func path(t *testing.T, r Root, name string) string {
	t.Helper()
	p, err := r.Path("app", name)
	must(t, err)
	return p
}

func markerPath(r Root, name string) string { return filepath.Join(r.path, "app", markerDir, name) }

// external puts a file in place without Dill's writer.
func external(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0700))
	must(t, os.WriteFile(p, []byte(content), 0600))
	must(t, os.Chown(p, os.Geteuid(), os.Getegid()))
	must(t, os.Chmod(p, mode))
}

func TestWriteReadRemove(t *testing.T) {
	root, grant := testRoot(t)
	if _, err := root.Inspect("app", "db", grant); !errors.Is(err, Missing) {
		t.Fatalf("before write: %v", err)
	}
	if _, err := os.Lstat(root.path); !os.IsNotExist(err) {
		t.Fatal("a reader created the root")
	}
	old := unix.Umask(0077)
	defer unix.Umask(old)
	must(t, root.Write("app", "db", grant, []byte(sentinel)))
	for p, mode := range map[string]os.FileMode{
		root.path:                            0711,
		filepath.Join(root.path, "app"):      0711,
		filepath.Dir(markerPath(root, "db")): 0700,
		path(t, root, "db"):                  0400,
	} {
		info, err := os.Lstat(p)
		must(t, err)
		if info.Mode().Perm() != mode {
			t.Errorf("%s mode %o, want %o", p, info.Mode().Perm(), mode)
		}
	}
	info, err := os.Lstat(markerPath(root, "db"))
	must(t, err)
	if !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatal("marker is not an empty regular file")
	}
	data, rev, err := root.Read("app", "db", grant)
	must(t, err)
	if string(data) != sentinel || len(rev) != 41 || rev[0] != 'f' {
		t.Fatalf("read returned %d bytes, revision length %d", len(data), len(rev))
	}
	if managed, err := root.Inspect("app", "db", grant); err != nil || !managed {
		t.Fatal(managed, err)
	}

	grant.Mode = 0440
	must(t, root.Write("app", "db", grant, []byte("next")))
	data, next, err := root.Read("app", "db", grant)
	must(t, err)
	if string(data) != "next" || next == rev {
		t.Fatal("rewrite did not replace content and revision")
	}

	removed, err := root.Remove("app", "db")
	if err != nil || !removed {
		t.Fatal(removed, err)
	}
	for _, p := range []string{path(t, root, "db"), markerPath(root, "db")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatal("left behind:", p)
		}
	}
	if removed, err = root.Remove("app", "db"); err != nil || removed {
		t.Fatal(removed, err)
	}
	if removed, err = root.Remove("other", "db"); err != nil || removed {
		t.Fatal(removed, err)
	}
}

func TestMarkerLifecycle(t *testing.T) {
	root, grant := testRoot(t)
	must(t, root.Write("app", "db", grant, []byte("one")))
	// A marker outliving its file is rewritten, or cleared by remove.
	must(t, os.Remove(path(t, root, "db")))
	if managed, err := root.Inspect("app", "db", grant); !managed || !errors.Is(err, Missing) {
		t.Fatal(managed, err)
	}
	must(t, root.Write("app", "db", grant, []byte("two")))
	must(t, os.Remove(path(t, root, "db")))
	if removed, err := root.Remove("app", "db"); err != nil || removed {
		t.Fatal(removed, err)
	}
	if _, err := os.Lstat(markerPath(root, "db")); !os.IsNotExist(err) {
		t.Fatal("stale marker kept")
	}
}

// The stamp stays while the file does, also when the same is written again, and
// tells one that took its place.
func TestStamp(t *testing.T) {
	root, grant := testRoot(t)
	if _, err := root.Stamp("app", "db"); err == nil {
		t.Fatal("a file that is not there has a stamp")
	}
	stamp := func() string {
		t.Helper()
		got, err := root.Stamp("app", "db")
		must(t, err)
		return got
	}
	must(t, root.Write("app", "db", grant, []byte("one")))
	first := stamp()
	if _, _, err := root.Read("app", "db", grant); err != nil || stamp() != first {
		t.Fatal("reading changed the stamp", err)
	}
	must(t, root.Write("app", "db", grant, []byte("one")))
	if stamp() != first {
		t.Fatal("the same value replaced the file")
	}
	other := grant
	other.Mode = 0440
	must(t, root.Write("app", "db", other, []byte("one")))
	second := stamp()
	must(t, root.Write("app", "db", other, []byte("two")))
	if second == first || stamp() == second {
		t.Fatal("a replaced file has the stamp of the old one")
	}
}

func TestExternalFilesAreNeverChanged(t *testing.T) {
	root, grant := testRoot(t)
	p := path(t, root, "db")
	external(t, p, sentinel, 0400)
	if managed, err := root.Inspect("app", "db", grant); managed || err != nil {
		t.Fatal(managed, err)
	}
	if err := root.Write("app", "db", grant, []byte("mine")); !errors.Is(err, External) {
		t.Fatal(err)
	}
	if _, err := root.Remove("app", "db"); !errors.Is(err, External) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	must(t, err)
	if string(data) != sentinel {
		t.Fatal("external file changed")
	}
	// A managed name that became something else is not ours either.
	must(t, root.Write("app", "key", grant, []byte("one")))
	must(t, os.Remove(path(t, root, "key")))
	must(t, os.Symlink(p, path(t, root, "key")))
	if err := root.Write("app", "key", grant, []byte("two")); !errors.Is(err, External) {
		t.Fatal(err)
	}
	if _, err := root.Remove("app", "key"); !errors.Is(err, External) {
		t.Fatal(err)
	}
}

func TestReasons(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  Error
		setup func(t *testing.T, p string, g *Grant)
	}{
		{"missing", Missing, func(*testing.T, string, *Grant) {}},
		{"directory", NotRegular, func(t *testing.T, p string, _ *Grant) { must(t, os.MkdirAll(p, 0700)) }},
		{"fifo", NotRegular, func(t *testing.T, p string, _ *Grant) { must(t, unix.Mkfifo(p, 0400)) }},
		{"symlink", Symlink, func(t *testing.T, p string, _ *Grant) {
			external(t, p+"-target", sentinel, 0400)
			must(t, os.Symlink(p+"-target", p))
		}},
		{"dangling", Symlink, func(t *testing.T, p string, _ *Grant) { must(t, os.Symlink("nowhere", p)) }},
		{"empty", Empty, func(t *testing.T, p string, _ *Grant) { external(t, p, "", 0400) }},
		{"too large", TooLarge, func(t *testing.T, p string, _ *Grant) { external(t, p, strings.Repeat("x", MaxSize+1), 0400) }},
		{"group writable", UnsafeMode, func(t *testing.T, p string, _ *Grant) { external(t, p, sentinel, 0420) }},
		{"other writable", UnsafeMode, func(t *testing.T, p string, _ *Grant) { external(t, p, sentinel, 0402) }},
		{"uid", OwnerMismatch, func(t *testing.T, p string, g *Grant) { external(t, p, sentinel, 0400); g.UID++ }},
		{"gid", OwnerMismatch, func(t *testing.T, p string, g *Grant) { external(t, p, sentinel, 0400); g.GID++ }},
		{"mode", ModeMismatch, func(t *testing.T, p string, _ *Grant) { external(t, p, sentinel, 0600) }},
		{"setuid", ModeMismatch, func(t *testing.T, p string, _ *Grant) { external(t, p, sentinel, 0400|os.ModeSetuid) }},
		{"unreadable", Unreadable, func(t *testing.T, p string, _ *Grant) {
			if os.Geteuid() == 0 {
				t.Skip("root reads everything")
			}
			external(t, p, sentinel, 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, grant := testRoot(t)
			must(t, os.MkdirAll(filepath.Join(root.path, "app"), 0700))
			tc.setup(t, path(t, root, "db"), &grant)
			data, rev, err := root.Read("app", "db", grant)
			if err != tc.want || data != nil || rev != "" {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestLargestValue(t *testing.T) {
	root, grant := testRoot(t)
	for _, value := range [][]byte{nil, bytes.Repeat([]byte("x"), MaxSize+1)} {
		if err := root.Write("app", "db", grant, value); !errors.Is(err, InvalidRequest) {
			t.Fatal(err)
		}
	}
	must(t, root.Write("app", "db", grant, bytes.Repeat([]byte("x"), MaxSize)))
	data, _, err := root.Read("app", "db", grant)
	if err != nil || len(data) != MaxSize {
		t.Fatal(len(data), err)
	}
}

func TestSymlinkAnywhereInPath(t *testing.T) {
	for _, level := range []string{"parent", "root", "stack", "markers"} {
		t.Run(level, func(t *testing.T) {
			root, grant := testRoot(t)
			base := filepath.Dir(root.path)
			real := filepath.Join(base, "real")
			nested, err := NewRoot(filepath.Join(base, "parent", "secrets"))
			must(t, err)
			must(t, nested.Write("app", "db", grant, []byte(sentinel)))
			link := map[string]string{
				"parent":  filepath.Join(base, "parent"),
				"root":    nested.path,
				"stack":   filepath.Join(nested.path, "app"),
				"markers": filepath.Dir(markerPath(nested, "db")),
			}[level]
			must(t, os.Rename(link, real))
			must(t, os.Symlink(real, link))

			managed, err := nested.Inspect("app", "db", grant)
			if level == "markers" {
				if managed || err != nil {
					t.Fatal("followed the marker directory:", managed, err)
				}
			} else if !errors.Is(err, Symlink) {
				t.Fatal(err)
			}
			if err := nested.Write("app", "db", grant, []byte("mine")); !errors.Is(err, Unavailable) {
				t.Fatal(err)
			}
			if _, err := nested.Remove("app", "db"); err == nil {
				t.Fatal("removed through a symlink")
			}
		})
	}
}

func TestUnsafeDirectories(t *testing.T) {
	for _, level := range []string{"root", "stack", "markers"} {
		for _, bit := range []os.FileMode{0020, 0002} {
			t.Run(level+"/"+bit.String(), func(t *testing.T) {
				root, grant := testRoot(t)
				must(t, root.Write("app", "db", grant, []byte(sentinel)))
				dir := map[string]string{
					"root":    root.path,
					"stack":   filepath.Join(root.path, "app"),
					"markers": filepath.Dir(markerPath(root, "db")),
				}[level]
				must(t, os.Chmod(dir, 0700|bit))
				if _, _, err := root.Read("app", "db", grant); !errors.Is(err, UnsafeDirectory) {
					t.Fatal(err)
				}
				if _, err := root.Inspect("app", "db", grant); !errors.Is(err, UnsafeDirectory) {
					t.Fatal(err)
				}
				if err := root.Write("app", "db", grant, []byte("mine")); !errors.Is(err, Unavailable) {
					t.Fatal(err)
				}
				if _, err := root.Remove("app", "db"); !errors.Is(err, Unavailable) {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path(t, root, "db"))
				must(t, err)
				if string(data) != sentinel {
					t.Fatal("changed a file in an unsafe directory")
				}
			})
		}
	}
}

func TestSafeDirectoryOwner(t *testing.T) {
	for _, tc := range []struct {
		uid  uint32
		want bool
	}{{0, true}, {1000, true}, {1001, false}} {
		var st unix.Stat_t
		st.Mode, st.Uid = unix.S_IFDIR|0755, tc.uid
		if safeDir(st, 1000) != tc.want {
			t.Fatal(tc.uid)
		}
	}
}

// Swapping the name between a good file and a symlink must never yield the
// link target.
func TestReadNeverFollowsAReplacedFile(t *testing.T) {
	root, grant := testRoot(t)
	must(t, root.Write("app", "db", grant, []byte("good")))
	p := path(t, root, "db")
	other := filepath.Join(filepath.Dir(root.path), "other")
	external(t, other, sentinel, 0400)
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
			}
			_ = os.Symlink(other, p+".link")
			_ = os.Rename(p+".link", p)
			next := p + ".file"
			_ = os.WriteFile(next, []byte("good"), 0400)
			_ = os.Chown(next, os.Geteuid(), os.Getegid())
			_ = os.Rename(next, p)
		}
	}()
	for range 2000 {
		data, _, err := root.Read("app", "db", grant)
		if err == nil && string(data) != "good" {
			t.Error("read followed a symlink")
			break
		}
	}
	close(done)
	<-stopped
}

func TestWriteClearsInterruptedTemporaries(t *testing.T) {
	root, grant := testRoot(t)
	must(t, root.Write("app", "db", grant, []byte("one")))
	stale := filepath.Join(root.path, "app", tempPrefix+"stale")
	external(t, stale, sentinel, 0400)
	must(t, root.Write("app", "db", grant, []byte("two")))
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatal("temporary kept")
	}
}

func TestRejectedNames(t *testing.T) {
	root, grant := testRoot(t)
	for _, name := range []string{"", ".managed", "..", "a/b", "A", "1a", strings.Repeat("a", 64)} {
		for _, pair := range [][2]string{{name, "db"}, {"app", name}} {
			if err := root.Write(pair[0], pair[1], grant, []byte("x")); !errors.Is(err, InvalidRequest) {
				t.Fatal(pair, err)
			}
			if _, err := root.Remove(pair[0], pair[1]); !errors.Is(err, InvalidRequest) {
				t.Fatal(pair, err)
			}
			if _, _, err := root.Read(pair[0], pair[1], grant); !errors.Is(err, InvalidRequest) {
				t.Fatal(pair, err)
			}
		}
	}
	for _, p := range []string{"", "relative", "/", "/a/../b", "/a/", "/a//b"} {
		if _, err := NewRoot(p); err == nil {
			t.Fatal("accepted", p)
		}
	}
}

func TestRequirements(t *testing.T) {
	cfg := &config.DillConfig{
		Secrets: []config.SecretRequirement{{Name: "shared"}, {Name: "api"}, {Name: "unused"}},
		Services: map[string]*config.Service{
			"a": {Secrets: []config.SecretGrant{{Name: "shared", UID: 1, Mode: 0400}, {Name: "api", UID: 7, GID: 8, Mode: 0440}}},
			"b": {Secrets: []config.SecretGrant{{Name: "shared", UID: 2, Mode: 0400}, {Name: "api", UID: 7, GID: 8, Mode: 0440}}},
		},
	}
	want := []Requirement{
		{Name: "api", Grant: Grant{7, 8, 0440}},
		{Name: "shared", Grant: Grant{1, 0, 0400}, Conflict: true, ConflictText: "Secret shared is granted with different uid, gid or mode: " +
			"the service a has uid 1, gid 0, mode 0400; the service b has uid 2, gid 0, mode 0400. Give every grant of it the same uid, gid and mode in the recipe."},
	}
	got := Requirements(cfg)
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatal(got[i], want[i])
		}
	}
}

// The folder of a stack goes with its last file, and only if Dill made it and
// nothing else is in it.
func TestRemoveTakesTheEmptyFolder(t *testing.T) {
	root, grant := testRoot(t)
	for _, name := range []string{"one", "two"} {
		must(t, root.Write("app", name, grant, []byte("v")))
	}
	folder := filepath.Join(root.path, "app")
	gone := func() bool {
		_, err := os.Lstat(folder)
		return errors.Is(err, os.ErrNotExist)
	}
	if _, err := root.Remove("app", "one"); err != nil || gone() {
		t.Fatal("with another file left:", gone(), err)
	}
	if removed, err := root.Remove("app", "two"); err != nil || !removed || !gone() {
		t.Fatal("after the last file:", removed, gone(), err)
	}
	if _, err := os.Stat(root.path); err != nil {
		t.Fatal("the root went too:", err)
	}
	// It is made again when there is something to write.
	must(t, root.Write("app", "one", grant, []byte("v")))
	// A file that someone else put there keeps the folder.
	must(t, os.WriteFile(filepath.Join(folder, "external"), []byte("x"), 0400))
	if _, err := root.Remove("app", "one"); err != nil || gone() {
		t.Fatal("with an external file:", gone(), err)
	}
	// One that Dill never wrote into stays, though it is empty.
	other := filepath.Join(root.path, "theirs")
	must(t, os.Mkdir(other, 0700))
	if removed, err := root.Remove("theirs", "one"); err != nil || removed {
		t.Fatal(removed, err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("a folder Dill did not make:", err)
	}
}

func TestWriteHelper(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := NewRoot(filepath.Join(dir, "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	path, err := root.WriteHelper([]byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	check := func(path, want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		info, statErr := os.Stat(path)
		if err != nil || statErr != nil || string(data) != want || info.Mode().Perm() != 0o755 {
			t.Fatal(string(data), info.Mode(), err, statErr)
		}
	}
	check(path, "one")
	first, _ := os.Stat(path)
	again, err := root.WriteHelper([]byte("one"))
	if second, _ := os.Stat(path); err != nil || again != path || !os.SameFile(first, second) {
		t.Fatal("rewritten:", again, err)
	}
	other, err := root.WriteHelper([]byte("two"))
	if err != nil || other == path {
		t.Fatal(other, err)
	}
	check(path, "one")
	// A file that is not what its name says is replaced.
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteHelper([]byte("one")); err != nil {
		t.Fatal(err)
	}
	check(path, "one")
}
