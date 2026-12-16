package remoteui

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/projectreview"
	"github.com/umayr/brine/internal/targetregistry"
	"github.com/umayr/brine/internal/web"
)

// shellMarkers are present on every page rendered through the shared shell and
// absent from the standalone fallback.
var shellMarkers = []string{
	`class="ui-shell"`, `aria-label="Main navigation"`, `href="/targets"`, `href="/static/theme.css"`,
	`/static/vendor/brine.css`, `/static/vendor/app.js`, `data-palette-open`, `id="palette"`, `<main id="main-content"`,
}

func shellFor(t *testing.T, a *auth.Authenticator) Shell {
	t.Helper()
	return web.New(nil, nil, nil, nil, "docker", false, a, time.Second)
}

func mustContainAll(t *testing.T, what, body string, want []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Errorf("%s: missing %q", what, s)
		}
	}
}

// Every warning and confirmation sentence below is copied from the pages as they
// were before the redesign. They must survive restyling word for word.
var (
	hostsSentences = []string{
		"Read-only preview. Identity changes disable access. Logs and inspection metadata may contain secrets.",
		"Enrollment state: enrolled. Live availability is checked when inventory is opened.",
		"Forget this target in Brine (does not revoke the host token)",
		`action="/remote/forget"`, `name="confirm" value="yes" required`,
		`action="/remote/pair"`, "Pair HTTPS target",
	}
	inspectSentences = []string{
		"Inspection metadata, including commands, paths and health tests, may contain secrets. Logs and environment values may also contain secrets; do not share your screen.",
		"Select Refresh memory to read the current usage.", "Select Refresh metrics to take a snapshot.",
		"Follow live logs (up to five minutes)", "Show last 100 log lines", "Stop logs",
		`action="/remote/reveal/review"`, "Review environment reveal",
	}
	enrollmentSentences = []string{
		"Independently obtain and verify every pin and identity out of band. Do not approve values learned only from this connection.",
		"Remote inspection metadata and logs may contain secrets. Access to a container engine can grant host-level privileges; enroll only a trusted, isolated target.",
		"I independently verified every field out of band", "Approve exact records",
		"For uncertain outcomes, reconcile the registry before starting another review. A new review never repeats an approval automatically.",
		`action="/remote/enrollment/approve"`, `name="confirm" value="yes" required`,
	}
	deploymentSentences = []string{
		"Only transfer trusted projects. Staging may contain credentials; the configured target can evaluate Pkl with the agent account’s privileges. This is not a sandbox. Effective Brine variables are not transferred. No files have been sent yet.",
		"Send these exact files and request a preview", `action="/remote/deployment/stage"`, `name="confirm" value="transfer" required`,
		"Stage and preview",
	}
)

func TestRemotePagesRenderInsideShellWithExactSentences(t *testing.T) {
	a, _ := auth.New(auth.Config{User: "admin", Password: "secret"})
	shell := shellFor(t, a)
	req := httptest.NewRequest(http.MethodGet, "/remote", nil)
	inspection := &Inspection{ID: testID, Name: "web", Stack: "app", Service: "web", Image: "i", ImageID: "sha", State: "running", ObservedAt: "now", Labels: map[string]string{"dill.managed": "true"}}
	cases := []struct {
		name, title string
		render      func(http.ResponseWriter, Shell)
		want        []string
	}{
		{"hosts", "Remote hosts", func(w http.ResponseWriter, s Shell) {
			writePage(w, req, s, 200, "Remote hosts", view, page{CSRF: "c", Hosts: []Host{{ID: "h1", Name: "h1", State: "enrolled", HTTPS: true}}})
		}, hostsSentences},
		{"inspect", "Remote hosts", func(w http.ResponseWriter, s Shell) {
			writePage(w, req, s, 200, "Remote hosts", view, page{CSRF: "c", Host: "h1", Container: testID, Inspection: inspection, RevealEnabled: true})
		}, inspectSentences},
		{"enrollment", "Enroll remote host", func(w http.ResponseWriter, s Shell) {
			rec := targetregistry.Record{ID: "h1", Revision: 1, Port: 22, Generation: 1}
			writePage(w, req, s, 200, "Enroll remote host", enrollmentView, enrollmentPage{CSRF: "c", Token: "t", Candidate: displayEnrollmentFields(rec)})
		}, enrollmentSentences},
		{"deployment", "Remote deployment", func(w http.ResponseWriter, s Shell) {
			p := deploymentPage{CSRF: "c", Host: "h1", Stack: "app"}
			p.Review = reviewPreview()
			writePage(w, req, s, 200, "Remote deployment", deploymentView, p)
		}, deploymentSentences},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shelled := httptest.NewRecorder()
			tc.render(shelled, shell)
			body := shelled.Body.String()
			mustContainAll(t, "shell", body, shellMarkers)
			mustContainAll(t, "shell", body, tc.want)
			if !strings.Contains(body, "<title>"+tc.title+" — Brine</title>") || shelled.Header().Get("Content-Type") != "text/html; charset=utf-8" {
				t.Errorf("title or content type: %q", shelled.Header().Get("Content-Type"))
			}
			// Without a shell the same body still renders, with no shell chrome.
			bare := httptest.NewRecorder()
			tc.render(bare, nil)
			mustContainAll(t, "standalone", bare.Body.String(), tc.want)
			if strings.Contains(bare.Body.String(), `class="ui-shell"`) {
				t.Error("standalone page carries the shell")
			}
		})
	}
}

