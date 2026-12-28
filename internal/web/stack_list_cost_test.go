package web

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

func allocated(do func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	do()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// A page that is polled reads each stack once. The stack's meta.json is made
// large, so what is allocated counts how often it is read.
func TestPolledPagesReadEachStackOnce(t *testing.T) {
	r := newDeployRig(t)
	st, err := r.store.Get("web")
	testutil.OK(t, err)
	meta := filepath.Join(filepath.Dir(st.PklPath), "meta.json")
	data, err := os.ReadFile(meta)
	testutil.OK(t, err)
	testutil.OK(t, os.WriteFile(meta, append(data, bytes.Repeat([]byte(" "), 8<<20)...), 0o600))
	once := allocated(func() {
		_, err := r.store.Get("web")
		testutil.OK(t, err)
	})
	for _, path := range []string{"/web/attention/count", "/attention", "/web/stacks", "/web/dashboard"} {
		var code int
		reads := allocated(func() { code = r.do("GET", path, r.session, nil).Code })
		// The page's own allocations are far less than half a read.
		if n := (reads + once/2) / once; code != 200 || n != 1 {
			t.Errorf("%s: %d, the stack was read %d times", path, code, n)
		}
	}
}

// A plan that waits for a second person is said on its stack's row.
func TestAWaitingPlanIsSaidOnItsRow(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	rec := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionUp, "", "workspace", "", -time.Minute, "")
	rec.Stack, rec.StackID, rec.State, rec.PlannedBy, rec.SentAt = "web", "web", hostdeploy.StateReviewed, "sso:bob", nil
	testutil.OK(t, r.svc.Store.Save(rec))
	row := func() bool {
		return strings.Contains(r.do("GET", "/web/stacks", r.session, nil).Body.String(), "waits for approval")
	}
	if row() {
		t.Fatal("a plan waits where nobody has to approve")
	}
	testutil.OK(t, r.store.SetApproval("web", true, "local"))
	if !row() {
		t.Fatal("the row does not say that a plan waits")
	}
}
