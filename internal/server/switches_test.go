package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// withSwitches is a server started with no option that sets a switch, and its
// password's owner signed in.
func withSwitches(t *testing.T, change func(*config.Config)) *classFixture {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir, cfg.Given = filepath.Join(backupTestRoot(t), "data"), map[string]bool{}
	testutil.OK(t, os.Mkdir(cfg.DataDir, 0o700))
	if change != nil {
		change(cfg)
	}
	authn, creds, _, err := auth.NewWithCredentials(auth.Config{}, cfg.DataDir)
	testutil.OK(t, err)
	testutil.OK(t, authn.EnablePeople(cfg.DataDir))
	f := &classFixture{authn: authn, password: creds.Password, ownerToken: creds.APIToken}
	f.s = newServer(t, Deps{Config: cfg, Auth: authn})
	f.owner = f.signIn(t, creds.User, creds.Password)
	return f
}

// turn sends a switch's form as who.
func (f *classFixture) turn(who principal, name switches.Name, form url.Values, csrf bool) *httptest.ResponseRecorder {
	r := fixtureRequest(http.MethodPost, "/settings/switches/"+string(name), form.Encode())
	if who.cookie != nil {
		r.AddCookie(who.cookie)
	}
	if csrf {
		r.Header.Set("X-CSRF-Token", who.csrf)
	}
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	return w
}

func (f *classFixture) page(path string) *httptest.ResponseRecorder {
	r := fixtureRequest(http.MethodGet, path, "")
	r.AddCookie(f.owner.cookie)
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	return w
}

func (f *classFixture) on(t *testing.T, want map[switches.Name]bool) {
	t.Helper()
	for name, on := range want {
		if f.s.switches.On(name) != on {
			t.Errorf("%s: on %v, want %v", name, !on, on)
		}
	}
}

var fromTheStart = map[switches.Name]bool{switches.Webhooks: true, switches.MetricsHistory: true, switches.Backup: true, switches.Metrics: false, switches.Console: false,
	switches.WarnNoBackup: true, switches.WarnChangedOutside: true, switches.WarnDiskFull: true, switches.WarnTriggerExpired: true, switches.WarnNotNow: true}

func TestFeaturesAreThereFromTheStart(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, nil)
	f.on(t, fromTheStart)
	if f.s.webhooks == nil || f.s.history == nil || f.s.backup == nil || f.s.backup.Destination != filepath.Join(f.s.Config.DataDir, "backups") {
		t.Fatal("a feature was not opened")
	}
	if record, err := f.s.backup.Run(context.Background(), "manual"); err != nil || record.Result != "succeeded" {
		t.Fatal("no snapshot in the data folder:", record.Reason, err)
	}
	if info, err := os.Stat(f.s.backup.Destination); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatal(info, err)
	}
	if page := f.page("/settings/backup").Body.String(); !strings.Contains(page, "same disk") {
		t.Error("the page does not say where the backups are")
	}
}

func TestOnlyAnOwnerWithACSRFTokenSwitches(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, nil)
	denied := map[string]struct {
		who  principal
		csrf bool
	}{
		"signed out":    {principal{}, false},
		"no CSRF token": {f.owner, false},
		"a deployer":    {f.session(t, "sso:deployer", auth.RoleDeployer), true},
		"a viewer":      {f.session(t, "sso:viewer", auth.RoleViewer), true},
	}
	for who, as := range denied {
		for name, on := range fromTheStart {
			form := url.Values{"password": {f.password}}
			if !on {
				form.Set("on", "on")
			}
			if w := f.turn(as.who, name, form, as.csrf); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized && w.Code != http.StatusFound {
				t.Errorf("%s switched %s: %d", who, name, w.Code)
			}
		}
	}
	r := fixtureRequest(http.MethodPost, "/settings/switches/console", "on=on")
	r.Header.Set("Authorization", "Bearer "+f.ownerToken)
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Error("an API token switched:", w.Code)
	}
	f.on(t, fromTheStart)
}

