package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// The check made while typing is Validate's own route: the same refusals, which
// are recorded. An accepted one is not, so that typing does not bury the log.
func TestLiveCheckIsRefusedLikeValidateAndNotRecorded(t *testing.T) {
	s := auditServer(t)
	if _, err := s.store.Create("web", "saved"); err != nil {
		t.Fatal(err)
	}
	const path = "/web/stacks/web/validate"
	body := url.Values{"live": {"1"}, "pkl_content": {"draft"}}.Encode()
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}

	if w := request(s, http.MethodPost, path, body, form); w.Code == http.StatusOK || strings.Contains(w.Body.String(), "verdict") {
		t.Fatalf("without a session: %d %s", w.Code, w.Body)
	}
	bad := map[string]string{"Content-Type": form["Content-Type"], "Authorization": "Bearer wrong"}
	if w := request(s, http.MethodPost, path, body, bad); w.Code != http.StatusUnauthorized {
		t.Fatalf("with a wrong token: %d %s", w.Code, w.Body)
	}

	login := request(s, http.MethodPost, "/login", url.Values{"user": {"admin"}, "password": {"synthetic-password"}}.Encode(), form)
	var cookie string
	for _, c := range login.Result().Cookies() {
		cookie = c.Name + "=" + c.Value
	}
	session := map[string]string{"Content-Type": form["Content-Type"], "Cookie": cookie}
	if w := request(s, http.MethodPost, path, body, session); w.Code != http.StatusForbidden {
		t.Fatalf("without the CSRF token: %d %s", w.Code, w.Body)
	}
	s.web.EnableBackup(stubBackup{})
	page := httptest.NewRequest(http.MethodGet, "/settings/backup", nil)
	page.Header.Set("Cookie", cookie)
	pw := httptest.NewRecorder()
	s.router.ServeHTTP(pw, page)
	m := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(pw.Body.String())
	if len(m) != 2 {
		t.Fatal("no CSRF token on the page")
	}
	session["X-CSRF-Token"] = m[1]

	validated := func() int {
		entries, err := s.audit.Read("stack.validate", 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries.Entries)
	}
	refused := validated()
	if refused != 3 {
		t.Fatalf("%d refusals recorded", refused)
	}
	if w := request(s, http.MethodPost, path, body, session); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"verdict":"unchecked"`) {
		t.Fatalf("signed in: %d %s", w.Code, w.Body)
	}
	if got := validated(); got != refused {
		t.Fatal("an accepted check was recorded")
	}
	request(s, http.MethodPost, path, url.Values{"pkl_content": {"draft"}}.Encode(), session)
	if got := validated(); got != refused+1 {
		t.Fatal("the Validate button was not recorded")
	}
}
