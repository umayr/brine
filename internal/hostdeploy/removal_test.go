package hostdeploy

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

func removalHost(actions ...string) *fakeHost {
	f := newFake()
	f.deploy = &agentapi.DeployInfo{Api: DeployAPI, Actions: actions}
	f.plan = &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: &agentapi.DeployPlan{
		Digest: "d2",
		Changes: []*agentapi.PlannedChange{
			{Verb: "remove", Resource: &agentapi.DeployResource{Kind: "container", Name: "web"}},
			{Verb: "remove", Resource: &agentapi.DeployResource{Kind: "network", Name: "web"}},
		},
	}}}
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(OutcomeSucceeded)}}}}}
	return f
}

func TestOnlyWhatTheHostListsIsOffered(t *testing.T) {
	f := removalHost("up", "stop")
	s, in := setup(t, f)
	got, err := s.Actions(context.Background(), "h1")
	if err != nil || len(got) != 3 || got[0] != ActionUp || got[1] != ActionUpdate || got[2] != ActionStop {
		t.Fatalf("actions: %v %v", got, err)
	}
	in.Action = ActionDown
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrActionUnavailable) {
		t.Fatalf("down was planned although the host does not list it: %v", err)
	}
	if len(f.planReqs) != 0 {
		t.Fatal("the host was asked to plan an action it does not list")
	}
	// A Dill that lists nothing applies up only.
	old := removalHost()
	s, in = setup(t, old)
	if got, _ := s.Actions(context.Background(), "h1"); len(got) != 2 || got[0] != ActionUp || got[1] != ActionUpdate {
		t.Fatalf("an old host: %v", got)
	}
	in.Action = ActionStop
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrActionUnavailable) {
		t.Fatalf("stop on an old host: %v", err)
	}
}

func TestStopUsesTheProjectWhenItCanBeRead(t *testing.T) {
	f := removalHost("up", "stop", "down")
	s, in := setup(t, f)
	in.Action = ActionStop
	rec, err := s.Plan(context.Background(), in)
	if err != nil || rec.ActionName() != ActionStop || rec.Fallback != "" || rec.TakeOver {
		t.Fatalf("plan: %+v %v", rec, err)
	}
	req := f.planReqs[0].GetRequest()
	if req.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_STOP || req.GetRecipe().GetSnapshotId() == "" {
		t.Fatalf("request: %v", req)
	}
	// Variables changing after the review still refuse, as for a deploy.
	if _, err := s.Request(rec, map[string]string{"BRINE_VAR_A": "2"}); !errors.Is(err, ErrVariables) {
		t.Fatalf("changed variables: %v", err)
	}
}