func TestWhatWeakensProtectionAsksForThePassword(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, nil)
	for name, form := range map[switches.Name]url.Values{
		switches.Console:  {"on": {"on"}},
		switches.Metrics:  {"on": {"on"}},
		switches.Webhooks: {},
		switches.Backup:   {},
	} {
		for _, password := range []string{"", "not the password"} {
			form.Set("password", password)
			if w := f.turn(f.owner, name, form, true); w.Code < 400 {
				t.Errorf("%s without the password: %d", name, w.Code)
			}
		}
	}
	if w := f.turn(f.owner, switches.Backup, url.Values{"on": {"on"}, "keep": {"2"}}, true); w.Code < 400 {
		t.Error("fewer snapshots without the password:", w.Code)
	}
	f.on(t, fromTheStart)
	// What does not weaken it asks for nothing.
	if w := f.turn(f.owner, switches.Backup, url.Values{"on": {"on"}, "keep": {"20"}, "every": {"3600"}}, true); w.Code != http.StatusSeeOther {
		t.Error("more often and more kept:", w.Code, w.Body)
	}
	if w := f.turn(f.owner, switches.MetricsHistory, url.Values{}, true); w.Code != http.StatusSeeOther {
		t.Error("history off:", w.Code)
	}
}

func TestSwitchingTakesEffectAtOnceAndStays(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, nil)
	hook := "/hooks/trg_" + strings.Repeat("a", 32)
	ingress := func() int {
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, fixtureRequest(http.MethodPost, hook, `{}`))
		return w.Code
	}
	metrics := func() int {
		r := fixtureRequest(http.MethodGet, "/metrics", "")
		r.AddCookie(f.owner.cookie)
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, r)
		return w.Code
	}
	on := url.Values{"on": {"on"}, "password": {f.password}}
	off := url.Values{"password": {f.password}}
	with := ingress()
	if metrics() != http.StatusNotFound {
		t.Error("/metrics is served from the start")
	}
	for name, form := range map[switches.Name]url.Values{switches.Webhooks: off, switches.Backup: off, switches.Metrics: on, switches.Console: on} {
		if w := f.turn(f.owner, name, form, true); w.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// As without the option: the ordinary sign-in refuses it.
	if without := ingress(); without == with || without != http.StatusUnauthorized {
		t.Errorf("an incoming webhook while off: %d, and %d while on", without, with)
	}
	if metrics() != http.StatusOK {
		t.Error("/metrics is not served once on")
	}
	r := fixtureRequest(http.MethodGet, "/api/backup", "")
	r.Header.Set("Authorization", "Bearer "+f.ownerToken)
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Error("backups answer while off:", w.Code)
	}
	// Only the events and the signed requests go with the switch.
	for path, part := range map[string]string{"/settings/alerts": `hx-post="/settings/alerts"`, "/settings/reliability": `id="rel-start"`,
		"/settings/webhooks": `id="hooks-view"`, "/settings/webhooks?saved=webhooks": "Saved."} {
		if page := f.page(path); !strings.Contains(page.Body.String(), part) {
			t.Errorf("%s lacks %s: %d", path, part, page.Code)
		}
	}
	f.s.audit.Flush()
	if log := auditFile(t, f.s); !strings.Contains(log, "settings.switch") || !strings.Contains(log, "console") {
		t.Error("no switch in the audit log:", log)
	}

	export := f.page("/settings/export").Body.String()
	for _, part := range []string{"webhooks = false", "metrics = true", "console = true", "enabled = false"} {
		if !strings.Contains(export, part) {
			t.Errorf("the export lacks %q:\n%s", part, export)
		}
	}

	f.s = remake(t, f.s, func(*Deps) {})
	f.on(t, map[switches.Name]bool{switches.Webhooks: false, switches.MetricsHistory: true, switches.Backup: false, switches.Metrics: true, switches.Console: true})
}

