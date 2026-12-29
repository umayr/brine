package findings

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

var now = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// summarize is "severity:name:word" of each finding, sorted: their order says
// nothing.
func summarize(found []Finding) []string {
	out := make([]string, len(found))
	for i, f := range found {
		out[i] = string(f.Severity) + ":" + f.Subject.Name + ":" + f.Word
	}
	slices.Sort(out)
	return out
}

func runningRows(n int) []engine.ContainerInfo {
	return slices.Repeat([]engine.ContainerInfo{{ID: "1", Name: "web", State: "running", Status: "Up"}}, n)
}

func deployAt(stack, host string, action hostdeploy.Action, outcome hostdeploy.Outcome, age time.Duration) Deploy {
	sent := now.Add(-age)
	rec := &hostdeploy.Record{RequestID: "0123456789abcdef0123456789abcdef", Stack: stack, StackID: store.StackID(stack), Host: "h", Action: action, Actor: "admin",
		CreatedAt: sent.Add(-time.Minute), SentAt: &sent, UpdatedAt: sent.Add(time.Second), State: hostdeploy.StateRecorded, Outcome: outcome}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	return Deploy{Stack: "local/" + stack, HostName: host, Record: rec}
}

// A finding says what it is of in words for programs, and what was not read is
// said.
func TestJudgeSaysWhatAndWhatIsNotKnown(t *testing.T) {
	t.Parallel()
	stacks := []*store.Stack{{ID: "id-media", Name: "media"}, {ID: "id-shop", Name: "shop", Host: "h1"}}
	got := Judge(Facts{StacksRead: Done, Stacks: stacks, ContainersRead: Done, Containers: []engine.ContainerInfo{
		{ID: "c1", Name: "media-web-1", Stack: "media", State: "exited", Status: "Exited (1) 2 hours ago"}},
		HostsRead: Done, Hosts: []hosts.Host{{ID: "h1", Name: "alpha", LastSeen: now}}, BackupsRead: Failed,
		Disks: map[string]*Disk{hostdeploy.LocalHost: {Used: 0.5, At: now}}}, now)

	want := Subject{Name: "media", Host: "local", Stack: "local/media", StackName: "media", StackID: "id-media", Service: "web", Container: "c1"}
	i := slices.IndexFunc(got.Findings, func(f Finding) bool { return f.Kind == ContainerCrashed })
	if i < 0 || got.Findings[i].Subject != want || got.Findings[i].Word != "web crashed" || got.Findings[i].Ended != "2 hours ago" {
		t.Errorf("crashed: %+v", got.Findings)
	}
	i = slices.IndexFunc(got.Findings, func(f Finding) bool { return f.Kind == HostNotConnected })
	if i < 0 || got.Findings[i].Subject.Host != "h1" || got.Findings[i].SinceIs != LastSeen {
		t.Errorf("host: %+v", got.Findings)
	}
	for _, not := range []NotJudged{
		{Source: SourceBackups, Failed: true}, {Source: SourceDeploys}, {Source: SourceAudit},
		{Source: SourceContainers, Host: "h1", HostName: "alpha"}, {Source: SourceDisk, Host: "h1", HostName: "alpha"},
	} {
		if !slices.Contains(got.NotJudged, not) {
			t.Errorf("%+v is not said to be unjudged: %+v", not, got.NotJudged)
		}
	}
	for _, not := range got.NotJudged {
		if not.Source == SourceStacks || not.Source == SourceHosts || not.Host == hostdeploy.LocalHost {
			t.Errorf("%+v was read", not)
		}
	}
	// Facts that say nothing was read find nothing, and say so of every source.
	empty := Judge(Facts{}, now)
	if len(empty.Findings) != 0 {
		t.Errorf("of nothing: %+v", empty.Findings)
	}
	for _, source := range []Source{SourceStacks, SourceContainers, SourceHosts, SourceDisk, SourceDeploys, SourceAutoDeploys, SourceWaiting, SourceMoves,
		SourceStackBackups, SourceTriggers, SourceDeliveries, SourceAlerts, SourceBackups, SourceAudit} {
		if !slices.ContainsFunc(empty.NotJudged, func(n NotJudged) bool { return n.Source == source }) {
			t.Errorf("%s is left out of what was not read", source)
		}
	}
}

