package hostdeploy

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

func planOf(removals ...*agentapi.PlannedRemoval) *agentapi.PlanResponse {
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: &agentapi.DeployPlan{Digest: "d1", Removals: removals}}}
}

// What is asked for depends on the agent and on what the request is; an
// explicit wish that cannot be met is refused, never dropped.
func TestRemovalIsAskedOnlyWhereItCanBe(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(*PlanInput)
		old     bool // the agent does not report removal
		asked   bool
		refused error
	}{
		"off when nobody asks":              {change: func(*PlanInput) {}},
		"deploy":                            {change: func(in *PlanInput) { in.RemoveSnapshots = Must }, asked: true},
		"update":                            {change: func(in *PlanInput) { in.RemoveSnapshots, in.Action = Must, ActionUpdate }, asked: true},
		"with rollback":                     {change: func(in *PlanInput) { in.RemoveSnapshots, in.Rollback = Must, Must }, asked: true},
		"the default":                       {change: func(in *PlanInput) { in.RemoveSnapshots = IfSupported }, asked: true},
		"the default on an older agent":     {change: func(in *PlanInput) { in.RemoveSnapshots = IfSupported }, old: true},
		"asked of an older agent":           {change: func(in *PlanInput) { in.RemoveSnapshots = Must }, old: true, refused: ErrRemovalUnsupported},
		"the default of a stop":             {change: func(in *PlanInput) { in.RemoveSnapshots, in.Action = IfSupported, ActionStop }},
		"a stop":                            {change: func(in *PlanInput) { in.RemoveSnapshots, in.Action = Must, ActionStop }, refused: ErrRemovalRequest},
		"a start":                           {change: func(in *PlanInput) { in.RemoveSnapshots, in.Action = Must, ActionStart }, refused: ErrRemovalRequest},
		"a teardown":                        {change: func(in *PlanInput) { in.RemoveSnapshots, in.Action = Must, ActionTeardown }, refused: ErrRemovalRequest},
		"with a restore":                    {change: func(in *PlanInput) { in.RemoveSnapshots, in.Restore = Must, map[string]string{"db": "a1"} }, refused: ErrRemovalRequest},
		"with accepted data":                {change: func(in *PlanInput) { in.RemoveSnapshots, in.AcceptData = Must, []string{"db"} }, refused: ErrRemovalRequest},
		"with going back to an earlier one": {change: func(in *PlanInput) { in.RemoveSnapshots, in.GoBack = Must, "0123456789abcdef0123456789abcdef" }, refused: ErrRemovalRequest},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.deploy.Actions = []string{"up", "stop", "start", "teardown", "recover"}
			f.deploy.Snapshots, f.deploy.Restore, f.deploy.SnapshotRemoval = true, true, !tc.old
			s, in := setup(t, f)
			tc.change(&in)
			rec, err := s.Plan(t.Context(), in)
			if tc.refused != nil {
				if !errors.Is(err, tc.refused) || len(f.planReqs) != 0 {
					t.Fatalf("%v after %d plans", err, len(f.planReqs))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if rec.RemovesSnapshots() != tc.asked || f.planReqs[len(f.planReqs)-1].GetRequest().GetRemoveSnapshots() != tc.asked {
				t.Fatalf("asked: %s", rec.Request)
			}
			if rec.RemovalSupported != (!tc.old && IsDeploy(in.Action)) {
				t.Fatalf("supported: %v", rec.RemovalSupported)
			}
		})
	}
}

