package hostdeploy

import (
	"context"
	"errors"
	"io"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

// lifecycleHost lists every action Dill's host package offers from v0.27.0 on.
func lifecycleHost() *fakeHost {
	f := removalHost(ActionUp, ActionStart, ActionStop, ActionRestart, ActionDown, ActionTeardown)
	f.deploy.SecretFiles = true
	return f
}

// succeeds gives the next apply a stream that reports success.
func succeeds(f *fakeHost) {
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: OutcomeSucceeded}}}}}
}

// secretHost answers the stack's secret requirements with one file.
type secretHost struct{ *fakeHost }

func (secretHost) SecretRequirements(context.Context, *agentapi.SecretRequirementsRequest, ...grpc.CallOption) (*agentapi.SecretRequirementsResponse, error) {
	grants := &agentapi.SecretGrants{Items: []*agentapi.SecretGrant{{Name: "db", Mode: 0o400}}}
	return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Grants{Grants: grants}}, nil
}

type oneValue struct{}

func (oneValue) Acquire(context.Context, secrets.Selector) (secrets.Value, error) {
	return secrets.NewValue([]byte("synthetic"))
}
func (oneValue) ManagedConnections() []secretproviders.Connection {
	return []secretproviders.Connection{{ID: "vault", Kind: "Vault KV v2"}}
}

func TestEveryListedActionIsOffered(t *testing.T) {
	s, _ := setup(t, lifecycleHost())
	got, err := s.Actions(context.Background(), "h1")
	want := []string{ActionUp, ActionUpdate, ActionStart, ActionStop, ActionRestart, ActionDown, ActionTeardown}
	if err != nil || len(got) != len(want) {
		t.Fatalf("actions: %v %v", got, err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("actions: %v", got)
		}
	}
}

// Start, restart and teardown send the project: Dill refuses them without it,
// so they never fall back to the stack's labels.
func TestStartRestartAndTeardownSendTheProject(t *testing.T) {
	for _, action := range []string{ActionStart, ActionRestart, ActionTeardown} {
		f := lifecycleHost()
		s, in := setup(t, f)
		in.Action = action
		rec, err := s.Plan(context.Background(), in)
		if err != nil || rec.State != StateReviewed || rec.Fallback != "" {
			t.Fatalf("%s: %+v %v", action, rec, err)
		}
		req := f.planReqs[0].GetRequest()
		if req.GetRecipe() == nil || req.GetAction().String() != "DEPLOY_ACTION_"+map[string]string{ActionStart: "START", ActionRestart: "RESTART", ActionTeardown: "TEARDOWN"}[action] {
			t.Fatalf("%s sent as %v with recipe %v", action, req.GetAction(), req.GetRecipe())
		}

		f = lifecycleHost()
		s, in = setup(t, f)
		in.Action = action
		in.Source.Archive = func() (io.ReadCloser, error) { return nil, errors.New("unreadable") }
		var fallback *FallbackError
		if _, err := s.Plan(context.Background(), in); err == nil || errors.As(err, &fallback) || len(f.planReqs) != 0 {
			t.Fatalf("%s of an unreadable project: %v plans=%d", action, err, len(f.planReqs))
		}
	}
}

