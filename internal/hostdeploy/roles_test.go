package hostdeploy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
)

// signedIn is the context of a request from an account of that role.
func signedIn(t *testing.T, role auth.Role) context.Context {
	t.Helper()
	a, err := auth.New(auth.Config{User: "owner", Password: "a password that is long enough", APIToken: "0123456789012345678901234567890123456789"})
	if err != nil {
		t.Fatal(err)
	}
	routes := chi.NewRouter()
	routes.Get("/", func(http.ResponseWriter, *http.Request) {})
	a.SetRoutes(routes)
	session, err := a.StartSession("someone", role)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
	var ctx context.Context
	a.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).ServeHTTP(httptest.NewRecorder(), r)
	if ctx == nil {
		t.Fatal("not admitted")
	}
	return context.WithoutCancel(ctx) // as a deploy runs, detached from its request
}

// What destroys, overrides or takes over is the owner's, though planning and
// applying are a deployer's.
func TestDeployerCannotAskForOwnerActs(t *testing.T) {
	deployer := signedIn(t, auth.RoleDeployer)
	for name, ask := range map[string]func(*PlanInput){
		"teardown":          func(in *PlanInput) { in.Action = ActionTeardown },
		"delete data":       func(in *PlanInput) { in.Action, in.DeleteData = ActionTeardown, true },
		"restore":           func(in *PlanInput) { in.Restore = map[string]string{"web": "snapshot"} },
		"accept data":       func(in *PlanInput) { in.AcceptData = []string{"web"} },
		"skip a save":       func(in *PlanInput) { in.SkipSnapshots = []string{"web"} },
		"unrecorded":        func(in *PlanInput) { in.RestoreUnrecorded = []string{"snapshot"} },
		"take-over volumes": func(*PlanInput) {},
	} {
		s, in := setup(t, newFake())
		ask(&in)
		ctx := deployer
		if name == "take-over volumes" {
			ctx = WithTakeOverVolumes(ctx, []string{"web_data"})
		}
		if _, err := s.Plan(ctx, in); !errors.Is(err, ErrOwnerOnly) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A plan and apply of what is written is a deployer's.
	f := newFake()
	f.apply = &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: result(OutcomeSucceeded, "").GetResult()}}}}
	s, in := setup(t, f)
	rec, err := s.Plan(deployer, in)
	if err != nil {
		t.Fatal(err)
	}
	ap := applyIn(rec, in)
	ap.TakeOver = true
	if _, err := s.Apply(deployer, ap); !errors.Is(err, ErrOwnerOnly) {
		t.Errorf("take-over: %v", err)
	}
	ap.TakeOver, ap.RestoreUnrecorded = false, []string{"snapshot"}
	if _, err := s.Apply(deployer, ap); !errors.Is(err, ErrOwnerOnly) {
		t.Errorf("unrecorded at apply: %v", err)
	}
	ap.RestoreUnrecorded = nil
	run, err := s.Apply(deployer, ap)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)

	// Nor may a deployer send what an owner reviewed for them to destroy.
	s, in = setup(t, newFake())
	rec, err = s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	rec.TakeOver = true
	if err := s.Store.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(deployer, applyIn(rec, in)); !errors.Is(err, ErrOwnerOnly) {
		t.Errorf("an owner's review: %v", err)
	}
}
