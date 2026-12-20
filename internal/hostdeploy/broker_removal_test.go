package hostdeploy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// labelledHost is a host that offers every action and has a container of the
// stack with Dill's secret-enabled label.
func labelledHost() *fakeHost {
	f := newFake()
	f.deploy.Actions = []string{"up", "start", "stop", "restart", "down", "teardown"}
	f.containers = []*agentapi.Container{
		{Name: "/web-app", Stack: "web", Labels: map[string]string{"dill.secret-enabled": "1", "dill.stack": "web"}},
	}
	return f
}

// gateRefusal is a legacy gate's refusal, which a reviewed removal may override
// when acknowledgeable is set, as the gate marks its label and record causes.
type gateRefusal struct {
	cause           string
	acknowledgeable bool
}

func (e gateRefusal) Error() string                   { return "strict secret functionality is disabled: " + e.cause }
func (e gateRefusal) LegacyCause() string             { return e.cause }
func (e gateRefusal) AcknowledgesBrokerRemoval() bool { return e.acknowledgeable }

func gatedLocal(t *testing.T, f *fakeHost) (*Service, PlanInput) {
	s, in := setup(t, f)
	in.Host = LocalHost
	s.LocalGate = func(context.Context, string) error {
		return gateRefusal{cause: "its container web-app carries dill.secret-enabled", acknowledgeable: true}
	}
	return s, in
}

func TestBrokerRemovalGoesAheadOnlyForAReviewedRemoval(t *testing.T) {
	for _, action := range []string{ActionStop, ActionDown, ActionTeardown} {
		t.Run(action, func(t *testing.T) {
			f := labelledHost()
			s, in := gatedLocal(t, f)
			in.Action, in.AllowBrokerRemoval = action, true
			rec, err := s.Plan(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if !rec.BrokerRemoval() || !strings.Contains(string(rec.Request), "allowBrokerRemoval") {
				t.Fatalf("the review does not carry the acknowledgement: %s", rec.Request)
			}
			if _, err := s.Apply(context.Background(), applyIn(rec, in)); !errors.Is(err, ErrConfirmStack) || f.applies != 0 {
				t.Fatalf("without the stack's name: %v, applies %d", err, f.applies)
			}
			bad := applyIn(rec, in)
			bad.Confirm = "Web"
			if _, err := s.Apply(context.Background(), bad); !errors.Is(err, ErrConfirmStack) || f.applies != 0 {
				t.Fatalf("with another name: %v", err)
			}
			f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeSucceeded, "").GetResult()}}}}
			ok := applyIn(rec, in)
			ok.Confirm = "web"
			run, err := s.Apply(context.Background(), ok)
			if err != nil {
				t.Fatal(err)
			}
			wait(t, run)
			if !f.lastReq.GetRequest().GetAllowBrokerRemoval() || f.lastReq.GetDigest() != "d1" {
				t.Fatalf("the host was not sent the reviewed request: %v", f.lastReq)
			}
		})
	}
}

func TestBrokerRemovalNeverLoosensAnythingElse(t *testing.T) {
	// The legacy gate still refuses what is not a flagged removal.
	for _, action := range []string{ActionUp, ActionStart, ActionRestart, ActionTeardown} {
		f := labelledHost()
		s, in := gatedLocal(t, f)
		in.Action = action
		if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrLegacySecret) {
			t.Errorf("%s without the acknowledgement: %v", action, err)
		}
	}
	// The acknowledgement is refused on every action but a whole-stack removal.
	for _, action := range []string{ActionUp, ActionStart, ActionRestart} {
		s, in := gatedLocal(t, labelledHost())
		in.Action, in.AllowBrokerRemoval = action, true
		if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrBrokerRemoval) {
			t.Errorf("%s with it: %v", action, err)
		}
	}
	s, in := gatedLocal(t, labelledHost())
	in.Action, in.AllowBrokerRemoval, in.Services = ActionStop, true, []string{"app"}
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrBrokerRemoval) {
		t.Errorf("a stop of some services: %v", err)
	}
	in.Services, in.Transient = nil, true
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrBrokerRemoval) {
		t.Errorf("a transient plan: %v", err)
	}
}

