package web

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

// every byte value, so nothing is treated as text.
func allBytes() []byte {
	b := make([]byte, 256)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

func (r *deployRig) upload(path, filename, from string, data []byte, header map[string]string) *httptest.ResponseRecorder {
	r.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if filename != "" {
		_ = mw.WriteField("path", filename)
	}
	if from != "" {
		fw, _ := mw.CreateFormFile("file", from)
		_, _ = fw.Write(data)
	}
	_ = mw.Close()
	req := httptest.NewRequest("POST", path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.router.ServeHTTP(w, req)
	return w
}

// A binary file is uploaded, listed, shown without its bytes, downloaded as the
// exact bytes, replaced, shipped in the archive and deleted; nothing about it
// is ever treated as text or as a page.
func TestWorkspaceBinaryFileEndToEnd(t *testing.T) {
	r := newDeployRig(t)
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.handler.recipes = recipes
	data := allBytes()
	if w := r.upload("/web/stacks/web/files/upload", "certs/server.p12", "any.p12", data, nil); w.Code == 200 {
		t.Fatalf("an upload without a session was accepted: %d", w.Code)
	}
	w := r.upload("/web/stacks/web/files/upload", "certs/server.p12", "any.p12", data, r.session)
	if w.Code != 200 || w.Header().Get("HX-Redirect") != "/stacks/web/edit?file=certs%2Fserver.p12" {
		t.Fatalf("upload: %d %q %s", w.Code, w.Header().Get("HX-Redirect"), w.Body.String())
	}
	// The name defaults to the file's own.
	if w := r.upload("/web/stacks/web/files/upload", "", `C:\fakepath\ca.crt`, []byte("\xff\xfe"), r.session); w.Header().Get("HX-Redirect") != "/stacks/web/edit?file=ca.crt" {
		t.Fatalf("default name: %d %q %s", w.Code, w.Header().Get("HX-Redirect"), w.Body.String())
	}

	w = r.do("GET", "/stacks/web/edit?file=certs%2Fserver.p12", r.session, nil)
	page := w.Body.String()
	if w.Code != 200 || !strings.Contains(page, "256 bytes") || !strings.Contains(page, "not text") || !strings.Contains(page, "Download") ||
		strings.Contains(page, `id="pkl-editor"`) || strings.Contains(page, `id="editor-form"`) || !strings.Contains(page, `hx-delete="/web/stacks/web/files/certs%2Fserver.p12"`) ||
		!strings.Contains(page, `href="/web/stacks/web/download?file=certs%2Fserver.p12"`) || !strings.Contains(page, `id="replace-file-form"`) {
		t.Fatalf("editor: %d %s", w.Code, page)
	}
	if !strings.Contains(page, ">certs/server.p12<") && !strings.Contains(page, "certs/server.p12") {
		t.Fatal("the list does not show the file")
	}

	w = r.do("GET", "/web/stacks/web/download?file=certs%2Fserver.p12", r.session, nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) || w.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("download: %d %v %d bytes", w.Code, w.Header(), w.Body.Len())
	}
	if w := r.do("GET", "/web/stacks/web/download?file=certs%2Fserver.p12", nil, nil); w.Code == 200 {
		t.Fatalf("a download without a session: %d", w.Code)
	}
	if w := r.do("GET", "/web/stacks/web/download?file=..%2Fmeta.json", r.session, nil); w.Code == 200 {
		t.Fatalf("download of meta.json: %d", w.Code)
	}

	// Pkl is text; a text file's text editor still refuses bytes that are not.
	if w := r.upload("/web/stacks/web/files/upload", "x.pkl", "x.pkl", data, r.session); w.Header().Get("HX-Redirect") != "" || !strings.Contains(w.Body.String(), "Pkl") {
		t.Fatalf("a Pkl upload: %d %s", w.Code, w.Body.String())
	}
	if w := r.upload("/web/stacks/web/files/upload", "meta.json", "meta.json", []byte("{}"), r.session); w.Header().Get("HX-Redirect") != "" {
		t.Fatalf("meta.json upload: %d %s", w.Code, w.Body.String())
	}
	if w := r.upload("/web/stacks/web/files/upload", "big.bin", "big.bin", make([]byte, 5<<20), r.session); w.Header().Get("HX-Redirect") != "" {
		t.Fatalf("an oversize upload: %d %s", w.Code, w.Body.String())
	}
	if w := r.upload("/web/stacks/web/files/upload", "none.bin", "", nil, r.session); w.Header().Get("HX-Redirect") != "" {
		t.Fatalf("an upload without a file: %d", w.Code)
	}

	// The archive sent to a host carries the bytes.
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
	got := map[string][]byte{}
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
		got[h.Name] = b
	}
	if !bytes.Equal(got["certs/server.p12"], data) || !bytes.Equal(got["ca.crt"], []byte("\xff\xfe")) {
		t.Fatalf("archive = %d entries, p12 %d bytes", len(got), len(got["certs/server.p12"]))
	}

	// Replace keeps the name and puts in the new bytes.
	if w := r.upload("/web/stacks/web/files/upload", "certs/server.p12", "new.p12", []byte{0, 1, 2}, r.session); w.Code != 200 {
		t.Fatalf("replace: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("GET", "/web/stacks/web/download?file=certs%2Fserver.p12", r.session, nil); !bytes.Equal(w.Body.Bytes(), []byte{0, 1, 2}) {
		t.Fatalf("replaced: %x", w.Body.Bytes())
	}
	if w := r.do("DELETE", "/web/stacks/web/files/certs%2Fserver.p12", r.session, nil); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("GET", "/web/stacks/web/download?file=certs%2Fserver.p12", r.session, nil); w.Code != 404 {
		t.Fatalf("after delete: %d", w.Code)
	}
}

// In a Git stack, download and the editor read only what the stack deploys:
// what Git tracks and what the editor keeps, not what a container wrote into
// the checkout through a bind.
func TestGitStackServesOnlyTheFilesItDeploys(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := newDeployRig(t)
	recipes, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.handler.recipes = recipes
	r.handler.git = gitpkg.New()
	repo, _ := r.store.RepoDir("g")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "certs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "certs", "server.der"), allBytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "certs", "note.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "source")
	if _, err := r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "certs", "leak.bin"), []byte{9, 9}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "cache.bin"), []byte{0, 1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.store.WriteFile("g", "extra.pkl", "x = 1\n"); err != nil {
		t.Fatal(err)
	}
	get := func(file string) *httptest.ResponseRecorder {
		return r.do("GET", "/web/stacks/g/download?file="+file, r.session, nil)
	}
	if w := get("compose.pkl"); w.Code != 200 {
		t.Fatalf("a tracked file: %d", w.Code)
	}
	if w := get("extra.pkl"); w.Code != 200 {
		t.Fatalf("a file the editor keeps: %d", w.Code)
	}
	// A tracked binary file deploys: it is shown read-only and downloads exactly.
	if w := get("certs%2Fserver.der"); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), allBytes()) {
		t.Fatalf("a tracked binary file: %d %d bytes", w.Code, w.Body.Len())
	}
	w := r.do("GET", "/stacks/g/edit?file=certs%2Fserver.der", r.session, nil)
	page := w.Body.String()
	if w.Code != 200 || !strings.Contains(page, "256 bytes") || !strings.Contains(page, "Download") || strings.Contains(page, "replace-file-form") || strings.Contains(page, "Delete file") || !strings.Contains(page, "Tracked by Git") {
		t.Fatalf("editor of a tracked binary file: %d %s", w.Code, page)
	}
	// A tracked text file that is not Pkl is shown, read only, with no Save.
	w = r.do("GET", "/stacks/g/edit?file=certs%2Fnote.txt", r.session, nil)
	page = w.Body.String()
	if w.Code != 200 || !strings.Contains(page, "hello") || !strings.Contains(page, "readonly") || strings.Contains(page, "editor-form") || strings.Contains(page, ">Save<") || !strings.Contains(page, "Tracked by Git") {
		t.Fatalf("editor of a tracked text file: %d %s", w.Code, page)
	}
	if w := get("certs%2Fleak.bin"); w.Code != 404 {
		t.Fatalf("an untracked file: %d", w.Code)
	}
	if w := get("cache.bin"); w.Code != 404 || bytes.Contains(w.Body.Bytes(), []byte{0, 1, 2}) {
		t.Fatalf("a file a container wrote: %d", w.Code)
	}
	if w := r.do("GET", "/stacks/g/edit?file=cache.bin", r.session, nil); w.Code != 404 {
		t.Fatalf("the editor read a file a container wrote: %d", w.Code)
	}
	if w := r.do("GET", "/stacks/g/edit?file=compose.pkl", r.session, nil); w.Code != 200 {
		t.Fatalf("the editor read a tracked file: %d", w.Code)
	}
}