// A teardown is sent only with the stack's exact name, checked here for every
// caller; a wrong name leaves the review as it was.
func TestTeardownNeedsTheExactStackName(t *testing.T) {
	f := lifecycleHost()
	s, in := setup(t, f)
	in.Action = ActionTeardown
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	for _, typed := range []string{"", "Web", "web ", "other"} {
		a := applyIn(rec, in)
		a.Confirm = typed
		if _, err := s.Apply(context.Background(), a); !errors.Is(err, ErrConfirmStack) || f.applies != 0 {
			t.Fatalf("typed %q: %v applies=%d", typed, err, f.applies)
		}
	}
	if got, _ := s.Store.Load("web", rec.RequestID); got.State != StateReviewed {
		t.Fatalf("state after a wrong name: %s", got.State)
	}
	a := applyIn(rec, in)
	a.Confirm = "web"
	run, err := s.Apply(context.Background(), a)
	if err != nil {
		t.Fatalf("exact name: %v", err)
	}
	if p := wait(t, run); p.Result == nil || f.applies != 1 {
		t.Fatalf("exact name: %+v applies=%d", p, f.applies)
	}
	if f.lastReq.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN {
		t.Fatalf("applied %v", f.lastReq.GetRequest().GetAction())
	}
	// The name does not unlock any other action's review.
	in.Action = ActionStart
	start, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	succeeds(f)
	a = applyIn(start, in)
	a.Confirm = "not checked"
	run, err = s.Apply(context.Background(), a)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if wait(t, run); f.applies != 2 {
		t.Fatalf("start: applies=%d", f.applies)
	}
}

// Automation passes no typed name, so it never tears a stack down, and a
// teardown of a stack Brine did not deploy is refused even with the name.
func TestUnattendedTeardownIsRefused(t *testing.T) {
	f := lifecycleHost()
	s, in := setup(t, f)
	in.Action = ActionTeardown
	if _, err := s.Automate(context.Background(), in, nil); !errors.Is(err, ErrNotDeployedByBrine) || f.applies != 0 {
		t.Fatalf("teardown of a stack Brine did not deploy: %v applies=%d", err, f.applies)
	}
	in.Confirm = "web"
	if _, err := s.Automate(context.Background(), in, nil); !errors.Is(err, ErrNotDeployedByBrine) || f.applies != 0 {
		t.Fatalf("with the name: %v applies=%d", err, f.applies)
	}
	// Once Brine has deployed it, a teardown still needs the name.
	removal := f.plan
	f.plan = newFake().plan
	in.Action, in.Confirm = ActionUp, ""
	if _, err := s.Automate(context.Background(), in, nil); err != nil || f.applies != 1 {
		t.Fatalf("up: %v applies=%d", err, f.applies)
	}
	f.plan = removal
	in.Action = ActionTeardown
	if _, err := s.Automate(context.Background(), in, nil); !errors.Is(err, ErrConfirmStack) || f.applies != 1 {
		t.Fatalf("teardown without the name: %v applies=%d", err, f.applies)
	}
}

// Start and restart write the stack's secret files before they are sent, as
// the program does, without recording them as a deploy's; a broker stack is
// refused for every action that sends the project.
func TestStartAndRestartWriteSecretFilesWithoutRecordingADeploy(t *testing.T) {
	f := lifecycleHost()
	s, in := setup(t, f)
	dataDir := t.TempDir()
	stacks, err := store.NewFSStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("web", "value = 1\n"); err != nil {
		t.Fatal(err)
	}
	records := secretfiles.NewStore(dataDir, stacks)
	if err := records.Set("web", "db", 0, "owner", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "kv/app", Key: "password"}); err != nil {
		t.Fatal(err)
	}
	s.Secrets = secretfiles.NewManager(records)
	s.Secrets.Providers = oneValue{}
	s.Dir = dir{secretHost{f}}
	target := secretfiles.RemoteTarget("h1")

	for _, action := range []string{ActionStart, ActionRestart} {
		in.Action = action
		f.written = 0
		rec, err := s.Plan(context.Background(), in)
		if err != nil || f.written == 0 {
			t.Fatalf("%s plan: %v written=%d", action, err, f.written)
		}
		f.written = 0
		succeeds(f)
		run, err := s.Apply(context.Background(), applyIn(rec, in))
		if err != nil || f.written == 0 {
			t.Fatalf("%s apply: %v written=%d", action, err, f.written)
		}
		wait(t, run)
		if _, err := records.Applied("web", target); err == nil {
			t.Fatalf("%s was recorded as a deploy's secret files", action)
		}
	}
	in.Action = ActionStop
	f.written = 0
	if _, err := s.Plan(context.Background(), in); err != nil || f.written != 0 {
		t.Fatalf("stop: %v written=%d", err, f.written)
	}

	s.Secrets.Protected = func(string) (bool, error) { return true, nil }
	for _, action := range []string{ActionUp, ActionStart, ActionRestart, ActionTeardown} {
		in.Action = action
		if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrBroker) {
			t.Fatalf("%s of a broker stack: %v", action, err)
		}
	}
}