// Without a readable project, and when the host cannot evaluate it, stop and
// down find the stack by its labels. The review says so.
func TestRemovalFallsBackToLabelsAndSaysWhy(t *testing.T) {
	t.Run("source unreadable", func(t *testing.T) {
		f := removalHost("up", "stop", "down")
		s, in := setup(t, f)
		in.Action = ActionDown
		in.Source.Archive = func() (io.ReadCloser, error) { return nil, errors.New("no files") }
		rec, err := s.Plan(context.Background(), in)
		if err != nil || rec.Fallback != FallbackSource || rec.Source != "" || rec.SnapshotID != "" {
			t.Fatalf("plan: %+v %v", rec, err)
		}
		if req := f.planReqs[0].GetRequest(); req.GetRecipe() != nil || req.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_DOWN {
			t.Fatalf("request: %v", req)
		}
		// No project, so no variables to have changed.
		if _, err := s.Request(rec, map[string]string{"anything": "x"}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("host cannot evaluate it", func(t *testing.T) {
		f := removalHost("up", "stop", "down")
		inner := f.plan
		f.planFor = func(r *agentapi.PlanRequest) *agentapi.PlanResponse {
			if r.GetRequest().GetRecipe() != nil {
				return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "evaluation_failed"}}}
			}
			return inner
		}
		s, in := setup(t, f)
		in.Action = ActionStop
		rec, err := s.Plan(context.Background(), in)
		if err != nil || rec.Fallback != FallbackEvaluate || len(f.planReqs) != 2 {
			t.Fatalf("plan: %+v %v reqs=%d", rec, err, len(f.planReqs))
		}
	})
	// Dill v0.29.0 reports two kinds of invalid recipe by codes of their own,
	// and they are treated as invalid_config was. A code nobody here knows is a
	// refusal, never an unknown outcome.
	for reason, falls := range map[string]bool{"secret_unavailable": true, "data_left_behind": true, "invalid_config": true, "a_code_from_the_future": false} {
		t.Run("refusal "+reason, func(t *testing.T) {
			f := removalHost("up", "stop", "down")
			inner := f.plan
			f.planFor = func(r *agentapi.PlanRequest) *agentapi.PlanResponse {
				if r.GetRequest().GetRecipe() != nil {
					return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: reason, Detail: "kept as sent"}}}
				}
				return inner
			}
			s, in := setup(t, f)
			in.Action = ActionStop
			rec, err := s.Plan(context.Background(), in)
			var refused *Refused
			switch {
			case falls && (err != nil || rec.Fallback != FallbackEvaluate || len(f.planReqs) != 2):
				t.Fatalf("plan: %+v %v reqs=%d", rec, err, len(f.planReqs))
			case !falls && (!errors.As(err, &refused) || refused.Refusal.GetReason() != reason || refused.Refusal.GetDetail() != "kept as sent"):
				t.Fatalf("a refusal was not kept: %v", err)
			}
		})
	}
	t.Run("any other refusal is the host's answer", func(t *testing.T) {
		f := removalHost("up", "stop", "down")
		f.planFor = func(*agentapi.PlanRequest) *agentapi.PlanResponse {
			return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "stack_busy"}}}
		}
		s, in := setup(t, f)
		in.Action = ActionStop
		var refused *Refused
		if _, err := s.Plan(context.Background(), in); !errors.As(err, &refused) || len(f.planReqs) != 1 {
			t.Fatalf("%v reqs=%d", err, len(f.planReqs))
		}
	})
}

// A stop or down needs no take-over and no secret files, is saved before it is
// sent and is never sent twice.
func TestDownIsSavedBeforeItIsSentAndNotSentTwice(t *testing.T) {
	f := removalHost("up", "stop", "down")
	s, in := setup(t, f)
	in.Action = ActionDown
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	f.onApply = func() {
		cur, err := s.Store.Load("web", rec.RequestID)
		if err != nil || cur.State != StateSending {
			t.Errorf("not saved as sending before the call: %+v %v", cur, err)
		}
	}
	run, err := s.Apply(context.Background(), ApplyInput{Stack: "web", RequestID: rec.RequestID, Host: "h1", Actor: "owner", Variables: in.Variables})
	if err != nil {
		t.Fatal(err)
	}
	for from := 0; ; {
		p := run.Wait(context.Background(), from)
		if p.Done {
			break
		}
		from = p.Next
	}
	if _, err := s.Apply(context.Background(), ApplyInput{Stack: "web", RequestID: rec.RequestID, Host: "h1", Actor: "owner", Variables: in.Variables}); err == nil || f.applies != 1 {
		t.Fatalf("sent again: %v applies=%d", err, f.applies)
	}
	got, _ := s.Store.Load("web", rec.RequestID)
	if got.Outcome != OutcomeSucceeded || got.ActionName() != ActionDown {
		t.Fatalf("record: %+v", got)
	}
}

// Taking a stack down does not make Brine its owner: a later deploy of a stack
// Brine never deployed still needs the confirmation.
func TestStopAndDownDoNotCountAsDeployingTheStack(t *testing.T) {
	f := removalHost("up", "stop", "down")
	s, in := setup(t, f)
	in.Action = ActionDown
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Apply(context.Background(), ApplyInput{Stack: "web", RequestID: rec.RequestID, Host: "h1", Variables: in.Variables})
	if err != nil {
		t.Fatal(err)
	}
	for from := 0; ; {
		p := run.Wait(context.Background(), from)
		if p.Done {
			break
		}
		from = p.Next
	}
	if deployed, err := s.Store.Deployed("web", "h1", time.Time{}); err != nil || deployed {
		t.Fatalf("deployed=%v err=%v", deployed, err)
	}
}

