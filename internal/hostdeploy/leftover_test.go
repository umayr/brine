package hostdeploy

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

func hostVolumes(volumes ...*agentapi.Volume) *agentapi.ListResourcesResponse {
	return &agentapi.ListResourcesResponse{Volumes: &agentapi.Volumes{Items: volumes, StacksReported: true}}
}

// A stack Brine has not deployed to the host, or deleted since, is asked to
// confirm before it uses volumes that hold an earlier stack's data, on this
// machine as on a paired host.
func TestLeftoverVolumesNeedTakeOver(t *testing.T) {
	for _, tc := range []struct {
		name      string
		resources *agentapi.ListResourcesResponse
		err       error
		external  string // a volume the plan names as external
		want      []string
		unknown   bool
		other     map[string]string
	}{
		{name: "leftover", resources: hostVolumes(&agentapi.Volume{Name: "web_data", Stack: "web"}, &agentapi.Volume{Name: "db", Stack: "web"},
			&agentapi.Volume{Name: "other_data", Stack: "other"}, &agentapi.Volume{Name: "webapp_data"}), want: []string{"db", "web_data"}},
		// Volumes Dill did not make, under the name it would give one.
		{name: "not made by Dill", resources: hostVolumes(&agentapi.Volume{Name: "web_pg", ComposeProject: "web"}, &agentapi.Volume{Name: "web_logs"},
			&agentapi.Volume{Name: "shared"}), want: []string{"web_logs", "web_pg"}, other: map[string]string{"web_logs": "", "web_pg": "web"}},
		{name: "not made by Dill, external", resources: hostVolumes(&agentapi.Volume{Name: "web_pg", ComposeProject: "web"}), external: "web_pg"},
		{name: "none", resources: hostVolumes(&agentapi.Volume{Name: "other_data", Stack: "other"})},
		{name: "external on purpose", resources: hostVolumes(&agentapi.Volume{Name: "web_data", Stack: "web"}), external: "web_data"},
		{name: "not answered", err: errors.New("no answer"), unknown: true},
		{name: "list not read", resources: &agentapi.ListResourcesResponse{}, unknown: true},
		{name: "older agent", resources: &agentapi.ListResourcesResponse{Volumes: &agentapi.Volumes{Items: []*agentapi.Volume{{Name: "web_data"}}}}, unknown: true},
	} {
		for _, host := range []string{"h1", LocalHost} {
			t.Run(tc.name+"/"+host, func(t *testing.T) {
				f := newFake()
				f.resources, f.resourcesErr = tc.resources, tc.err
				if tc.external != "" {
					plan := f.plan.GetPlan()
					plan.Changes = append(plan.Changes, &agentapi.PlannedChange{Verb: "none", External: true,
						Resource: &agentapi.DeployResource{Kind: "volume", Name: tc.external}})
				}
				s, in := setup(t, f)
				in.Host = host
				rec, err := s.Plan(context.Background(), in)
				if err != nil {
					t.Fatal(err)
				}
				asks := len(tc.want) > 0 || tc.unknown
				if rec.TakeOver != asks || (asks && (!slices.Equal(rec.TakeOverVolumes, tc.want) || rec.VolumesUnknown != tc.unknown || rec.TakeOverResources)) || !maps.Equal(rec.OtherVolumes, tc.other) {
					t.Fatalf("take over %v, volumes %v, unknown %v, resources %v", rec.TakeOver, rec.TakeOverVolumes, rec.VolumesUnknown, rec.TakeOverResources)
				}
				if !asks {
					return
				}
				if _, err := s.Apply(context.Background(), applyIn(rec, in)); !errors.Is(err, ErrNeedsTakeOver) || f.applies != 0 {
					t.Fatalf("applied without confirmation: %v", err)
				}
				// Nobody is there to confirm an automated deploy.
				out, err := s.Automate(context.Background(), in, nil)
				var takeOver *TakeOverError
				if !errors.As(err, &takeOver) || !errors.Is(err, ErrNeedsTakeOver) || out.Sent || f.applies != 0 || !slices.Equal(takeOver.Volumes, tc.want) || takeOver.Unknown != tc.unknown {
					t.Fatalf("automate: %v", err)
				}
			})
		}
	}
}