func TestBrokerRemovalNeedsLabelledContainers(t *testing.T) {
	f := labelledHost()
	f.containers = []*agentapi.Container{{Name: "/web-app", Stack: "web", Labels: map[string]string{"dill.stack": "web"}}}
	s, in := gatedLocal(t, f)
	in.Action, in.AllowBrokerRemoval = ActionDown, true
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrNotLabelled) {
		t.Fatalf("no labels: %v", err)
	}
	if all, _ := s.Store.List("web"); len(all) != 0 {
		t.Fatal("a refused plan left a record")
	}
}

func TestATriggerCannotAcknowledgeTheBrokerLabels(t *testing.T) {
	for _, action := range []string{ActionStop, ActionDown, ActionTeardown} {
		f := labelledHost()
		s, in := gatedLocal(t, f)
		in.Action, in.AllowBrokerRemoval, in.Confirm = action, true, "web"
		if _, err := s.Automate(context.Background(), in, nil); !errors.Is(err, ErrBrokerRemoval) {
			t.Fatalf("%s: %v", action, err)
		}
		if all, _ := s.Store.List("web"); len(all) != 0 || f.applies != 0 {
			t.Fatalf("%s: something was saved or sent", action)
		}
	}
}

func TestAReviewedRequestIsTheOnlySourceOfTheAcknowledgement(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	rec, err := s.Plan(context.Background(), in) // an up
	if err != nil {
		t.Fatal(err)
	}
	var req agentapi.DeployRequest
	if err := protojson.Unmarshal(rec.Request, &req); err != nil {
		t.Fatal(err)
	}
	req.AllowBrokerRemoval = true
	rec.Request, _ = protojson.Marshal(&req)
	if err := s.Store.Save(rec); err != nil {
		t.Fatal(err)
	}
	ok := applyIn(rec, in)
	ok.Confirm = "web"
	if _, err := s.Apply(context.Background(), ok); !errors.Is(err, ErrUnreadable) || f.applies != 0 {
		t.Fatalf("an up carrying the acknowledgement: %v, applies %d", err, f.applies)
	}
}

func TestAStopWithoutTheAcknowledgementSendsNone(t *testing.T) {
	f := labelledHost()
	s, in := setup(t, f)
	in.Action = ActionStop
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if rec.BrokerRemoval() || strings.Contains(string(rec.Request), "allowBrokerRemoval") {
		t.Fatalf("%s", rec.Request)
	}
}

// A stack the retired broker still protects is migrated or removed from its
// Variables tab: the acknowledgement does not open another way.
func TestBrokerRemovalKeepsTheProtectedStateClassification(t *testing.T) {
	f := labelledHost()
	s, in := setup(t, f)
	stacks, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Secrets = secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), stacks))
	s.Secrets.Protected = func(string) (bool, error) { return true, nil }
	for _, action := range []string{ActionStop, ActionDown, ActionTeardown} {
		in.Action, in.AllowBrokerRemoval = action, true
		if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrBroker) {
			t.Errorf("%s: %v", action, err)
		}
	}
	s.Secrets.Protected = func(string) (bool, error) { return false, errors.New("unreadable") }
	in.Action = ActionDown
	if _, err := s.Plan(context.Background(), in); err == nil || errors.Is(err, ErrBroker) {
		t.Errorf("unreadable state must not enable it: %v", err)
	}
}

