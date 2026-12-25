//go:build linux || darwin

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Only the owner's browser session, with a CSRF token, changes alert
// destinations, and no page, API answer or audit entry repeats a key.
func TestAlertDestinationsAreWriteOnly(t *testing.T) {
	s := webhookServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.prepareWebhooks(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); s.webhooks.Close() })
	owner := (&classFixture{authn: s.authn}).signIn(t, "admin", "fixture-only-password")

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
		if w := send(http.MethodPost, "/settings/alerts", body, session(true)); w.Header().Get("HX-Redirect") != "/settings/alerts" {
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
	if err := s.webhooks.DeleteAlertDestination(ctx, list()[2].ID); err != nil {
		t.Fatal(err)
	}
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

// Git auto-deploy tells each pass it was refused, or was not.
func TestGitAutoDeployRefusalIsAnAlert(t *testing.T) {
	s := webhookServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.prepareWebhooks(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); s.webhooks.Close() })
	if _, err := s.webhooks.SaveAlertDestination(ctx, webhooks.AlertInput{Kind: webhooks.AlertNtfy, Address: "https://ntfy.example.invalid/a", Kinds: []string{"auto_deploy_waiting"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Create("blog", "x = 1"); err != nil {
		t.Fatal(err)
	}
	var told []string
	answers := []struct {
		out deploys.AutoDeployResult
		err error
	}{{err: deploys.ErrGitRevision}, {}}
	g := &gitAutoDeployer{web: &answering{}, now: time.Now, logf: func(string, ...any) {}, reason: func(error) string { return "revision_unavailable" },
		logged: map[string]string{}, running: map[string]chan struct{}{}}
	g.tell = func(ctx context.Context, name, reason string) {
		told = append(told, reason)
		s.alertAutoDeploy(ctx, name, reason)
	}
	for _, a := range answers {
		g.web = &answering{out: a.out, err: a.err}
		g.running["blog"] = make(chan struct{})
		g.workers.Add(1)
		g.pass(ctx, "blog")
	}
	if !slices.Equal(told, []string{"revision_unavailable", ""}) {
		t.Fatal(told)
	}
	list, err := s.webhooks.AlertDestinations(ctx)
	if err != nil || list[0].Waiting != 1 {
		t.Fatal(list, err)
	}
}

type answering struct {
	out deploys.AutoDeployResult
	err error
}

func (*answering) AutoDeploys(*store.Stack) bool                   { return true }
func (*answering) NoteAutoDeploy(string, deploys.AutoDeployStatus) {}
func (a *answering) AutoDeployGit(context.Context, string) (deploys.AutoDeployResult, error) {
	return a.out, a.err
}
