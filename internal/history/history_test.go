package history

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// secret is in files that are kept, and must be in no error.
const secret = "hunter2-hunter2"

var web = &store.Stack{ID: "web", Name: "web", CreatedAt: time.Date(2026, 12, 25, 15, 4, 5, 6, time.UTC)}

func open(t testing.TB, data string) *History {
	t.Helper()
	stacks, err := testutil.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	return Open(t.Context(), data, stacks, git.New())
}

// text is a version's files, with one that says which it is.
func text(content string) map[string]File {
	return map[string]File{"compose.pkl": {Content: []byte(content)}, "conf/app.env": {Content: []byte("KEY=" + secret)}}
}

func keep(t testing.TB, h *History, stack *store.Stack, files map[string]File) Version {
	t.Helper()
	v, err := h.Keep(t.Context(), stack, Version{Entrypoint: "compose.pkl", By: "ana", How: Browser}, files)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func numbers(t testing.TB, h *History, stack *store.Stack) (all []int) {
	t.Helper()
	list, err := h.List(t.Context(), stack, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range list {
		all = append(all, v.Number)
	}
	return all
}

// same is whether the list has a version as Keep returned it.
func same(listed, kept Version) bool {
	listed.Changed = 0
	return listed == kept
}

// reads checks that a version holds exactly files.
func reads(t testing.TB, h *History, stack *store.Stack, number int, files map[string]File) {
	t.Helper()
	v, got, err := h.Read(t.Context(), stack, number)
	if err != nil || v.Number != number {
		t.Fatalf("version %d: %+v, %v", number, v, err)
	}
	if !maps.EqualFunc(files, got, func(a, b File) bool { return a.Executable == b.Executable && bytes.Equal(a.Content, b.Content) }) {
		t.Fatalf("version %d is not as it was kept: %v, want %v", number, got, files)
	}
}

func repositories(t testing.TB, data string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(data, "history", "web-*", "[0-9n]*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

func TestVersions(t *testing.T) {
	t.Parallel()
	h := open(t, t.TempDir())
	if got := numbers(t, h, web); got != nil {
		t.Fatalf("versions before the first: %v", got)
	}
	if _, _, err := h.Read(t.Context(), web, 1); !errors.Is(err, ErrNoVersion) {
		t.Fatal(err)
	}
	before := time.Now()
	first := keep(t, h, web, text("one"))
	if first.Number != 1 || first.By != "ana" || first.How != Browser || first.At.Before(before.Add(-time.Second)) {
		t.Fatalf("%+v", first)
	}
	if again, err := h.Keep(t.Context(), web, Version{Entrypoint: "compose.pkl", By: "bo", How: API}, text("one")); err != nil || again != first {
		t.Fatalf("the same files made a version: %+v, %v", again, err)
	}
	// The entrypoint and being executable are part of a version.
	other, err := h.Keep(t.Context(), web, Version{Entrypoint: "other.pkl", How: Outside}, text("one"))
	if err != nil || other.Number != 2 || other.Digest == first.Digest {
		t.Fatalf("%+v, %v", other, err)
	}
	files := text("one")
	files["conf/app.env"] = File{Content: files["conf/app.env"].Content, Executable: true}
	keep(t, h, web, files)
	delete(files, "compose.pkl")
	files["new.pkl"] = File{}
	restored, err := h.Keep(t.Context(), web, Version{Entrypoint: "compose.pkl", By: "ana\x00\n", How: Restore, From: 2}, files)
	if err != nil {
		t.Fatal(err)
	}
	reads(t, h, web, 1, text("one"))
	reads(t, h, web, 4, files)

	if got := numbers(t, h, web); !reflect.DeepEqual(got, []int{4, 3, 2, 1}) {
		t.Fatal(got)
	}
	page, err := h.List(t.Context(), web, 0, 1)
	if err != nil || len(page) != 1 || !same(page[0], restored) || page[0].From != 2 {
		t.Fatalf("%+v, %v", page, err)
	}
	if page, err = h.List(t.Context(), web, 2, 1); err != nil || len(page) != 1 || !same(page[0], other) {
		t.Fatalf("%+v, %v", page, err)
	}
	if page, err = h.List(t.Context(), web, 4, 10); err != nil || page != nil {
		t.Fatalf("%+v, %v", page, err)
	}
	for _, number := range []int{-1, 0, 5} {
		if _, _, err := h.Read(t.Context(), web, number); !errors.Is(err, ErrNoVersion) {
			t.Fatalf("version %d: %v", number, err)
		}
	}
}

// A stack made again under a name does not get the history of the one before.
func TestStackMadeAgain(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	again := &store.Stack{ID: "web", Name: "web", CreatedAt: web.CreatedAt.Add(time.Nanosecond)}
	if got := numbers(t, h, again); got != nil {
		t.Fatal(got)
	}
	keep(t, h, again, text("two"))
	reads(t, h, web, 1, text("one"))
	reads(t, h, again, 1, text("two"))
	// The same moment, as the store reads it back.
	reads(t, h, &store.Stack{ID: "web", Name: "web", CreatedAt: web.CreatedAt.In(time.FixedZone("", 3600))}, 1, text("one"))
	for _, bad := range []*store.Stack{{ID: "web", Name: "web"}, {ID: "../web", Name: "../web", CreatedAt: web.CreatedAt}} {
		if _, err := h.Keep(t.Context(), bad, Version{}, text("one")); err == nil {
			t.Fatalf("kept for %+v", bad)
		}
	}
	info, err := os.Stat(filepath.Join(data, "history"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("%v, %v", info, err)
	}
}

// odd is what Git would treat specially if it could.
func odd() map[string]File {
	files := map[string]File{
		".gitattributes": {Content: []byte("* text eol=crlf ident filter=evil export-ignore working-tree-encoding=UTF-16\n")},
		".gitmodules":    {Content: []byte("[submodule \"x\"]\n\tpath = ../x\n\turl = ext::sh -c evil\n")},
		"all.bytes":      {},
		"run.sh":         {Content: []byte("#!/bin/sh\n"), Executable: true},
	}
	var all []byte
	for i := range 256 {
		all = append(all, byte(i))
	}
	files["all.bytes"] = File{Content: all}
	for _, name := range []string{
		".gitignore", ".gitkeep", ".git.pkl", "git~1", "dir/.gitattributes", "HEAD", "Case.pkl", "case.pkl", "Dir/a", "dir/a",
		"line\nend.pkl", "tab\t.pkl", `back\slash.pkl`, `"quoted".pkl`, `"`, "\xff\xfe.pkl", "é.pkl", "e\u0301.pkl", " space ", "-dash", ":(glob)*", "a => b",
	} {
		files[name] = File{Content: []byte("$Id$ mixed\r\nline\nends\r of " + name)}
	}
	return files
}

func TestNamesAndContentComeBack(t *testing.T) {
	t.Parallel()
	h := open(t, t.TempDir())
	keep(t, h, web, odd())
	reads(t, h, web, 1, odd())
}

func TestRefusedFiles(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	for _, name := range []string{"", "/etc/passwd", "a//b", "a/", ".", "a/../b", ".git", ".git/config", "a/.GIT/b", "nul\x00.pkl"} {
		_, err := h.Keep(t.Context(), web, Version{}, map[string]File{name: {Content: []byte(secret)}})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) || strings.Contains(err.Error(), secret) {
			t.Errorf("%q: %v", name, err)
		}
	}
	many := map[string]File{}
	for i := range maxFiles + 1 {
		many[fmt.Sprint(i)] = File{}
	}
	for what, files := range map[string]map[string]File{
		"a file that is a folder": {"a": {}, "a/b": {}},
		"too many":                many,
		"too large":               {"a": {Content: make([]byte, store.MaxFileBytes)}, "b": {Content: []byte("x")}},
	} {
		if _, err := h.Keep(t.Context(), web, Version{}, files); err == nil {
			t.Errorf("%s was kept", what)
		}
	}
	if _, err := h.Keep(t.Context(), web, Version{Entrypoint: "\xff.pkl"}, text("one")); err == nil {
		t.Error("an entrypoint that cannot be described was kept")
	}
	if _, err := os.Stat(filepath.Join(data, "history")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("something was made: %v", err)
	}
	delete(many, "0")
	many["1"] = File{Content: make([]byte, store.MaxFileBytes)}
	keep(t, h, web, many)
	reads(t, h, web, 1, many)
}

// Nothing in the environment or the configuration changes what Git does.
func TestNothingOutsideMatters(t *testing.T) {
	home, touched := t.TempDir(), filepath.Join(t.TempDir(), "touched")
	write := func(name, content string) string {
		path := filepath.Join(home, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o700)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	evil := "#!/bin/sh\necho evil >> " + touched + "\nexit 1\n"
	for _, hook := range []string{"reference-transaction", "pre-commit", "post-commit", "pre-auto-gc", "update"} {
		write("hooks/"+hook, evil)
		write("template/hooks/"+hook, evil)
	}
	program := write("evil", evil)
	attributes := write("attributes", "* text eol=crlf filter=evil\n")
	config := write(".gitconfig", fmt.Sprintf(`[core]
	hooksPath = %[1]s/hooks
	attributesFile = %[2]s
	autocrlf = true
	fsmonitor = %[3]s
	pager = %[3]s
	ignoreCase = true
	bare = false
[init]
	templateDir = %[1]s/template
	defaultObjectFormat = sha256
[commit]
	gpgSign = true
[gpg]
	program = %[3]s
[log]
	showSignature = true
	date = relative
[filter "evil"]
	clean = %[3]s
	smudge = %[3]s
	required = true
[fastimport]
	unpackLimit = 1000
[extensions]
	worktreeConfig = true
`, home, attributes, program))
	elsewhere := t.TempDir()
	for key, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "GIT_CONFIG_GLOBAL": config, "GIT_CONFIG_SYSTEM": config,
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "core.hooksPath", "GIT_CONFIG_VALUE_0": filepath.Join(home, "hooks"),
		"GIT_CONFIG_PARAMETERS": "'core.hooksPath'='" + filepath.Join(home, "hooks") + "'",
		"GIT_TEMPLATE_DIR":      filepath.Join(home, "template"),
		"GIT_DIR":               elsewhere, "GIT_COMMON_DIR": elsewhere, "GIT_WORK_TREE": elsewhere, "GIT_INDEX_FILE": filepath.Join(elsewhere, "index"),
		"GIT_OBJECT_DIRECTORY": elsewhere, "GIT_ALTERNATE_OBJECT_DIRECTORIES": elsewhere, "GIT_NAMESPACE": "evil",
		"GIT_DEFAULT_HASH": "sha256", "GIT_PAGER": program, "GIT_EXTERNAL_DIFF": program, "GIT_TRACE": touched,
	} {
		t.Setenv(key, value)
	}
	data := t.TempDir()
	h := open(t, data)
	for i := range maxPacks + 2 {
		files := odd()
		files["n"] = File{Content: fmt.Append(nil, i)}
		keep(t, h, web, files)
		if i%25 == 0 {
			reads(t, h, web, i+1, files)
		}
	}
	if err := h.Clear(t.Context(), web); err != nil {
		t.Fatal(err)
	}
	if said, err := os.ReadFile(touched); err == nil {
		t.Fatalf("something from outside ran: %s", said)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) > 0 {
		t.Fatalf("Git wrote elsewhere: %v", entries)
	}
	if hooks, _ := filepath.Glob(filepath.Join(repositories(t, data)[0], "hooks", "*")); hooks != nil {
		t.Fatalf("hooks came from a template: %v", hooks)
	}
}

func TestSavesAtOnce(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	// Two of them, as a lock within one would not be enough after a crash.
	both := []*History{open(t, data), open(t, data)}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			h := both[i%2]
			v, err := h.Keep(t.Context(), web, Version{How: API}, text(fmt.Sprint(i)))
			if err != nil {
				t.Error(err)
			} else if _, files, err := h.Read(t.Context(), web, v.Number); err != nil || string(files["compose.pkl"].Content) != fmt.Sprint(i) {
				t.Errorf("version %d: %v", v.Number, err)
			}
		})
	}
	wg.Wait()
	if got := numbers(t, both[0], web); len(got) != 20 || got[0] != 20 || got[19] != 1 {
		t.Fatal(got)
	}
}

// Saves make one pack of many now and then, and no Git is left running: one
// would still have the lock.
// Not parallel: a program that another test starts has the lock for a moment.
func TestRepack(t *testing.T) {
	data := t.TempDir()
	h := open(t, data)
	most := 0
	for i := range 2*maxPacks + 10 {
		keep(t, h, web, text(fmt.Sprint(i)))
		lock, err := os.Open(filepath.Join(filepath.Dir(repositories(t, data)[0]), "lock"))
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			t.Fatal("a Git is still running after a save")
		}
		lock.Close()
		packs, _ := filepath.Glob(filepath.Join(repositories(t, data)[0], "objects/pack/*.pack"))
		most = max(most, len(packs))
	}
	if most != maxPacks {
		t.Fatalf("%d packs", most)
	}
	for i := range 2*maxPacks + 10 {
		reads(t, h, web, i+1, text(fmt.Sprint(i)))
	}
}