// The gate always runs. A reviewed removal is let past the label and the record
// only; a refusal about state Brine cannot read or match is still a refusal, so
// missing or unreadable state never enables a legacy mutation.
func TestBrokerRemovalOverridesOnlyTheLabelAndRecordCauses(t *testing.T) {
	for _, cause := range []string{
		"Brine's retired strict-secret state cannot be read for it",
		"its containers cannot be listed or inspected",
		"Brine cannot tell which one stack its recipe belongs to",
		"its container web-old is not labelled as one of its Dill services, so its secret history is unknown",
	} {
		for _, action := range []string{ActionStop, ActionDown, ActionTeardown} {
			f := labelledHost()
			s, in := gatedLocal(t, f)
			s.LocalGate = func(context.Context, string) error { return gateRefusal{cause: cause} }
			in.Action, in.AllowBrokerRemoval = action, true
			if _, err := s.Plan(context.Background(), in); action == ActionTeardown && !errors.Is(err, ErrLegacySecret) {
				t.Errorf("teardown, %q: %v", cause, err)
			}
		}
	}
	// A gate that gave no typed refusal at all is a refusal too.
	s, in := gatedLocal(t, labelledHost())
	s.LocalGate = func(context.Context, string) error { return errors.New("unreadable") }
	in.Action, in.AllowBrokerRemoval = ActionTeardown, true
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrLegacySecret) {
		t.Errorf("an untyped refusal: %v", err)
	}
	// And at Apply: a gate that changed since the review refuses.
	f := labelledHost()
	s, in = gatedLocal(t, f)
	in.Action, in.AllowBrokerRemoval = ActionTeardown, true
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	s.LocalGate = func(context.Context, string) error {
		return gateRefusal{cause: "Brine's retired strict-secret state cannot be read for it"}
	}
	ok := applyIn(rec, in)
	ok.Confirm = "web"
	if _, err := s.Apply(context.Background(), ok); !errors.Is(err, ErrLegacySecret) || f.applies != 0 {
		t.Fatalf("apply: %v, applies %d", err, f.applies)
	}
}

type failingList struct{ *fakeHost }

func (failingList) ListContainers(context.Context, *agentapi.ListContainersRequest, ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	return nil, errors.New("the host went away")
}

func TestBrokerRemovalSaysWhenTheHostCannotListContainers(t *testing.T) {
	f := labelledHost()
	s, in := setup(t, f)
	s.Dir = dir{failingList{f}}
	in.Action, in.AllowBrokerRemoval = ActionDown, true
	_, err := s.Plan(context.Background(), in)
	if err == nil || errors.Is(err, ErrNotLabelled) || !strings.Contains(err.Error(), "could not be asked") {
		t.Fatalf("err = %v", err)
	}
}

// protectedLocal is a local stack the retired broker protects, with a labelled
// container and a gate that marks the label as one a removal may override.
func protectedLocal(t *testing.T, f *fakeHost) (*Service, PlanInput) {
	s, in := gatedLocal(t, f)
	stacks, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Secrets = secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), stacks))
	s.Secrets.Protected = func(string) (bool, error) { return true, nil }
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: OutcomeSucceeded}}}}}
	in.Action, in.Confirm = ActionDown, "web"
	return s, in
}

// The broker page's down, confirmed with the stack's name, goes to the agent
// with the labels acknowledged, on the protected stack that refuses the
// acknowledgement everywhere else.
func TestRemoveForBrokerTakesDownAProtectedStack(t *testing.T) {
	f := labelledHost()
	s, in := protectedLocal(t, f)
	out, err := s.RemoveForBroker(context.Background(), in)
	if err != nil || !out.Sent || f.applies != 1 {
		t.Fatalf("remove: %v sent=%v applies=%d", err, out.Sent, f.applies)
	}
	if !f.lastReq.GetRequest().GetAllowBrokerRemoval() || out.Record.ActionName() != ActionDown {
		t.Fatalf("sent %v", f.lastReq.GetRequest())
	}
	// The same acknowledgement from the page or a trigger is still refused.
	page := in
	page.AllowBrokerRemoval = true
	if _, err := s.Plan(context.Background(), page); !errors.Is(err, ErrBroker) {
		t.Fatalf("page: %v", err)
	}
	if _, err := s.Automate(context.Background(), page, nil); !errors.Is(err, ErrBrokerRemoval) {
		t.Fatalf("automate: %v", err)
	}
}

// A stack with no labelled container left is taken down without the
// acknowledgement, which Dill does not need for it.
func TestRemoveForBrokerWithoutLabelsSendsAPlainDown(t *testing.T) {
	f := labelledHost()
	f.containers = []*agentapi.Container{{Name: "/web-app", Stack: "web", Labels: map[string]string{"dill.stack": "web"}}}
	s, in := protectedLocal(t, f)
	if out, err := s.RemoveForBroker(context.Background(), in); err != nil || !out.Sent || f.lastReq.GetRequest().GetAllowBrokerRemoval() {
		t.Fatalf("remove: %v sent=%v req=%v", err, out.Sent, f.lastReq.GetRequest())
	}
}