// What was reviewed is what is sent, with the digest that binds it, and an
// agent replaced by an older one since is sent nothing.
func TestReviewedRemovalIsWhatIsSent(t *testing.T) {
	for _, asked := range []bool{true, false} {
		f := newFake()
		f.deploy.SnapshotRemoval = true
		f.plan = planOf(&agentapi.PlannedRemoval{Service: "db", Snapshots: []*agentapi.RemovableSnapshot{{Id: "a1"}}})
		s, in := setup(t, f)
		in.RemoveSnapshots = MustIf(asked)
		rec, err := s.Plan(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		if asked {
			f.deploy.SnapshotRemoval = false
			if _, err := s.Apply(t.Context(), applyIn(rec, in)); !errors.Is(err, ErrRemovalUnsupported) || f.applies != 0 {
				t.Fatal(err, f.applies)
			}
			f.deploy.SnapshotRemoval = true
		}
		// What the caller says now changes nothing.
		in.RemoveSnapshots = MustIf(!asked)
		f.apply = succeeded()
		run, err := s.Apply(t.Context(), applyIn(rec, in))
		if err != nil {
			t.Fatal(err)
		}
		wait(t, run)
		if f.lastReq.GetDigest() != "d1" || f.lastReq.GetRequest().GetRemoveSnapshots() != asked {
			t.Fatal(f.lastReq)
		}
	}
}

// Without the recipe's own remove command the host lists nothing, and Brine
// names no snapshot itself: the request carries only the wish.
func TestAutomaticRemovalNamesNoSnapshot(t *testing.T) {
	f := newFake()
	f.deploy.SnapshotRemoval = true
	f.plan, f.apply = planOf(), succeeded()
	s, in := setup(t, f)
	in.RemoveSnapshots = IfSupported
	out, err := s.Automate(context.Background(), in, nil)
	if err != nil || !out.Sent {
		t.Fatal(out, err)
	}
	want := &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "web", RemoveSnapshots: true}
	got := proto.Clone(f.lastReq.GetRequest()).(*agentapi.DeployRequest)
	got.Recipe = nil
	if !proto.Equal(got, want) || len(SnapshotResults(out.Record)) != 0 {
		t.Fatal(got)
	}
}

func removalRecord(t *testing.T, id string, minute int, outcome Outcome, plan []*agentapi.PlannedRemoval, states map[string]string) *Record {
	t.Helper()
	encode := func(m proto.Message) []byte {
		data, err := protojson.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	res := &agentapi.DeployResult{Outcome: string(outcome)}
	for snapshot, state := range states {
		res.Resources = append(res.Resources, &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: snapshot, Service: "db"}, Verb: "remove", State: state})
	}
	return &Record{RequestID: id, Host: "h", CreatedAt: time.Date(2026, 12, 1, 10, minute, 0, 0, time.UTC), State: StateRecorded, Outcome: outcome,
		Request: encode(&agentapi.DeployRequest{RemoveSnapshots: true}), Plan: encode(&agentapi.DeployPlan{Removals: plan}), Result: encode(res)}
}

func TestRemovalWords(t *testing.T) {
	for state, want := range map[string]string{"running": "removing", "done": "removed", "failed": "remove_failed", "unknown": "remove_unknown", "kept": "kept", "not_attempted": "not attempted"} {
		got := SnapshotResults(removalRecord(t, "r", 0, OutcomeSucceeded, nil, map[string]string{"a1": state}))
		if len(got) != 1 || got[0].State != want || got[0].Operation != "remove" || got[0].ID != "a1" || got[0].Service != "db" {
			t.Errorf("%s: %+v", state, got)
		}
	}
	for _, state := range []string{"removing", "removed", "remove_failed", "remove_unknown"} {
		if Restorable(&agentapi.DataSnapshot{State: state}) {
			t.Errorf("%s can be restored", state)
		}
	}
}

