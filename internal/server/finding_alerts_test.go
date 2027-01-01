//go:build linux || darwin

package server

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

var judgedAt = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

var (
	blogStack = &store.Stack{ID: "blog", Name: "blog", CreatedAt: judgedAt.Add(-30 * 24 * time.Hour)}
	shopStack = &store.Stack{ID: "shop", Name: "shop", Host: "1", CreatedAt: judgedAt.Add(-30 * 24 * time.Hour)}
)

// markers are what a job printed or a container said, which no alert repeats.
const marker = "marker-output-41c8"

func jobRecord(stack *store.Stack, id, actor string, outcome hostdeploy.Outcome, change func(*hostdeploy.Record)) findings.Deploy {
	request, _ := protojson.Marshal(&agentapi.DeployRequest{JobName: "migrate"})
	r := &hostdeploy.Record{RequestID: id, Stack: stack.Name, StackID: stack.ID, Action: hostdeploy.ActionJob, State: hostdeploy.StateRecorded, Request: request,
		Outcome: outcome, Actor: actor, Reason: marker, CreatedAt: judgedAt.Add(-time.Hour), UpdatedAt: judgedAt.Add(-time.Hour)}
	if change != nil {
		change(r)
	}
	at := "local/" + stack.Name
	if stack.Host != "" {
		at = "nas/" + stack.Name
	}
	return findings.Deploy{Stack: at, HostName: "brine-box", Record: r}
}

func jobLeft(id, stack, status string) engine.ContainerInfo {
	return engine.ContainerInfo{ID: id, Name: stack + "-migrate", State: "exited", Status: status, Labels: map[string]string{"dill.job-stack": stack, "dill.job-name": "migrate"}}
}

// healthy are facts in which everything was read and nothing is wrong.
func healthy() findings.Facts {
	return findings.Facts{
		Names:      namesOf{"1": "nas"},
		StacksRead: findings.Done, Stacks: []*store.Stack{blogStack, shopStack},
		ContainersRead: findings.Done, Machine: "brine-box",
		HostsRead: findings.Done, Hosts: []hosts.Host{{ID: "1", Name: "nas", Connected: true}},
		HostContainers: map[string]fleet.Reading{"1": {State: fleet.Known, At: judgedAt}},
		Disks:          map[string]*findings.Disk{"local": {Used: 0.5}, "1": {Used: 0.5}},
		DeploysRead:    findings.Done, BackupsRead: findings.Done,
		PendingAfter: time.Hour,
	}
}

type namesOf map[string]string

func (n namesOf) HostName(id string) string { return n[id] }

func judge(f findings.Facts, held ...string) ([]webhooks.Trouble, func(string) bool) {
	return troublesOf(f, findings.Judge(f, judgedAt), func(st *store.Stack) bool { return slices.Contains(held, st.Name) })
}

func subjects(troubles []webhooks.Trouble) []string {
	var out []string
	for _, t := range troubles {
		out = append(out, t.Subject)
	}
	slices.Sort(out)
	return out
}

var (
	blogID    = webhookStackID(blogStack)
	shopID    = webhookStackID(shopStack)
	blogJob   = "job|" + blogID + "|migrate"
	shopJob   = "job|" + shopID + "|migrate"
	everyKind = []string{"engine", "disk|local", "disk|1", blogJob, shopJob, "backup"}
)

// wrong are facts with each thing that is alerted of.
func wrong() findings.Facts {
	f := healthy()
	f.Disks = map[string]*findings.Disk{"local": {Used: 0.93}, "1": {Used: 0.9}}
	f.Containers = []engine.ContainerInfo{jobLeft("c-blog", "blog", "Exited (1) 1 minute ago")}
	f.Deploys = []findings.Deploy{jobRecord(shopStack, "r-shop", "admin", hostdeploy.OutcomeFailed, nil)}
	f.BackupInterval = time.Hour
	f.Backups = []backup.Record{{At: judgedAt.Add(-3 * time.Hour), Result: backup.Succeeded, Trigger: "schedule"}}
	return f
}

