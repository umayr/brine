package server

import (
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/web"
)

// A browser may ask for the manifest without cookies, so it and its icons are
// served signed out, and both layouts name them.
func TestBrineCanBeAddedToAHomeScreen(t *testing.T) {
	a, err := auth.New(auth.Config{User: "admin", Password: "fixture-only-password", APIToken: "fixture-only-token"})
	testutil.OK(t, err)
	s := newServer(t, Deps{Auth: a})
	get := func(path, token, mediaType string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), mediaType) || len(w.Result().Cookies()) != 0 {
			t.Fatalf("%s: %d %v", path, w.Code, w.Header())
		}
		return w
	}

	// A page names sage's; theme.js puts another accent in its place.
	dark, _, _ := strings.Cut(web.ThemeCSS(), `:root[data-theme="light"]`)
	accents := regexp.MustCompile(`--accent-(\w+): #(\w{6});`).FindAllStringSubmatch(dark, -1)
	if len(accents) < 6 {
		t.Fatalf("accents of the theme: %v", accents)
	}
	for _, accent := range accents {
		name, colour := accent[1], accent[2]
		file := name
		if name == "sage" {
			file = "app"
		}
		var manifest struct {
			ID       string `json:"id"`
			StartURL string `json:"start_url"`
			Display  string `json:"display"`
			Icons    []struct{ Src, Sizes, Purpose string }
		}
		testutil.OK(t, json.Unmarshal(get("/static/phone/"+file+".webmanifest", "", "application/manifest+json").Body.Bytes(), &manifest))
		if manifest.ID != "/" || manifest.StartURL != "/" || manifest.Display != "standalone" {
			t.Fatalf("%s: manifest: %+v", name, manifest)
		}
		sizes := map[string]string{"/static/phone/" + name + "-touch.png": "180x180"}
		masked := false
		for _, icon := range manifest.Icons {
			if !strings.HasPrefix(icon.Src, "/static/phone/"+name+"-") {
				t.Errorf("%s: the manifest names %s", name, icon.Src)
			}
			sizes[icon.Src] = icon.Sizes
			masked = masked || icon.Purpose == "maskable"
		}
		if !masked || len(sizes) != 4 {
			t.Fatalf("%s: icons: %+v", name, manifest.Icons)
		}
		for src, want := range sizes {
			picture, err := png.Decode(get(src, "", "image/png").Body)
			testutil.OK(t, err)
			size := picture.Bounds()
			if got := fmt.Sprintf("%dx%d", size.Dx(), size.Dy()); got != want {
				t.Errorf("%s is %s, not %s", src, got, want)
			}
			// Drawn before the accent changed: run scripts/draw-accent-icons.mjs.
			r, g, b, _ := picture.At(size.Dx()/2, size.Dy()/20).RGBA()
			if got := fmt.Sprintf("%02x%02x%02x", r>>8, g>>8, b>>8); got != colour {
				t.Errorf("%s is #%s, and the accent #%s", src, got, colour)
			}
		}
	}

	for path, token := range map[string]string{"/login": "", "/": "fixture-only-token"} {
		head, _, _ := strings.Cut(get(path, token, "text/html").Body.String(), "</head>")
		for _, want := range []string{
			`viewport-fit=cover`, `<meta name="theme-color"`,
			`<link rel="manifest" href="/static/phone/app.webmanifest">`,
			`<link rel="icon" href="/static/phone/sage-192.png?v=`,
			`<link rel="apple-touch-icon" href="/static/phone/sage-touch.png?v=`,
		} {
			if !strings.Contains(head, want) {
				t.Errorf("%s: the head lacks %s", path, want)
			}
		}
	}
}