func TestClear(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	if err := h.Clear(t.Context(), web); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"one", "two", "three"} {
		keep(t, h, web, text(content))
	}
	newest := keep(t, h, web, text("three"))
	old := repositories(t, data)[0]
	aside := filepath.Join(t.TempDir(), "old")
	if err := os.CopyFS(aside, os.DirFS(old)); err != nil {
		t.Fatal(err)
	}
	onlyNewest := func(h *History) {
		t.Helper()
		list, err := h.List(t.Context(), web, 0, 10)
		if err != nil || len(list) != 1 || !same(list[0], newest) || list[0].Changed != 2 {
			t.Fatalf("%+v, %v", list, err)
		}
		reads(t, h, web, 3, text("three"))
		if _, _, err := h.Read(t.Context(), web, 2); !errors.Is(err, ErrNoVersion) {
			t.Fatal(err)
		}
		dirs := repositories(t, data)
		if len(dirs) != 1 || dirs[0] == old {
			t.Fatalf("still there: %v", dirs)
		}
		out, err := exec.Command("git", "--git-dir="+dirs[0], "cat-file", "--batch-all-objects", "--batch").Output()
		if err != nil || strings.Contains(string(out), "\none\n") || strings.Contains(string(out), "\ntwo\n") || !strings.Contains(string(out), "\nthree\n") {
			t.Fatalf("objects after clearing: %q, %v", out, err)
		}
	}
	if err := h.Clear(t.Context(), web); err != nil {
		t.Fatal(err)
	}
	onlyNewest(h)

	// Brine stopped after the step, before the old one was gone.
	for _, name := range []string{old, filepath.Join(filepath.Dir(old), "new")} {
		if err := os.CopyFS(name, os.DirFS(aside)); err != nil {
			t.Fatal(err)
		}
	}
	reads(t, h, web, 3, text("three"))
	onlyNewest(open(t, data))
	if v := keep(t, h, web, text("four")); v.Number != 4 {
		t.Fatalf("%+v", v)
	}
}

