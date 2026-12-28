package web

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
)

type countedHosts struct {
	*hosttest.DeployDir
	lists *atomic.Int64
}

func (c countedHosts) List() []hosts.Host {
	c.lists.Add(1)
	return c.DeployDir.List()
}

// Activity names every record's host from one reading of the paired hosts.
func TestActivityReadsHostNamesOnce(t *testing.T) {
	r := newDeployRig(t)
	lists := new(atomic.Int64)
	r.handler.fleet = r.handler.hosts.newHostsAccess(countedHosts{r.dir, lists}, r.lab.Manager())
	read := func() (int64, string) {
		t.Helper()
		lists.Store(0)
		w := r.do("GET", "/activity", r.session, nil)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		return lists.Load(), w.Body.String()
	}
	r.sentRecord(t, 1, hostdeploy.OutcomeSucceeded, imagePlan("docker.io/library/app:1", "a"))
	one, _ := read()
	for i := range 20 {
		r.sentRecord(t, 2+i, hostdeploy.OutcomeSucceeded, imagePlan("docker.io/library/app:1", "a"))
	}
	removed := r.sentRecord(t, 30, hostdeploy.OutcomeSucceeded, imagePlan("docker.io/library/app:1", "a"))
	removed.Host = "gone"
	if err := r.svc.Store.Save(removed); err != nil {
		t.Fatal(err)
	}
	many, body := read()
	if many != one {
		t.Errorf("the paired hosts were read %d times for 22 records and %d for one", many, one)
	}
	for _, name := range []string{"edge", "its removed host"} {
		if !strings.Contains(body, name) {
			t.Errorf("Activity does not name %q", name)
		}
	}
}