// A container's own start, stop and restart name its service. Dill finds it
// through the project, so a scoped request always sends it and never runs by
// labels; services on an action that takes the whole stack are refused.
func TestServicesSendTheProjectAndNeverRunByLabels(t *testing.T) {
	for _, action := range []string{ActionStart, ActionStop, ActionRestart} {
		f := lifecycleHost()
		s, in := setup(t, f)
		in.Action, in.Services = action, []string{"app"}
		rec, err := s.Plan(context.Background(), in)
		if err != nil || rec.Fallback != "" {
			t.Fatalf("%s: %+v %v", action, rec, err)
		}
		req := f.planReqs[0].GetRequest()
		if req.GetRecipe() == nil || len(req.GetServices()) != 1 || req.GetServices()[0] != "app" || req.GetNoDeps() {
			t.Fatalf("%s sent as %v", action, req)
		}

		f = lifecycleHost()
		s, in = setup(t, f)
		in.Action, in.Services = action, []string{"app"}
		in.Source.Archive = func() (io.ReadCloser, error) { return nil, errors.New("unreadable") }
		var fallback *FallbackError
		if _, err := s.Automate(context.Background(), in, nil); err == nil || errors.As(err, &fallback) || len(f.planReqs) != 0 || f.applies != 0 {
			t.Fatalf("%s of an unreadable project: %v plans=%d", action, err, len(f.planReqs))
		}
	}
	for _, action := range []string{ActionUp, ActionDown, ActionTeardown} {
		f := lifecycleHost()
		s, in := setup(t, f)
		in.Action, in.Services = action, []string{"app"}
		if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrServices) || len(f.planReqs) != 0 {
			t.Fatalf("%s with services: %v", action, err)
		}
	}
}

// A down may run by labels unattended only with the stack's exact name, which a
// person typed to delete the stack and its containers. Nothing else unlocks it.
func TestDownByLabelsNeedsTheTypedName(t *testing.T) {
	unreadable := func(in *PlanInput) {
		in.Source.Archive = func() (io.ReadCloser, error) { return nil, errors.New("unreadable") }
	}
	for _, typed := range []string{"", "Web", "other"} {
		f := lifecycleHost()
		s, in := setup(t, f)
		in.Host = LocalHost
		unreadable(&in)
		in.Action, in.Confirm = ActionDown, typed
		var fallback *FallbackError
		if _, err := s.Automate(context.Background(), in, nil); !errors.As(err, &fallback) || f.applies != 0 {
			t.Fatalf("typed %q: %v applies=%d", typed, err, f.applies)
		}
	}
	// A stop is not a delete: the name does not let it run by labels.
	f := lifecycleHost()
	s, in := setup(t, f)
	in.Host = LocalHost
	unreadable(&in)
	in.Action, in.Confirm = ActionStop, "web"
	var fallback *FallbackError
	if _, err := s.Automate(context.Background(), in, nil); !errors.As(err, &fallback) || f.applies != 0 {
		t.Fatalf("stop with the name: %v applies=%d", err, f.applies)
	}
	in.Action = ActionDown
	out, err := s.Automate(context.Background(), in, nil)
	if err != nil || !out.Sent || out.Record == nil || out.Record.Fallback != FallbackSource || f.applies != 1 {
		t.Fatalf("down with the name: %+v %v applies=%d", out, err, f.applies)
	}
	if f.lastReq.GetRequest().GetRecipe() != nil || f.lastReq.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_DOWN {
		t.Fatalf("sent %v", f.lastReq.GetRequest())
	}
}
