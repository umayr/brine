//go:build linux || darwin

package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/testutil"
)

const hiddenRoute = "/web/attention/hidden"

// hideKeys is what the page sends to hide the message of the menu that p sees
// under name.
func (rig *proposeRig) hideKeys(t *testing.T, p principal, name string) []string {
	t.Helper()
	body := rig.send(rig.as(p, false, http.MethodGet, "/attention")).Body.String()
	menu := regexp.MustCompile(`(?s)aria-label="Hide: ` + regexp.QuoteMeta(name) + `".*?data-hide-keys="([^"]+)"`)
	if m := menu.FindStringSubmatch(body); m != nil {
		return strings.Fields(m[1])
	}
	t.Fatalf("nothing to hide for %s:\n%s", name, body)
	return nil
}

// posted is the request that hides or shows for p, with p's CSRF token.
func (rig *proposeRig) posted(p principal, form url.Values) *http.Request {
	r := rig.as(p, true, http.MethodPost, hiddenRoute)
	body := form.Encode()
	r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func (rig *proposeRig) hide(p principal, form url.Values) *httptest.ResponseRecorder {
	return rig.send(rig.posted(p, form))
}

func TestHidingAndShowingAMessage(t *testing.T) {
	t.Parallel()
	rig := writingRig(t)
	var at string
	rig.s = remake(t, rig.s, func(d *Deps) { at = filepath.Join(d.Config.DataDir, hidden.File) })
	viewer, deployer := rig.session(t, "sso:viewer", auth.RoleViewer), rig.session(t, "sso:deployer", auth.RoleDeployer)
	keys := rig.hideKeys(t, deployer, "app No backup")
	if body := rig.send(rig.as(viewer, false, http.MethodGet, "/attention")).Body.String(); strings.Contains(body, "data-hide") {
		t.Error("a viewer is offered Hide")
	}
	hide := url.Values{"for": {"week"}, "key": keys}
	noCSRF := rig.posted(deployer, hide)
	noCSRF.Header.Del("X-CSRF-Token")
	token := func(value string) *http.Request {
		r := rig.posted(deployer, hide)
		r.Header.Del("Cookie")
		r.Header.Del("X-CSRF-Token")
		r.Header.Set("Authorization", "Bearer "+value)
		return r
	}
	refused := func(form url.Values) {
		t.Helper()
		if w := rig.send(rig.posted(viewer, form)); w.Code != http.StatusForbidden {
			t.Errorf("a viewer: %d %s", w.Code, w.Body)
		}
	}
	for who, request := range map[string]*http.Request{
		"no CSRF token":        noCSRF,
		"an owner's API token": token(rig.ownerToken),
		"a token for a stack":  token(rig.limited("app-write", auth.RightDeploy, "app")),
		"an agent":             token(rig.agent("bot", auth.Proposal{Stacks: rig.bound("app")})),
		"the metrics key":      token(rig.metricsKey),
	} {
		if w := rig.send(request); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", who, w.Code, w.Body)
		}
	}
	refused(hide)
	if _, err := os.Stat(at); !os.IsNotExist(err) {
		t.Fatal("a refused request saved:", err)
	}

	// An identity that matches nothing now hides nothing.
	for name, form := range map[string]url.Values{
		"made up":       {"for": {"keep"}, "key": {"made-up"}},
		"one of two":    {"for": {"keep"}, "key": {keys[0], "made-up"}},
		"no time":       {"key": keys},
		"nothing":       {"for": {"keep"}},
		"of showing it": {"for": {"show"}, "id": {"made-up"}},
	} {
		if w := rig.hide(deployer, form); w.Code != http.StatusConflict && w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if _, err := os.Stat(at); !os.IsNotExist(err) {
		t.Fatal("a refused request saved:", err)
	}

	w := rig.hide(deployer, hide)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	ids := hidden.Open(at).Records()
	if len(ids) != 1 || ids[0].By != auth.LocalOwner || ids[0].Until.Sub(ids[0].At) < 5*24*time.Hour {
		t.Fatalf("saved: %+v", ids)
	}
	page := rig.send(rig.as(viewer, false, http.MethodGet, "/attention")).Body.String()
	if !strings.Contains(page, "Hidden by the local owner") || strings.Contains(page, "data-show") {
		t.Error("a viewer's page:", page)
	}
	rig.s.audit.Flush()
	if log := auditFile(t, rig.s); !strings.Contains(log, "attention.hide") {
		t.Error("not in the audit log:", log)
	}

	show := url.Values{"for": {"show"}, "id": {ids[0].ID}}
	refused(show)
	if len(hidden.Open(at).Records()) != 1 {
		t.Fatal("a viewer showed it")
	}
	if w := rig.hide(deployer, show); w.Code != http.StatusOK || len(hidden.Open(at).Records()) != 0 {
		t.Fatalf("show: %d %s", w.Code, w.Body)
	}

	// A file that cannot be read hides nothing, says so, and is left alone.
	testutil.OK(t, os.WriteFile(at, []byte("{"), 0o600))
	rig.s = remake(t, rig.s, func(*Deps) {})
	page = rig.send(rig.as(rig.owner, false, http.MethodGet, "/attention")).Body.String()
	if !strings.Contains(page, "Hidden messages") || strings.Contains(page, "data-hide") {
		t.Error("with an unreadable file:", page)
	}
	if w := rig.hide(rig.owner, hide); w.Code != http.StatusServiceUnavailable {
		t.Errorf("with an unreadable file: %d %s", w.Code, w.Body)
	}
	if got, err := os.ReadFile(at); err != nil || string(got) != "{" {
		t.Errorf("written over: %q %v", got, err)
	}
}
