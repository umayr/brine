package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/metricshistory"
)

// fakeHistory recorded CPU in the second step of any range, and nothing else.
type fakeHistory struct {
	status metricshistory.Status
	asked  []string
}

func (f *fakeHistory) Status() metricshistory.Status { return f.status }
func (f *fakeHistory) Read(_ context.Context, host string, from, to time.Time, step time.Duration) ([]metricshistory.Point, error) {
	f.asked = append(f.asked, host)
	points := make([]metricshistory.Point, int(to.Sub(from)/step))
	for i := range points {
		points[i].Start = from.Add(time.Duration(i) * step)
	}
	half := 0.5
	points[1].CPU = &half
	return points, nil
}

func (f *fakeHistory) Hosts(context.Context) ([]string, error) { return nil, nil }
func (f *fakeHistory) Preview(context.Context, string, time.Time) (metricshistory.Clearing, error) {
	return metricshistory.Clearing{}, nil
}
func (f *fakeHistory) Clear(context.Context, string, time.Time) (int64, error) { return 0, nil }
func (f *fakeHistory) Keep(context.Context, int) error                         { return nil }

func pairedID(t *testing.T, m *hosts.Manager, name string) string {
	t.Helper()
	for _, h := range m.List() {
		if h.Name == name {
			return h.ID
		}
	}
	t.Fatalf("%s is not paired", name)
	return ""
}

type historyBody struct {
	StepMS    int64 `json:"step_ms"`
	Recording bool  `json:"recording"`
	Reason    string
	Points    []struct {
		Start time.Time `json:"start"`
		CPU   *float64  `json:"cpu"`
		Disk  *float64  `json:"disk"`
	} `json:"points"`
}

func TestHostHistoryChartsRecordedStepsAndGaps(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	if _, err := rig.lab.Pair("live", agentapi.Access_ACCESS_DEPLOY, service(engineID("eng-1"), true)); err != nil {
		t.Fatal(err)
	}
	id := pairedID(t, rig.lab.Manager(), "live")
	path := "/web/hosts/" + id + "/history?range="
	if w := rig.do("GET", path+"1h", hostsBearer(), nil); w.Code != http.StatusNotFound {
		t.Fatalf("history off: %d", w.Code)
	}
	if settings := rig.do("GET", "/settings/metrics-history", hostsBearer(), nil).Body.String(); !strings.Contains(settings, `id="switch-metrics-history"`) || strings.Contains(settings, "metrics-history-size") {
		t.Error("Settings does not say history is off")
	}
	history := &fakeHistory{status: metricshistory.Status{Recording: true, Path: "/synthetic/metrics-history.db", Size: 4096}}
	rig.handler.History = history
	for r, want := range map[string]struct {
		step   time.Duration
		points int
	}{"1h": {time.Minute, 60}, "24h": {5 * time.Minute, 288}, "7d": {30 * time.Minute, 336}} {
		w := rig.do("GET", path+r, hostsBearer(), nil)
		var body historyBody
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("%s: %d %s", r, w.Code, w.Body)
		}
		if body.StepMS != want.step.Milliseconds() || len(body.Points) != want.points || !body.Recording {
			t.Fatalf("%s: step %d, %d points", r, body.StepMS, len(body.Points))
		}
		// Nothing recorded is null, never zero.
		if body.Points[0].CPU != nil || body.Points[1].CPU == nil || *body.Points[1].CPU != 0.5 || body.Points[1].Disk != nil {
			t.Fatalf("%s: %+v %+v", r, body.Points[0], body.Points[1])
		}
		if !strings.Contains(w.Body.String(), `"cpu":null`) {
			t.Fatalf("%s: a gap is not null", r)
		}
	}
	if len(history.asked) != 3 || history.asked[0] != id {
		t.Fatalf("read %v", history.asked)
	}
	for _, bad := range []string{path + "2h", path, "/web/hosts/00000000000000ff/history?range=1h"} {
		if w := rig.do("GET", bad, hostsBearer(), nil); w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", bad, w.Code)
		}
	}
	if w := rig.do("GET", path+"1h", nil, nil); w.Code == http.StatusOK {
		t.Fatalf("unauthenticated: %d", w.Code)
	}

	settings := rig.do("GET", "/settings/metrics-history", hostsBearer(), nil).Body.String()
	for _, want := range []string{"/synthetic/metrics-history.db", `id="metrics-history-size">` + formatBytes(4096)} {
		if !strings.Contains(settings, want) {
			t.Errorf("Settings lacks %q", want)
		}
	}
	if strings.Contains(settings, "Not recording") {
		t.Error("Settings says a history that records does not")
	}
	page := rig.do("GET", "/hosts/"+id, hostsBearer(), nil).Body.String()
	for _, want := range []string{`data-range="1h"`, `data-range="7d"`, "data-history"} {
		if !strings.Contains(page, want) {
			t.Errorf("host page lacks %q", want)
		}
	}
	if strings.Contains(page, "Metrics history is off") {
		t.Error("history ranges are disabled while history is on")
	}
	history.status = metricshistory.Status{Path: "/synthetic/metrics-history.db", Reason: "Not recording since 2026-12-20T10:00:00Z: the disk or the history's size limit is full. Brine tries again every minute."}
	page = rig.do("GET", "/hosts/"+id, hostsBearer(), nil).Body.String()
	if !strings.Contains(page, `id="history-stopped"`) || !strings.Contains(page, "the disk or the history&#39;s size limit is full") {
		t.Error("a stopped history does not say why on the host page")
	}
	if settings := rig.do("GET", "/settings/metrics-history", hostsBearer(), nil).Body.String(); !strings.Contains(settings, `id="metrics-history-stopped"`) || !strings.Contains(settings, "Brine tries again every minute") {
		t.Error("Settings does not say why recording stopped")
	}
}