func TestDamage(t *testing.T) {
	t.Parallel()
	for what, damage := range map[string]func(dir string) error{
		"no branch":           func(dir string) error { return os.Remove(filepath.Join(dir, "refs/heads/main")) },
		"an empty branch":     func(dir string) error { return os.Truncate(filepath.Join(dir, "refs/heads/main"), 0) },
		"no HEAD":             func(dir string) error { return os.Remove(filepath.Join(dir, "HEAD")) },
		"a damaged config":    func(dir string) error { return os.WriteFile(filepath.Join(dir, "config"), []byte("[core"), 0o600) },
		"an empty repository": func(dir string) error { return errors.Join(os.RemoveAll(dir), os.Mkdir(dir, 0o700)) },
		"no objects":          func(dir string) error { return os.RemoveAll(filepath.Join(dir, "objects/pack")) },
		"a branch that is nowhere": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "refs/heads/main"), []byte(strings.Repeat("ab", 20)+"\n"), 0o600)
		},
		"cut packs": func(dir string) error {
			packs, err := filepath.Glob(filepath.Join(dir, "objects/pack/*.pack"))
			for _, pack := range packs {
				err = errors.Join(err, os.Chmod(pack, 0o600), os.Truncate(pack, 40))
			}
			return err
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			data := t.TempDir()
			h := open(t, data)
			keep(t, h, web, text("one"))
			keep(t, h, web, text("two"))
			dir := repositories(t, data)[0]
			if err := damage(dir); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, dir)
			h = open(t, data)
			_, listed := h.List(t.Context(), web, 0, 10)
			_, _, read := h.Read(t.Context(), web, 1)
			_, kept := h.Keep(t.Context(), web, Version{Entrypoint: "compose.pkl"}, text("three"))
			for call, err := range map[string]error{"List": listed, "Read": read, "Keep": kept, "Clear": h.Clear(t.Context(), web)} {
				if !errors.Is(err, ErrUnreadable) || strings.Contains(fmt.Sprint(err), secret) {
					t.Errorf("%s: %v", call, err)
				}
			}
			if after := snapshot(t, dir); !maps.Equal(before, after) || len(repositories(t, data)) != 1 {
				t.Error("the damaged repository was changed")
			}
		})
	}
}