func TestJudge(t *testing.T) {
	t.Parallel()
	stack := func(name string) *store.Stack { return &store.Stack{ID: store.StackID(name), Name: name} }
	unhealthy := "unhealthy"
	syncedAt := now.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		in   Facts
		want []string
	}{
		{name: "nothing observed is calm", in: Facts{}},
		{
			name: "a host with more containers than are observed",
			in:   Facts{Observing: true, LocalName: "This machine", Containers: runningRows(webhooks.MaxObserved), Hosts: []hosts.Host{{ID: "h1", Name: "nas", Connected: true}}, HostContainers: map[string]fleet.Reading{"h1": {State: fleet.Known, Containers: runningRows(webhooks.MaxObserved + 1)}}},
			want: []string{"unknown:nas:Containers are not observed"},
		},
		{
			name: "healthy running containers are not flagged",
			in:   Facts{Stacks: []*store.Stack{stack("a")}, Containers: []engine.ContainerInfo{{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "a"}}},
		},
		{
			name: "unmanaged exited 0 is a finished job, not a problem",
			in: Facts{Containers: []engine.ContainerInfo{
				{ID: "1", Name: "job", State: "exited", Status: "Exited (0) 2 hours ago"}}},
		},
		{
			name: "unmanaged exited non-zero, dead, restarting and unhealthy are flagged, each at its own severity",
			in: Facts{Containers: []engine.ContainerInfo{
				{ID: "1", Name: "crashed", State: "exited", Status: "Exited (1) 1 hour ago"},
				{ID: "2", Name: "gone", State: "dead", Status: "Dead"},
				{ID: "3", Name: "loop", State: "restarting", Status: "Restarting (1) 4 seconds ago"},
				{ID: "4", Name: "sick", State: "running", Status: "Up 1 hour (unhealthy)", HealthStatus: &unhealthy},
			}},
			want: []string{"err:crashed:crashed", "err:gone:crashed", "warn:loop:restarting", "warn:sick:unhealthy"},
		},
		{
			name: "an exit with no reported code is unknown, never failed or fine",
			in:   Facts{Containers: []engine.ContainerInfo{{ID: "1", Name: "odd", State: "exited", Status: "Exited"}}},
			want: []string{"unknown:odd:unknown"},
		},
		{
			name: "managed containers roll up into one stack item at the worst severity",
			in: Facts{Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "media"},
				{ID: "2", Name: "indexer", State: "exited", Status: "Exited (137) 18 minutes ago", Stack: "media"},
				{ID: "3", Name: "cache", State: "restarting", Status: "Restarting", Stack: "media"},
			}},
			want: []string{"err:media:2 down"},
		},
		{
			name: "a kill is wrong unless it was the end of a stop",
			in: Facts{Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "wealthfolio-old", State: "exited", Status: "Exited (137) 3 hours ago", Killed: engine.KilledByStop},
				{ID: "2", Name: "asked", State: "exited", Status: "Exited (143) 3 hours ago"},
				{ID: "3", Name: "stray", State: "exited", Status: "Exited (137) 3 hours ago"},
				{ID: "4", Name: "big", State: "exited", Status: "Exited (137) 3 hours ago", Killed: engine.KilledByMemory},
				{ID: "5", Name: "jellyfin", State: "exited", Status: "Exited (137) 3 hours ago", Stack: "media", Killed: engine.KilledByStop}}},
			want: []string{"err:big:crashed", "err:stray:killed"},
		},
		{
			name: "another tool's crash is told for a week, and longer when its time is not known",
			in: Facts{Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "six", State: "exited", Status: "Exited (1) 6 days ago"},
				{ID: "2", Name: "seven", State: "exited", Status: "Exited (1) 7 days ago"},
				{ID: "3", Name: "killed", State: "exited", Status: "Exited (137) 2 weeks ago"},
				{ID: "4", Name: "gone", State: "dead", Status: "Dead"},
				{ID: "5", Name: "untimed", State: "exited", Status: "Exited (1) 292 years ago"},
				{ID: "6", Name: "codeless", State: "exited", Status: "Exited"},
				{ID: "7", Name: "job", State: "exited", Status: "Exited (1) 3 weeks ago", Labels: map[string]string{"dill.job-stack": "byhand", "dill.job-name": "dump"}},
				{ID: "8", Name: "jellyfin", State: "exited", Status: "Exited (1) 3 weeks ago", Stack: "media"}}},
			want: []string{"err:gone:crashed", "err:media:jellyfin crashed", "err:six:crashed", "err:untimed:crashed", "unknown:codeless:unknown"},
		},
		{
			name: "while Brine's stacks cannot be read, no container is said to be another's",
			in: Facts{StacksRead: Failed, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "old", State: "exited", Status: "Exited (1) 3 weeks ago"}}},
			want: []string{"err:Stacks:Inventory unavailable", "err:old:crashed"},
		},
		{
			name: "a managed stack that was stopped is no news",
			in: Facts{Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "jellyfin", State: "exited", Status: "Exited (0) 2 hours ago", Stack: "media"}}},
			want: []string{},
		},
		{
			name: "a container whose stack is not registered stays its own item",
			in: Facts{Stacks: []*store.Stack{stack("a")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "stray", State: "exited", Status: "Exited (2) 1 hour ago", Stack: "gone"}}},
			want: []string{"err:stray:crashed"},
		},
		{
			name: "containers that were not read are not known, and no item is made of them",
			in: Facts{Machine: "nas", ContainersRead: Failed, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "ghost", State: "dead"}}},
			want: []string{"unknown:nas:Containers not read"},
		},
		{
			name: "an engine that does not answer is wrong, as a paired host's is",
			in:   Facts{Machine: "nas", ContainersRead: Failed, Local: fleet.Reading{Why: fleet.EngineDown}},
			want: []string{"err:nas:Engine unavailable"},
		},
		{
			name: "a read that timed out is not known",
			in:   Facts{Machine: "nas", ContainersRead: Failed, Local: fleet.Reading{Why: fleet.TimedOut}},
			want: []string{"unknown:nas:Containers not read"},
		},
		{
			name: "every inventory failure is its own error",
			in:   Facts{Machine: "nas", StacksRead: Failed, ContainersRead: Failed},
			want: []string{"err:Stacks:Inventory unavailable", "unknown:nas:Containers not read"},
		},
		{
			name: "git sync errors are warnings carrying the reported text",
			in: Facts{Stacks: []*store.Stack{
				{ID: "app", Name: "app", Git: &store.GitSource{SyncError: "authentication required", LastSyncAt: &syncedAt}}, {ID: "ok", Name: "ok", Git: &store.GitSource{}}}},
			want: []string{"warn:app:Git sync failed"},
		},
		{
			name: "only the latest deploy record per stack counts; error and unknown stay separate",
			in: Facts{PendingAfter: 10 * time.Minute, Deploys: []Deploy{
				deployAt("a", "this machine", "up", "failed", 3*time.Hour),
				deployAt("a", "this machine", "up", "succeeded", 2*time.Hour), // later success clears it
				deployAt("b", "this machine", "up", "failed", time.Hour),
				deployAt("c", "this machine", "up", "unknown", time.Hour),
			}},
			want: []string{"err:b:Deploy failed", "unknown:c:Deploy outcome unknown"},
		},
		{
			name: "a request without an outcome is unknown only once it is overdue",
			in: Facts{PendingAfter: 10 * time.Minute, Deploys: []Deploy{
				deployAt("fresh", "this machine", "up", "", time.Minute),
				deployAt("stale", "this machine", "up", "", time.Hour),
			}},
			want: []string{"unknown:stale:Deploy outcome unknown"},
		},
		{
			name: "webhooks: exhausted and retrying are warnings; delivered and fresh pending are silent",
			in: Facts{Deliveries: []Delivery{
				{Endpoint: "release", Status: "exhausted", Attempts: 8, HTTPStatus: 503, At: now},
				{Endpoint: "chat", Status: "pending", Attempts: 2, ErrorCategory: "timeout", At: now},
				{Endpoint: "audit", Status: "pending", At: now},
				{Endpoint: "ops", Status: "delivered", At: now},
				{Endpoint: "old", Status: "exhausted", Attempts: 8, At: now.Add(-time.Hour)},
				{Endpoint: "old", Status: "delivered", At: now},
			}},
			want: []string{"warn:release:Webhook delivery failed", "warn:chat:Webhook retrying"},
		},
		{
			name: "unreadable recorded outcomes are unknown, not silently fine",
			in:   Facts{DeploysRead: Failed, DeliveriesRead: Failed},
			want: []string{"unknown:Deploy records:Unavailable", "unknown:Webhook delivery history:Unavailable"},
		},
		{
			name: "a healthy audit log is not flagged",
			in:   Facts{Audit: &audit.Status{State: audit.StateOK, Used: 1, Max: 100}},
			want: nil,
		},
		{
			name: "audit log unreadable is unknown, not empty",
			in:   Facts{Audit: &audit.Status{State: audit.StateUnavailable, Reason: "The audit log is damaged or unreadable."}},
			want: []string{"unknown:Audit log:Unavailable"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarize(Judge(tc.in, now).Findings)
			slices.Sort(tc.want)
			if len(tc.want) == 0 && len(got) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("items\n got %v\nwant %v", got, tc.want)
			}
		})
	}
}