// A stop or down of a stack Brine never deployed is marked so the review can
// say it. It asks for no take-over, and once Brine has deployed the stack the
// mark is gone.
func TestRemovalOfAStackBrineDidNotDeployIsMarkedNotBlocked(t *testing.T) {
	f := removalHost("up", "stop", "down")
	s, in := setup(t, f)
	in.Action = ActionDown
	rec, err := s.Plan(context.Background(), in)
	if err != nil || !rec.NotDeployedByBrine || rec.TakeOver {
		t.Fatalf("plan: %+v %v", rec, err)
	}
	// Apply needs no confirmation.
	run, err := s.Apply(context.Background(), ApplyInput{Stack: "web", RequestID: rec.RequestID, Host: "h1", Variables: in.Variables})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	for from := 0; ; {
		p := run.Wait(context.Background(), from)
		if p.Done {
			break
		}
		from = p.Next
	}
}

// The label fallback means exactly one thing: Brine could not read the files or
// the host could not evaluate them. The host refusing or dropping the upload is
// its own answer and is returned.
func TestHostRefusingTheUploadIsNotAnUnreadableProject(t *testing.T) {
	f := removalHost("up", "stop", "down")
	f.uploadErr = errors.New("snapshot store is full")
	s, in := setup(t, f)
	in.Action = ActionDown
	if rec, err := s.Plan(context.Background(), in); err == nil || !strings.Contains(err.Error(), "snapshot store is full") {
		t.Fatalf("plan: %+v %v", rec, err)
	}
	if len(f.planReqs) != 0 {
		t.Fatal("went on by labels after the host refused the upload")
	}
}

// A trigger has nobody to read "without the project", so it sends nothing.
func TestAutomatedRemovalByLabelsIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		prepare  func(*fakeHost, *PlanInput)
		fallback Fallback
	}{
		{"unreadable", func(_ *fakeHost, in *PlanInput) {
			in.Source.Archive = func() (io.ReadCloser, error) { return nil, errors.New("gone") }
		}, FallbackSource},
		{"does not evaluate", func(f *fakeHost, _ *PlanInput) {
			inner := f.plan
			f.planFor = func(r *agentapi.PlanRequest) *agentapi.PlanResponse {
				if r.GetRequest().GetRecipe() != nil {
					return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "evaluation_failed"}}}
				}
				return inner
			}
		}, FallbackEvaluate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := removalHost("up", "stop", "down")
			s, in := setup(t, f)
			in.Action = ActionStop
			tc.prepare(f, &in)
			// A person's review is open.
			mine := in
			mine.Action = ActionDown
			review, err := s.Plan(context.Background(), mine)
			if tc.fallback != FallbackSource && err != nil {
				t.Fatal(err)
			}
			_, err = s.Automate(context.Background(), in, nil)
			var fb *FallbackError
			if !errors.As(err, &fb) || fb.Fallback != tc.fallback || f.applies != 0 {
				t.Fatalf("err=%v applies=%d", err, f.applies)
			}
			if review != nil {
				if _, lerr := s.Store.Load("web", review.RequestID); lerr != nil {
					t.Fatalf("the person's review was replaced: %v", lerr)
				}
			}
		})
	}
}

func TestRequestRefusesARecordWhoseActionDiffersFromItsRequest(t *testing.T) {
	f := removalHost("up", "stop", "down")
	s, in := setup(t, f)
	in.Action = ActionStop
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	rec.Action = ActionDown
	if _, err := s.Request(rec, in.Variables); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("%v", err)
	}
}

// An unattended down of a stack Brine never deployed is refused, leaving a
// person's open review alone; an unattended stop of it is allowed, as it removes
// nothing.
func TestUnattendedDownOfAStackBrineDidNotDeployIsRefused(t *testing.T) {
	f := removalHost("up", "stop", "down")
	s, in := setup(t, f)
	mine := in
	mine.Action = ActionStop
	review, err := s.Plan(context.Background(), mine)
	if err != nil {
		t.Fatal(err)
	}
	in.Action = ActionDown
	if _, err := s.Automate(context.Background(), in, nil); !errors.Is(err, ErrNotDeployedByBrine) || f.applies != 0 {
		t.Fatalf("down: %v applies=%d", err, f.applies)
	}
	if _, err := s.Store.Load("web", review.RequestID); err != nil {
		t.Fatalf("the person's review was replaced: %v", err)
	}
	in.Action = ActionStop
	if out, err := s.Automate(context.Background(), in, nil); err != nil || f.applies != 1 || out.Record == nil || !out.Record.NotDeployedByBrine {
		t.Fatalf("stop: %v applies=%d", err, f.applies)
	}
}
