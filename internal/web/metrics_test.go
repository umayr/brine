package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/testutil"
)

func (r *deployRig) scrape() string {
	return string(r.handler.metrics.collectMetrics("v1.2.0", time.Now()))
}

func hasSamples(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(body, "\n"+line) {
			t.Errorf("missing %s in:\n%s", line, body)
		}
	}
}

func lacks(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(body, part) {
			t.Errorf("unexpected %q in:\n%s", part, body)
		}
	}
}

// record saves a request of stack "web" on host, sent age ago.
func (r *deployRig) record(t *testing.T, id string, age time.Duration, host string, action hostdeploy.Action, outcome hostdeploy.Outcome, saves map[string]string) {
	t.Helper()
	at := time.Now().Add(-age).UTC()
	rec := &hostdeploy.Record{RequestID: strings.Repeat(id, 32), Stack: "web", StackID: "web", Host: host, Action: action,
		CreatedAt: at, SentAt: &at, State: hostdeploy.StateRecorded, Outcome: outcome}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	result := &agentapi.DeployResult{Outcome: string(outcome)}
	for service, state := range saves {
		result.Resources = append(result.Resources, &agentapi.ResourceResult{Verb: "save", State: state,
			Detail:   "secret detail",
			Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "snapshot-id", Service: service}})
	}
	rec.Result, _ = protojson.Marshal(result)
	// The stack was made before every request of these tests.
	testutil.OK(t, r.svc.Store.Save(rec))
}

func TestMetricsAreOffUnlessEnabled(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	rec := httptest.NewRecorder()
	r.handler.ServeMetrics(rec, httptest.NewRequest("GET", "/metrics", nil), "v1.2.0")
	if rec.Code != 404 {
		t.Fatalf("off: %d", rec.Code)
	}
	r.handler.Metrics = true
	rec = httptest.NewRecorder()
	r.handler.ServeMetrics(rec, httptest.NewRequest("GET", "/metrics", nil), "v1.2.0")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("on: %d %s", rec.Code, rec.Header())
	}
}

func TestMetricsReportADeployAndItsDriftAsLastChecked(t *testing.T) {
	t.Parallel()
	r := deployedRig(t)
	r.handler.Metrics = true
	body := r.scrape()
	hasSamples(t, body,
		`brine_build_info{version="v1.2.0"} 1`,
		`brine_stacks_readable 1`,
		`brine_stack_info{host="edge",stack="web"} 1`,
		`brine_stack_records_readable{host="edge",stack="web"} 1`,
		`brine_stack_last_deploy_info{host="edge",stack="web",result="succeeded"} 1`,
		`brine_stack_last_deploy_timestamp_seconds{host="edge",stack="web"} `,
		`brine_stack_operation_unanswered{host="edge",stack="web"} 0`,
		`brine_stack_operation_outcome_unknown{host="edge",stack="web"} 0`,
		`brine_stack_data_unknown_services{host="edge",stack="web"} 0`,
		`brine_host_connected{host="edge"} 1`,
	)
	// Never checked, and never read: no series says it is fine.
	lacks(t, body, "brine_stack_drift", "brine_stack_update_interrupted{", "brine_host_containers_timestamp", "brine_host_agent_version_match{")

	r.host.Verb = "recreate"
	r.drift(t, "")
	hasSamples(t, r.scrape(), `brine_stack_drift_info{host="edge",stack="web",state="changed"} 1`,
		`brine_stack_drift_check_timestamp_seconds{host="edge",stack="web"} `)

	// A request since the check makes it say nothing.
	r.record(t, "a", 0, "h1", "up", "failed", nil)
	body = r.scrape()
	hasSamples(t, body, `brine_stack_last_deploy_info{host="edge",stack="web",result="failed"} 1`)
	lacks(t, body, "brine_stack_drift")

	// A scrape asks no host anything.
	r.dir.Host = nil
	r.scrape()
}

