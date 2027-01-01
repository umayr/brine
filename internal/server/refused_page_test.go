package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
)

// A browser that is refused, or asks for what is not there, stays in the app:
// the same status, and nothing of the page it was refused.
func TestRefusalsAreAPageOnlyForASignedInBrowser(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	viewer, owner := f.session(t, "sso:viewer", auth.RoleViewer), f.session(t, "sso:owner", auth.RoleOwner)
	ask := func(who *principal, path, accept string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://brine.test"+path, nil)
		if who != nil {
			r = f.as(*who, false, http.MethodGet, path)
		}
		r.Header.Set("Accept", accept)
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		return f.send(r)
	}
	const html = "text/html,application/xhtml+xml"
	for _, tc := range []struct {
		who         principal
		path, title string
		status      int
		back        string
		viewer      bool
	}{
		{viewer, "/settings/git", "Not allowed", http.StatusForbidden, `href="/settings">Settings</a>`, true},
		{owner, "/nowhere/<b>", "Not found", http.StatusNotFound, `href="/">Dashboard</a>`, false},
		{owner, "/routines/none", "Not found", http.StatusNotFound, `href="/routines">Routines</a>`, false},
	} {
		w := ask(&tc.who, tc.path, html)
		body := w.Body.String()
		if w.Code != tc.status || !strings.Contains(body, `<h1 class="ui-head-title">`+tc.title+`</h1>`) || !strings.Contains(body, tc.back) || !strings.Contains(body, `class="ui-shell"`) {
			t.Errorf("%s: %d %s", tc.path, w.Code, body)
		}
		if tc.viewer && (strings.Contains(body, "git-https-token") || strings.Contains(body, `href="/repositories"`)) {
			t.Errorf("%s shows a viewer what is an owner's", tc.path)
		}
		// A script, htmx and the API get the words alone.
		for _, headers := range [][]string{{"HX-Request", "true"}, {"Accept", "*/*"}} {
			if w := ask(&tc.who, tc.path, html, headers...); w.Code != tc.status || strings.Contains(w.Body.String(), "<html") {
				t.Errorf("%s with %v: %d %.80s", tc.path, headers, w.Code, w.Body.String())
			}
		}
	}
	if w := ask(&owner, "/api/nowhere", html); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "<html") {
		t.Errorf("the API answers with a page: %d", w.Code)
	}
	if w := ask(nil, "/nowhere", html); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Errorf("signed out: %d %s", w.Code, w.Body.String())
	}
}
