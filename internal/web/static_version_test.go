package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/testutil"
)

const (
	immutable = "max-age=31536000, immutable"
	// The one address that stays as it is: a browser tells an app added to the
	// home screen apart, and updates it, by where its manifest is.
	manifest = "/static/phone/app.webmanifest"
)

var (
	staticAddress = regexp.MustCompile(`/static/[^"'\s<>)\x60]*`)
	staticCall    = regexp.MustCompile(`\{\{static "([^"]+)"\}\}`)
	// What html/template writes for an address in a script's string.
	fromScript = strings.NewReplacer(`\/`, `/`, `\u003d`, `=`)
)

// Every address of a static file that a page is sent with names what that file
// holds, so the browser may keep it.
func TestPagesAskForStaticFilesByContent(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.router.(chi.Router).Get("/login", r.handler.Auth.HandleLogin)

	pages := []string{
		"/login", "/", "/stacks", "/stacks/new", "/stacks/local/web", "/stacks/local/web?tab=compose", "/containers", "/resources/images", "/resources/networks",
		"/hosts", "/activity", "/attention", "/routines", "/recipes", "/settings", "/settings/live-updates", "/settings/logs",
	}
	seen := map[string]bool{}
	for _, page := range pages {
		header := r.session
		if page == "/login" {
			header = nil
		}
		w := r.do("GET", page, header, nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", page, w.Code)
			continue
		}
		for _, address := range staticAddress.FindAllString(fromScript.Replace(w.Body.String()), -1) {
			if address == manifest || seen[address] {
				continue
			}
			seen[address] = true
			got := r.do("GET", address, nil, nil)
			if got.Code != 200 || got.Header().Get("Cache-Control") != immutable {
				t.Errorf("%s asks for %s: %d %q", page, address, got.Code, got.Header().Get("Cache-Control"))
			}
		}
	}
	for _, name := range []string{"theme.js", "theme.css", "vendor/brine.css", "vendor/app.js", "vendor/htmx.min.js", "stack-page.js", "vendor/editor.js", "vendor/modes.js"} {
		if !seen[staticURL(name)] {
			t.Errorf("no page asked for %s; the pages read were %d", name, len(seen))
		}
	}
}

// No template writes an address by hand, also one of a page no test renders, and
// each names a file there is.
func TestTemplatesNameStaticFilesByContent(t *testing.T) {
	t.Parallel()
	sources := map[string]string{}
	testutil.OK(t, fs.WalkDir(templateFS, "templates", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := templateFS.ReadFile(name)
		sources[name] = string(data)
		return err
	}))
	for _, name := range []string{"../auth/auth.go", "../auth/factor_pages.go"} {
		data, err := os.ReadFile(name)
		testutil.OK(t, err)
		sources[name] = string(data)
	}
	written := regexp.MustCompile(`((src|href)=|from |import\()["']` + `/static/[^"']*`)
	for name, source := range sources {
		for _, m := range written.FindAllString(source, -1) {
			if !strings.HasSuffix(m, manifest) {
				t.Errorf("%s writes %s", name, m)
			}
		}
		for _, m := range staticCall.FindAllStringSubmatch(source, -1) {
			if _, ok := embeddedAssets()["/static/"+m[1]]; !ok {
				t.Errorf("%s names %s, which is not there", name, m[1])
			}
		}
	}
	// A script that loads another must ask by the address its page uses, or
	// the browser loads it twice.
	testutil.OK(t, fs.WalkDir(staticFS, "static", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".js") {
			return err
		}
		data, err := staticFS.ReadFile(name)
		if written.Match(data) {
			t.Errorf("%s writes %s", name, written.Find(data))
		}
		return err
	}))
}

func TestOnlyTheContentAskedForIsKept(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, false)
	right := staticURL("theme.css")
	_, tag, _ := strings.Cut(right, "?v=")
	_, other, _ := strings.Cut(staticURL("theme.js"), "?v=")
	if tag == "" || other == "" || tag == other {
		t.Fatalf("tags: %q %q", tag, other)
	}
	get := func(address string, headers ...string) *httptest.ResponseRecorder {
		header := map[string]string{}
		for i := 0; i < len(headers); i += 2 {
			header[headers[i]] = headers[i+1]
		}
		return rig.do("GET", address, header, nil)
	}
	for _, query := range []string{"", "?v=", "?v=shell-3", "?v=" + other, "?v=" + tag + "-gzip", "?v=" + url.QueryEscape(tag+" "), "?v=old&v=" + tag, "?V=" + tag} {
		if w := get("/static/theme.css" + query); w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%q: %d %q", query, w.Code, w.Header().Get("Cache-Control"))
		}
	}
	plain := get(right)
	packed := get(right, "Accept-Encoding", "gzip")
	if plain.Header().Get("Cache-Control") != immutable || packed.Header().Get("Cache-Control") != immutable || packed.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("right version: %v %v", plain.Header(), packed.Header())
	}
	if w := get(right, "If-None-Match", plain.Header().Get("ETag")); w.Code != http.StatusNotModified || w.Header().Get("Cache-Control") != immutable {
		t.Errorf("revalidated: %d %v", w.Code, w.Header())
	}
	// An error is not the file, whatever was asked.
	for address, w := range map[string]*httptest.ResponseRecorder{
		"range":   get(right, "Range", "bytes=999999999-"),
		"missing": get("/static/gone.css?v=" + tag),
	} {
		if w.Code < 400 || strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("%s: %d %q", address, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}
