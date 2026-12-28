package history

import (
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// saves is a stack that was there before its history.
func saves(t *testing.T) (string, *History, *store.FSStore, *store.Stack) {
	t.Helper()
	data := t.TempDir()
	h := open(t, data)
	stack, err := h.stacks.Create("app", "// one")
	if err != nil {
		t.Fatal(err)
	}
	return data, h, h.stacks, stack
}

func said(t *testing.T, h *History, stack *store.Stack) (all []string) {
	t.Helper()
	list, err := h.List(t.Context(), stack, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range slices.Backward(list) {
		all = append(all, string(v.How)+" "+v.By)
	}
	return all
}

func TestSaving(t *testing.T) {
	t.Parallel()
	data, h, stacks, app := saves(t)
	save := func(content string) {
		defer h.Saving(t.Context(), "app", "ana", Browser)()
		if err := stacks.WriteFile("app", "compose.pkl", content); err != nil {
			t.Error(err)
		}
	}
	save("// two")
	save("// two")
	if err := os.WriteFile(filepath.Join(data, "stacks", "app", "compose.pkl"), []byte("// theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	// What a container wrote there is not source.
	if err := os.WriteFile(filepath.Join(data, "stacks", "app", "data.db"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	save("// three")
	if got := said(t, h, app); !slices.Equal(got, []string{"outside ", "browser ana", "outside ", "browser ana"}) {
		t.Fatalf("%q", got)
	}
	for i, content := range []string{"// one", "// two", "// theirs", "// three"} {
		reads(t, h, app, i+1, map[string]File{"compose.pkl": {Content: []byte(content)}})
	}
	now, files, err := h.Now(app)
	list, _ := h.List(t.Context(), app, 0, 1)
	if err != nil || len(files) != 1 || now.Digest != list[0].Digest {
		t.Fatalf("%+v, %v", now, err)
	}
}

func TestChangedFilesAreCounted(t *testing.T) {
	t.Parallel()
	h := open(t, t.TempDir())
	files := text("one")
	keep(t, h, web, files)
	files["odd\nname \"é\""] = File{Content: []byte("x")}
	files["compose.pkl"] = File{Content: []byte("two")}
	keep(t, h, web, files)
	delete(files, "conf/app.env")
	keep(t, h, web, files)
	if _, err := h.Keep(t.Context(), web, Version{Entrypoint: "other.pkl"}, files); err != nil {
		t.Fatal(err)
	}
	list, err := h.List(t.Context(), web, 0, -1)
	var got []int
	for _, v := range list {
		got = append(got, v.Changed)
	}
	if err != nil || !slices.Equal(got, []int{0, 1, 2, 2}) {
		t.Fatalf("%v, %v", got, err)
	}
}

// Whatever becomes of the history, the save goes on.
func TestASaveStands(t *testing.T) {
	t.Parallel()
	data, h, stacks, app := saves(t)
	h.Saved(t.Context(), "app", "ana", Browser)
	repository, _ := filepath.Glob(filepath.Join(data, "history", "app-*", "1"))
	if err := os.Remove(filepath.Join(repository[0], "HEAD")); err != nil {
		t.Fatal(err)
	}
	slow := Open(t.Context(), t.TempDir(), stacks, &git.Runner{Binary: filepath.Join(t.TempDir(), "none")})
	for _, h := range []*History{h, slow, nil} {
		h.Saving(t.Context(), "app", "ana", Browser)()
	}
	if _, err := h.List(t.Context(), app, 0, 1); !errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	again := &store.Stack{ID: "web", Name: "web", CreatedAt: web.CreatedAt.Add(time.Hour)}
	other := &store.Stack{ID: "web-2", Name: "web-2", CreatedAt: web.CreatedAt}
	for _, stack := range []*store.Stack{web, again, other} {
		keep(t, h, stack, text("one"))
	}
	damaged, _ := filepath.Glob(filepath.Join(data, "history", "web-20*", "1", "HEAD"))
	if err := os.WriteFile(damaged[0], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.Remove(t.Context(), "web"); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(filepath.Join(data, "history"))
	if len(left) != 1 || !strings.HasPrefix(left[0].Name(), "web-2-") || len(numbers(t, h, other)) != 1 {
		t.Fatal(left)
	}
	if err := open(t, t.TempDir()).Remove(t.Context(), "web"); err != nil {
		t.Fatal(err)
	}
}

// The page tells by the digest which version a deploy was of.
func TestDigestIsThatOfADeploy(t *testing.T) {
	files := odd()
	for name, f := range files {
		files[name] = File{Content: f.Content}
	}
	source := hostdeploy.Source{Archive: func() (io.ReadCloser, error) {
		return hostdeploy.ArchiveFiles(slices.Collect(maps.Keys(files)), func(name string) (string, error) { return string(files[name].Content), nil })
	}}
	deployed, err := hostdeploy.DigestSource(source, "compose.pkl")
	if err != nil || deployed.Files != digest("compose.pkl", files) {
		t.Fatalf("a deploy has %s, a version %s: %v", deployed.Files, digest("compose.pkl", files), err)
	}
}