// Once deployed, a stack is not asked about its own volumes again, after a
// teardown either, until it is deleted and made anew.
func TestDeployedStackIsNotAskedAboutItsVolumes(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	born := time.Time{}
	s.Known = func(string) (time.Time, error) { return born, nil }
	f.apply = succeeded()
	run, err := s.Apply(context.Background(), applyIn(mustPlan(t, s, in), in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)

	f.resources = hostVolumes(&agentapi.Volume{Name: "web_data", Stack: "web"})
	// After a teardown the host has the volumes and no container.
	if rec := mustPlan(t, s, in); rec.TakeOver {
		t.Fatalf("asked again: %v", rec.TakeOverVolumes)
	}
	born = time.Now().Add(time.Second) // deleted and created anew
	if rec := mustPlan(t, s, in); !rec.TakeOver || !slices.Equal(rec.TakeOverVolumes, []string{"web_data"}) {
		t.Fatalf("a new stack of the same name: %+v", rec)
	}
}

// A first deploy that did not succeed, with its containers gone, still made the
// volumes that carry Dill's labels for the stack. Those are not asked about.
// What Dill did not make is asked about as before, as is everything where the
// host declined the request, so that nothing of it ran.
func TestFailedFirstDeployKnowsItsOwnVolumes(t *testing.T) {
	ours := &agentapi.Volume{Name: "web_data", Stack: "web"}
	foreign := &agentapi.Volume{Name: "web_pg", ComposeProject: "web"}
	for _, tc := range []struct {
		outcome Outcome
		volumes []*agentapi.Volume
		want    []string
	}{
		{outcome: OutcomeFailed, volumes: []*agentapi.Volume{ours}},
		{outcome: OutcomeCancelled, volumes: []*agentapi.Volume{ours}},
		{outcome: OutcomeFailed, volumes: []*agentapi.Volume{ours, foreign}, want: []string{"web_pg"}},
		{outcome: OutcomeDeclined, volumes: []*agentapi.Volume{ours}, want: []string{"web_data"}},
	} {
		t.Run(string(tc.outcome)+"/"+strconv.Itoa(len(tc.volumes)), func(t *testing.T) {
			f := newFake()
			s, in := setup(t, f)
			in.Host = LocalHost
			born := time.Time{}
			s.Known = func(string) (time.Time, error) { return born, nil }
			f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{
				{Part: &agentapi.ApplyResponse_Result{Result: result(tc.outcome, "").GetResult()}},
			}}
			run, err := s.Apply(context.Background(), applyIn(mustPlan(t, s, in), in))
			if err != nil {
				t.Fatal(err)
			}
			wait(t, run)

			f.resources = hostVolumes(tc.volumes...)
			rec := mustPlan(t, s, in)
			if rec.TakeOver != (len(tc.want) > 0) || !slices.Equal(rec.TakeOverVolumes, tc.want) {
				t.Fatalf("take over %v, volumes %v", rec.TakeOver, rec.TakeOverVolumes)
			}
			// A stack deleted and made anew did not make them.
			born = time.Now().Add(time.Second)
			if rec := mustPlan(t, s, in); !rec.TakeOver || len(rec.TakeOverVolumes) != len(tc.volumes) {
				t.Fatalf("a new stack of the same name: %v", rec.TakeOverVolumes)
			}
		})
	}
}

// A recipe that names an external volume or network is not for that reason a
// stack to take over.
func TestExternalResourcesAloneAreNoTakeOver(t *testing.T) {
	f := newFake()
	plan := f.plan.GetPlan()
	for _, kind := range []string{"volume", "network"} {
		plan.Changes = append(plan.Changes, &agentapi.PlannedChange{Verb: "none", External: true, Resource: &agentapi.DeployResource{Kind: kind, Name: "shared"}})
	}
	s, in := setup(t, f)
	if rec := mustPlan(t, s, in); rec.TakeOver {
		t.Fatalf("take over: %+v", rec)
	}
}

func succeeded() *applyStream {
	return &applyStream{msgs: []*agentapi.ApplyResponse{
		{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeSucceeded, "").GetResult()}},
	}}
}