func reviewPreview() *projectreview.Preview { return &projectreview.Preview{Entrypoint: "main.pkl"} }

func TestShellKeepsStatusCodesAndAlerts(t *testing.T) {
	a, _ := auth.New(auth.Config{User: "admin", Password: "secret"})
	shell := shellFor(t, a)
	req := httptest.NewRequest(http.MethodGet, "/remote/deployment", nil)
	w := httptest.NewRecorder()
	p := deploymentPage{Host: "h", ID: "1a23456789abcdef0123456789abcdef", Status: &agentclient.DeploymentStatus{State: "unknown", Effects: "unknown", Stack: "s"}}
	writePage(w, req, shell, http.StatusConflict, "Remote deployment", deploymentView, p)
	body := w.Body.String()
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d", w.Code)
	}
	mustContainAll(t, "unknown status", body, []string{
		`role="alert">Outcome unknown. Dill recorded this request but could not determine its outcome. Inspect the target before taking further action; do not retry based on this result.`,
		"Stack s · State unknown · Effects unknown", `class="rmt-status ui-st-unknown"`,
	})
	if strings.Contains(body, "ui-st-ok") {
		t.Error("an unknown outcome must not look successful")
	}
}

// The real handlers must carry the shell when one is set, including their error pages.
func TestHandlersUseTheShellWhenSet(t *testing.T) {
	a, _ := auth.New(auth.Config{User: "admin", Password: "secret"})
	shell := shellFor(t, a)
	f := &fake{}
	h, err := New(f, a)
	if err != nil {
		t.Fatal(err)
	}
	h.SetShell(shell)
	login := httptest.NewRecorder()
	lr := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=secret"))
	lr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	a.HandleLogin(login, lr)
	cookie := login.Result().Cookies()[0]
	r := httptest.NewRequest("GET", "/remote", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.Protected().ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d cache %q", w.Code, w.Header().Get("Cache-Control"))
	}
	mustContainAll(t, "hosts", w.Body.String(), append(shellMarkers, "Read-only preview. Identity changes disable access. Logs and inspection metadata may contain secrets."))

	reg, err := targetregistry.Open(filepath.Join(t.TempDir(), "targets"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEnrollmentHandler(a, reg, &enrollmentObserverFixture{})
	if err != nil {
		t.Fatal(err)
	}
	e.SetShell(shell)
	r = httptest.NewRequest("GET", "/remote/enrollment", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	e.Protected().ServeHTTP(&enrollmentTestWriter{w}, r)
	mustContainAll(t, "enrollment", w.Body.String(), append(shellMarkers, enrollmentSentences[:2]...))
	if !strings.Contains(w.Body.String(), `name="_csrf"`) {
		t.Error("enrollment form lost its CSRF field")
	}
	// An unauthenticated or bearer request is refused with the same page and 403.
	r = httptest.NewRequest("GET", "/remote/enrollment", nil)
	r.Header.Set("Authorization", "Bearer x")
	w = httptest.NewRecorder()
	e.serveEnrollment(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `role="alert">Interactive admin session required`) {
		t.Fatalf("denial: %d %q", w.Code, w.Body.String())
	}
}
