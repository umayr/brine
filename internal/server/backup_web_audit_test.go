package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/web"
)

type stubBackup struct{}

func (stubBackup) Settings() web.BackupSettings {
	return web.BackupSettings{Destination: "/d", Keep: 1}
}
func (stubBackup) History() ([]backup.Record, error) { return nil, nil }
func (stubBackup) Run(string) (backup.Record, error) {
	return backup.Record{Result: backup.Succeeded, Snapshot: "s"}, nil
}

// The Backup page's run is audited like /api/backup: a started entry before the
// snapshot and a result entry after, linked by one operation id.
func TestWebBackupRunIsAuditedStartedAndResult(t *testing.T) {
	t.Parallel()
	s := auditServer(t)
	s.web.Backup = stubBackup{}
	login := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"user": {"admin"}, "password": {"synthetic-password"}}.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lw := httptest.NewRecorder()
	s.router.ServeHTTP(lw, login)
	cookies := lw.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login failed")
	}
	with := func(method, path string, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = "192.0.2.7:4242"
		req.Header.Set("HX-Request", "true")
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
	m := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(with("GET", "/settings/backup", "").Body.String())
	if len(m) != 2 {
		t.Fatal("no CSRF token on the page")
	}
	if w := with("POST", "/settings/backup/run", m[1]); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Backup succeeded") {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	page, _ := s.audit.Read("backup.run", 0, 10)
	var started, result *audit.Entry
	for i := range page.Entries {
		if e := &page.Entries[i]; e.Result == audit.ResultStarted {
			started = e
		} else {
			result = e
		}
	}
	if started == nil || result == nil || started.Op == "" || started.Op != result.Op || result.Result != audit.ResultAccepted || started.Actor == audit.Anonymous {
		t.Fatalf("entries: %+v", page.Entries)
	}
}