// Content that is not what was kept is not passed off as it, although Git takes
// it: here a commit of somebody else's making.
func TestReadChecksContent(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	r := &repository{git: git.New(), dir: repositories(t, data)[0]}
	newest, err := r.newest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	newest.Number++
	if err := r.write(t.Context(), r.dir, newest.id, newest.Version, text("two")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Read(t.Context(), web, 2); !errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			var data []byte
			data, err = os.ReadFile(filepath.Join(dir, name))
			files[name] = string(data)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestOff(t *testing.T) {
	script := func(says string) string {
		path := filepath.Join(t.TempDir(), "git")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+says+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for binary, why := range map[string]string{
		filepath.Join(t.TempDir(), "none"):  "not installed",
		script("exit 1"):                    "does not run",
		script("echo git version 2.35.9"):   "needs Git 2.36 or later, and this machine has 2.35",
		script("echo git version 1.99.0"):   "needs Git 2.36",
		script("echo something else"):       "unknown",
		script("echo git version of today"): "unknown",
	} {
		data := t.TempDir()
		h := Open(t.Context(), data, nil, &git.Runner{Binary: binary})
		_, kept := h.Keep(t.Context(), web, Version{}, text("one"))
		_, listed := h.List(t.Context(), web, 0, 1)
		for _, err := range []error{h.Available(t.Context()), kept, listed, h.Clear(t.Context(), web)} {
			if !errors.Is(err, ErrOff) || !strings.Contains(err.Error(), why) {
				t.Errorf("%s: %v", why, err)
			}
		}
		if entries, _ := os.ReadDir(data); len(entries) > 0 {
			t.Errorf("%s: something was made", why)
		}
	}
	for _, version := range []string{"2.36.0", "2.50.1 (Apple Git-155)", "3.0.0"} {
		h := Open(t.Context(), t.TempDir(), nil, &git.Runner{Binary: script("echo 'git version " + version + "'")})
		if err := h.Available(t.Context()); err != nil {
			t.Error(err)
		}
	}
}

// What is wrong with one stack's folder leaves the others their history.
func TestOpenBesideABadFolder(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	keep(t, open(t, data), web, text("one"))
	bad := filepath.Join(data, "history", "bad-20260101T000000.000000000Z")
	if err := errors.Join(os.MkdirAll(filepath.Join(bad, "lock"), 0o700), os.WriteFile(filepath.Join(data, "history", ".DS_Store"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	reads(t, open(t, data), web, 1, text("one"))
}

func TestCancelled(t *testing.T) {
	t.Parallel()
	h := open(t, t.TempDir())
	keep(t, h, web, text("one"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.List(ctx, web, 0, 1); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
}

// A stack may be deleted, and its history with it, while a save waits for that
// history.
func TestAStackDeletedDuringASave(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	folders, err := filepath.Glob(filepath.Join(data, "history", "web-*"))
	if err != nil || len(folders) != 1 {
		t.Fatal(folders, err)
	}
	folder := folders[0]
	held, err := h.hold(t.Context(), folder, unix.LOCK_EX)
	testutil.OK(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := h.Keep(context.Background(), web, Version{Entrypoint: "compose.pkl"}, text("two"))
		done <- err
	}()
	time.Sleep(100 * time.Millisecond) // so that it waits
	testutil.OK(t, os.RemoveAll(folder))
	held.release()
	if err := <-done; !errors.Is(err, store.ErrStackNotFound) {
		t.Fatal(err)
	}
}
