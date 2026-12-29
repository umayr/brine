package web

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// What a page asks of a paired host that is slow or does not answer.

// countedHost counts the reads of containers, and can fail them.
type countedHost struct {
	*hosttest.DeployHost
	lists, describes atomic.Int32
	listFails        atomic.Bool
}

func (h *countedHost) Describe(ctx context.Context, r *agentapi.DescribeRequest, o ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	h.describes.Add(1)
	return h.DeployHost.Describe(ctx, r, o...)
}

func (h *countedHost) ListContainers(ctx context.Context, r *agentapi.ListContainersRequest, o ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	h.lists.Add(1)
	if h.listFails.Load() {
		return nil, errors.New("synthetic: no answer")
	}
	return h.DeployHost.ListContainers(ctx, r, o...)
}

type countedDir struct {
	*hosttest.DeployDir
	host *countedHost
}

func (d countedDir) Client(id string) (agentapi.HostServiceClient, error) {
	if _, err := d.DeployDir.Client(id); err != nil {
		return nil, err
	}
	return d.host, nil
}

// countedStackRig is a stack on a paired host, with a container an update set
// aside.
func countedStackRig(t *testing.T) (*deployRig, *countedHost) {
	t.Helper()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	host := &countedHost{DeployHost: r.host}
	dir := countedDir{r.dir, host}
	r.handler.fleet = r.handler.hosts.newHostsAccess(dir, r.lab.Manager())
	r.svc = enableDeploys(t, r.handler, hosttest.Requests(dir, hostdeploy.NewStore(t.TempDir())), false)
	r.host.Existing = []*agentapi.Container{{Id: "c1", Name: "web-app.dill-previous", Image: "web:1", State: "exited", Stack: "web", Labels: map[string]string{"dill.stack": "web"}}}
	return r, host
}

func (r *deployRig) stackPage() string {
	return r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
}

var hostActionButtons = []string{`id="host-update-button"`, `id="host-stop-button"`, `id="host-down-button"`, "Recover previous containers"}

// A paired stack's page has its set-aside containers and its actions from one
// read of the host's containers.
func TestPairedStackPageReadsContainersOnce(t *testing.T) {
	t.Parallel()
	r, host := countedStackRig(t)
	body := r.stackPage()
	for _, want := range append(hostActionButtons, "web-app.dill-previous") {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if n := host.lists.Load(); n != 1 {
		t.Errorf("%d reads of the containers", n)
	}

	// A change is followed by a read made after it.
	r.host.Existing = nil
	engine.Changed()
	if body := r.stackPage(); strings.Contains(body, "web-app.dill-previous") {
		t.Error("the page shows what was read before the change")
	}
}

// A host whose containers were not read is asked nothing more, and nothing is
// offered beyond what is offered while its actions are unknown.
func TestPairedStackPageWhoseReadFailed(t *testing.T) {
	t.Parallel()
	r, host := countedStackRig(t)
	host.listFails.Store(true)
	body := r.stackPage()
	for _, unwanted := range append(hostActionButtons, "web-app.dill-previous") {
		if strings.Contains(body, unwanted) {
			t.Errorf("page has %q", unwanted)
		}
	}
	for _, want := range []string{"could not be asked", "Containers not readable", `id="host-plan-button"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if lists, describes := host.lists.Load(), host.describes.Load(); lists != 1 || describes != 0 {
		t.Errorf("%d reads of the containers and %d descriptions", lists, describes)
	}
}

// A host that cannot deploy offers only Plan, whatever its containers say.
func TestPairedStackPageOfAReadOnlyHost(t *testing.T) {
	t.Parallel()
	r, _ := countedStackRig(t)
	r.host.ReadOnly, r.host.Existing = true, nil
	body := r.stackPage()
	for _, unwanted := range hostActionButtons {
		if strings.Contains(body, unwanted) {
			t.Errorf("page has %q", unwanted)
		}
	}
	for _, want := range []string{"could not be asked", `id="host-plan-button"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// A host that was not read has figures that are not available, never none, and
// the other hosts keep theirs. The first read after it is back measures it.
func TestUsageOfAHostThatCannotBeReadAndComesBack(t *testing.T) {
	t.Parallel()
	rig, st := quietRig(t)
	rig.local.Add(stackContainer("app", "web", "running", "Up"))
	far := hosttest.NewEngine("far", stackContainer("far", "web", "running", "Up"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_READ_ONLY, far)
	addStack(t, st, "app", "")
	addStack(t, st, "far", id)

	far.SetDown(true)
	// Read by a page, so the host is known to be failing.
	if _, err := rig.handler.fleet.engines.Read(t.Context(), id, kindContainers); err == nil || !rig.handler.fleet.engines.Failing(id) {
		t.Fatalf("not failing: %v", err)
	}
	got := dashboardFigures(t, rig.get("/web/usage"))
	if f := got["far"]; !f.Running || f.CPU != "" || f.Memory != "" {
		t.Errorf("unread: %+v", f)
	}
	if f := got["app"]; f.CPU == "" {
		t.Errorf("the other host: %+v", f)
	}
	if body := rig.get("/web/hosts/" + id + "/usage").Body.String(); !strings.Contains(body, "Containers not readable") {
		t.Errorf("host page: %s", body)
	}

	far.SetDown(false)
	if f := dashboardFigures(t, rig.get("/web/usage"))["far"]; f.CPU != "1.5%" {
		t.Errorf("back: %+v", f)
	}
}

// A host known not to answer is not waited for as long as it may take.
func TestUsageDoesNotWaitForAHostKnownToFail(t *testing.T) {
	t.Parallel()
	rig, st := quietRig(t)
	far := hosttest.NewEngine("far", stackContainer("far", "web", "running", "Up"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_READ_ONLY, far)
	addStack(t, st, "far", id)
	far.SetDown(true)
	_, _ = rig.handler.fleet.engines.Read(t.Context(), id, kindContainers)
	far.SetDown(false)
	far.SetListDelay(time.Hour)

	start := time.Now()
	got := dashboardFigures(t, rig.get("/web/usage"))
	if f := got["far"]; !f.Running || f.CPU != "" {
		t.Errorf("unread: %+v", f)
	}
	rig.get("/web/hosts/" + id + "/usage")
	if took := time.Since(start); took >= fleet.ReadTimeout {
		t.Errorf("waited %v", took)
	}
}

// listTimeEngine records how long its list may take.
type listTimeEngine struct {
	engine.Engine
	left time.Duration
}

func (e *listTimeEngine) ListContainers(ctx context.Context) ([]engine.ContainerInfo, error) {
	if at, ok := ctx.Deadline(); ok {
		e.left = time.Until(at)
	}
	return nil, ctx.Err()
}

func TestUsageListIsBoundedAsAnyReadOfAHost(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), hostUsageTimeout)
	defer cancel()
	eng := &listTimeEngine{}
	readHostSamples(ctx, eng, false, func(engine.ContainerInfo) bool { return true })
	if eng.left <= 0 || eng.left > fleet.ReadTimeout {
		t.Errorf("the list may take %v", eng.left)
	}
}
