package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStaticFilesAreCompressedAndRevalidated(t *testing.T) {
	t.Parallel()
	h := serveEmbedded(http.NotFoundHandler())
	get := func(header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/static/ui.js", nil)
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	want, err := staticFS.ReadFile("static/ui.js")
	if err != nil {
		t.Fatal(err)
	}
	plain := get()
	if plain.Body.String() != string(want) || plain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("plain: %d %v", plain.Code, plain.Header())
	}
	packed := get("Accept-Encoding", "br, gzip")
	zr, err := gzip.NewReader(packed.Body)
	if err != nil {
		t.Fatal(err, packed.Header())
	}
	if got, err := io.ReadAll(zr); err != nil || string(got) != string(want) {
		t.Fatal("gzip differs", err)
	}
	if get("Accept-Encoding", "gzip;q=0").Header().Get("Content-Encoding") != "" {
		t.Fatal("gzip sent though refused")
	}
	tag, packedTag := plain.Header().Get("ETag"), packed.Header().Get("ETag")
	if tag == "" || tag == packedTag || packed.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("validators: %q %q", tag, packedTag)
	}
	if w := get("Accept-Encoding", "gzip", "If-None-Match", packedTag); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("current file: %d, %d bytes", w.Code, w.Body.Len())
	}
	if w := get("If-None-Match", `"old"`); w.Code != http.StatusOK {
		t.Fatalf("stale file: %d", w.Code)
	}
}

// One compressor makes them all, so each file must still be its own.
func TestCompressedFilesAreWhole(t *testing.T) {
	t.Parallel()
	for name, a := range embeddedAssets() {
		if a.gz == nil {
			continue
		}
		zr, err := gzip.NewReader(bytes.NewReader(a.gz))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if raw, err := io.ReadAll(zr); err != nil || !bytes.Equal(raw, a.raw) {
			t.Errorf("%s is another file compressed (%v)", name, err)
		}
	}
}