// While the stacks cannot be read, no container is said to be another tool's.
func TestJudgeUnreadStacksCallNoContainerAnothers(t *testing.T) {
	t.Parallel()
	crashed := []engine.ContainerInfo{{ID: "1", Name: "db", State: "exited", Status: "Exited (1) now", Stack: "shop"}}
	for name, in := range map[string]Facts{
		"no stack could be listed":    {StacksRead: Failed, Containers: crashed},
		"the stack's data is damaged": {Unreadable: []store.UnreadableStack{{Name: "shop"}}, Containers: crashed},
	} {
		for _, item := range Judge(in, now).Findings {
			if item.Other {
				t.Errorf("%s: %+v", name, item)
			}
		}
	}
}

// An update that left containers set aside is one finding, unless Brine's own
// request on the stack is still running: that is the update at work.
func TestJudgeInterruptedUpdate(t *testing.T) {
	t.Parallel()
	facts := Facts{PendingAfter: time.Minute, Stacks: []*store.Stack{{ID: "web", Name: "web"}},
		Containers: []engine.ContainerInfo{{Name: "web-app.dill-previous", Stack: "web"}}}
	items := Judge(facts, now).Findings
	if len(items) != 1 || items[0].Kind != ContainersSetAside || items[0].Count != 1 {
		t.Fatalf("%+v", items)
	}
	sent := now.Add(-time.Second)
	facts.Deploys = []Deploy{{Stack: "local/web", Record: &hostdeploy.Record{Outcome: hostdeploy.OutcomeRunning, SentAt: &sent}}}
	if items := Judge(facts, now).Findings; len(items) != 0 {
		t.Fatalf("a running update is not interrupted: %+v", items)
	}
}

