package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
)

// renamingPairing renames the hosts of dir.
type renamingPairing struct {
	hosts.Pairing
	dir *hosttest.DeployDir
}

func (p renamingPairing) Rename(_ context.Context, id, name string) error {
	for i := range p.dir.Listed {
		if p.dir.Listed[i].ID == id {
			p.dir.Listed[i].Name = name
		}
	}
	return nil
}

// Renaming a host changes its stacks' addresses and nothing else, also while one
// of them deploys.
func TestAHostIsRenamedWhileItsStackDeploys(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := rollbackRig(t, target)
			host, was := hostdeploy.LocalHost, r.handler.addressName(hostdeploy.LocalHost)
			if target != "local" {
				r.handler.fleet = r.handler.hosts.newHostsAccess(r.dir, renamingPairing{r.lab.Manager(), r.dir})
				host, was = "h1", "edge"
			}
			before, err := r.store.Get("web")
			if err != nil {
				t.Fatal(err)
			}
			id := requestID(t, r.plan(nil))
			renamed := 0
			r.host.OnApply = func() {
				renamed = r.post("/hosts/"+host+"/name", url.Values{"name": {"attic"}}).Code
			}
			// The rig sends the old address where the stack now has another.
			apply := r.onHost("/web/stacks/local/web/host/apply")
			w := r.hostsRig.do("POST", apply, r.session, url.Values{"request": {id}, "take_over": {"on"}})
			if w.Code != http.StatusOK || renamed != http.StatusSeeOther {
				t.Fatalf("apply: %d %s; rename: %d", w.Code, w.Body, renamed)
			}
			after, err := r.store.Get("web")
			if err != nil || after.Host != before.Host || after.Name != before.Name || after.ID != before.ID {
				t.Fatalf("the stack changed: %+v, %v", after, err)
			}
			recs, err := r.svc.Store.List("web")
			if err != nil || len(recs) != 1 || recs[0].Outcome != hostdeploy.OutcomeSucceeded {
				t.Fatalf("records: %+v, %v", recs, err)
			}
			get := func(path string) (int, string) {
				w := r.hostsRig.do("GET", path, r.session, nil)
				return w.Code, w.Body.String()
			}
			if code, body := get("/stacks/attic/web"); code != http.StatusOK || !strings.Contains(body, `data-stack-ref="attic/web"`) || strings.Contains(body, "/stacks/"+was+"/") {
				t.Errorf("the page at its new address: %d %s", code, body)
			}
			if code, body := get("/web/stacks/attic/web/host/status?request=" + id); code != http.StatusOK || !strings.Contains(body, id) {
				t.Errorf("the deploy at the new address: %d %s", code, body)
			}
			if code, _ := get("/stacks/" + was + "/web"); code != http.StatusNotFound {
				t.Errorf("the old address: %d", code)
			}
		})
	}
}
