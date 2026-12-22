package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

// deleteRig is a hosts rig with a stack that deploys to a paired host, and a
// fake host-stack runner so that an unresolved request can be set.
type deleteRig struct {
	*hostsAPIRig
	fake *fakeHostStacks
	host string
	eng  *hosttest.Engine
	agnt *hosttest.Agent
}

func newDeleteRig(t *testing.T) *deleteRig {
	t.Helper()
	rig := newHostsAPIRigWithStore(t)
	fake := &fakeHostStacks{}
	rig.start.SetHostStacks(fake)
	eng := hosttest.NewEngine("e1", apiRunning("web"))
	id, agnt := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	if _, err := rig.stacks.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := rig.stacks.SetHost("demo", id); err != nil {
		t.Fatal(err)
	}
	return &deleteRig{hostsAPIRig: rig, fake: fake, host: id, eng: eng, agnt: agnt}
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
	return d.do("DELETE", "/api/stacks/demo", body, true)
}

var errTest = errors.New("synthetic records failure")

func readBody(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return w.Body.String()
}

// Deleting a host stack keeps the host untouched: nothing is removed, stopped or
// pulled there, and the stack record goes only when a fresh read shows none of
// its containers.
func TestDeleteHostStackRemovesTheRecordWhenNothingRemains(t *testing.T) {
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
	for _, call := range d.fake.calls {
		if strings.HasPrefix(call, "remove:") || strings.HasPrefix(call, "run") {
			t.Errorf("a host action ran: %s", call)
		}
	}
}

// Each of these refusals keeps the stack and says what is unknown or remains.
func TestDeleteHostStackRefusesWhatItCannotConfirm(t *testing.T) {
	ownedBy := func(d *deleteRig) {
		d.eng.Add(engine.ContainerInfo{Name: "demo-web", Image: "nginx:1", State: "running", Status: "Up", Stack: "demo", Labels: map[string]string{"dill.stack": "demo"}})
	}
	for _, tc := range []struct {
		name, says string
		status     int
		setup      func(*testing.T, *deleteRig)
	}{
		{"containers remain", "containers remain on alpha", http.StatusConflict, func(t *testing.T, d *deleteRig) { ownedBy(d) }},
		{"unresolved request", "is not resolved yet", http.StatusConflict, func(t *testing.T, d *deleteRig) { d.fake.unresolved = true }},
		{"records unreadable", "could not be read", http.StatusInternalServerError, func(t *testing.T, d *deleteRig) { d.fake.unresolvedErr = errTest }},
		{"disconnected", "is not connected", http.StatusServiceUnavailable, func(t *testing.T, d *deleteRig) {
			d.agnt.Stop()
			waitDisconnected(t, d.hostsAPIRig, d.host)
		}},
		{"revoked", "no longer paired", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			if err := d.lab.Manager().Revoke(context.Background(), d.host); err != nil {
				t.Fatal(err)
			}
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
	d := newDeleteRig(t)
	cookie, csrf := d.session(t)
	send := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("DELETE", "/api/stacks/demo", strings.NewReader(`{}`))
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
	d := newDeleteRig(t)
	d.fake.holdErr = context.DeadlineExceeded
	if resp := d.remove(t, ""); resp.Code != http.StatusConflict {
		t.Fatalf("status %d %s", resp.Code, resp.Body)
	}
	d.stillThere(t)
	d.fake.holdErr, d.fake.calls = nil, nil
	if resp := d.remove(t, ""); resp.Code != http.StatusNoContent {
		t.Fatalf("status %d %s", resp.Code, resp.Body)
	}
	if got := strings.Join(d.fake.calls, ","); got != "hold:demo,unresolved:demo,release:demo" {
		t.Errorf("calls: %s", got)
	}
}

// Forget deletes only the record, and only of a stack whose host cannot answer.
func TestForgetStack(t *testing.T) {
	const body = `{"forget":true,"confirm":"demo"}`
	disconnect := func(t *testing.T, d *deleteRig) {
		d.agnt.Stop()
		waitDisconnected(t, d.hostsAPIRig, d.host)
	}
	revoke := func(t *testing.T, d *deleteRig) {
		if err := d.lab.Manager().Revoke(context.Background(), d.host); err != nil {
			t.Fatal(err)
		}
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
			d.fake.unresolved = true
		}},
		{"connected", body, "use Delete", http.StatusConflict, func(*testing.T, *deleteRig) {}},
		{"disconnected with an unresolved request", body, "Revoke the host first", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			disconnect(t, d)
			d.fake.unresolved = true
		}},
		{"records unreadable", body, "could not be read", http.StatusInternalServerError, func(t *testing.T, d *deleteRig) {
			revoke(t, d)
			d.fake.unresolvedErr = errTest
		}},
		{"held", body, "being planned or sent", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			revoke(t, d)
			d.fake.holdErr = context.DeadlineExceeded
		}},
		{"no name", `{"forget":true}`, "name exactly", http.StatusBadRequest, revoke},
		{"wrong name", `{"forget":true,"confirm":"Demo"}`, "name exactly", http.StatusBadRequest, revoke},
		{"with removal", `{"forget":true,"confirm":"demo","remove_containers":true}`, "removes no containers", http.StatusBadRequest, revoke},
		{"local stack", body, "Only a stack on a paired host", http.StatusConflict, func(t *testing.T, d *deleteRig) {
			if err := d.stacks.SetHost("demo", ""); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDeleteRig(t)
			tc.setup(t, d)
			resp := d.remove(t, tc.body)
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
	d := newDeleteRig(t)
	if err := d.lab.Manager().Revoke(context.Background(), d.host); err != nil {
		t.Fatal(err)
	}
	const body = `{"forget":true,"confirm":"demo"}`
	if w := d.do("DELETE", "/api/stacks/demo", body, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", w.Code)
	}
	cookie, _ := d.session(t)
	req := httptest.NewRequest("DELETE", "/api/stacks/demo", strings.NewReader(body))
	req.Header.Set("Cookie", cookie)
	w := httptest.NewRecorder()
	d.router.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("without CSRF: %d %s", w.Code, w.Body)
	}
	d.stillThere(t)
}
