package server

import (
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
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

	var manifest struct {
		StartURL string `json:"start_url"`
		Display  string `json:"display"`
		Icons    []struct{ Src, Sizes, Purpose string }
	}
	testutil.OK(t, json.Unmarshal(get("/static/vendor/app.webmanifest", "", "application/manifest+json").Body.Bytes(), &manifest))
	if manifest.StartURL != "/" || manifest.Display != "standalone" {
		t.Fatalf("manifest: %+v", manifest)
	}
	sizes := map[string]string{"/static/vendor/apple-touch-icon.png": "180x180"}
	masked := false
	for _, icon := range manifest.Icons {
		sizes[icon.Src] = icon.Sizes
		masked = masked || icon.Purpose == "maskable"
	}
	if !masked || len(sizes) != 4 {
		t.Fatalf("icons: %+v", manifest.Icons)
	}
	for src, want := range sizes {
		picture, err := png.Decode(get(src, "", "image/png").Body)
		testutil.OK(t, err)
		if got := fmt.Sprintf("%dx%d", picture.Bounds().Dx(), picture.Bounds().Dy()); got != want {
			t.Errorf("%s is %s, not %s", src, got, want)
		}
	}

	for path, token := range map[string]string{"/login": "", "/": "fixture-only-token"} {
		head, _, _ := strings.Cut(get(path, token, "text/html").Body.String(), "</head>")
		for _, want := range []string{
			`viewport-fit=cover`, `<meta name="theme-color"`,
			`<link rel="manifest" href="/static/vendor/app.webmanifest">`,
			`<link rel="apple-touch-icon" href="/static/vendor/apple-touch-icon.png">`,
		} {
			if !strings.Contains(head, want) {
				t.Errorf("%s: the head lacks %s", path, want)
			}
		}
	}
}
