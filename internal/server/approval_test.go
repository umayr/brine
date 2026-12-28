package server

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func (f *classFixture) post(p principal, path string, form url.Values) *http.Request {
	r := fixtureRequest(http.MethodPost, path, form.Encode())
	r.Body = io.NopCloser(strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(p.cookie)
	r.Header.Set("X-CSRF-Token", p.csrf)
	return r
}

// Turning a second person on and off is an owner's act from a page, turning it
// off asks for the password, and a protected stack cannot be deleted.
func TestSecondPersonSetting(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	approval := func() (on bool, by string) {
		t.Helper()
		st, err := f.s.Stacks.Get("web")
		if err != nil {
			t.Fatal(err)
		}
		if st.Approval == nil {
			return false, ""
		}
		return st.Approval.Required, st.Approval.By
	}
	if w := f.send(f.post(f.owner, "/web/stacks/local/web/approval/on", nil)); w.Code != http.StatusNoContent {
		t.Fatalf("on: %d %s", w.Code, w.Body)
	}
	if on, _ := approval(); !on {
		t.Fatal("not on")
	}
	for name, form := range map[string]url.Values{"no password": nil, "wrong password": {"password": {"not it at all"}}} {
		if w := f.send(f.post(f.owner, "/web/stacks/local/web/approval/off", form)); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if on, _ := approval(); !on {
			t.Fatalf("%s turned it off", name)
		}
	}
	page := f.send(f.as(f.owner, false, http.MethodGet, "/stacks/local/web")).Body.String()
	for _, want := range []string{`id="stack-approval"`, "Turn off", `id="approval-password"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	// Deleting would take the setting with it.
	token := f.token(t, "ci", 3)
	for _, body := range []string{`{}`, `{"remove_containers":true,"confirm":"web"}`, `{"forget":true,"confirm":"web"}`} {
		r := withToken(token, http.MethodDelete, "/api/stacks/local/web")
		r.Body = io.NopCloser(strings.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Set("Content-Type", "application/json")
		if w := f.send(r); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "second person") {
			t.Errorf("delete %s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := f.send(f.post(f.owner, "/web/stacks/local/web/approval/off", url.Values{"password": {f.password}})); w.Code != http.StatusNoContent {
		t.Fatalf("off: %d %s", w.Code, w.Body)
	}
	on, by := approval()
	if on || by == "" {
		t.Fatalf("off: %v by %q", on, by)
	}
	if page := f.send(f.as(f.owner, false, http.MethodGet, "/stacks/local/web")).Body.String(); !strings.Contains(page, "<p>Turned off</p><p>Set by "+by) {
		t.Error("the stack does not say who turned it off")
	}
}
