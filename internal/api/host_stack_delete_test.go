package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// deleteRig is a hosts rig with a stack that deploys to a paired host, and a
// fake host-stack runner so that an unresolved request can be set.
type deleteRig struct {
	*hostsAPIRig
	host string
	eng  *hosttest.Engine
	agnt *hosttest.Agent
}

func newDeleteRig(t *testing.T) *deleteRig {
	t.Helper()
	rig := newHostsAPIRigWithStore(t)
	eng := hosttest.NewEngine("e1", apiRunning("web"))
	id, agnt := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	testutil.Create(t, rig.stacks, "demo", "x")
	testutil.OK(t, rig.stacks.SetHost("demo", id))
	return &deleteRig{hostsAPIRig: rig, host: id, eng: eng, agnt: agnt}
}

// address is where the API has the stack, on whichever host it is now.
func (d *deleteRig) address(t *testing.T) string {
	t.Helper()
	st, err := d.stacks.Get("demo")
	testutil.OK(t, err)
	return "/api/stacks/" + cmp.Or(st.Host, "local") + "/demo"
}

// stillThere reports whether the stack record is kept, which every refusal must do.
func (d *deleteRig) stillThere(t *testing.T) {
	t.Helper()
	if _, err := d.stacks.Get("demo"); err != nil {
		t.Fatalf("the stack was deleted: %v", err)
	}
}

func (d *deleteRig) remove(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	return d.do("DELETE", d.address(t), body, true)
}

// hold has a request for the stack in the making, until release or the test ends.
func (d *deleteRig) hold(t *testing.T) (release func()) {
	t.Helper()
	unlock, err := d.fake.service.Hold(context.Background(), "demo")
	testutil.OK(t, err)
	release = sync.OnceFunc(unlock)
	t.Cleanup(release)
	return release
}

// removeWithin is remove by a caller who waits no longer than ctx allows.
func (d *deleteRig) removeWithin(t *testing.T, ctx context.Context, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, "DELETE", d.address(t), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+hostsAPIToken)
	w := httptest.NewRecorder()
	d.router.ServeHTTP(w, req)
	return w
}

var errTest = errors.New("synthetic failure")

func readBody(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return w.Body.String()
}

// Deleting a host stack keeps the host untouched: nothing is removed, stopped or
// pulled there, and the stack record goes only when a fresh read shows none of
// its containers.
func TestDeleteHostStackRemovesTheRecordWhenNothingRemains(t *testing.T) {
	t.Parallel()
	d := newDeleteRig(t)
	// A container that only shares the stack's name is not the stack's.
	d.eng.Add(engine.ContainerInfo{Name: "demo-web", Image: "nginx:1", State: "running", Status: "Up"})
	resp := d.remove(t, `{"remove_containers":true}`)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("status %d %s", resp.Code, resp.Body)
	}
	if _, err := d.stacks.Get("demo"); err == nil {
		t.Fatal("the stack record was kept")
	}
	if got := strings.Join(d.eng.Changes(), ","); got != "" {
		t.Errorf("the host was changed: %s", got)
	}
	if d.fake.Applies != 0 {
		t.Errorf("a host action ran: %v", d.fake.calls)
	}
}

// Each of these refusals keeps the stack and says what is unknown or remains.
func TestDeleteHostStackRefusesWhatItCannotConfirm(t *testing.T) {
	t.Parallel()
	ownedBy := func(d *deleteRig) {
		d.eng.Add(engine.ContainerInfo{Name: "demo-web", Image: "nginx:1", State: "running", Status: "Up", Stack: "demo", Labels: map[string]string{"dill.stack": "demo"}})
	}
	for _, tc := range []struct {
		name, says string
		status     int
		setup      func(*testing.T, *deleteRig)
	}{
		{"containers remain", "containers remain on alpha", http.StatusConflict, func(t *testing.T, d *deleteRig) { ownedBy(d) }},
		{"unresolved request", "is not resolved yet", http.StatusConflict, func(t *testing.T, d *deleteRig) { d.fake.unanswered(t, "demo", d.host) }},
		{"records unreadable", "could not be read", http.StatusInternalServerError, func(t *testing.T, d *deleteRig) { d.fake.unreadable(t, "demo") }},
		{"disconnected", "is not connected", http.StatusServiceUnavailable, func(t *testing.T, d *deleteRig) {
			d.agnt.Stop()
			waitDisconnected(t, d.hostsAPIRig, d.host)
		}},
		{"revoked", "no longer paired", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			testutil.OK(t, d.lab.Manager().Revoke(context.Background(), d.host))
		}},
		{"read fails", "could not be read", http.StatusBadGateway, func(t *testing.T, d *deleteRig) { d.eng.SetDown(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDeleteRig(t)
			tc.setup(t, d)
			resp := d.remove(t, `{"remove_containers":true}`)
			if resp.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", resp.Code, tc.status, resp.Body)
			}
			body := readBody(t, resp)
			// The page shows only this shape, so every refusal uses it.
			if !strings.Contains(body, `"code":"not_deleted"`) || !strings.Contains(body, "Nothing was deleted") || !strings.Contains(body, tc.says) {
				t.Fatalf("body: %s", body)
			}
			if tc.name == "containers remain" && !strings.Contains(body, "Teardown") {
				t.Errorf("the refusal does not point to Teardown: %s", body)
			}
			if got := strings.Join(d.eng.Changes(), ","); got != "" {
				t.Errorf("the host was changed: %s", got)
			}
			d.stillThere(t)
		})
	}
}

