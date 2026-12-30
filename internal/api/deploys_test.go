package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// deployRig is what an API deploys with, over one synthetic host that is this
// machine's and every paired one.
type deployRig struct {
	*hosttest.DeployHost
	service *deploys.Service
	// calls is what the host was told to run, as "action:stack".
	calls   []string
	records *hostdeploy.Store
	dir     string
	// onPlan, when set, runs as the host is asked to plan, under its context,
	// and onApply as it is told to run.
	onPlan  func(context.Context)
	onApply func()
}

func newDeployRig(t testing.TB, stacks *store.FSStore, change ...func(*deploys.Deps)) *deployRig {
	t.Helper()
	d := &deployRig{DeployHost: &hosttest.DeployHost{}, dir: t.TempDir()}
	d.records = hostdeploy.NewStore(d.dir)
	d.OnApply = func() {
		d.calls = append(d.calls, called(d.Applied.GetRequest()))
		if d.onApply != nil {
			d.onApply()
		}
	}
	var err error
	deps := deploys.Deps{Stacks: stacks, Requests: hosttest.Requests(nil, d.records),
		Hosts: &deploys.Hosts{Local: d, Paired: everyHost{d}}, Dill: dill.New(), Git: git.New()}
	for _, set := range change {
		set(&deps)
	}
	d.service, err = deploys.New(deps)
	testutil.OK(t, err)
	return d
}

func (d *deployRig) Plan(ctx context.Context, in *agentapi.PlanRequest, opts ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	if d.onPlan != nil {
		d.onPlan(ctx)
	}
	return d.DeployHost.Plan(ctx, in, opts...)
}

// unanswered has the stack's host h1 owe an answer to a request.
func (d *deployRig) unanswered(t testing.TB, stack, host string) {
	t.Helper()
	testutil.OK(t, d.records.Save(&hostdeploy.Record{Version: 1, RequestID: hostdeploy.NewRequestID(), Stack: stack, StackID: store.StackID(stack), Host: host, CreatedAt: time.Now().UTC(), State: hostdeploy.StateSending, Source: "workspace"}))
}

// unreadable damages the stack's records.
func (d *deployRig) unreadable(t testing.TB, stack string) {
	t.Helper()
	d.unanswered(t, stack, "h1")
	found, err := filepath.Glob(filepath.Join(d.dir, stack, "*.json"))
	testutil.OK(t, err)
	testutil.OK(t, os.WriteFile(found[0], []byte("{"), 0o600))
}

// held reports whether no request for the stack can start now.
func (d *deployRig) held(stack string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	release, err := d.service.Hold(ctx, store.StackID(stack))
	if err != nil {
		return true
	}
	release()
	return false
}

// called names a request by what was asked of the stack.
func called(r *agentapi.DeployRequest) string {
	action := strings.ToLower(strings.TrimPrefix(r.GetAction().String(), "DEPLOY_ACTION_"))
	if services := r.GetServices(); len(services) > 0 {
		return "service:" + action + ":" + r.GetStack() + ":" + strings.Join(services, "+")
	}
	switch {
	case r.GetJobName() != "":
		action += " " + r.GetJobName()
		if r.GetRetryJob() {
			action += " retry"
		}
	case action == "recover":
		action += " " + strings.ToLower(strings.TrimPrefix(r.GetRecover().String(), "RECOVER_CHOICE_"))
	}
	if r.GetRemoveSnapshots() {
		action = "remove " + action
	}
	if r.GetRollback() {
		action = "rollback " + action
	}
	return action + ":" + r.GetStack()
}

type everyHost struct{ client agentapi.HostServiceClient }

func (everyHost) List() []hosts.Host { return nil }
func (everyHost) Get(id string) (hosts.Host, bool) {
	return hosts.Host{ID: id, Name: id, Connected: true}, true
}
func (d everyHost) Client(string) (agentapi.HostServiceClient, error) { return d.client, nil }
