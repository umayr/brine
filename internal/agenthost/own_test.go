package agenthost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

// ownEngine answers for the agent's container: that of the service agent of the
// stack brine.
type ownEngine struct {
	Engine
	err error
}

func (e ownEngine) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	if e.err != nil {
		return nil, e.err
	}
	return &engine.ContainerInfo{ID: "me", Labels: map[string]string{"dill.stack": "brine", "dill.service": "agent"}}, nil
}

func changed(service string, verb host.Verb) host.Change {
	return host.Change{Resource: host.Resource{Kind: host.Container, Name: "brine-" + service, Service: service}, Verb: verb}
}

// refused asks for the request by Plan and by Apply, and returns the words they
// refuse it with, "" when both take it.
func refused(t *testing.T, c agentapi.HostServiceClient, fake *fakeDeployer, id string, request *agentapi.DeployRequest) string {
	t.Helper()
	planned, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: request})
	if err != nil {
		t.Fatal(err)
	}
	words := planned.GetRefusal().GetDetail()
	if (planned.GetPlan() == nil) != (words != "") || words != "" && planned.GetRefusal().GetReason() != string(host.ReasonInvalidRequest) {
		t.Fatalf("plan: %v", planned)
	}
	before := len(fake.applied)
	if words == "" {
		fake.release <- host.Result{Outcome: host.OutcomeSucceeded}
	}
	stream, err := c.Apply(t.Context(), &agentapi.ApplyRequest{RequestId: id, Request: request, Digest: "digest-1"})
	if err != nil {
		t.Fatal(err)
	}
	var said string
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if r := m.GetRefusal(); r != nil {
			said = r.GetDetail()
		}
	}
	if said != words {
		t.Fatalf("plan refuses with %q, apply with %q", words, said)
	}
	if ran := len(fake.applied) - before; (ran == 1) != (words == "") {
		t.Fatalf("%d applies of a request refused with %q", ran, words)
	}
	if words == "" {
		<-fake.started
	}
	return words
}

func TestTheAgentDoesNotStopItsOwnStack(t *testing.T) {
	t.Parallel()
	const (
		brine  = "This stack runs Brine; it cannot stop or restart itself"
		agent  = "This stack runs the Brine agent; stop or restart it on the host"
		unread = "The Brine agent cannot inspect its own container; stop or restart the stack on the host"
	)
	for action, verb := range map[agentapi.DeployAction]host.Verb{
		agentapi.DeployAction_DEPLOY_ACTION_STOP:     host.VerbStop,
		agentapi.DeployAction_DEPLOY_ACTION_RESTART:  host.VerbRestart,
		agentapi.DeployAction_DEPLOY_ACTION_DOWN:     host.VerbRemove,
		agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN: host.VerbRemove,
		agentapi.DeployAction_DEPLOY_ACTION_SAVE:     host.VerbRestart,
	} {
		whole := []host.Change{changed("web", verb), changed("agent", verb)}
		other := []host.Change{changed("web", verb)}
		for name, tc := range map[string]struct {
			self, stack string
			services    []string
			changes     []host.Change
			local       bool
			unreadable  bool
			elsewhere   bool
			want        string
		}{
			"whole stack":              {self: "me", stack: "brine", changes: whole, want: agent},
			"on Brine's machine":       {self: "me", stack: "brine", changes: whole, local: true, want: brine},
			"own service":              {self: "me", stack: "brine", services: []string{"agent"}, changes: whole[1:], want: agent},
			"reached through another":  {self: "me", stack: "brine", services: []string{"web"}, changes: whole, want: agent},
			"another service":          {self: "me", stack: "brine", services: []string{"web"}, changes: other},
			"own service left running": {self: "me", stack: "brine", changes: []host.Change{changed("web", verb), changed("agent", host.VerbNone)}},
			"another stack":            {self: "me", stack: "shop", changes: whole},
			"not in a container":       {stack: "brine", changes: whole},
			"not inspectable":          {self: "me", stack: "shop", changes: other, unreadable: true, want: unread},
			"on another engine":        {self: "me", stack: "brine", changes: whole, elsewhere: true},
			"nothing is stopped":       {self: "me", stack: "shop", changes: []host.Change{changed("web", host.VerbNone)}, unreadable: true},
		} {
			t.Run(fmt.Sprintf("%s %s", action, name), func(t *testing.T) {
				c, fake, service, _ := deploying(t)
				own := ownEngine{Engine: service.Engine}
				if tc.unreadable {
					own.err = errors.New("no answer")
				}
				if tc.elsewhere {
					own.err = fmt.Errorf("inspect: %w", cerrdefs.ErrNotFound)
				}
				service.Engine, service.Self, service.OwnDataFolder = own, tc.self, tc.local
				fake.changes = tc.changes
				request := &agentapi.DeployRequest{Action: action, Stack: tc.stack, Services: tc.services}
				if got := refused(t, c, fake, "request-1", request); got != tc.want {
					t.Fatalf("refused with %q, want %q", got, tc.want)
				}
			})
		}
	}
}

func TestStartAndUpOfTheAgentsOwnStackAreNotRefused(t *testing.T) {
	t.Parallel()
	for action, verb := range map[agentapi.DeployAction]host.Verb{
		agentapi.DeployAction_DEPLOY_ACTION_START: host.VerbStart,
		agentapi.DeployAction_DEPLOY_ACTION_UP:    host.VerbRecreate,
	} {
		c, fake, service, _ := deploying(t)
		service.Engine, service.Self = ownEngine{Engine: service.Engine}, "me"
		fake.changes = []host.Change{changed("agent", verb)}
		if got := refused(t, c, fake, "request-1", &agentapi.DeployRequest{Action: action, Stack: "brine"}); got != "" {
			t.Errorf("%s: %q", action, got)
		}
	}
}

func TestAMoveOfTheAgentsOwnStackIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		self, stack string
		unreadable  bool
		want        bool
	}{
		"own stack":          {self: "me", stack: "brine", want: true},
		"another stack":      {self: "me", stack: "shop"},
		"not in a container": {stack: "brine"},
		"not inspectable":    {self: "me", stack: "shop", unreadable: true, want: true},
	} {
		c, _, service := moving(t)
		own := ownEngine{Engine: service.Engine}
		if tc.unreadable {
			own.err = errors.New("no answer")
		}
		service.Engine, service.Self = own, tc.self
		stream, err := c.SurveyMove(t.Context(), &agentapi.SurveyMoveRequest{Stack: tc.stack, Recipe: &agentapi.DeployRecipe{SnapshotId: mustUpload(t, c, tc.stack, archive(t, [2]string{"main.pkl", "x"})), Entrypoint: "main.pkl"}})
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for {
			m, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(name, err)
			}
			for _, r := range m.GetSurvey().GetReasons() {
				if !r.GetWarning() {
					codes = append(codes, r.GetCode())
				}
			}
		}
		if (len(codes) == 1 && codes[0] == moveOwnStack) != tc.want || !tc.want && len(codes) != 0 {
			t.Errorf("%s: %v", name, codes)
		}
	}
}
