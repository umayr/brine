package hostdeploy

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// lifecycleHost also takes secret files.
func lifecycleHost() *fakeHost {
	f := removalHost()
	f.deploy.SecretFiles = true
	return f
}

// succeeds gives the next apply a stream that reports success.
func succeeds(f *fakeHost) {
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(OutcomeSucceeded)}}}}}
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
func (oneValue) View() secretproviders.View { return oneValue{} }

// Start, restart and teardown send the project: Dill refuses them without it,
// so they never fall back to the stack's labels.
func TestStartRestartAndTeardownSendTheProject(t *testing.T) {
	t.Parallel()
	for _, action := range []Action{ActionStart, ActionRestart, ActionTeardown} {
		f := lifecycleHost()
		s, in := setup(t, f)
		in.Action = action
		rec, err := s.Plan(context.Background(), in)
		if err != nil || rec.State != StateReviewed || rec.Fallback != "" {
			t.Fatalf("%s: %+v %v", action, rec, err)
		}
		req := f.planReqs[0].GetRequest()
		if req.GetRecipe() == nil || req.GetAction().String() != "DEPLOY_ACTION_"+map[Action]string{ActionStart: "START", ActionRestart: "RESTART", ActionTeardown: "TEARDOWN"}[action] {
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	f := lifecycleHost()
	s, in := setup(t, f)
	dataDir := t.TempDir()
	stacks := testutil.Stacks(t, dataDir)
	testutil.Create(t, stacks, "web", "value = 1\n")
	records := secretfiles.NewStore(dataDir, stacks)
	testutil.OK(t, records.Set("web", "db", 0, "owner", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "kv/app", Key: "password"}))
	s.Secrets = secretfiles.NewManager(records)
	s.Secrets.SetProviders(oneValue{})
	s.Dir = dir{secretHost{f}}
	target := secretfiles.RemoteTarget("h1")

	for _, action := range []Action{ActionStart, ActionRestart} {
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
}

// A container's own start, stop and restart name its service. Dill finds it
// through the project, so a scoped request always sends it and never runs by
// labels; services on an action that takes the whole stack are refused.
func TestServicesSendTheProjectAndNeverRunByLabels(t *testing.T) {
	t.Parallel()
	for _, action := range []Action{ActionStart, ActionStop, ActionRestart} {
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
	for _, action := range []Action{ActionUp, ActionDown, ActionTeardown} {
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
	t.Parallel()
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

// movedFrom is a host that a stack was moved off: it has the move's state, and
// says which secret files it is told to remove.
type movedFrom struct {
	secretHost
	state   string
	removed []string
}

func (h *movedFrom) MoveStatus(context.Context, *agentapi.MoveStatusRequest, ...grpc.CallOption) (*agentapi.MoveStatusResponse, error) {
	return &agentapi.MoveStatusResponse{Answer: &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_State{State: &agentapi.MoveState{State: h.state}}}}, nil
}

func (h *movedFrom) RemoveSecret(_ context.Context, in *agentapi.RemoveSecretRequest, _ ...grpc.CallOption) (*agentapi.RemoveSecretResponse, error) {
	h.removed = append(h.removed, in.GetName())
	return &agentapi.RemoveSecretResponse{}, nil
}

// A new stack of the name on the host one was moved off gets none of its secret
// files. While the move's mark is there nothing is written or removed, and after
// that they are removed before the new one's next operation.
func TestAMovedStacksSecretFilesAreNotTheNextOnes(t *testing.T) {
	t.Parallel()
	f := lifecycleHost()
	h := &movedFrom{secretHost: secretHost{f}, state: host.MoveMarked}
	s, in := setup(t, f)
	dataDir := t.TempDir()
	stacks := testutil.Stacks(t, dataDir)
	testutil.Create(t, stacks, "web", "value = 1\n")
	records := secretfiles.NewStore(dataDir, stacks)
	testutil.OK(t, records.Set("web", "db", 0, "owner", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "kv/app", Key: "password"}))
	s.Secrets = secretfiles.NewManager(records)
	s.Secrets.SetProviders(oneValue{})
	s.Dir, s.Known = dir{h}, stacks.Get
	testutil.OK(t, stacks.SetHost("web", "h1"))
	in.Action = ActionStart
	if _, err := s.Plan(context.Background(), in); err != nil || f.written == 0 {
		t.Fatal(err, f.written)
	}
	// It moves to h2, and h1 gets a new stack of its name.
	testutil.OK(t, stacks.SetHost("web", "h2"))
	stacks.SetNewID(func(string) store.StackID { return "new-web" })
	_, err := stacks.CreateFiles("h1", "web", "compose.pkl", map[string]string{"compose.pkl": "value = 2\n"})
	testutil.OK(t, err)
	in.Stack, f.written = "new-web", 0
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "moved off this host") || f.written != 0 || len(h.removed) != 0 {
			t.Errorf("%s: %v, written %d, removed %v", what, err, f.written, h.removed)
		}
	}
	_, err = s.Plan(context.Background(), in)
	refused("plan", err)
	refused("removal with the stack", s.RemoveSecretFiles(context.Background(), "new-web", "h1"))
	h.state = host.MoveCancelled
	if _, err := s.Plan(context.Background(), in); err != nil || f.written != 0 || !slices.Equal(h.removed, []string{"db"}) {
		t.Errorf("once the mark is ended: %v, written %d, removed %v", err, f.written, h.removed)
	}
}
