//go:build linux || darwin

package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// Only the owner's browser session, with a CSRF token, changes alert
// destinations, and no page, API answer or audit entry repeats a key.
func TestAlertDestinationsAreWriteOnly(t *testing.T) {
	t.Parallel()
	s := webhookServer(t)
	ctx := t.Context()
	owner := (&classFixture{authn: s.Auth}).signIn(t, "admin", "fixture-only-password")

	const secret, token = "synthetic-hook-5b1e", "synthetic-token-9a02"
	send := func(method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
		r := fixtureRequest(method, path, body)
		r.Header.Set("Origin", "http://"+r.Host)
		change(r)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w
	}
	session := func(csrf bool) func(*http.Request) {
		return func(r *http.Request) {
			r.AddCookie(owner.cookie)
			if csrf {
				r.Header.Set("X-CSRF-Token", owner.csrf)
			}
		}
	}
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer fixture-token") }
	nobody := func(*http.Request) {}
	add := url.Values{"kind": {"discord"}, "address": {"https://discord.example.invalid/api/webhooks/1/" + secret}, "kinds": {"host"}}.Encode()
	ntfy := url.Values{"kind": {"ntfy"}, "address": {"https://ntfy.example.invalid/topic"}, "key": {token}, "kinds": {"host", "backup_failed"}}.Encode()
	refused := func(code int) bool {
		return code == http.StatusForbidden || code == http.StatusUnauthorized || code == http.StatusFound || code == http.StatusSeeOther
	}
	list := func() []webhooks.AlertDestination {
		out, err := s.webhooks.AlertDestinations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for name, change := range map[string]func(*http.Request){"nobody": nobody, "no CSRF": session(false), "API token": bearer} {
		if w := send(http.MethodPost, "/settings/alerts", add, change); !refused(w.Code) || len(list()) != 0 {
			t.Fatalf("%s added a destination: %d", name, w.Code)
		}
	}
	for _, body := range []string{add, ntfy} {
		if w := send(http.MethodPost, "/settings/alerts", body, session(true)); !strings.HasPrefix(w.Header().Get("HX-Redirect"), "/settings/alerts?added=al_") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	id := list()[0].ID
	for name, change := range map[string]func(*http.Request){"nobody": nobody, "no CSRF": session(false), "API token": bearer} {
		for _, path := range []string{"/settings/alerts/" + id, "/settings/alerts/" + id + "/test", "/settings/alerts/" + id + "/delete"} {
			if w := send(http.MethodPost, path, add, change); !refused(w.Code) || len(list()) != 2 {
				t.Errorf("%s %s: %d", name, path, w.Code)
			}
		}
	}
	for _, path := range []string{"/api/alerts", "/settings/alerts", "/settings/alerts/fields?kind=discord"} {
		if w := send(http.MethodGet, path, "", nobody); !refused(w.Code) {
			t.Errorf("nobody read %s: %d", path, w.Code)
		}
	}
	answers := send(http.MethodGet, "/api/alerts", "", bearer).Body.String() + send(http.MethodGet, "/settings/alerts", "", session(false)).Body.String()
	home := url.Values{"kind": {"ntfy"}, "address": {"http://192.168.77.1/topic"}, "private": {"on"}, "kinds": {"host"}}.Encode()
	for name, change := range map[string]func(*http.Request){"nobody": nobody, "no CSRF": session(false), "API token": bearer} {
		if w := send(http.MethodPost, "/settings/alerts", home, change); !refused(w.Code) || len(list()) != 2 {
			t.Fatalf("%s allowed a private address: %d", name, w.Code)
		}
	}
	if w := send(http.MethodPost, "/settings/alerts", home, session(true)); w.Header().Get("HX-Redirect") == "" || len(list()) != 3 || !list()[2].Private {
		t.Fatal(w.Code, w.Body.String())
	}
	if log, err := os.ReadFile(s.audit.Path()); err != nil || !strings.Contains(string(log), `"options":["private-network"]`) {
		t.Fatal(string(log), err)
	}
	testutil.OK(t, s.webhooks.DeleteAlertDestination(ctx, list()[2].ID))
	// E-mail goes through the same paths, and its password is never answered.
	password := "synthetic-mail-password"
	mail := url.Values{"kind": {"email"}, "address": {"127.0.0.1"}, "port": {"1"}, "encryption": {"tls"}, "private": {"on"}, "user": {"brine"}, "key": {password}, "from": {"brine@example.com"}, "to": {"me@example.com"}, "kinds": {"host"}}.Encode()
	for name, change := range map[string]func(*http.Request){"nobody": nobody, "no CSRF": session(false), "API token": bearer} {
		if w := send(http.MethodPost, "/settings/alerts", mail, change); !refused(w.Code) || len(list()) != 2 {
			t.Fatalf("%s added a mail server: %d", name, w.Code)
		}
	}
	if w := send(http.MethodPost, "/settings/alerts", mail, session(true)); w.Header().Get("HX-Redirect") == "" || len(list()) != 3 {
		t.Fatal(w.Code, w.Body.String())
	}
	mailed := send(http.MethodPost, "/settings/alerts/"+list()[2].ID+"/test", "", session(true)).Body.String()
	mailed += send(http.MethodGet, "/api/alerts", "", bearer).Body.String() + send(http.MethodGet, "/settings/alerts", "", session(false)).Body.String()
	trail, err := os.ReadFile(s.audit.Path())
	if err != nil || strings.Contains(mailed+string(trail), password) || !strings.Contains(mailed, "Cannot connect to the mail server.") || !strings.Contains(mailed, `"to":["me@example.com"]`) {
		t.Fatal(mailed, err)
	}
	testutil.OK(t, s.webhooks.DeleteAlertDestination(ctx, list()[2].ID))
	// A refusal repeats nothing that was typed.
	bad := url.Values{"kind": {"slack"}, "address": {"http://slack.example.invalid/" + secret}, "kinds": {"host"}}.Encode()
	answers += send(http.MethodPost, "/settings/alerts", bad, session(true)).Body.String()
	answers += send(http.MethodPost, "/settings/alerts/"+id+"/test", "", session(true)).Body.String()
	log, err := os.ReadFile(s.audit.Path())
	if err != nil || !strings.Contains(string(log), "alert.destination.create") {
		t.Fatal(string(log), err)
	}
	for _, value := range []string{secret, token} {
		if strings.Contains(answers+string(log), value) {
			t.Fatal("a key was repeated")
		}
	}
	if !strings.Contains(answers, "ntfy.example.invalid") {
		t.Fatal(answers)
	}

	// Brine's own failed backup is one alert, and names no stack.
	s.alertBackup(backup.Record{Result: backup.Failed, Reason: "synthetic"})
	s.alertBackup(backup.Record{Result: backup.Failed, Reason: "synthetic"})
	s.alertBackup(backup.Record{Result: backup.Succeeded})
	if got := list()[1].Waiting; got != 1 {
		t.Fatalf("the same failed backup twice is one alert, got %d", got)
	}
	name := s.alertName(ctx, webhooks.Resource{}, webhooks.Resource{ID: hostTargetID("gone"), Name: "nas"})
	if !name.Gone || name.Host != "nas" {
		t.Fatalf("%+v", name)
	}

	if w := send(http.MethodPost, "/settings/alerts/"+id+"/delete", "", session(true)); w.Header().Get("HX-Redirect") != "/settings/alerts" || len(list()) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
}

// A refused pass of Git auto-deploy is an alert, and one that was not is none.
func TestGitAutoDeployRefusalIsAnAlert(t *testing.T) {
	t.Parallel()
	s := webhookServer(t)
	ctx := t.Context()
	if _, err := s.webhooks.SaveAlertDestination(ctx, webhooks.AlertInput{Kind: webhooks.AlertNtfy, Address: "https://ntfy.example.invalid/a", Kinds: []string{"auto_deploy_waiting"}}); err != nil {
		t.Fatal(err)
	}
	testutil.Create(t, s.Stacks, "blog", "x = 1")
	s.alertAutoDeploy(ctx, "blog", "revision_unavailable")
	s.alertAutoDeploy(ctx, "blog", "")
	list, err := s.webhooks.AlertDestinations(ctx)
	if err != nil || list[0].Waiting != 1 {
		t.Fatal(list, err)
	}
}
