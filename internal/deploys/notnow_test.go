package deploys

import (
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// saysNo has the host decline every request as a game that says not now would,
// until it says yes.
func saysNo(r *rig) (yes func()) {
	r.host.Outcome, r.host.Reason = hostdeploy.OutcomeDeclined, string(host.ReasonNotNow)
	r.host.NotNow = []*agentapi.NotNow{{Service: "game", Job: "idle", Said: "2 are playing"}}
	return func() { r.host.Outcome, r.host.Reason, r.host.NotNow = "", "", nil }
}

// A commit told not now waits, over a restart, and is asked again from the start
// without ever going ahead by itself.
func TestAGitDeployToldNotNowWaits(t *testing.T) {
	r, at, _ := waitRig(t)
	push := r.gitRepo(t)
	push("amends \"y\"\n")
	yes := saysNo(r)
	out, err := r.AutoDeployGit(t.Context(), "g")
	if err != nil || out.Held == nil || !out.Held.NotNow || out.Held.Words() != "2 are playing" {
		t.Fatalf("%+v, %v", out, err)
	}

	s, err := New(r.deps)
	if err != nil {
		t.Fatal(err)
	}
	r.Service = s
	r.clock(at)
	waiting := func() *Held {
		t.Helper()
		st, err := r.stacks.Get("g")
		if err != nil {
			t.Fatal(err)
		}
		w, err := r.Waiting(st)
		if err != nil {
			t.Fatal(err)
		}
		return w.Deploy
	}
	sent := r.host.Applies
	r.pass(t.Context())
	if w := waiting(); w == nil || !w.NotNow || r.host.Applies != sent {
		t.Fatalf("asked again at once, or forgotten: %+v, sent %d", w, r.host.Applies-sent)
	}
	at.at = at.at.Add(askSlow)
	r.pass(t.Context())
	if w := waiting(); w == nil || r.host.Applies != sent+1 || len(r.host.Applied.GetStopAnyway()) != 0 {
		t.Fatalf("%+v, sent %d, anyway %v", w, r.host.Applies-sent, r.host.Applied.GetStopAnyway())
	}
	yes()
	at.at = at.at.Add(askSlow)
	r.pass(t.Context())
	if w := waiting(); w != nil || r.host.Applies != sent+2 || len(r.host.Applied.GetStopAnyway()) != 0 {
		t.Fatalf("%+v, sent %d", w, r.host.Applies-sent)
	}
}

// A person who cancels what waits ends the "not now" that stood over it.
func TestACancelledWaitEndsTheStandingNotNow(t *testing.T) {
	r, _, _ := waitRig(t)
	push := r.gitRepo(t)
	push("amends \"y\"\n")
	saysNo(r)
	if out, err := r.AutoDeployGit(t.Context(), "g"); err != nil || out.Held == nil {
		t.Fatalf("%+v, %v", out, err)
	}
	st, err := r.stacks.Get("g")
	testutil.OK(t, err)
	since := func() time.Time {
		t.Helper()
		on, _ := r.Host(st)
		records, err := r.Records(st.ID)
		testutil.OK(t, err)
		standing := hostdeploy.NotNowStanding(records, on)
		if standing == nil {
			t.Fatal("no standing not now")
		}
		return standing.NotNowSince
	}
	if since().IsZero() {
		t.Fatal("not told since when")
	}
	testutil.OK(t, r.CancelWait(t.Context(), st, "admin"))
	if got := since(); !got.IsZero() {
		t.Fatal("still stands, since ", got)
	}
}

// A save that is told not now until the limit is missed, not left out.
func TestASaveToldNotNowIsMissed(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	saysNo(sv.rig)
	for _, at := range []string{"2031-03-10T10:15:00Z", "2031-03-10T10:21:00Z", "2031-03-10T10:27:00Z", "2031-03-10T10:45:01Z"} {
		sv.to(t, at)
		if len(sv.host.Applied.GetStopAnyway()) != 0 {
			t.Fatal("went ahead by itself")
		}
	}
	if len(sv.saves) < 2 {
		t.Fatalf("not asked again: %v", sv.saves)
	}
	sv.missed(t, "db", whyNotNow)
	sv.missed(t, "files", whyNotNow)
}

// A save told not now that hears a yes within its window is made, and not missed.
func TestASaveToldNotNowIsMadeOnceTheAppSaysYes(t *testing.T) {
	t.Parallel()
	sv := saving(t, monday, dbAndFiles())
	yes := saysNo(sv.rig)
	sv.to(t, "2031-03-10T10:15:00Z")
	asked := len(sv.saves)
	yes()
	sv.to(t, "2031-03-10T10:21:00Z")
	if asked != 1 || len(sv.saves) != 2 || len(sv.host.Applied.GetStopAnyway()) != 0 {
		t.Fatalf("asked %d, saves %v", asked, sv.saves)
	}
	sv.notMissed(t, "after the yes")
}