func TestStuckRemovals(t *testing.T) {
	failed := removalRecord(t, "r1", 0, OutcomeSucceeded, []*agentapi.PlannedRemoval{{Service: "db", Snapshots: []*agentapi.RemovableSnapshot{{Id: "a1"}, {Id: "a2"}, {Id: "a3"}}}},
		map[string]string{"a1": "failed", "a2": "unknown", "a3": "done"})
	plain := removalRecord(t, "r2", 1, OutcomeSucceeded, nil, nil)
	plain.Request = []byte(`{}`)
	other := removalRecord(t, "r2", 1, OutcomeSucceeded, nil, nil)
	other.Host = "elsewhere"
	for name, tc := range map[string]struct {
		later *Record
		want  []string
	}{
		"nothing later":                         {nil, []string{"a1", "a2"}},
		"a deploy that removes nothing":         {plain, []string{"a1", "a2"}},
		"another host's":                        {other, []string{"a1", "a2"}},
		"one removed":                           {removalRecord(t, "r2", 1, OutcomeSucceeded, []*agentapi.PlannedRemoval{{Service: "db", Waiting: 1}}, map[string]string{"a1": "done"}), []string{"a2"}},
		"tried again":                           {removalRecord(t, "r2", 1, OutcomeSucceeded, []*agentapi.PlannedRemoval{{Service: "db", Snapshots: []*agentapi.RemovableSnapshot{{Id: "a1"}, {Id: "a2"}}}}, map[string]string{"a1": "kept", "a2": "not_attempted"}), []string{"a1", "a2"}},
		"why the others are left alone":         {removalRecord(t, "r2", 1, OutcomeSucceeded, []*agentapi.PlannedRemoval{{Service: "db", Why: "an earlier removal is still running"}}, nil), []string{"a1", "a2"}},
		"a failed deploy":                       {removalRecord(t, "r2", 1, OutcomeFailed, nil, nil), []string{"a1", "a2"}},
		"no remove command any more":            {removalRecord(t, "r2", 1, OutcomeSucceeded, nil, nil), nil},
		"nothing left to remove of the service": {removalRecord(t, "r2", 1, OutcomeSucceeded, []*agentapi.PlannedRemoval{{Service: "db"}}, nil), []string{"a2"}},
	} {
		t.Run(name, func(t *testing.T) {
			records := []*Record{failed}
			if tc.later != nil {
				records = []*Record{tc.later, failed} // in any order
			}
			var got []string
			for _, x := range StuckRemovals(records, "h") {
				got = append(got, x.ID)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("%v, want %v", got, tc.want)
			}
		})
	}
}

// A deploy that deletes nothing still settles an unknown removal on the host, as
// one that saves does. What the host lists after it is what Brine says from then
// on, whatever the deploy came to; without that answer it stays unknown.
func TestTheHostSaysWhatAnUnknownRemovalCameTo(t *testing.T) {
	for name, tc := range map[string]struct {
		listed  string
		outcome Outcome
		want    string
	}{
		"removed":                {"removed", OutcomeSucceeded, ""},
		"failed":                 {"remove_failed", OutcomeSucceeded, "remove_failed"},
		"settled, then declined": {"remove_failed", OutcomeDeclined, "remove_failed"},
		"still unknown":          {"remove_unknown", OutcomeSucceeded, "remove_unknown"},
		"still running":          {"removing", OutcomeSucceeded, "remove_unknown"},
		"another one is listed":  {"", OutcomeSucceeded, "remove_unknown"},
		"the host cannot say":    {"unreadable", OutcomeSucceeded, "remove_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			s, in := setup(t, f)
			earlier := removalRecord(t, "0123456789abcdef0123456789abcdef", 0, OutcomeSucceeded, nil, map[string]string{"a1": "unknown"})
			earlier.Stack, earlier.Host = in.Stack, in.Host
			testutil.OK(t, s.Store.Save(earlier))
			switch tc.listed {
			case "":
				f.saved = []*agentapi.DataSnapshot{{Id: "b2", Service: "db", State: "removed"}}
			case "unreadable":
			default:
				f.saved = []*agentapi.DataSnapshot{{Id: "a1", Service: "db", State: tc.listed}}
			}
			f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(tc.outcome, "").GetResult()}}}}
			run, err := s.Apply(t.Context(), applyIn(mustPlan(t, s, in), in))
			if err != nil {
				t.Fatal(err)
			}
			wait(t, run)
			records, err := s.Store.List(in.Stack)
			if err != nil || len(records) != 2 {
				t.Fatal(records, err)
			}
			got := ""
			for _, x := range StuckRemovals(records, in.Host) {
				got += x.State
			}
			if got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
		})
	}
}