func TestRemoveForBrokerRefusesAnythingElse(t *testing.T) {
	cases := map[string]struct {
		change func(*Service, *PlanInput)
		want   error
	}{
		"no typed name":    {func(_ *Service, in *PlanInput) { in.Confirm = "" }, ErrConfirmStack},
		"another name":     {func(_ *Service, in *PlanInput) { in.Confirm = "other" }, ErrConfirmStack},
		"a stop":           {func(_ *Service, in *PlanInput) { in.Action = ActionStop }, ErrBrokerRemoval},
		"a teardown":       {func(_ *Service, in *PlanInput) { in.Action = ActionTeardown }, ErrBrokerRemoval},
		"some services":    {func(_ *Service, in *PlanInput) { in.Services = []string{"app"} }, ErrBrokerRemoval},
		"a transient plan": {func(_ *Service, in *PlanInput) { in.Transient = true }, ErrBrokerRemoval},
		"a quarantine": {func(s *Service, _ *PlanInput) {
			s.Quarantine = func(string) error { return errors.New("an intent names it") }
		}, ErrQuarantined},
		"unreadable protected state": {func(s *Service, _ *PlanInput) {
			s.Secrets.Protected = func(string) (bool, error) { return false, errors.New("unreadable") }
		}, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := labelledHost()
			s, in := protectedLocal(t, f)
			c.change(s, &in)
			_, err := s.RemoveForBroker(context.Background(), in)
			if err == nil || (c.want != nil && !errors.Is(err, c.want)) || f.applies != 0 {
				t.Fatalf("%v, applies %d", err, f.applies)
			}
		})
	}
}

// A Service whose quarantine was never wired refuses every action on Brine's
// own host, and a check that says it is not configured refuses the same way.
func TestLocalActionsNeedTheQuarantine(t *testing.T) {
	for name, q := range map[string]func(string) error{
		"nil":            nil,
		"not configured": func(string) error { return ErrNoQuarantine },
	} {
		t.Run(name, func(t *testing.T) {
			f := labelledHost()
			s, in := setup(t, f)
			in.Host, s.Quarantine = LocalHost, q
			for _, action := range []string{ActionUp, ActionStop, ActionDown} {
				in.Action = action
				if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrNoQuarantine) {
					t.Errorf("%s: %v", action, err)
				}
			}
			if len(f.planReqs) != 0 {
				t.Fatal("the agent was asked to plan")
			}
		})
	}
}

// The probe finds a down RemoveForBroker would throw away before anything is
// saved, so a person's open review of the stack stays.
func TestRemoveForBrokerKeepsAnOpenReview(t *testing.T) {
	f := labelledHost()
	s, in := setup(t, f)
	stacks, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Secrets = secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), stacks))
	s.Secrets.Protected = func(string) (bool, error) { return true, nil }
	// On a host Brine never deployed the stack to, the down is not Brine's to
	// send unattended.
	in.Action = ActionStop
	open, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	in.Action, in.Confirm = ActionDown, "web"
	if _, err := s.RemoveForBroker(context.Background(), in); !errors.Is(err, ErrNotDeployedByBrine) || f.applies != 0 {
		t.Fatalf("remove: %v, applies %d", err, f.applies)
	}
	if rec, err := s.Store.Load("web", open.RequestID); err != nil || rec.State != StateReviewed {
		t.Fatalf("the open review was replaced: %v", err)
	}
}

// A review RemoveForBroker saved and never sent, as when Brine stops between
// its plan and its apply, cannot be applied from anywhere else on a protected
// stack: that would skip the broker page's cleanup. State that cannot be read
// refuses too.
func TestApplyRefusesABrokerReviewLeftBehind(t *testing.T) {
	f := labelledHost()
	s, in := protectedLocal(t, f)
	in.AllowBrokerRemoval, in.brokerMigration = true, true
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	page := applyIn(rec, in)
	page.Confirm = "web"
	if _, err := s.Apply(context.Background(), page); !errors.Is(err, ErrBroker) || f.applies != 0 {
		t.Fatalf("page apply: %v, applies %d", err, f.applies)
	}
	s.Secrets.Protected = func(string) (bool, error) { return false, errors.New("unreadable") }
	migration := page
	migration.brokerMigration = true
	if _, err := s.Apply(context.Background(), migration); err == nil || f.applies != 0 {
		t.Fatalf("unreadable state: %v, applies %d", err, f.applies)
	}
	s.Secrets.Protected = func(string) (bool, error) { return true, nil }
	run, err := s.Apply(context.Background(), migration)
	if err != nil {
		t.Fatalf("broker apply: %v", err)
	}
	for p := run.Wait(context.Background(), 0); !p.Done; p = run.Wait(context.Background(), p.Next) {
	}
	if f.applies != 1 {
		t.Fatalf("broker apply sent %d", f.applies)
	}
}

