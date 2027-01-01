package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/webhooks"
)

// What the settings file names is read in place of what is saved, refused in
// pages and API, and never written over what is saved.
func TestSettingsFile(t *testing.T) {
	t.Parallel()
	s, _, _, _ := dispatcherServer(t)
	ctx := context.Background()
	secret := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(secret, []byte("synthetic-alert-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	saved, err := s.groups.Save(groups.Group{Name: "home", Note: "kept"})
	if err != nil {
		t.Fatal(err)
	}
	example, err := s.Stacks.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	identity, _, err := groups.Stacks(s.Stacks, hostNames{s}).Stack(example.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.groups.SaveFoundations([]groups.Member{{Stack: example.ID, Identity: identity}}); err != nil {
		t.Fatal(err)
	}
	phone, err := s.webhooks.SaveAlertDestination(ctx, webhooks.AlertInput{Name: "phone", Kind: "ntfy", Address: "https://ntfy.example.com/saved", Kinds: []string{"host"}})
	if err != nil {
		t.Fatal(err)
	}

	no, days, tries := false, 5, 4
	zone, network, every := "Asia/Karachi", "10.200.0.0/16", settingsfile.Seconds(24*3600)
	file := &settingsfile.File{
		Path:         "/config/brine.pkl",
		Updates:      settingsfile.Updates{Check: &no, WaitDays: &days},
		Reliability:  settingsfile.Reliability{Tries: &tries},
		JobSchedules: settingsfile.JobSchedules{TimeZone: &zone},
		Git:          settingsfile.Git{PollInterval: &every},
		Networks:     settingsfile.Networks{Range: &network},
		Groups:       map[string][]string{"home": {"local/example", "local/not-there"}},
		Foundations:  []string{"local/example", "local/not-there"},
		Alerts:       map[string]settingsfile.Alert{"phone": {Kind: "ntfy", Address: "https://ntfy.example.com/filed", TokenFile: secret}},
		Destinations: map[string]settingsfile.Destination{"nas": {Kind: "restic", Address: "rest:https://nas.example.com/app", Keep: 7, ReadBackEvery: 30 * 24 * 3600}},
		Agents:       settingsfile.Agents{Enabled: &no},
		Tokens:       settingsfile.Tokens{EndAfter: &every},
	}
	people := backupTestRoot(t)
	if err := s.Auth.EnablePeople(people); err != nil {
		t.Fatal(err)
	}
	if err := s.Auth.EnableLimitedTokens(people); err != nil {
		t.Fatal(err)
	}
	s = remake(t, s, func(d *Deps) { d.Settings = file })
	owner := (&classFixture{authn: s.Auth}).signIn(t, "admin", "fixture-only-password")
	send := func(method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
		r := fixtureRequest(method, path, body)
		change(r)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w
	}
	session := func(r *http.Request) { r.AddCookie(owner.cookie); r.Header.Set("X-CSRF-Token", owner.csrf) }
	asJSON := func(r *http.Request) { session(r); r.Header.Set("Content-Type", "application/json") }

	alerts, err := s.webhooks.AlertDestinations(ctx)
	if err != nil || len(alerts) != 1 || !alerts[0].FromFile || alerts[0].Address != "https://ntfy.example.com/filed" {
		t.Fatalf("alerts: %+v %v", alerts, err)
	}
	group, err := s.groups.Get(saved.ID)
	if err != nil || !group.FromFile || group.Note != "kept" || len(group.Stacks) != 1 || !slices.Equal(group.Missing, []string{"local/not-there"}) {
		t.Fatalf("group: %+v %v", group, err)
	}
	if found, err := s.groups.Foundations(); err != nil || len(found) != 1 || found[0].Identity != identity || !s.groups.FoundationsFromFile() {
		t.Fatalf("foundations: %+v %v", found, err)
	}

	kept := func() string {
		var all strings.Builder
		for _, name := range []string{"groups.json", "foundations.json", "update-checks.json", "git-settings.json", "network-range.json", "backup-destinations.json", "agents.json", "people.json"} {
			data, _ := os.ReadFile(filepath.Join(s.Config.DataDir, name))
			all.WriteString(name + string(data) + "\n")
		}
		return all.String()
	}
	before := kept()
	for path, form := range map[string]url.Values{
		"/settings/updates":                            {"days": {"9"}},
		"/settings/git/defaults":                       {"poll_interval": {"2m"}},
		"/settings/general/network-range":              {"range": {"10.9.0.0/16"}},
		"/settings/tokens/days":                        {"days": {"3"}},
		"/settings/agents":                             {"on": {"on"}},
		"/settings/time-zone":                          {"zone": {"Europe/Berlin"}},
		"/settings/reliability":                        {"tries": {"9"}, "minutes": {"5"}, "alert_minutes": {"10"}},
		"/settings/backup/destinations":                {"name": {"nas"}, "kind": {"restic"}, "address": {"rest:https://other.example.com/app"}, "keep": {"1"}, "read_days": {"1"}, "variable": {""}, "connection": {""}, "path": {""}, "key": {""}, "version": {""}},
		"/settings/backup/destinations/delete":         {"name": {"nas"}},
		"/settings/foundations":                        {"stack": {"local/example"}},
		"/settings/foundations/move":                   {"stack": {"local/example"}, "to": {"up"}},
		"/settings/groups/" + saved.ID:                 {"name": {"home"}, "version": {"1"}},
		"/settings/groups/" + saved.ID + "/delete":     {"version": {"1"}},
		"/settings/alerts/" + alerts[0].ID:             {"address": {"https://ntfy.example.com/other"}, "kinds": {"host"}},
		"/settings/alerts/" + alerts[0].ID + "/delete": {},
	} {
		w := send(http.MethodPost, path, form.Encode(), session)
		if !strings.Contains(strings.ToLower(w.Body.String()), "set by") {
			t.Errorf("%s was not refused: %d %s", path, w.Code, w.Body.String())
		}
	}
	// A new destination under a name of the file's would be told nothing.
	w := send(http.MethodPost, "/settings/alerts", url.Values{"name": {"phone"}, "kind": {"ntfy"}, "address": {"https://ntfy.example.com/new"}, "kinds": {"host"}}.Encode(), session)
	if w.Header().Get("HX-Redirect") != "" {
		t.Error("a second destination of the name was added")
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/groups/" + saved.ID, `{"name":"home","stacks":[],"version":1}`},
		{http.MethodPut, "/api/foundations", `{"stacks":["local/example"]}`},
		{http.MethodPut, "/api/time-zone", `{"zone":"Europe/Berlin"}`},
		{http.MethodDelete, "/api/time-zone", ""},
		{http.MethodPost, "/api/groups", `{"name":"home","stacks":[]}`},
		{http.MethodDelete, "/api/groups/" + saved.ID + "?version=1", ""},
	} {
		if w := send(c.method, c.path, c.body, asJSON); w.Code != http.StatusConflict {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body.String())
		}
	}
	if after := kept(); after != before {
		t.Errorf("a refused change was saved:\n%s\nwas:\n%s", after, before)
	}

	// Each page marks what it cannot change.
	for _, page := range []string{"updates", "reliability", "git", "general", "groups", "alerts", "backup", "agents", "tokens"} {
		if w := send(http.MethodGet, "/settings/"+page, "", session); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-by-file") {
			t.Errorf("/settings/%s: %d, or nothing is marked", page, w.Code)
		} else if strings.Contains(w.Body.String(), "synthetic-alert-token") {
			t.Errorf("/settings/%s shows a secret", page)
		}
	}

	// The export is the owner's browser session's only, and has no secrets.
	for name, change := range map[string]func(*http.Request){
		"signed out": func(*http.Request) {},
		"API token":  func(r *http.Request) { r.Header.Set("Authorization", "Bearer fixture-token") },
	} {
		if w := send(http.MethodGet, "/settings/export", "", change); w.Code == http.StatusOK || strings.Contains(w.Body.String(), "brine:settings") {
			t.Errorf("%s reads the export: %d", name, w.Code)
		}
	}
	export := send(http.MethodGet, "/settings/export", "", session)
	if export.Code != http.StatusOK || strings.Contains(export.Body.String(), "synthetic-alert-token") {
		t.Fatal(export.Code, export.Body.String())
	}

	// Without the file, what was saved before is back.
	s = remake(t, s, func(d *Deps) { d.Settings = nil })
	alerts, err = s.webhooks.AlertDestinations(ctx)
	if err != nil || len(alerts) != 1 || alerts[0].ID != phone.ID || alerts[0].Address != "https://ntfy.example.com/saved" {
		t.Errorf("alerts after: %+v %v", alerts, err)
	}
	if group, err := s.groups.Get(saved.ID); err != nil || group.FromFile || group.Note != "kept" || len(group.Stacks) != 0 {
		t.Errorf("group after: %+v %v", group, err)
	}
	if found, err := s.groups.Foundations(); err != nil || s.groups.FoundationsFromFile() || len(found) != 1 || found[0].Identity != identity {
		t.Errorf("foundations after: %+v %v", found, err)
	}
	if s.deploys.Updates().DefaultWait() != 0 || !s.deploys.Updates().Enabled() {
		t.Error("the file's update settings were saved")
	}

	// Brine starts with what it exported.
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("Pkl unavailable")
	}
	path := filepath.Join(t.TempDir(), "brine.pkl")
	if err := os.WriteFile(path, export.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := settingsfile.Load(ctx, pkl, path)
	if err != nil {
		t.Fatalf("%v\n%s", err, export.Body)
	}
	// A group's stacks are written as the file reads them: host and name.
	if !slices.Contains(read.Groups["home"], "local/example") {
		t.Errorf("the export names the group's stacks as %q", read.Groups["home"])
	}
	if !slices.Contains(read.Foundations, "local/example") {
		t.Errorf("the export names the foundations as %q", read.Foundations)
	}
	s = remake(t, s, func(d *Deps) { d.Settings = read })
	if s.deploys.Updates().DefaultWait() != 5 || s.deploys.Updates().Enabled() {
		t.Errorf("the export does not give the settings:\n%s", export.Body)
	}
	if name, _, err := s.deploys.TimeZone(); err != nil || name != zone {
		t.Errorf("the export gives the time zone %q, %v", name, err)
	}
}