func TestMetricsReportWaitingRequestsAndSaves(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	r.handler.Metrics = true
	time.Sleep(time.Millisecond)

	r.record(t, "a", 0, "h1", "up", "succeeded", map[string]string{"db": "done", "cache": "done"})
	r.record(t, "b", 0, "h1", "up", "failed", map[string]string{"db": "failed", "cache": "skipped"})
	body := r.scrape()
	hasSamples(t, body,
		`brine_service_last_save_info{host="edge",stack="web",service="cache",result="saved"} 1`,
		`brine_service_last_save_info{host="edge",stack="web",service="db",result="failed"} 1`,
		`brine_service_snapshot_timestamp_seconds{host="edge",stack="web",service="db"} `,
	)
	lacks(t, body, "snapshot-id", "secret detail", strings.Repeat("a", 32))

	// A service the newest successful deploy no longer has keeps no series.
	r.record(t, "e", 0, "h1", "up", "succeeded", nil)
	rec, err := r.svc.Store.Load("web", strings.Repeat("e", 32))
	if err != nil {
		t.Fatal(err)
	}
	rec.Plan, _ = protojson.Marshal(&agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{
		{Verb: "none", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-db", Service: "db"}}}})
	testutil.OK(t, r.svc.Store.Save(rec))
	body = r.scrape()
	hasSamples(t, body, `brine_service_last_save_info{host="edge",stack="web",service="db",`)
	lacks(t, body, `service="cache"`)

	r.record(t, "c", 0, "h1", "stop", "unknown", nil)
	r.record(t, "d", 0, "h1", "up", "", nil)
	hasSamples(t, r.scrape(),
		`brine_stack_last_deploy_info{host="edge",stack="web",result="running"} 1`,
		`brine_stack_operation_unanswered{host="edge",stack="web"} 0`,
		`brine_stack_operation_outcome_unknown{host="edge",stack="web"} 1`)
	later := string(r.handler.metrics.collectMetrics("v1.2.0", time.Now().Add(time.Hour)))
	hasSamples(t, later,
		`brine_stack_last_deploy_info{host="edge",stack="web",result="no_answer"} 1`,
		`brine_stack_operation_unanswered{host="edge",stack="web"} 1`)
}

// Each expired snapshot counts by the newest thing known of its removal, until
// a later request has removed it.
func TestMetricsCountUnfinishedRemovals(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	r.handler.Metrics = true
	expect := func(failed, unknown int) {
		t.Helper()
		body := r.scrape()
		hasSamples(t, body,
			fmt.Sprintf(`brine_stack_snapshot_removals_unfinished{host="edge",stack="web",result="failed"} %d`, failed),
			fmt.Sprintf(`brine_stack_snapshot_removals_unfinished{host="edge",stack="web",result="unknown"} %d`, unknown))
		lacks(t, body, expiredID, retriedID, "exit 1")
	}
	deploy := func(id string, results ...*agentapi.ResourceResult) {
		t.Helper()
		time.Sleep(time.Millisecond) // records are ordered by time
		r.record(t, id, 0, "h1", "up", "succeeded", nil)
		rec, err := r.svc.Store.Load("web", strings.Repeat(id, 32))
		if err != nil {
			t.Fatal(err)
		}
		rec.Request, _ = protojson.Marshal(&agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, RemoveSnapshots: true})
		rec.Result, _ = protojson.Marshal(&agentapi.DeployResult{Outcome: "succeeded", Resources: results})
		testutil.OK(t, r.svc.Store.Save(rec))
	}
	expect(0, 0)
	deploy("a", removalResult(expiredID, "failed"), removalResult(retriedID, "unknown"))
	expect(1, 1)
	deploy("b", removalResult(expiredID, "done"), removalResult(retriedID, "failed"))
	expect(1, 0)
	deploy("c", removalResult(retriedID, "done"))
	expect(0, 0)
}

func TestMetricsOmitWhatCannotBeRead(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	dir := t.TempDir()
	r.handler.Metrics, r.svc.Store = true, hostdeploy.NewStore(dir)
	testutil.OK(t, os.MkdirAll(filepath.Join(dir, "web"), 0o700))
	testutil.Write(t, filepath.Join(dir, "web", "damaged"), "x")
	body := r.scrape()
	hasSamples(t, body, `brine_stack_records_readable{host="edge",stack="web"} 0`)
	lacks(t, body, "brine_stack_last_deploy", "brine_stack_operation", "brine_stack_data_unknown_services{", "brine_stack_snapshot_removals_unfinished{")
}

func TestMetricsInterruptedUpdateOnEitherMachine(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.handler.Metrics = true
	r.local.Add(engine.ContainerInfo{ID: "1", Name: "web-app-brine-old", Stack: "web"})
	lacks(t, r.scrape(), "brine_stack_update_interrupted{")
	r.handler.metrics.lookLocal(context.Background())
	body := r.scrape()
	hasSamples(t, body, `brine_host_containers_timestamp_seconds{host="local"} `,
		`brine_stack_update_interrupted{host="local",stack="web"} `)

	// An old look says nothing, and says how old it is.
	old := string(r.handler.metrics.collectMetrics("v1.2.0", time.Now().Add(time.Hour)))
	lacks(t, old, "brine_stack_update_interrupted{")
	hasSamples(t, old, `brine_host_containers_timestamp_seconds{host="local"} `)

	// Nor does one that a later read failed to renew. No scrape asks the engine.
	r.local.SetDown(true)
	r.handler.metrics.lookLocal(context.Background())
	calls := r.local.Calls()
	body = r.scrape()
	lacks(t, body, "brine_stack_update_interrupted{")
	hasSamples(t, body, `brine_host_containers_timestamp_seconds{host="local"} `)
	if n := r.local.Calls() - calls; n != 0 {
		t.Errorf("a scrape asked the engine %d times", n)
	}
}

func TestMetricsHostsAreNamedOnceAndGoWithTheirStacks(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.handler.Metrics = true
	describe := func(v string) *agentapi.DescribeResponse { return &agentapi.DescribeResponse{AgentVersion: v} }
	now := time.Now()
	r.dir.Listed = []hosts.Host{
		{ID: "h2", Name: `a"b\c`, PairedAt: now, Description: describe("v1.1.0")},
		{ID: "h1", Name: `a"b\c`, PairedAt: now.Add(-time.Hour), Connected: true, Description: describe("v1.2.0")},
		{ID: "h3", Name: "local", PairedAt: now, Refused: "why it was refused"},
	}
	body := r.scrape()
	hasSamples(t, body,
		`brine_host_connected{host="a-b-c"} 1`,
		`brine_host_connected{host="a-b-c-2"} 0`,
		`brine_host_agent_version_match{host="a-b-c"} 1`,
		`brine_host_agent_version_match{host="a-b-c-2"} 0`,
		`brine_host_refused{host="local-2"} 1`,
	)
	lacks(t, body, "why it was refused")

	// A stack on a host that is no longer paired, and a deleted stack, have
	// no series.
	r.store.SetHost("web", "gone")
	lacks(t, r.scrape(), `stack="web"`)
	r.store.SetHost("web", "")
	hasSamples(t, r.scrape(), `brine_stack_info{host="local",stack="web"} 1`)
	testutil.OK(t, r.store.Delete("web"))
	lacks(t, r.scrape(), `stack="web"`)
}

func TestMetricsCountFindingsFromWhatIsHeld(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.handler.Metrics = true
	testutil.Create(t, r.store, "zzmarker", "amends \"x\"\n")
	r.store.SetHost("web", "h1")
	time.Sleep(time.Millisecond) // a record older than its stack is not its own
	r.record(t, "a", 0, "h1", "up", "failed", nil)
	r.local.Add(engine.ContainerInfo{ID: "1", Name: "zzmarker-app-1", Stack: "zzmarker", State: "exited", Status: "Exited (1) 2 minutes ago"})
	r.local.Add(engine.ContainerInfo{ID: "2", Name: "zzmarker-db-1", Stack: "zzmarker", State: "restarting", Status: "Restarting (1) 2 seconds ago"})
	r.local.Add(engine.ContainerInfo{ID: "3", Name: "zzother", State: "exited", Status: "Exited (1) 2 minutes ago"})

	// Before the first look, nothing is said of any host's containers, and
	// nothing is read to say it.
	calls := r.local.Calls() + r.local.Lists()
	body := r.scrape()
	hasSamples(t, body,
		`brine_findings{kind="deploy_failed",severity="err"} 1`,
		`brine_findings_not_judged{source="containers"} 3`)
	lacks(t, body, `kind="container_`)
	if n := r.local.Calls() + r.local.Lists() - calls; n != 0 {
		t.Errorf("a scrape asked the engine %d times", n)
	}

	r.handler.metrics.lookLocal(context.Background())
	calls = r.local.Calls() + r.local.Lists()
	body = r.scrape()
	// The stack counts once, by the worst of its containers. One in no stack of
	// Brine's does not count.
	hasSamples(t, body,
		`brine_findings{kind="container_crashed",severity="err"} 1`,
		`brine_findings{kind="deploy_failed",severity="err"} 1`,
		`brine_findings_not_judged{source="containers"} 2`)
	// Webhooks and backups are off, so they are left out.
	lacks(t, body, `source="alerts"`, `source="backups"`, `source="triggers"`)
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "brine_findings") && (strings.Contains(line, "zz") || strings.Contains(line, "web")) {
			t.Errorf("a finding names something: %s", line)
		}
	}
	if n := r.local.Calls() + r.local.Lists() - calls; n != 0 {
		t.Errorf("a scrape asked the engine %d times", n)
	}

	// A look that is outdated is not judged.
	now := r.handler.engines.Now
	r.handler.engines.Now = func() time.Time { return now().Add(-time.Hour) }
	r.handler.metrics.lookLocal(context.Background())
	r.handler.engines.Now = now
	body = r.scrape()
	hasSamples(t, body, `brine_findings_not_judged{source="containers"} 3`)
	lacks(t, body, `kind="container_`)

	// One that failed is a finding and not judged.
	r.local.SetDown(true)
	r.handler.metrics.lookLocal(context.Background())
	body = r.scrape()
	hasSamples(t, body,
		`brine_findings{kind="engine_unavailable",severity="err"} 1`,
		`brine_findings_not_judged{source="containers"} 3`)
	lacks(t, body, `kind="container_`)
}

func TestMetricsSayWhatCouldNotBeJudged(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	r.store.SetHost("web", "h1")
	dir := t.TempDir()
	r.handler.Metrics, r.svc.Store = true, hostdeploy.NewStore(dir)
	testutil.OK(t, os.MkdirAll(filepath.Join(dir, "web"), 0o700))
	testutil.Write(t, filepath.Join(dir, "web", "damaged"), "x")
	body := r.scrape()
	hasSamples(t, body, `brine_findings_not_judged{source="deploys"} 1`)
	lacks(t, body, `kind="deploy_failed"`)
}