// The broker page's preview plans the down RemoveForBroker sends, labels
// acknowledged, and keeps nothing.
func TestPreviewBrokerRemovalAcknowledgesTheLabelsAndKeepsNothing(t *testing.T) {
	f := labelledHost()
	s, in := protectedLocal(t, f)
	in.Confirm = ""
	rec, err := s.PreviewBrokerRemoval(context.Background(), in)
	if err != nil || rec == nil || len(f.planReqs) != 1 || !f.planReqs[0].GetRequest().GetAllowBrokerRemoval() {
		t.Fatalf("preview: %v %v", err, f.planReqs)
	}
	if open, err := s.Store.Unresolved("web"); err != nil || open != nil || f.applies != 0 {
		t.Fatalf("the preview was kept or sent: %v %v applies %d", open, err, f.applies)
	}
	if _, err := s.Apply(context.Background(), ApplyInput{Stack: "web", RequestID: rec.RequestID, Host: in.Host, Confirm: "web"}); err == nil || f.applies != 0 {
		t.Fatal("a preview was applied")
	}
}

func TestPreviewBrokerRemovalWithoutLabelsPlansAPlainDown(t *testing.T) {
	f := labelledHost()
	f.containers = []*agentapi.Container{{Name: "/web-app", Stack: "web", Labels: map[string]string{"dill.stack": "web"}}}
	s, in := protectedLocal(t, f)
	last := func() *agentapi.DeployRequest { return f.planReqs[len(f.planReqs)-1].GetRequest() }
	if _, err := s.PreviewBrokerRemoval(context.Background(), in); err != nil || len(f.planReqs) == 0 || last().GetAllowBrokerRemoval() {
		t.Fatalf("preview: %v %v", err, f.planReqs)
	}
}

func TestPreviewBrokerRemovalRefusesAnythingElse(t *testing.T) {
	for name, change := range map[string]func(*PlanInput){
		"a stop":             func(in *PlanInput) { in.Action = ActionStop },
		"a teardown":         func(in *PlanInput) { in.Action = ActionTeardown },
		"some services":      func(in *PlanInput) { in.Services = []string{"app"} },
		"already transient":  func(in *PlanInput) { in.Transient = true },
		"an acknowledgement": func(in *PlanInput) { in.AllowBrokerRemoval = true },
		"no stack":           func(in *PlanInput) { in.Stack = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := labelledHost()
			s, in := protectedLocal(t, f)
			change(&in)
			if _, err := s.PreviewBrokerRemoval(context.Background(), in); !errors.Is(err, ErrBrokerRemoval) || len(f.planReqs) != 0 {
				t.Fatalf("%v, planned %v", err, f.planReqs)
			}
		})
	}
}

// The preview refuses what RemoveForBroker refuses, so the page never lists a
// removal the confirmation then turns down: here a paired host's stack that
// Brine did not deploy.
func TestPreviewBrokerRemovalRefusesAStackBrineDidNotDeploy(t *testing.T) {
	f := labelledHost()
	s, in := setup(t, f)
	stacks, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Secrets = secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), stacks))
	s.Secrets.Protected = func(string) (bool, error) { return true, nil }
	in.Action = ActionDown
	rec, err := s.PreviewBrokerRemoval(context.Background(), in)
	if !errors.Is(err, ErrNotDeployedByBrine) || rec == nil || !rec.NotDeployedByBrine {
		t.Fatalf("preview: %v %+v", err, rec)
	}
	in.Confirm = "web"
	if _, err := s.RemoveForBroker(context.Background(), in); !errors.Is(err, ErrNotDeployedByBrine) || f.applies != 0 {
		t.Fatalf("remove: %v applies %d", err, f.applies)
	}
}