// asLocal makes a synthetic paired host stand in for Brine's own agent.
type asLocal struct {
	m  *hosts.Manager
	id string
}

func (d asLocal) Client(id string) (agentapi.HostServiceClient, error) {
	if id != hostdeploy.LocalHost {
		return nil, hosts.ErrNotConnected
	}
	return d.m.Client(d.id)
}

// Brine's own machine is a host on the Hosts pages, with live metrics and
// history through its own agent, even with pairing off; it cannot be edited
// or revoked.
func TestThisMachineIsAHost(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, false)
	if _, err := rig.lab.Pair("own", agentapi.Access_ACCESS_DEPLOY, service(engineID("eng-own"), true)); err != nil {
		t.Fatal(err)
	}
	// Without Brine's own agent it has its page, with nothing to measure.
	if w := rig.do("GET", "/hosts/local", hostsBearer(), nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `data-host-metrics="none"`) || strings.Contains(w.Body.String(), "data-range=") {
		t.Fatalf("without Brine's own agent: %d", w.Code)
	}
	if w := rig.do("GET", "/web/hosts/stream?host=local&interval=5", hostsBearer(), nil); w.Code != http.StatusNotFound {
		t.Fatalf("stream without Brine's own agent: %d", w.Code)
	}
	enableDeploys(t, rig.handler, hosttest.Requests(asLocal{rig.lab.Manager(), pairedID(t, rig.lab.Manager(), "own")}, hostdeploy.NewStore(t.TempDir())), true)
	history := &fakeHistory{status: metricshistory.Status{Recording: true}}
	rig.handler.History = history

	list := rig.do("GET", "/hosts", hostsBearer(), nil)
	body := list.Body.String()
	if list.Code != http.StatusOK || !strings.Contains(body, `href="/hosts/local"`) || !strings.Contains(body, ">local<") || !strings.Contains(body, "Cannot add a host") || !strings.Contains(body, `data-href="/hosts/local"`) || !strings.Contains(body, "/static/hosts.js") {
		t.Fatalf("Hosts index: %d", list.Code)
	}
	// A live figure without a sample yet says so to a screen reader.
	if !strings.Contains(body, "CPU not reported yet") {
		t.Error("the live figures do not say that nothing is reported yet")
	}
	page := rig.do("GET", "/hosts/local", hostsBearer(), nil)
	body = page.Body.String()
	if page.Code != http.StatusOK {
		t.Fatalf("/hosts/local: %d", page.Code)
	}
	if n := strings.Count(body, `<dt>Agent</dt>`); n != 1 {
		t.Errorf("/hosts/local names its agent %d times", n)
	}
	for _, want := range []string{">local<", "Docker 27.4", `data-host-metrics="live"`, `data-range="24h"`, `href="/containers?host=local"`} {
		if !strings.Contains(body, want) {
			t.Errorf("/hosts/local lacks %q", want)
		}
	}
	for _, refused := range []string{"data-host-open", "data-host-revoke-open", "host-revoke-dialog", "/web/hosts/local/summary"} {
		if strings.Contains(body, refused) {
			t.Errorf("/hosts/local has %q", refused)
		}
	}

	resp := rig.stream("host=local&interval=5")
	events := readEvents(t, resp, func(e sseEvent) bool { return e.Kind == "sample" })
	if last := events[len(events)-1]; last.Kind != "sample" || last.Data["host"] != "local" {
		t.Fatalf("stream for local: %+v", events)
	}
	if w := rig.do("GET", "/web/hosts/local/history?range=1h", hostsBearer(), nil); w.Code != http.StatusOK || len(history.asked) == 0 || slices.ContainsFunc(history.asked, func(id string) bool { return id != "local" }) {
		t.Fatalf("history for local: %d %v", w.Code, history.asked)
	}

	// With pairing on too, local is still not a pairing: it cannot be revoked,
	// and a paired host is unaffected.
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(rig.lab.Manager(), rig.lab.Manager())
	body = rig.do("GET", "/hosts", hostsBearer(), nil).Body.String()
	if strings.Index(body, "<bdi>local<") > strings.Index(body, "<bdi>own<") || !strings.Contains(body, "<bdi>own<") || !strings.Contains(body, "<bdi>local<") {
		t.Error("Brine's own host is not listed first")
	}
	if w := rig.do("POST", "/hosts/local/revoke", rig.session(), url.Values{"confirm": {">local<"}}); w.Code != http.StatusNotFound {
		t.Fatalf("revoke local: %d", w.Code)
	}
	if _, ok := rig.lab.Manager().Get(pairedID(t, rig.lab.Manager(), "own")); !ok {
		t.Fatal("revoking local touched a paired host")
	}
}

