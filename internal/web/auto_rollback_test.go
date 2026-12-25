package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// Git auto-deploy rolls back by the stack's setting, which is on for a new
// stack. A rolled-back commit is not sent again and does not become the deployed
// revision.
func TestGitAutoDeployRollsBackAndDoesNotResend(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			var r *deployRig
			if target == "local" {
				r, _ = newLocalDeployRig(t)
			} else {
				r = newDeployRig(t)
			}
			r.host.Actions = []string{"up", "recover"}
			gitAutoDeployStack(t, r)
			if target == "paired" {
				if err := r.store.SetHost("g", "h1"); err != nil {
					t.Fatal(err)
				}
			}
			r.host.Outcome, r.host.Resources = "failed", []*agentapi.ResourceResult{result("container", "g-app", "restored")}
			ctx := context.Background()
			out, err := r.handler.deploys.AutoDeployGit(ctx, "g")
			if err != nil || !out.Deploy.Sent || !r.host.Applied.GetRequest().GetRollback() || out.Deploy.Record.RollbackState() != hostdeploy.RolledBack {
				t.Fatalf("%+v %v", out, err)
			}
			if out, err = r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.AlreadySent || r.host.Applies != 1 {
				t.Fatalf("resent: %+v %v (applies %d)", out, err, r.host.Applies)
			}
		})
	}
}

// A host that cannot roll back, or a Dill that refuses to, is sent nothing.
// Turning the setting off deploys without.
func TestGitAutoDeployNeverDropsRollback(t *testing.T) {
	for name, tc := range map[string]struct {
		actions []string
		refusal string
		want    error
	}{
		"older agent":  {[]string{"up"}, "", hostdeploy.ErrRollbackUnsupported},
		"dill refuses": {[]string{"up", "recover"}, "the project has a pre-deploy job", hostdeploy.ErrRollbackRefused},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeployRig(t)
			r.host.Actions, r.host.RollbackRefusal = tc.actions, tc.refusal
			gitAutoDeployStack(t, r)
			if err := r.store.SetHost("g", "h1"); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			out, err := r.handler.deploys.AutoDeployGit(ctx, "g")
			if !errors.Is(err, tc.want) || out.Deploy.Sent || r.host.Applies != 0 {
				t.Fatalf("%+v %v (applies %d)", out, err, r.host.Applies)
			}
			if err := r.store.SetAutoRollback("g", false); err != nil {
				t.Fatal(err)
			}
			if out, err = r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent || r.host.Applied.GetRequest().GetRollback() {
				t.Fatalf("off: %+v %v", out, err)
			}
		})
	}
}

// A push that changes a bound file deploys: without rollback, which would put
// old containers back on the new file, and the record says so.
func TestGitAutoDeployReplacingABoundFileGoesWithoutRollback(t *testing.T) {
	r := newDeployRig(t)
	r.host.Actions, r.host.RollbackRefusal = []string{"up", "recover"}, host.RollbackChangesFile+"web/app.conf"
	gitAutoDeployStack(t, r)
	if err := r.store.SetHost("g", "h1"); err != nil {
		t.Fatal(err)
	}
	out, err := r.handler.deploys.AutoDeployGit(context.Background(), "g")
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
