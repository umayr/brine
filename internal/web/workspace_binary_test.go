package web

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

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
