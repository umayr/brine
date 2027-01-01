package hostdeploy

import (
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

// sends is the host's answer to the next request, as streams are read once.
func sends(outcome Outcome, reason host.Reason, said ...*agentapi.NotNow) *applyStream {
	return &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{
		Outcome: string(outcome), Reason: string(reason), NotNow: said}}}}}
}

func gameSaysNo() *applyStream {
	return sends(OutcomeDeclined, host.ReasonNotNow, &agentapi.NotNow{Service: "game", Job: "idle", Said: "2 are playing"})
}

// A service is stopped anyway only where it has said no, and a person named it.
func TestStopAnywayNamesOnlyWhoSaidNo(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	owner := signedIn(t, auth.RoleOwner)
	plan := f.plan.GetPlan()
	plan.AsksFirst, plan.Asks = []string{"game", "web"}, []*agentapi.PlannedAsk{{Service: "game"}, {Service: "web"}}
	send := func(anyway ...string) (*Record, error) {
		rec := planAs(t, s, owner, in)
		ask := applyIn(rec, in)
		ask.StopAnyway = anyway
		run, err := s.Apply(owner, ask)
		if err != nil {
			return nil, err
		}
		wait(t, run)
		return s.Store.Load(rec.StackID, rec.RequestID)
	}
	refused := func(anyway ...string) {
		t.Helper()
		sent := f.applies
		_, err := send(anyway...)
		var held *HeldError
		if !errors.As(err, &held) || !held.NotNow || f.applies != sent {
			t.Fatalf("%v: %v, sent %d", anyway, err, f.applies-sent)
		}
	}

	refused("game") // Nothing has said no yet.
	f.apply = gameSaysNo()
	told, err := send()
	testutil.OK(t, err)
	if no := told.NotNowDeclined(); no == nil || no.Asked[0].Said != "2 are playing" || no.Error() != "game says not now." {
		t.Fatalf("%+v", no)
	}
	refused("web")
	refused("game", "web")

	f.apply = done()
	gone, err := send("game")
	testutil.OK(t, err)
	if !slices.Equal(f.lastReq.GetStopAnyway(), []string{"game"}) || len(gone.Anyway) != 1 || gone.Anyway[0].Service != "game" {
		t.Fatalf("%v %+v", f.lastReq.GetStopAnyway(), gone.Anyway)
	}
}

// Automatic work names nobody by itself. The keeper, which mends what is broken,
// names everyone who asks first.
func TestOnlyTheKeeperStopsAnywayByItself(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	owner := signedIn(t, auth.RoleOwner)
	plan := f.plan.GetPlan()
	plan.AsksFirst, plan.Asks = []string{"game"}, []*agentapi.PlannedAsk{{Service: "game"}}
	send := func(options SendOptions) {
		t.Helper()
		rec := planAs(t, s, owner, in)
		ask := applyIn(rec, in)
		ask.SendOptions = options
		run, err := s.Apply(owner, ask)
		testutil.OK(t, err)
		wait(t, run)
	}
	for range 2 {
		f.apply = gameSaysNo()
		send(SendOptions{})
		if got := f.lastReq.GetStopAnyway(); len(got) != 0 {
			t.Fatalf("stopped anyway by itself: %v", got)
		}
	}
	f.apply = done()
	send(SendOptions{Unasked: true})
	if got := f.lastReq.GetStopAnyway(); !slices.Equal(got, []string{"game"}) {
		t.Fatalf("the keeper asks: %v", got)
	}
}

// A request is made again only as it was reviewed.
func TestAgainRefusesAPlanThatChanged(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	owner := signedIn(t, auth.RoleOwner)
	f.apply = gameSaysNo()
	old := planAs(t, s, owner, in)
	run, err := s.Apply(owner, applyIn(old, in))
	testutil.OK(t, err)
	wait(t, run)

	f.plan.GetPlan().Digest = "d2"
	if _, err := s.Again(owner, old.StackID, old.RequestID, in.Variables); !errors.Is(err, ErrPlanChanged) {
		t.Fatal(err)
	}
	f.plan.GetPlan().Digest = "d1"
	again, err := s.Again(owner, old.StackID, old.RequestID, in.Variables)
	testutil.OK(t, err)
	if again.RequestID == old.RequestID || again.State != StateReviewed {
		t.Fatalf("%+v", again)
	}
}

func TestNotNowSaidNamesEachService(t *testing.T) {
	t.Parallel()
	got := NotNowSaid([]NotNow{{Service: "db"}, {Service: "game", Said: "2 are playing"}, {Service: "web", CheckFailed: true}, {Service: "world", Job: "save-world", Failed: true}})
	if want := "db: not now, game: 2 are playing, web: check failed, save-world failed"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
