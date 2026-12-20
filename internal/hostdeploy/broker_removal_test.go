package hostdeploy

import (
	"context"
	"errors"
	"strings"
	"testing"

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

func gatedLocal(t *testing.T, f *fakeHost) (*Service, PlanInput) {
	s, in := setup(t, f)
	in.Host = LocalHost
	s.LocalGate = func(context.Context, string) error { return errors.New("strict secret functionality is disabled") }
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
