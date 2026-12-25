package web

import (
	"archive/tar"
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// A workspace stack keeps a config it binds, the editor leaves it as text, and
// the archive sent to a host carries it beside the Pkl files.
func TestWorkspaceStackFilesCarryABoundConfig(t *testing.T) {
	r := newDeployRig(t)
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.handler.recipes = recipes
	if w := r.post("/web/stacks/web/files", url.Values{"filename": {"nginx.conf"}}); w.Code != 200 || w.Header().Get("HX-Redirect") != "/stacks/web/edit?file=nginx.conf" {
		t.Fatalf("create: %d %q %s", w.Code, w.Header().Get("HX-Redirect"), w.Body.String())
	}
	w := r.do("PUT", "/web/stacks/web/files/nginx.conf", r.session, url.Values{"pkl_content": {"server {}\n"}})
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	for _, name := range []string{"meta.json", ".env", "a/../b.conf", "a/x.pkl", "/etc/b.conf"} {
		if w := r.post("/web/stacks/web/files", url.Values{"filename": {name}}); strings.Contains(w.Header().Get("HX-Redirect"), "edit") {
			t.Errorf("%s was created", name)
		}
	}

	w = r.do("GET", "/stacks/web/edit?file=nginx.conf", r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "File contents: <b><bdi>nginx.conf") ||
		!strings.Contains(body, `disabled title="only Pkl files are validated"`) || !strings.Contains(body, `disabled title="only Pkl files are formatted"`) {
		t.Fatalf("editor: %d %s", w.Code, body)
	}
	w = r.do("GET", "/stacks/web/edit?file=compose.pkl", r.session, nil)
	if strings.Contains(w.Body.String(), "only Pkl files are") {
		t.Fatal("a Pkl file's Validate or Format is disabled")
	}

	form := url.Values{"pkl_content": {"server {}\n"}, "active_file": {"nginx.conf"}}
	if w := r.post("/web/stacks/web/validate", form); !strings.Contains(w.Body.String(), "Only Pkl files are validated") {
		t.Errorf("validate: %d %s", w.Code, w.Body.String())
	}
	if w := r.post("/web/stacks/web/fmt", form); w.Code != 422 {
		t.Errorf("fmt: %d %s", w.Code, w.Body.String())
	}

	stack, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	src, err := r.handler.deploys.Source(context.Background(), stack, nil)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := src.Archive()
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	got := map[string]string{}
	tr := tar.NewReader(archive)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		got[h.Name] = string(b)
	}
	if got["nginx.conf"] != "server {}\n" || got["compose.pkl"] == "" {
		t.Fatalf("archive = %v", got)
	}
}

// A module below the top level is part of what a workspace stack deploys, on
// this machine and on a host: the archive carries lib/x.pkl, and not what a
// container keeps in a data folder.
func TestWorkspaceArchiveCarriesNestedModules(t *testing.T) {
	r := newDeployRig(t)
	stack, _ := r.store.Get("web")
	folder := filepath.Dir(stack.PklPath)
	for p, c := range map[string]string{"lib/x.pkl": "x = 1\n", "lib/deep/PklProject": "p\n", "data/db/blob.bin": "binary", "data/notes.txt": "n", ".git/config.pkl": "no"} {
		if err := os.MkdirAll(filepath.Join(folder, filepath.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, p), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	archive := func() (map[string]string, error) {
		src, err := r.handler.deploys.Source(context.Background(), stack, nil)
		if err != nil {
			return nil, err
		}
		rc, err := src.Archive()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		got := map[string]string{}
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return got, nil
			}
			if err != nil {
				return nil, err
			}
			b, _ := io.ReadAll(tr)
			got[h.Name] = string(b)
		}
	}
	got, err := archive()
	if err != nil {
		t.Fatal(err)
	}
	if got["lib/x.pkl"] != "x = 1\n" || got["lib/deep/PklProject"] != "p\n" || got["compose.pkl"] == "" || len(got) != 3 {
		t.Fatalf("archive = %v", got)
	}
	// A module that is a link is a source that cannot be read.
	outside := filepath.Join(t.TempDir(), "o.pkl")
	os.WriteFile(outside, []byte("o"), 0o600)
	if err := os.Symlink(outside, filepath.Join(folder, "lib", "link.pkl")); err != nil {
		t.Fatal(err)
	}
	if _, err := archive(); err == nil || !strings.Contains(err.Error(), "lib/link.pkl") {
		t.Fatalf("link: %v", err)
	}
}