// An unhealthy container's reason says so whether the engine put the health
// in Status (Docker) or reported it apart (Podman), and says it once.
func TestProblemCarriesTheHealth(t *testing.T) {
	t.Parallel()
	unhealthy := "unhealthy"
	for status, want := range map[string]string{
		"Up 42 seconds":             "Up 42 seconds (unhealthy)",
		"Up 21 seconds (unhealthy)": "Up 21 seconds (unhealthy)",
	} {
		p, ok := problemOf(engine.ContainerInfo{Name: "api", State: "running", Status: status, HealthStatus: &unhealthy})
		if !ok || p.Label != "Unhealthy" || p.Status != want {
			t.Errorf("%q: %+v", status, p)
		}
	}
}

func TestProblemCarriesTheRestartCount(t *testing.T) {
	t.Parallel()
	five, zero, one := uint64(5), uint64(0), uint64(1)
	loop := engine.ContainerInfo{ID: "a", Name: "api", State: "restarting", Status: "Restarting (1) 5 seconds ago", Stack: "s"}
	for _, tc := range []struct {
		count *uint64
		want  string
	}{
		{nil, "Restarting (1) 5 seconds ago"},
		{&zero, "Restarting (1) 5 seconds ago"},
		{&one, "Restarting (1) 5 seconds ago · restarted 1 time"},
		{&five, "Restarting (1) 5 seconds ago · restarted 5 times"},
	} {
		c := loop
		c.RestartCount = tc.count
		p, ok := problemOf(c)
		if !ok || p.Status != tc.want {
			t.Errorf("count %v: %q (%v), want %q", tc.count, p.Status, ok, tc.want)
		}
	}
	// A running container that restarted in the past is not a new problem.
	if _, ok := problemOf(engine.ContainerInfo{ID: "b", Name: "web", State: "running", Status: "Up 3 hours", RestartCount: &five}); ok {
		t.Error("a past restart count alone must not raise attention")
	}
}

