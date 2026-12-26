package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/hosttest"
)

// Creating a join command and revoking a host are audited with what the owner
// named, and the command never reaches the log.
func TestHostChangesAreAuditedWithoutTheCommand(t *testing.T) {
	t.Parallel()
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer lab.Close()
	s := remake(t, auditServer(t), pairedWith(lab.Manager(), lab.Manager()))

	login := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"user": {"admin"}, "password": {"synthetic-password"}}.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lw := httptest.NewRecorder()
	s.router.ServeHTTP(lw, login)
	cookies := lw.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login failed")
	}
	send := func(method, path, csrf string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.RemoteAddr = "192.0.2.7:4242"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		return w
	}
	m := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(send("GET", "/hosts", "", nil).Body.String())
	if len(m) != 2 {
		t.Fatal("no CSRF token")
	}
	w := send("POST", "/hosts/join", m[1], url.Values{"name": {"media"}, "access": {"read-only"}, "engine": {"docker"}, "brine_url": {"https://brine.example.test"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "BRINE_JOIN=") {
		t.Fatalf("join: %d %s", w.Code, w.Body)
	}
	command := regexp.MustCompile(`BRINE_JOIN=([^ \\"]+)`).FindStringSubmatch(w.Body.String())[1]
	// Pair it, then revoke it.
	if _, err := lab.Pair("media", agentapi.Access_ACCESS_READ_ONLY, &hosttest.Service{Description: &agentapi.DescribeResponse{}}); err != nil {
		t.Fatal(err)
	}
	id := lab.Manager().List()[0].ID
	if w := send("POST", "/hosts/"+id+"/revoke", m[1], url.Values{"confirm": {"media"}}); w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if w := send("POST", "/hosts/join", "", url.Values{"name": {"x"}}); w.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", w.Code)
	}

	log := auditFile(t, s)
	if strings.Contains(log, command) || strings.Contains(log, "BRINE_JOIN") || strings.Contains(log, "brine.example.test") {
		t.Fatalf("the audit log holds the command or its address:\n%s", log)
	}
	page, _ := s.audit.Read("host.", 0, 20)
	got := map[string]audit.Entry{}
	for _, e := range page.Entries {
		if e.Result == audit.ResultAccepted {
			got[e.Action] = e
		}
	}
	if e := got["host.join.create"]; e.Object != "media" || e.Via != "cookie" || e.Actor == audit.Anonymous {
		t.Errorf("join entry: %+v", e)
	}
	if e := got["host.revoke"]; e.Object != id {
		t.Errorf("revoke entry: %+v", e)
	}
	refused := 0
	for _, e := range page.Entries {
		if e.Result == audit.ResultRefused && e.Action == "host.join.create" {
			refused++
		}
	}
	if refused != 1 {
		t.Errorf("refused entries: %d", refused)
	}
}
