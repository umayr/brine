package server

import (
	"io"
	"net/http"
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