func equal(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s is %q, want %q", what, got, want)
	}
}

func overAll(over func(string) bool) (out []string) {
	for _, s := range everyKind {
		if over(s) {
			out = append(out, s)
		}
	}
	return out
}

func TestTroublesAreOfTheFindingsThatAreAlerted(t *testing.T) {
	t.Parallel()
	got, _ := judge(wrong())
	want := []string{"disk|local", "disk|1", blogJob, shopJob, "backup"}
	slices.Sort(want)
	if !slices.Equal(subjects(got), want) {
		t.Fatal(subjects(got))
	}
	for _, trouble := range got {
		if text := fmt.Sprintf("%+v", trouble); strings.Contains(text, marker) || strings.Contains(text, "Exited") {
			t.Fatal(text)
		}
		switch trouble.Subject {
		case blogJob:
			equal(t, "container", trouble.Container, "c-blog")
		case shopJob:
			equal(t, "request", trouble.Request, "r-shop")
			equal(t, "target", trouble.Target.ID, "host_1")
		case "backup":
			equal(t, "unless", trouble.Unless, "brine-backup")
		case "disk|local":
			equal(t, "state", trouble.State, "disk 93%")
		}
	}

	// A paired host's engine is told with the host, and only this machine's here.
	down := healthy()
	down.ContainersRead, down.Local = findings.Failed, fleet.Reading{Why: fleet.EngineDown}
	got, over := judge(down)
	if !slices.Equal(subjects(got), []string{"engine"}) || got[0].After != 5*time.Minute || over("engine") {
		t.Fatal(got)
	}
	down.Local.Why = fleet.TimedOut
	if got, over = judge(down); len(got) != 0 || over("engine") {
		t.Fatal("a read that timed out says nothing of the engine", got)
	}
}

func TestTroublesAreOverOnlyWhereJudged(t *testing.T) {
	t.Parallel()
	_, over := judge(healthy())
	if got := overAll(over); !slices.Equal(got, everyKind) {
		t.Fatal(got)
	}

	// Nothing was read: nothing is over.
	_, over = judge(findings.Facts{Names: namesOf{}})
	if got := overAll(over); len(got) != 0 {
		t.Fatal(got)
	}

	// Each unread source keeps what is judged by it.
	for name, test := range map[string]struct {
		unread func(*findings.Facts)
		kept   []string
	}{
		"containers": {func(f *findings.Facts) { f.ContainersRead = findings.Unread }, []string{"engine", blogJob}},
		"host":       {func(f *findings.Facts) { f.HostContainers = nil }, []string{shopJob}},
		"silent host": {func(f *findings.Facts) {
			f.Hosts = []hosts.Host{{ID: "1", Name: "nas"}}
		}, []string{"disk|1", shopJob}},
		"disk":        {func(f *findings.Facts) { f.Disks = nil }, []string{"disk|local", "disk|1"}},
		"records":     {func(f *findings.Facts) { f.DeploysRead = findings.Failed }, []string{blogJob, shopJob}},
		"own backups": {func(f *findings.Facts) { f.BackupsRead = findings.Unread }, []string{"backup"}},
		"disk at 88%": {func(f *findings.Facts) { f.Disks["local"] = &findings.Disk{Used: 0.88} }, []string{"disk|local"}},
	} {
		f := healthy()
		test.unread(&f)
		_, over := judge(f)
		var want []string
		for _, s := range everyKind {
			if !slices.Contains(test.kept, s) {
				want = append(want, s)
			}
		}
		if got := overAll(over); !slices.Equal(got, want) {
			t.Errorf("%s: over %v, want %v", name, got, want)
		}
	}
	f := healthy()
	f.Disks["local"] = &findings.Disk{Used: 0.879}
	if _, over = judge(f); !over("disk|local") {
		t.Fatal("a disk below 88% is over")
	}

	// What is gone is over, unless it may only be unreadable.
	f = healthy()
	f.Stacks, f.Hosts, f.HostContainers, f.Disks = nil, nil, nil, nil
	_, over = judge(f)
	if !over(blogJob) || !over("disk|1") || over("disk|local") {
		t.Fatal("gone")
	}
	f.Unreadable = []store.UnreadableStack{{Name: "blog"}}
	if _, over = judge(f); over(blogJob) {
		t.Fatal("an unreadable stack is taken as gone")
	}
}