// A name in the stack's folder that the editor did not make is not found by the
// editor, and says so, rather than failing as if the stack were broken.
func TestEditorSaysAFileThatIsNotTheStacksIsNotFound(t *testing.T) {
	r := newDeployRig(t)
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.handler.recipes = recipes
	stack, _ := r.store.Get("web")
	if err := os.WriteFile(filepath.Join(filepath.Dir(stack.PklPath), "acme.json"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := r.do("GET", "/stacks/web/edit?file=acme.json", r.session, nil)
	if w.Code != 404 || !strings.Contains(w.Body.String(), "not one of this stack's files") || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("editor: %d %s", w.Code, w.Body.String())
	}
}

// A folder of container data too big to search for modules is skipped, and the
// review says so, instead of the deploy failing or the omission going unseen.
func TestHostReviewSaysWhatTheSearchForModulesLeftOut(t *testing.T) {
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	stack, _ := r.store.Get("web")
	data := filepath.Join(filepath.Dir(stack.PklPath), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10100; i++ {
		if err := os.WriteFile(filepath.Join(data, "f"+strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := r.post("/web/stacks/web/host/plan", nil).Body.String()
	if !strings.Contains(body, "data-host-source-notes") || !strings.Contains(body, "data/ was not searched for modules: more than 10000 entries") {
		t.Fatalf("no note: %s", body)
	}
}

// A config below the top level is a file of the stack like nginx.conf: it is
// created, edited and deleted through its escaped path, shown as plain text, and
// sent in the archive, and what a container wrote beside it is not.
func TestWorkspaceStackFilesCarryANestedConfig(t *testing.T) {
	r := newDeployRig(t)
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.handler.recipes = recipes
	if w := r.post("/web/stacks/web/files", url.Values{"filename": {"conf/nginx.conf"}}); w.Code != 200 || w.Header().Get("HX-Redirect") != "/stacks/web/edit?file=conf%2Fnginx.conf" {
		t.Fatalf("create: %d %q %s", w.Code, w.Header().Get("HX-Redirect"), w.Body.String())
	}
	w := r.do("PUT", "/web/stacks/web/files/conf%2Fnginx.conf", r.session, url.Values{"pkl_content": {"server {}\n"}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Saved") {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	w = r.do("GET", "/stacks/web/edit?file=conf%2Fnginx.conf", r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "File contents: <b><bdi>conf/nginx.conf") || !strings.Contains(body, "server {}") ||
		!strings.Contains(body, `disabled title="only Pkl files are validated"`) || strings.Contains(body, "Nested module") ||
		!strings.Contains(body, `hx-delete="/web/stacks/web/files/conf%2Fnginx.conf"`) {
		t.Fatalf("editor: %d %s", w.Code, body)
	}
	form := url.Values{"pkl_content": {"server {}\n"}, "active_file": {"conf/nginx.conf"}}
	if w := r.post("/web/stacks/web/validate", form); !strings.Contains(w.Body.String(), "Only Pkl files are validated") {
		t.Errorf("validate: %d %s", w.Code, w.Body.String())
	}
	// A file a container wrote beside it is not the stack's.
	stack, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(stack.PklPath), "conf", "cache.db"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := r.handler.deploys.Source(context.Background(), stack, nil)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := src.Archive()
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	got := map[string]string{}
	tr := tar.NewReader(archive)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		got[h.Name] = string(b)
	}
	if got["conf/nginx.conf"] != "server {}\n" || got["compose.pkl"] == "" || len(got) != 2 {
		t.Fatalf("archive = %v", got)
	}
	if w := r.do("DELETE", "/web/stacks/web/files/conf%2Fcache.db", r.session, nil); !strings.Contains(w.Body.String(), "Brine leaves it alone") {
		t.Errorf("deleting a container's file: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("DELETE", "/web/stacks/web/files/conf%2Fnginx.conf", r.session, nil); w.Code != 200 || strings.Contains(w.Body.String(), "alert-error") {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if got, err := os.ReadFile(filepath.Join(filepath.Dir(stack.PklPath), "conf", "cache.db")); err != nil || string(got) != "data" {
		t.Fatalf("the container's file: %q %v", got, err)
	}
}
