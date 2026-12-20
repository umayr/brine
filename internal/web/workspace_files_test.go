package web

import (
	"archive/tar"
	"context"
	"io"
	"net/url"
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
	for _, name := range []string{"meta.json", ".env", "a/b.conf"} {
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
	src, err := r.handler.hostSource(context.Background(), stack)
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
