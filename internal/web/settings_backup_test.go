package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/httpx"
)

type fakeBackup struct {
	settings BackupSettings
	records  []backup.Record
	histErr  error
	runRec   backup.Record
	runErr   error
	runs     int
}

func (f *fakeBackup) Settings() BackupSettings          { return f.settings }
func (f *fakeBackup) History() ([]backup.Record, error) { return f.records, f.histErr }
func (f *fakeBackup) Run(string) (backup.Record, error) { f.runs++; return f.runRec, f.runErr }

type backupHarness struct {
	t       *testing.T
	router  http.Handler
	cookies []*http.Cookie
	csrf    string
}

func newBackupHarness(t *testing.T, control BackupControl) *backupHarness {
	t.Helper()
	authn, err := auth.New(auth.Config{User: "admin", Password: "fixture-only-password", APIToken: "fixture-only-token"})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{auth: authn}
	if control != nil {
		h.EnableBackup(control)
	}
	r := chi.NewRouter()
	r.Use(authn.Middleware)
	r.Post("/login", authn.HandleLogin)
	Mount(r, h, httpx.Timeouts{})
	hn := &backupHarness{t: t, router: r}
	login := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"user": {"admin"}, "password": {"fixture-only-password"}}.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, login)
	hn.cookies = lw.Result().Cookies()
	if len(hn.cookies) == 0 {
		t.Fatal("login cookie missing")
	}
	page := hn.do("GET", "/settings/backup", "cookie", false)
	m := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(page.Body.String())
	if len(m) != 2 {
		t.Fatal("CSRF meta missing")
	}
	hn.csrf = m[1]
	return hn
}

func (hn *backupHarness) do(method, path, mode string, token bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	switch mode {
	case "cookie":
		for _, c := range hn.cookies {
			req.AddCookie(c)
		}
	case "bearer":
		req.Header.Set("Authorization", "Bearer fixture-only-token")
	}
	if token {
		req.Header.Set("X-CSRF-Token", hn.csrf)
	}
	w := httptest.NewRecorder()
	hn.router.ServeHTTP(w, req)
	return w
}

var backupNow = time.Now().UTC()

func TestBackupPageUnconfigured(t *testing.T) {
	hn := newBackupHarness(t, nil)
	body := hn.do("GET", "/settings/backup", "cookie", false).Body.String()
	for _, want := range []string{"Backups are off", "--backup-dir", "--backup-keep", "--backup-interval", `aria-current="page">Backup`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{"Back up now", "Succeeded", "No backups recorded"} {
		if strings.Contains(body, bad) {
			t.Errorf("unconfigured page shows %q", bad)
		}
	}
	if w := hn.do("POST", "/settings/backup/run", "cookie", true); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("run without backups: %d", w.Code)
	}
}

func TestBackupPageStates(t *testing.T) {
	good := backup.Record{At: backupNow.Add(-time.Hour), Trigger: "schedule", Result: backup.Succeeded, Snapshot: "brine-snap-new"}
	older := backup.Record{At: backupNow.Add(-26 * time.Hour), Trigger: "manual", Result: backup.Failed, Reason: "destination is not writable"}
	settings := BackupSettings{Destination: "/srv/backups", Keep: 3, Interval: 24 * time.Hour}

	t.Run("success lists newest first with schedule and retention", func(t *testing.T) {
		hn := newBackupHarness(t, &fakeBackup{settings: settings, records: []backup.Record{older, good}})
		body := hn.do("GET", "/settings/backup", "cookie", false).Body.String()
		for _, want := range []string{"Succeeded", "Scheduled", "brine-snap-new", "Every day", "Keep 3 verified snapshots", "/srv/backups", "destination is not writable", "Back up now", "--restore-drill"} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q", want)
			}
		}
		if strings.Index(body, "brine-snap-new") > strings.Index(body, "destination is not writable") {
			t.Error("history is not newest first")
		}
		if strings.Contains(body, `type="submit" data-palette-action="Back up now" disabled`) {
			t.Error("button disabled for a browser session")
		}
	})
	t.Run("empty history is not success", func(t *testing.T) {
		hn := newBackupHarness(t, &fakeBackup{settings: BackupSettings{Destination: "/d", Keep: 1}})
		body := hn.do("GET", "/settings/backup", "cookie", false).Body.String()
		if !strings.Contains(body, "No backup has been recorded yet") || !strings.Contains(body, "Manual only") || strings.Contains(body, "Succeeded") {
			t.Error("empty state wrong")
		}
	})
	t.Run("unreadable history is unavailable, never success or empty", func(t *testing.T) {
		hn := newBackupHarness(t, &fakeBackup{settings: settings, records: []backup.Record{good}, histErr: errors.New("boom")})
		body := hn.do("GET", "/settings/backup", "cookie", false).Body.String()
		if !strings.Contains(body, "History unavailable") || !strings.Contains(body, "Unavailable") {
			t.Error("unavailable state missing")
		}
		for _, bad := range []string{"Succeeded", "No backup has been recorded", "No backups recorded", "brine-snap-new", "boom"} {
			if strings.Contains(body, bad) {
				t.Errorf("unavailable page shows %q", bad)
			}
		}
	})
	t.Run("a bearer token reads the page but cannot start a backup", func(t *testing.T) {
		hn := newBackupHarness(t, &fakeBackup{settings: settings})
		body := hn.do("GET", "/settings/backup", "bearer", false).Body.String()
		if !strings.Contains(body, "disabled") || !strings.Contains(body, "Sign in with a browser session") {
			t.Error("disabled reason missing")
		}
	})
}

