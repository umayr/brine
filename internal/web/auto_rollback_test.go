package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/testutil"
)

// A push that changes a bound file deploys: without rollback, which would put
// old containers back on the new file, and the record says so.
func TestGitAutoDeployReplacingABoundFileGoesWithoutRollback(t *testing.T) {
	r := newDeployRig(t)
	r.host.Actions, r.host.RollbackRefusal = []string{"up", "recover"}, host.RollbackChangesFile+"web/app.conf"
	gitAutoDeployStack(t, r)
	testutil.OK(t, r.store.SetHost("g", "h1"))
	out, err := r.handler.Deploys.AutoDeployGit(context.Background(), "g")
	if err != nil || !out.Deploy.Sent || r.host.Applied.GetRequest().GetRollback() {
		t.Fatalf("%+v %v", out, err)
	}
	const why = "Deployed without rollback: this update cannot be rolled back: it changes the bound file web/app.conf."
	if out.Deploy.Record.NoRollback != why {
		t.Fatal(out.Deploy.Record.NoRollback)
	}
	if page := r.do("GET", "/web/stacks/g/host/history", r.session, nil).Body.String(); !strings.Contains(page, why) {
		t.Fatal(page)
	}
}

func TestOnlyTheOwnersSessionSetsAutoRollback(t *testing.T) {
	r := newDeployRig(t)
	const path = "/web/stacks/web/auto-rollback"
	on := func() bool {
		st, err := r.store.Get("web")
		if err != nil {
			t.Fatal(err)
		}
		return st.AutoRollback
	}
	if !on() {
		t.Fatal("a new stack does not roll back")
	}
	page := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	if !strings.Contains(page, "Put the old containers back if an automatic deploy fails") {
		t.Fatal("the owner is not offered the setting")
	}
	if w := r.post(path, url.Values{}); w.Code != http.StatusOK || on() {
		t.Fatalf("owner: %d %s", w.Code, w.Body.String())
	}
	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for name, header := range map[string]map[string]string{"token": {"Authorization": "Bearer " + hostsToken}, "no CSRF token": noCSRF, "nobody": nil} {
		if w := r.do("POST", path, header, url.Values{"auto_rollback": {"on"}}); w.Code == http.StatusOK || on() {
			t.Fatalf("%s: %d", name, w.Code)
		}
	}
}
