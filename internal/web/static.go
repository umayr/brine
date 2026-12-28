package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"sync"
	"time"

	"github.com/umayr/brine/internal/auth"
)

//go:embed static
var staticFS embed.FS

// ThemeCSS is the theme file, for what shows the UI's colours outside a
// browser, as alert e-mail does.
func ThemeCSS() string {
	css, err := staticFS.ReadFile("static/theme.css")
	if err != nil {
		panic(err)
	}
	return string(css)
}

// A phone takes the manifest only under its own type, and Go names no type for a
// font; not every system knows either.
func init() {
	for ext, kind := range map[string]string{".webmanifest": "application/manifest+json", ".woff2": "font/woff2"} {
		if err := mime.AddExtensionType(ext, kind); err != nil {
			panic(err)
		}
	}
}

// asset is an embedded file as it is served: its bytes, gzip's when those are
// smaller, and a tag that changes when the content does.
type asset struct {
	raw, gz []byte
	tag     string
}

// embeddedAssets is worked out once a process: embedded files never change and
// carry no modification time a browser could revalidate with.
var embeddedAssets = sync.OnceValue(func() map[string]asset {
	assets := map[string]asset{}
	// One of each for all files: a compressor alone takes over a megabyte.
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	err := fs.WalkDir(staticFS, "static", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := staticFS.ReadFile(name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		a := asset{raw: raw, tag: hex.EncodeToString(sum[:16])}
		buf.Reset()
		zw.Reset(&buf)
		_, _ = zw.Write(raw) // a bytes.Buffer takes everything
		_ = zw.Close()
		if buf.Len() < len(raw) {
			a.gz = bytes.Clone(buf.Bytes())
		}
		assets["/"+name] = a
		return nil
	})
	if err != nil {
		panic(err) // the files are part of the program
	}
	return assets
})

// The sign-in pages are auth's, which cannot ask for an address itself.
func init() { auth.StaticURL = staticURL }

// staticURL is the address a page loads the file of static/ at. It names the
// content, so what a browser got there is good for as long as it asks for it.
func staticURL(name string) string {
	at := "/static/" + name
	if a, ok := embeddedAssets()[at]; ok {
		at += "?v=" + a.tag
	}
	return at
}

// serveEmbedded serves the embedded files, and leaves what is not one to next.
func serveEmbedded(next http.Handler) http.Handler {
	assets := embeddedAssets()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := assets[r.URL.Path]
		if !ok || r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		body, tag := a.raw, a.tag
		if a.gz != nil {
			w.Header().Set("Vary", "Accept-Encoding")
			if acceptsGzip(r) {
				body, tag = a.gz, tag+"-gzip"
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			}
		}
		w.Header().Set("ETag", `"`+tag+`"`)
		// Only of the content asked for: a page of another release asks for
		// another, and must not keep this one in its place.
		if r.URL.Query().Get("v") == a.tag {
			w.Header().Set("Cache-Control", "max-age=31536000, immutable")
		}
		http.ServeContent(w, r, path.Base(r.URL.Path), time.Time{}, bytes.NewReader(body))
	})
}