// A browser session's delete needs the CSRF header: without it the record stays,
// and with it the delete goes ahead as it does for a token.
func TestDeleteHostStackNeedsCSRFForASession(t *testing.T) {
	t.Parallel()
	d := newDeleteRig(t)
	cookie, csrf := d.session(t)
	send := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("DELETE", d.address(t), strings.NewReader(`{}`))
		req.Header.Set("Cookie", cookie)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("X-CSRF-Token", token)
		}
		w := httptest.NewRecorder()
		d.router.ServeHTTP(w, req)
		return w
	}
	if w := send(""); w.Code != http.StatusForbidden {
		t.Fatalf("without CSRF: %d %s", w.Code, w.Body)
	}
	d.stillThere(t)
	if w := send(csrf); w.Code != http.StatusNoContent {
		t.Fatalf("with CSRF: %d %s", w.Code, w.Body)
	}
}

// The stack is held from before the unresolved check until its record is gone,
// and a stack that cannot be held is kept.
func TestDeleteHostStackHoldsTheStack(t *testing.T) {
	t.Parallel()
	d := newDeleteRig(t)
	release := d.hold(t)
	d.fake.unreadable(t, "demo")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	// It says that it cannot hold the stack, not what its records hold.
	if resp := d.removeWithin(t, ctx, ""); resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), "being planned or sent") {
		t.Fatalf("status %d %s", resp.Code, resp.Body)
	}
	d.stillThere(t)
	release()

	d = newDeleteRig(t)
	held := false
	d.api.OnDeleted = func(context.Context, *store.Stack) error {
		held = d.fake.held("demo")
		return nil
	}
	if resp := d.remove(t, ""); resp.Code != http.StatusNoContent {
		t.Fatalf("status %d %s", resp.Code, resp.Body)
	}
	if !held || d.fake.held("demo") {
		t.Errorf("held while removed: %v, held after: %v", held, d.fake.held("demo"))
	}
}

// Forget deletes only the record, and only of a stack whose host cannot answer.
func TestForgetStack(t *testing.T) {
	t.Parallel()
	const body = `{"forget":true,"confirm":"demo"}`
	disconnect := func(t *testing.T, d *deleteRig) {
		d.agnt.Stop()
		waitDisconnected(t, d.hostsAPIRig, d.host)
	}
	revoke := func(t *testing.T, d *deleteRig) {
		testutil.OK(t, d.lab.Manager().Revoke(context.Background(), d.host))
	}
	for _, tc := range []struct {
		name, body, says string
		status           int
		setup            func(*testing.T, *deleteRig)
	}{
		{"disconnected", body, "", http.StatusNoContent, disconnect},
		{"revoked", body, "", http.StatusNoContent, revoke},
		{"revoked with an unresolved request", body, "", http.StatusNoContent, func(t *testing.T, d *deleteRig) {
			revoke(t, d)
			d.fake.unanswered(t, "demo", d.host)
		}},
		{"connected", body, "use Delete", http.StatusConflict, func(*testing.T, *deleteRig) {}},
		{"disconnected with an unresolved request", body, "Revoke the host first", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			disconnect(t, d)
			d.fake.unanswered(t, "demo", d.host)
		}},
		{"records unreadable", body, "could not be read", http.StatusInternalServerError, func(t *testing.T, d *deleteRig) {
			revoke(t, d)
			d.fake.unreadable(t, "demo")
		}},
		{"held", body, "being planned or sent", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			revoke(t, d)
			d.hold(t)
		}},
		{"no name", `{"forget":true}`, "name exactly", http.StatusBadRequest, revoke},
		{"wrong name", `{"forget":true,"confirm":"Demo"}`, "name exactly", http.StatusBadRequest, revoke},
		{"with removal", `{"forget":true,"confirm":"demo","remove_containers":true}`, "removes no containers", http.StatusBadRequest, revoke},
		{"local stack", body, "Only a stack on a paired host", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			testutil.OK(t, d.stacks.SetHost("demo", ""))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDeleteRig(t)
			tc.setup(t, d)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			resp := d.removeWithin(t, ctx, tc.body)
			if resp.Code != tc.status || !strings.Contains(resp.Body.String(), tc.says) {
				t.Fatalf("status %d, want %d: %s", resp.Code, tc.status, resp.Body)
			}
			if got := strings.Join(d.eng.Changes(), ","); got != "" {
				t.Errorf("the host was changed: %s", got)
			}
			if tc.status == http.StatusNoContent {
				if _, err := d.stacks.Get("demo"); err == nil {
					t.Fatal("the record was kept")
				}
				return
			}
			d.stillThere(t)
		})
	}
}

// Forget keeps the delete route's authentication and CSRF checks.
func TestForgetStackNeedsAuthenticationAndCSRF(t *testing.T) {
	t.Parallel()
	d := newDeleteRig(t)
	testutil.OK(t, d.lab.Manager().Revoke(context.Background(), d.host))
	const body = `{"forget":true,"confirm":"demo"}`
	if w := d.do("DELETE", d.address(t), body, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", w.Code)
	}
	cookie, _ := d.session(t)
	req := httptest.NewRequest("DELETE", d.address(t), strings.NewReader(body))
	req.Header.Set("Cookie", cookie)
	w := httptest.NewRecorder()
	d.router.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("without CSRF: %d %s", w.Code, w.Body)
	}
	d.stillThere(t)
}