func TestJudgeTriggers(t *testing.T) {
	t.Parallel()
	items := Judge(Facts{Triggers: []webhooks.Trigger{
		{Name: "past", ExpiresAt: now.Add(-time.Hour)},
		{Name: "later", ExpiresAt: now.Add(time.Hour)},
		{Name: "forever", NoEndDate: true},
	}}, now).Findings
	if len(items) != 1 || items[0].Subject.Name != "past" || items[0].Kind != TriggerExpired {
		t.Fatalf("%+v", items)
	}
	items = Judge(Facts{TriggersRead: Failed}, now).Findings
	if len(items) != 1 || items[0].Severity != Unknown {
		t.Fatalf("%+v", items)
	}
}

func TestJudgeSaysStorageIsFailing(t *testing.T) {
	t.Parallel()
	for health, want := range map[webhooks.Health]int{
		{Incoming: "running", Delivery: "running"}: 0,
		{Incoming: "failing", Delivery: "running"}: 1,
		{Incoming: "failing", Delivery: "failing"}: 2,
		// Unreadable triggers do not hide it.
		{Incoming: "failing"}: 1,
	} {
		items := Judge(Facts{Automation: health}, now).Findings
		if len(items) != want {
			t.Errorf("%+v: %+v", health, items)
		}
	}
	if items := Judge(Facts{Automation: webhooks.Health{Incoming: "failing"}, TriggersRead: Failed}, now).Findings; len(items) != 2 {
		t.Errorf("%+v", items)
	}
}