func mustPlan(t *testing.T, s *Service, in PlanInput) *Record {
	t.Helper()
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// A recover settles this stack's own interrupted update: it is no first deploy,
// so neither containers nor volumes Brine did not deploy are asked about.
func TestRecoverIsNotAskedToTakeOver(t *testing.T) {
	f := newFake()
	f.deploy.Actions = []string{"up", "recover"}
	f.containers = []*agentapi.Container{{Name: "web-1", Stack: "web"}, {Name: "web-1.dill-previous", Stack: "web"}}
	f.resources = hostVolumes(&agentapi.Volume{Name: "web_data", Stack: "web"})
	s, in := setup(t, f)
	in.Action, in.Recover = ActionRecover, RecoverPrevious
	rec := mustPlan(t, s, in)
	if rec.TakeOver || rec.TakeOverResources || len(rec.TakeOverVolumes) != 0 || rec.VolumesUnknown {
		t.Fatalf("take over: %+v", rec)
	}
	f.apply = succeeded()
	run, err := s.Apply(context.Background(), applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
}

// Containers an update set aside, and the volumes they mount, are that update's
// and not an earlier stack's leftovers.
func TestSetAsideContainersAreNotLeftovers(t *testing.T) {
	f := newFake()
	f.containers = []*agentapi.Container{{Name: "web-1.dill-previous", Stack: "web"}, {Name: "db-1.dill-previous-stopped", Stack: "web"}}
	f.resources = hostVolumes(
		&agentapi.Volume{Name: "web_data", Stack: "web", Containers: []string{"web-1", "web-1.dill-previous"}},
		&agentapi.Volume{Name: "db_data", Stack: "web", Containers: []string{"db-1.dill-previous-stopped"}})
	s, in := setup(t, f)
	if rec := mustPlan(t, s, in); rec.TakeOver {
		t.Fatalf("take over: %+v", rec)
	}
	// Another volume of the stack's name is still an earlier stack's.
	f.resources.Volumes.Items = append(f.resources.Volumes.Items, &agentapi.Volume{Name: "old_data", Stack: "web"})
	if rec := mustPlan(t, s, in); !rec.TakeOver || rec.TakeOverResources || !slices.Equal(rec.TakeOverVolumes, []string{"old_data"}) {
		t.Fatalf("take over: %+v", rec)
	}
}

// An upgrade from a Brine that never asked about volumes on this machine must
// not start asking, or hold auto-deploy, for a stack that is already there.
func TestLocalStackFromAnOlderBrineIsNotAsked(t *testing.T) {
	data := hostVolumes(&agentapi.Volume{Name: "web_data", Stack: "web"})
	running := []*agentapi.Container{{Name: "web-1", Stack: "web"}}
	local := func(t *testing.T) (*fakeHost, *Service, PlanInput) {
		f := newFake()
		f.resources = data
		s, in := setup(t, f)
		in.Host = LocalHost
		return f, s, in
	}
	// send applies what Plan reviews, with the outcome given.
	send := func(t *testing.T, f *fakeHost, s *Service, in PlanInput, outcome Outcome) {
		t.Helper()
		f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(outcome, "").GetResult()}}}}
		rec := mustPlan(t, s, in)
		confirmed := applyIn(rec, in)
		confirmed.TakeOver, confirmed.Confirm = rec.TakeOver, rec.Stack
		run, err := s.Apply(context.Background(), confirmed)
		if err != nil {
			t.Fatal(err)
		}
		wait(t, run)
	}
	asked := func(t *testing.T, s *Service, in PlanInput, want bool) {
		t.Helper()
		if rec := mustPlan(t, s, in); rec.TakeOver != want || rec.TakeOverResources {
			t.Fatalf("take over %v, volumes %v, resources %v", rec.TakeOver, rec.TakeOverVolumes, rec.TakeOverResources)
		}
	}

	// Its containers are there and this machine has no record of it.
	for _, name := range []string{"web-1", "web-1.dill-previous"} {
		t.Run("containers "+name, func(t *testing.T) {
			f, s, in := local(t)
			f.containers = []*agentapi.Container{{Name: name, Stack: "web"}}
			asked(t, s, in, false)
			f.apply = succeeded()
			if out, err := s.Automate(context.Background(), in, nil); err != nil || !out.Sent || f.applies != 1 {
				t.Fatalf("automate: %v", err)
			}
		})
	}
	// Only volumes are left and nothing says whose they are.
	t.Run("only volumes", func(t *testing.T) {
		_, s, in := local(t)
		asked(t, s, in, true)
	})
	// A request sent while the containers were there is remembered once a
	// Teardown has removed them.
	for _, action := range []Action{ActionUp, ActionDown, ActionTeardown, ActionStop, ActionRestart} {
		t.Run("after "+string(action), func(t *testing.T) {
			f, s, in := local(t)
			f.deploy.Actions = []string{"up", "down", "teardown", "stop", "restart"}
			f.containers = running
			sent := in
			sent.Action = action
			send(t, f, s, sent, OutcomeSucceeded)
			f.containers = nil
			asked(t, s, in, false)
		})
	}
	// A Teardown of a stack that had no containers says nothing about it.
	t.Run("teardown of nothing", func(t *testing.T) {
		f, s, in := local(t)
		f.deploy.Actions = []string{"up", "teardown"}
		sent := in
		sent.Action = ActionTeardown
		send(t, f, s, sent, OutcomeSucceeded)
		asked(t, s, in, true)
	})
	// Only a deploy that succeeded counts where no container was seen.
	for outcome, want := range map[Outcome]bool{OutcomeSucceeded: false, OutcomeFailed: true, OutcomeCancelled: true} {
		t.Run("deploy "+string(outcome), func(t *testing.T) {
			f, s, in := local(t)
			send(t, f, s, in, outcome)
			asked(t, s, in, want)
		})
	}
}