// failingDescribe is an agent whose Describe fails, counting each call.
type failingDescribe struct {
	agentapi.HostServiceClient
	calls *atomic.Int32
}

func (f failingDescribe) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	f.calls.Add(1)
	return nil, errors.New("down")
}

type failingLocal struct{ calls *atomic.Int32 }

func (d failingLocal) Client(string) (agentapi.HostServiceClient, error) {
	return failingDescribe{calls: d.calls}, nil
}

// A local agent that cannot describe itself is asked again only after the
// cache time, so each Hosts refresh does not wait for its timeout.
func TestThisMachineCachesAFailedDescribe(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, false)
	calls := &atomic.Int32{}
	enableDeploys(t, rig.handler, hosttest.Requests(failingLocal{calls}, hostdeploy.NewStore(t.TempDir())), true)
	for range 3 {
		host, ok := rig.handler.localHost(context.Background())
		if !ok || host.Connected {
			t.Fatalf("local host %+v %v", host, ok)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("Describe asked %d times", n)
	}
}

type describesUntilCancelled struct{ agentapi.HostServiceClient }

func (describesUntilCancelled) Describe(ctx context.Context, _ *agentapi.DescribeRequest, _ ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{}, ctx.Err()
}

type localClient struct{ client agentapi.HostServiceClient }

func (d localClient) Client(string) (agentapi.HostServiceClient, error) { return d.client, nil }

// A page left while this machine is described does not leave it shown as not
// connected to those that come after.
func TestThisMachineIsDescribedForAReaderThatLeft(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, false)
	enableDeploys(t, rig.handler, hosttest.Requests(localClient{describesUntilCancelled{}}, hostdeploy.NewStore(t.TempDir())), true)
	left, leave := context.WithCancel(t.Context())
	leave()
	rig.handler.localHost(left)
	if host, _ := rig.handler.localHost(t.Context()); !host.Connected {
		t.Error("the next reader is told that this machine is not connected")
	}
}