func TestJudgeBackups(t *testing.T) {
	t.Parallel()
	day := 24 * time.Hour
	rec := func(ago time.Duration, trigger, result string) backup.Record {
		return backup.Record{At: now.Add(-ago), Trigger: trigger, Result: result, Reason: "synthetic reason"}
	}
	for _, tc := range []struct {
		name string
		in   Facts
		want []string
	}{
		{"fresh success is silent", Facts{BackupInterval: day, Backups: []backup.Record{rec(time.Hour, "schedule", backup.Succeeded)}}, nil},
		{"no history is silent", Facts{BackupInterval: day}, nil},
		{"manual only is never overdue", Facts{Backups: []backup.Record{rec(30*day, "manual", backup.Succeeded)}}, nil},
		{"within twice the interval", Facts{BackupInterval: day, Backups: []backup.Record{rec(47*time.Hour, "schedule", backup.Succeeded)}}, nil},
		{"older than twice the interval", Facts{BackupInterval: day, Backups: []backup.Record{rec(49*time.Hour, "schedule", backup.Succeeded)}}, []string{"warn:Backups:Backup overdue"}},
		{"scheduled failure", Facts{BackupInterval: day, Backups: []backup.Record{rec(5*time.Hour, "schedule", backup.Succeeded), rec(time.Hour, "schedule", backup.Failed)}}, []string{"err:Scheduled backup:Backup failed"}},
		{"later manual success clears a scheduled failure", Facts{BackupInterval: day, Backups: []backup.Record{rec(2*time.Hour, "schedule", backup.Failed), rec(time.Hour, "manual", backup.Succeeded)}}, nil},
		{"scheduled failure stays after a later manual failure", Facts{BackupInterval: day, Backups: []backup.Record{rec(5*time.Hour, "schedule", backup.Failed), rec(time.Hour, "manual", backup.Failed)}}, []string{"err:Scheduled backup:Backup failed"}},
		{"scheduled failure with no success at all", Facts{BackupInterval: day, Backups: []backup.Record{rec(time.Hour, "schedule", backup.Failed)}}, []string{"err:Scheduled backup:Backup failed"}},
		{"exactly twice the interval is not overdue", Facts{BackupInterval: day, Backups: []backup.Record{rec(2*day, "schedule", backup.Succeeded)}}, nil},
		{"one second past twice the interval is overdue", Facts{BackupInterval: day, Backups: []backup.Record{rec(2*day+time.Second, "schedule", backup.Succeeded)}}, []string{"warn:Backups:Backup overdue"}},
		{"manual failure is not a scheduled failure", Facts{BackupInterval: day, Backups: []backup.Record{rec(2*time.Hour, "schedule", backup.Succeeded), rec(time.Hour, "manual", backup.Failed)}}, nil},
		{"failed and overdue", Facts{BackupInterval: day, Backups: []backup.Record{rec(60*time.Hour, "schedule", backup.Succeeded), rec(time.Hour, "schedule", backup.Failed)}}, []string{"err:Scheduled backup:Backup failed", "warn:Backups:Backup overdue"}},
		{"unreadable history is unknown", Facts{BackupInterval: day, BackupsRead: Failed}, []string{"unknown:Backup history:Unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarize(Judge(tc.in, now).Findings)
			slices.Sort(tc.want)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestJudgeStackBackups(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 10, 0, 0, 0, 0, time.UTC)
	run := func(status webhooks.RequestStatus, outcome webhooks.Outcome, age time.Duration) *webhooks.IncomingRequest {
		return &webhooks.IncomingRequest{Status: status, Outcome: outcome, CreatedAt: now.Add(-age)}
	}
	for name, tc := range map[string]struct {
		last *webhooks.IncomingRequest
		age  time.Duration // of the schedule
		kind string
	}{
		"new":               {nil, time.Hour, ""},
		"never ran":         {nil, 48 * time.Hour, "No backup recorded"},
		"fresh":             {run("completed", "success", time.Hour), 48 * time.Hour, ""},
		"old":               {run("completed", "success", 37*time.Hour), 48 * time.Hour, "Backup overdue"},
		"failed":            {run("completed", "failure", time.Hour), time.Hour, "Backup failed"},
		"refused":           {run("rejected", "", time.Hour), time.Hour, "Backup did not run"},
		"skipped":           {run("cancelled", "", time.Hour), time.Hour, "Backup skipped"},
		"unknown":           {run("unknown", "unknown", time.Hour), time.Hour, "Backup outcome unknown"},
		"inspected":         {run("resolved", "unknown", time.Hour), time.Hour, "Backup outcome unknown"},
		"completed no word": {run("completed", "", time.Hour), time.Hour, "Backup outcome unknown"},
		"running":           {run("running", "", time.Minute), time.Hour, ""},
	} {
		b := StackBackup{Stack: "web", Last: tc.last, Schedule: webhooks.Trigger{Enabled: true, Job: "backup", MaxAgeHours: 36, CreatedAt: now.Add(-tc.age)}}
		items := Judge(Facts{StackBackups: []StackBackup{b}}, now).Findings
		got := ""
		if len(items) > 0 {
			got = items[0].Word
		}
		if got != tc.kind {
			t.Errorf("%s: %q, want %q", name, got, tc.kind)
		}
	}
	if items := Judge(Facts{StackBackupsRead: Failed}, now).Findings; len(items) != 1 || items[0].Severity != Unknown {
		t.Fatal(items)
	}
}