// A stack deployed by an earlier Brine, whose record says nothing about volumes
// Dill did not make, is never asked about one it already uses, running or torn
// down.
func TestDeployedStackIsNotAskedAboutAVolumeDillDidNotMake(t *testing.T) {
	for _, host := range []string{"h1", LocalHost} {
		t.Run(host, func(t *testing.T) {
			f := newFake()
			s, in := setup(t, f)
			in.Host = host
			f.apply = succeeded()
			run, err := s.Apply(context.Background(), applyIn(mustPlan(t, s, in), in))
			if err != nil {
				t.Fatal(err)
			}
			wait(t, run)
			f.resources = hostVolumes(&agentapi.Volume{Name: "web_pg", ComposeProject: "web", Containers: []string{"web-db"}})
			for _, containers := range [][]*agentapi.Container{{{Name: "web-db", Stack: "web"}}, nil} {
				f.containers = containers
				if rec := mustPlan(t, s, in); rec.TakeOver {
					t.Fatalf("asked with containers %v: %v", containers, rec.TakeOverVolumes)
				}
			}
		})
	}
}

// One the stack's own containers already mount is not asked about where Brine
// has no record either: Dill deployed it without Brine.
func TestVolumeTheStacksContainersMountIsItsOwn(t *testing.T) {
	f := newFake()
	f.containers = []*agentapi.Container{{Name: "web-db", Stack: "web"}}
	f.resources = hostVolumes(&agentapi.Volume{Name: "web_pg", Containers: []string{"web-db"}})
	s, in := setup(t, f)
	if rec := mustPlan(t, s, in); len(rec.TakeOverVolumes) != 0 {
		t.Fatalf("volumes: %v", rec.TakeOverVolumes)
	}
}

// A deploy the host declined ran nothing, so the next one still asks, and takes
// the names.
func TestDeclinedDeployStillAsksOnAPairedHost(t *testing.T) {
	f := newFake()
	f.resources = hostVolumes(&agentapi.Volume{Name: "web_data", Stack: "web"})
	s, in := setup(t, f)
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeDeclined, "").GetResult()}}}}
	confirmed := applyIn(mustPlan(t, s, in), in)
	confirmed.TakeOver = true
	run, err := s.Apply(context.Background(), confirmed)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
	ctx := WithTakeOverVolumes(context.Background(), []string{"web_data"})
	testutil.OK(t, mustPlan(t, s, in).ConfirmTakeOver(ctx))
}

// The volumes and files that a stack's own move wrote are not an earlier
// stack's. Anything else there is asked about as before.
func TestMovedDataNeedsNoTakeOver(t *testing.T) {
	const move = "0123456789abcdef0123456789abcdef"
	changes := []*agentapi.PlannedChange{
		{Verb: "none", Resource: &agentapi.DeployResource{Kind: "volume", Name: "web_data"}},
		{Verb: "none", Resource: &agentapi.DeployResource{Kind: "file", Name: "conf/app.conf"}},
	}
	for name, tc := range map[string]struct {
		moved string
		extra []*agentapi.Volume
		want  []string
		asks  bool
	}{
		"moved":           {moved: move},
		"never moved":     {want: []string{"web_data"}, asks: true},
		"another move":    {moved: "ffffffffffffffffffffffffffffffff", want: []string{"web_data"}, asks: true},
		"one more volume": {moved: move, extra: []*agentapi.Volume{{Name: "web_old", Stack: "web"}}, want: []string{"web_old"}, asks: true},
	} {
		for _, host := range []string{"h1", LocalHost} {
			t.Run(name+"/"+host, func(t *testing.T) {
				f := newFake()
				f.resources = hostVolumes(append(tc.extra, &agentapi.Volume{Name: "web_data", Stack: "web", MoveId: move})...)
				f.plan.GetPlan().Changes = append(f.plan.GetPlan().Changes, changes...)
				s, in := setup(t, f)
				in.Host = host
				s.Moved = func(stack, on string) string {
					if stack != in.Stack || on != host {
						t.Errorf("asked about %s on %s", stack, on)
					}
					return tc.moved
				}
				if rec := mustPlan(t, s, in); rec.TakeOver != tc.asks || !slices.Equal(rec.TakeOverVolumes, tc.want) {
					t.Fatalf("take over %v, volumes %v, resources %v", rec.TakeOver, rec.TakeOverVolumes, rec.TakeOverResources)
				}
			})
		}
	}
}