func TestBackupRunDenialAndOutcomes(t *testing.T) {
	fake := &fakeBackup{settings: BackupSettings{Destination: "/d", Keep: 1}}
	hn := newBackupHarness(t, fake)
	for _, tc := range []struct {
		name, mode string
		token      bool
		want       int
	}{
		{"unauthenticated", "none", false, http.StatusUnauthorized},
		{"cookie without CSRF", "cookie", false, http.StatusForbidden},
		{"bearer token", "bearer", true, http.StatusForbidden},
	} {
		if w := hn.do("POST", "/settings/backup/run", tc.mode, tc.token); w.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.want)
		}
	}
	if w := hn.do("GET", "/settings/backup/run", "cookie", false); w.Code == http.StatusOK {
		t.Error("GET must not run a backup")
	}
	if fake.runs != 0 {
		t.Fatalf("denied requests started %d backups", fake.runs)
	}
	post := func() string {
		w := hn.do("POST", "/settings/backup/run", "cookie", true)
		if w.Code != http.StatusOK {
			t.Fatalf("run status %d", w.Code)
		}
		return w.Body.String()
	}
	fake.runRec = backup.Record{Result: backup.Succeeded, Snapshot: "brine-new"}
	if b := post(); !strings.Contains(b, "Backup succeeded") || !strings.Contains(b, "brine-new") {
		t.Errorf("success notice: %s", b)
	}
	fake.runRec, fake.runErr = backup.Record{Result: backup.Failed}, backup.ErrBusy
	if b := post(); !strings.Contains(b, "already running") || strings.Contains(b, "succeeded") {
		t.Errorf("busy notice: %s", b)
	}
	fake.runRec, fake.runErr = backup.Record{Result: backup.Failed, Reason: "disk full"}, nil
	if b := post(); !strings.Contains(b, "Backup failed") || !strings.Contains(b, "disk full") || strings.Contains(b, "succeeded") {
		t.Errorf("failed notice: %s", b)
	}
	fake.runRec, fake.runErr = backup.Record{Result: backup.Failed, Reason: "not private"}, errors.New("not private")
	if b := post(); !strings.Contains(b, "Backup failed") || !strings.Contains(b, "not private") {
		t.Errorf("error notice: %s", b)
	}
	if fake.runs != 4 {
		t.Fatalf("runs: %d", fake.runs)
	}
}

func TestBackupAttention(t *testing.T) {
	day := 24 * time.Hour
	rec := func(ago time.Duration, trigger, result string) backup.Record {
		return backup.Record{At: attentionNow.Add(-ago), Trigger: trigger, Result: result, Reason: "synthetic reason"}
	}
	for _, tc := range []struct {
		name string
		in   attentionInput
		want []string
	}{
		{"fresh success is silent", attentionInput{Now: attentionNow, BackupInterval: day, Backups: []backup.Record{rec(time.Hour, "schedule", backup.Succeeded)}}, nil},
		{"no history is silent", attentionInput{Now: attentionNow, BackupInterval: day}, nil},
		{"manual only is never overdue", attentionInput{Now: attentionNow, Backups: []backup.Record{rec(30*day, "manual", backup.Succeeded)}}, nil},
		{"within twice the interval", attentionInput{Now: attentionNow, BackupInterval: day, Backups: []backup.Record{rec(47*time.Hour, "schedule", backup.Succeeded)}}, nil},
		{"older than twice the interval", attentionInput{Now: attentionNow, BackupInterval: day, Backups: []backup.Record{rec(49*time.Hour, "schedule", backup.Succeeded)}}, []string{"warn:Backups:Backup overdue"}},
		{"scheduled failure", attentionInput{Now: attentionNow, BackupInterval: day, Backups: []backup.Record{rec(5*time.Hour, "schedule", backup.Succeeded), rec(time.Hour, "schedule", backup.Failed)}}, []string{"err:Scheduled backup:Backup failed"}},
		{"later manual success clears a scheduled failure", attentionInput{Now: attentionNow, BackupInterval: day, Backups: []backup.Record{rec(2*time.Hour, "schedule", backup.Failed), rec(time.Hour, "manual", backup.Succeeded)}}, nil},
		{"manual failure is not a scheduled failure", attentionInput{Now: attentionNow, BackupInterval: day, Backups: []backup.Record{rec(2*time.Hour, "schedule", backup.Succeeded), rec(time.Hour, "manual", backup.Failed)}}, nil},
		{"failed and overdue", attentionInput{Now: attentionNow, BackupInterval: day, Backups: []backup.Record{rec(60*time.Hour, "schedule", backup.Succeeded), rec(time.Hour, "schedule", backup.Failed)}}, []string{"err:Scheduled backup:Backup failed", "warn:Backups:Backup overdue"}},
		{"unreadable history is unknown", attentionInput{Now: attentionNow, BackupInterval: day, BackupsUnavailable: true}, []string{"unknown:Backup history:Unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarize(buildAttention(tc.in))
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}
