package server

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
)

// Stopping what said not now takes the right of the action and no less: naming a
// service gives a viewer nothing.
func TestStopAnywayNeedsTheRightOfItsAction(t *testing.T) {
	rig := newDataRig(t)
	viewer := rig.token(t, "reader", auth.RoleViewer)
	for _, call := range [][2]string{{http.MethodPost, "restart"}, {http.MethodPost, "stop"}, {http.MethodPost, "up"}, {http.MethodPost, "down"},
		{http.MethodPost, "apply"}, {http.MethodPost, "goback"}, {http.MethodPost, "backup"}, {http.MethodDelete, ""}} {
		r := withToken(viewer, call[0], strings.TrimSuffix("/api/stacks/local/app/"+call[1], "/"))
		r.Body = requestBody(`{"stop_anyway":["web"]}`)
		r.Header.Set("Content-Type", "application/json")
		if w := rig.send(r); w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d %s", call[0], call[1], w.Code, w.Body)
		}
	}
	session := rig.session(t, "sso:viewer", auth.RoleViewer)
	for _, path := range []string{"/host/apply", "/backups/run"} {
		r := rig.submit(session, "/web/stacks/local/app"+path, map[string][]string{"stop_anyway": {"web"}})
		if w := rig.send(r); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if sent, err := rig.s.deploys.Requests.Store.List("app"); err != nil || len(sent) != 0 {
		t.Fatalf("%v, %+v", err, sent)
	}
}

func requestBody(body string) io.ReadCloser { return io.NopCloser(strings.NewReader(body)) }

// Going ahead from the Save now button takes that button's right on that stack,
// from a browser session with its CSRF token.
func TestStopAnywayOnSaveNowNeedsItsCaller(t *testing.T) {
	f := newHeldFixture(t)
	path := "/web/stacks/local/" + heldMine + "/backups/run"
	form := url.Values{"stop_anyway": {"web"}}
	post := func(p principal, csrf bool) int {
		r := f.as(p, csrf, http.MethodPost, path)
		r.Body = requestBody(form.Encode())
		r.ContentLength = -1
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return f.do(r, nil).Code
	}
	deploys := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	for name, code := range map[string]int{
		"may only view the stack": post(f.held(t, "vera", stackLine(f.mine, auth.LevelView)), true),
		"deploys another stack":   post(f.held(t, "olly", stackLine(f.other, auth.LevelDeploy)), true),
		"no CSRF token":           post(deploys, false),
	} {
		if code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("%s: %d", name, code)
		}
	}
	// So that the refusals above are of the caller: the stack has no backup.
	if code := post(deploys, true); code != http.StatusConflict {
		t.Fatal("who may save is refused too: ", code)
	}
}