func TestWhatAnOptionSetsCannotBeSwitched(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, func(cfg *config.Config) {
		cfg.Given = map[string]bool{"webhooks-enabled": true, "metrics": true}
		cfg.Metrics = true
	})
	f.on(t, map[switches.Name]bool{switches.Webhooks: false, switches.Metrics: true})
	if f.s.webhooks == nil || f.s.keeper == nil {
		t.Error("--webhooks-enabled=false stopped alerts, schedules and starting apps again")
	}
	for name, form := range map[switches.Name]url.Values{switches.Webhooks: {"on": {"on"}}, switches.Metrics: {}} {
		form.Set("password", f.password)
		if w := f.turn(f.owner, name, form, true); w.Code != http.StatusConflict {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if page := f.page("/settings/general").Body.String(); !strings.Contains(page, "Set by option") {
		t.Error("the page does not say the option set it")
	}
}

func TestUnreadableSwitchesAreSaid(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, nil)
	testutil.OK(t, os.WriteFile(filepath.Join(f.s.Config.DataDir, switches.File), []byte("{"), 0o600))
	f.s = remake(t, f.s, func(*Deps) {})
	// It turns no warning off.
	f.on(t, map[switches.Name]bool{switches.Console: false, switches.Metrics: false, switches.Webhooks: false, switches.MetricsHistory: true, switches.Backup: true,
		switches.WarnNoBackup: true, switches.WarnChangedOutside: true, switches.WarnDiskFull: true, switches.WarnTriggerExpired: true, switches.WarnNotNow: true})
	for _, path := range []string{"/settings/general", "/settings/webhooks", "/settings/backup"} {
		if page := f.page(path).Body.String(); !strings.Contains(page, "Saved switches not readable") {
			t.Error(path, "does not say so")
		}
	}
	if page := f.page("/attention").Body.String(); !strings.Contains(page, "switches.json") {
		t.Error("Attention does not say so")
	}
}

// Storage that cannot be opened stops the start while webhooks are on. While they
// are off Brine starts without it, and says that alerts and schedules do not run.
func TestDamagedWebhookStorageIsSaidWhileOff(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, nil)
	if page := f.page("/attention").Body.String(); strings.Contains(page, "Alerts and schedules") {
		t.Error("said while they run")
	}
	if w := f.turn(f.owner, switches.Webhooks, url.Values{"password": {f.password}}, true); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code, w.Body)
	}
	dir := f.s.Config.WebhooksDir()
	f.s = remake(t, f.s, func(*Deps) {
		testutil.OK(t, os.Remove(filepath.Join(dir, webhooks.KeyFile)))
	})
	for path, part := range map[string]string{"/attention": "Alerts and schedules", "/settings/alerts": "could not be opened",
		"/settings/reliability": "could not be opened", "/settings/webhooks": "Webhooks not available"} {
		if page := f.page(path); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), part) {
			t.Errorf("%s lacks %q: %d", path, part, page.Code)
		}
	}
}

func TestWarningsAreTurnedOffByTheirSwitches(t *testing.T) {
	t.Parallel()
	f := withSwitches(t, nil)
	// Turning one off asks for no password.
	if w := f.turn(f.owner, switches.WarnDiskFull, url.Values{}, true); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings/alerts?saved=warn-disk-full" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	f.on(t, map[switches.Name]bool{switches.WarnDiskFull: false, switches.WarnNoBackup: true})
	f.s.audit.Flush()
	if log := auditFile(t, f.s); !strings.Contains(log, "warn-disk-full") {
		t.Error("not in the audit log:", log)
	}
	if export := f.page("/settings/export").Body.String(); !strings.Contains(export, "warnings {\n  diskFull = false\n}") {
		t.Error("the export:", export)
	}
	f.s = remake(t, f.s, func(*Deps) {})
	f.on(t, map[switches.Name]bool{switches.WarnDiskFull: false})
}

func TestAWarningTheSettingsFileSetsCannotBeSwitched(t *testing.T) {
	t.Parallel()
	off := false
	f := withSwitches(t, nil)
	f.s = remake(t, f.s, func(d *Deps) {
		d.Settings = &settingsfile.File{Warnings: settingsfile.Warnings{NoBackup: &off}}
	})
	f.on(t, map[switches.Name]bool{switches.WarnNoBackup: false, switches.WarnDiskFull: true})
	f.owner = f.signIn(t, "admin", f.password)
	w := f.turn(f.owner, switches.WarnNoBackup, url.Values{"on": {"on"}}, true)
	// Said at the switch that was refused, and at no other.
	if w.Code != http.StatusConflict || strings.Count(w.Body.String(), "so it cannot be changed here.") != 1 {
		t.Error(w.Code, w.Body)
	}
	if page := f.page("/settings/alerts").Body.String(); !strings.Contains(page, "Set by file") {
		t.Error("the page does not say the file set it")
	}
}
