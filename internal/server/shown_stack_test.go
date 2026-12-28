package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// An open page whose address is another stack's by now, as after a move and a
// new stack of the name, or two hosts that swapped names, does nothing with it.
func TestAPageThatShowsAnotherStackNowIsRefused(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	page := httptest.NewRecorder()
	rig.s.router.ServeHTTP(page, rig.as(rig.owner, true, "GET", "/stacks/local/app"))
	if want := `<meta name="brine-stack" content="local/app app">`; !strings.Contains(page.Body.String(), want) {
		t.Fatalf("the page does not say which stack it shows: %d %s", page.Code, page.Body)
	}
	console := "/web/containers/" + strings.Repeat("a", 64) + "/console"
	actions := []struct{ method, path string }{
		{"POST", "/web/stacks/local/app/host/plan"},
		{"DELETE", "/api/stacks/local/app"},
		{"POST", console},
		{"POST", "/web/stacks/local/app/move/cancel"},
	}
	send := func(method, path, shown string) *httptest.ResponseRecorder {
		r := rig.as(rig.owner, true, method, path)
		// A delete that is refused for what it asks, so that it deletes nothing
		// where it is let through.
		if method == "DELETE" {
			r.Body = io.NopCloser(strings.NewReader(`{"remove_containers":true,"keep_containers":true}`))
			r.ContentLength = -1
		}
		if shown != "" {
			r.Header.Set(shownHeader, shown)
		}
		w := httptest.NewRecorder()
		rig.s.router.ServeHTTP(w, r)
		return w
	}
	for _, a := range actions {
		if w := send(a.method, a.path, "local/app app"); w.Code == http.StatusConflict && strings.Contains(w.Body.String(), shownOther) {
			t.Errorf("%s %s is refused while the page shows its stack", a.method, a.path)
		}
	}
	// The stack moves away, and a new one gets its address.
	testutil.OK(t, rig.stacks.SetHost("app", "h1"))
	rig.stacks.SetNewID(func(string) store.StackID { return "the-new-app" })
	testutil.Create(t, rig.stacks, "app", "// new\n")
	for _, a := range actions {
		for shown, send := range map[string]func() *httptest.ResponseRecorder{
			"in a header": func() *httptest.ResponseRecorder { return send(a.method, a.path, "local/app app") },
			// As a plain form and an event stream send it.
			"in the address": func() *httptest.ResponseRecorder {
				return send(a.method, a.path+"?"+url.Values{shownField: {"local/app app"}}.Encode(), "")
			},
		} {
			if w := send(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), shownOther) {
				t.Errorf("%s %s, %s: %d %s", a.method, a.path, shown, w.Code, w.Body)
			}
		}
		if w := send(a.method, a.path, ""); w.Code == http.StatusConflict && strings.Contains(w.Body.String(), shownOther) {
			t.Errorf("%s %s without the header is refused", a.method, a.path)
		}
	}
	// A token says nothing of a page.
	r := withToken(rig.limited("app", auth.RightRead, "app"), "GET", "/api/stacks/local/app")
	r.Header.Set(shownHeader, "local/app app")
	w := httptest.NewRecorder()
	rig.s.router.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), shownOther) {
		t.Error("a token is told of the page", w.Body)
	}
	if w := send("POST", "/logout", "local/app app"); w.Code != http.StatusSeeOther {
		t.Errorf("signing out: %d %s", w.Code, w.Body)
	}
}