// While a request is open on a stack, or it is moved, its job is
// neither told nor over.
func TestTroublesOfAHeldStackAreNotTold(t *testing.T) {
	t.Parallel()
	got, _ := judge(wrong(), "blog", "shop")
	want := []string{"disk|local", "disk|1", "backup"}
	slices.Sort(want)
	if !slices.Equal(subjects(got), want) {
		t.Fatal(subjects(got))
	}
	_, over := judge(healthy(), "blog", "shop")
	for _, s := range []string{blogJob, shopJob} {
		if over(s) {
			t.Fatal("over while held:", s)
		}
	}
}

func TestAJobsRunThatIsNotToBeToldIsQuiet(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		record findings.Deploy
		quiet  bool
		state  string
	}{
		"failed":  {jobRecord(blogStack, "r1", "admin", hostdeploy.OutcomeFailed, nil), false, "failed"},
		"unknown": {jobRecord(blogStack, "r1", "admin", hostdeploy.OutcomeUnknown, nil), false, "unknown"},
		"acknowledged": {jobRecord(blogStack, "r1", "admin", hostdeploy.OutcomeUnknown, func(r *hostdeploy.Record) { r.Acknowledged = true }),
			true, "unknown"},
		"cancelled": {jobRecord(blogStack, "r1", "admin", hostdeploy.OutcomeCancelled, nil), true, "failed"},
		"a backup":  {jobRecord(blogStack, "r1", deploys.BackupActor, hostdeploy.OutcomeFailed, nil), true, "failed"},
	} {
		f := healthy()
		f.Deploys = []findings.Deploy{test.record}
		got, _ := judge(f)
		if len(got) != 1 || got[0].Quiet != test.quiet || got[0].State != test.state {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A job that runs badly has not failed, and one that succeeded is over.
	f := healthy()
	f.Deploys = []findings.Deploy{jobRecord(blogStack, "r1", "admin", hostdeploy.OutcomeSucceeded, nil)}
	f.Containers = []engine.ContainerInfo{jobLeft("c1", "blog", "Exited (0) 1 minute ago")}
	if got, over := judge(f); len(got) != 0 || !over(blogJob) {
		t.Fatal(got)
	}
}

func (e *jobEngine) InspectContainer(_ context.Context, id string) (*engine.ContainerInfo, error) {
	return &engine.ContainerInfo{ID: id, State: "exited"}, nil
}

type jobEngine struct {
	engine.Engine
	down bool
}

func (e *jobEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	if e.down {
		return nil, fmt.Errorf("list: %w", cerrdefs.ErrUnavailable)
	}
	return []engine.ContainerInfo{jobLeft("c1", "blog", "Exited (1) 1 minute ago")}, nil
}

// The alerts judge the reading that the sampler made, and only for a
// destination that wants them.
func TestAlertsJudgeWhatIsHeld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := webhookDeps(t)
	runtime := &jobEngine{}
	runner := dill.New()
	runner.Engine, runner.Socket = "docker", filepath.Join(t.TempDir(), "not-an-engine.sock")
	d.Agent = agent.NewLocalAgent(runtime, runner)
	_, err := d.Stacks.Create("blog", "")
	testutil.OK(t, err)
	s := newServer(t, d)

	destination, err := s.webhooks.SaveAlertDestination(ctx, webhooks.AlertInput{Kind: webhooks.AlertNtfy, Address: "https://ntfy.example.invalid/topic", Kinds: []string{"deploy_failed"}})
	testutil.OK(t, err)
	judged := func(waiting int) {
		t.Helper()
		testutil.OK(t, s.judgeAlerts(ctx))
		list, err := s.webhooks.AlertDestinations(ctx)
		testutil.OK(t, err)
		if list[0].Waiting != waiting {
			t.Fatalf("%d alerts wait, want %d", list[0].Waiting, waiting)
		}
	}
	// Nothing was read yet, so nothing is said of the engine or its containers.
	if facts, _ := s.web.HeldFindings(ctx); facts.ContainersRead != findings.Unread {
		t.Fatal("read for the alerts", facts.ContainersRead)
	}
	testutil.OK(t, s.sampleLocalRuntime(ctx))
	judged(0)
	_, err = s.webhooks.SaveAlertDestination(ctx, webhooks.AlertInput{ID: destination.ID, Kinds: []string{"job_failed"}})
	testutil.OK(t, err)

	// A request that is open holds the job back.
	stacks, err := s.Stacks.List()
	testutil.OK(t, err)
	open := jobRecord(stacks[0], strings.Repeat("a", 32), "admin", "", func(r *hostdeploy.Record) {
		r.Host, r.State, r.CreatedAt, r.UpdatedAt = hostdeploy.LocalHost, hostdeploy.StateSending, time.Now(), time.Now()
	}).Record
	testutil.OK(t, s.deploys.Requests.Store.Save(open))
	if !s.deploys.Requests.Occupied(stacks[0].ID, stacks[0].CreatedAt) {
		t.Fatal("the request is not open")
	}
	judged(0)
	open.State, open.Outcome = hostdeploy.StateRecorded, hostdeploy.OutcomeFailed
	testutil.OK(t, s.deploys.Requests.Store.Save(open))
	judged(1)
	judged(1)

	runtime.down = true
	if err := s.sampleLocalRuntime(ctx); err == nil {
		t.Fatal("sampled a stopped engine")
	}
	facts, result := s.web.HeldFindings(ctx)
	troubles, _ := troublesOf(facts, result, func(*store.Stack) bool { return false })
	if !slices.Contains(subjects(troubles), "engine") {
		t.Fatal("the stopped engine is not judged", subjects(troubles), facts.ContainersRead, facts.Local.Why)
	}
}

// A stack told not now for a day is alerted of without what its services said,
// and is over only once the records are read and it is no longer found.
func TestANotNowForADayIsAlerted(t *testing.T) {
	t.Parallel()
	f := healthy()
	result, err := protojson.Marshal(&agentapi.DeployResult{NotNow: []*agentapi.NotNow{{Service: "web", Job: "idle", Said: marker}}})
	testutil.OK(t, err)
	f.Deploys = []findings.Deploy{jobRecord(blogStack, "r1", "webhooks", hostdeploy.OutcomeDeclined, func(r *hostdeploy.Record) {
		r.Action, r.PlannedBy, r.Reason = hostdeploy.ActionRestart, hostdeploy.AutomaticPlanner, host.ReasonNotNow
		r.Result, r.NotNowSince = result, judgedAt.Add(-25*time.Hour)
	})}
	got, _ := judge(f)
	subject := "notnow|" + blogID
	if !slices.Equal(subjects(got), []string{subject}) || got[0].State != "web has said not now for a day" || strings.Contains(fmt.Sprintf("%+v", got), marker) {
		t.Fatalf("%+v", got)
	}
	if _, over := judge(healthy()); !over(subject) {
		t.Error("gone ahead, and not over")
	}
	unread := healthy()
	unread.DeploysRead = findings.Failed
	if _, over := judge(unread); over(subject) {
		t.Error("over though the records were not read")
	}
	if _, over := judge(healthy(), "blog"); over(subject) {
		t.Error("over while a request is at work")
	}
}
