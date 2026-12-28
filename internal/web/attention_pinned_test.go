package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// What Needs attention, the Dashboard and the pill show is pinned here, as
// rendered, for every kind of item and for sources that were not read. The
// files under testdata are what a person saw: they are not edited to make a
// change of code pass. BRINE_PIN=1 writes them anew, for a change that means to
// change what is shown.

var (
	pinSVG   = regexp.MustCompile(`(?s)<svg.*?</svg>`)
	pinClass = regexp.MustCompile(` class="[^"]*"`)
	pinSpace = regexp.MustCompile(`\s+`)
)

// condense keeps a fragment's words, links and data attributes, one item to a
// line.
func condense(html string) string {
	html = pinClass.ReplaceAllString(pinSVG.ReplaceAllString(html, ""), "")
	html = pinSpace.ReplaceAllString(html, " ")
	html = strings.ReplaceAll(html, `role="listitem"`, "\nrole=\"listitem\"")
	return strings.TrimSpace(strings.ReplaceAll(html, "<h2", "\n<h2")) + "\n"
}

func pinned(t *testing.T, file, got string) {
	t.Helper()
	path := filepath.Join("testdata", file)
	if os.Getenv("BRINE_PIN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got == string(want) {
		return
	}
	a, b := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	for i := range max(len(a), len(b)) {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			t.Fatalf("%s differs at line %d:\n got %s\nwant %s", path, i+1, x, y)
		}
	}
}

// showPinned is the queue as the three places show it.
func showPinned(t *testing.T, h *Handler, items []attentionItem) string {
	t.Helper()
	items = slices.Clone(items)
	var others []attentionItem
	for _, item := range items {
		if item.Other {
			others = append(others, item)
		}
	}
	items = slices.DeleteFunc(items, func(i attentionItem) bool { return i.Other })
	render := func(name string, data any) string {
		w := httptest.NewRecorder()
		h.home.render(w, name, data)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		return condense(w.Body.String())
	}
	alerts, more, _, needs, waits := dashboardNews(items, nil, false, may{})
	return "-- needs attention\n" + render("attention-queue", attentionQueue{Items: items, Others: others}) +
		fmt.Sprintf("-- dashboard: %d need, %d wait, %d more\n", needs, waits, more) +
		render("dashboard-body", dashboardView{Alerts: alerts, MoreAlerts: more, OtherAlerts: others}) +
		"-- pill\n" + render("attention-pill", struct {
		Count int
		Level string
	}{len(items), highestLevel(items)})
}

var pinNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return pinNow.Add(-d) }

// pinRecord is a request sent to the host of stack d ago.
func pinRecord(stack, host string, action hostdeploy.Action, outcome hostdeploy.Outcome, d time.Duration, id byte) findings.Deploy {
	sent := ago(d)
	rec := &hostdeploy.Record{RequestID: strings.Repeat(string(id), 32), Stack: stack, StackID: store.StackID(stack), Host: "local", Action: action, Actor: "admin",
		CreatedAt: sent.Add(-time.Minute), SentAt: &sent, UpdatedAt: sent.Add(time.Second), State: hostdeploy.StateRecorded, Outcome: outcome}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	return findings.Deploy{Stack: "local/" + stack, HostName: "This machine", Record: rec}
}

func pinContainer(id, name, stack, state, status string) engine.ContainerInfo {
	return engine.ContainerInfo{ID: id, Name: name, Stack: stack, State: state, Status: status}
}

// pinned cases are facts for every kind of item.
func pinnedEverything() attentionInput {
	unhealthy, restarts := "unhealthy", uint64(4)
	synced := ago(3 * time.Hour)
	names := map[string]string{"h1": "alpha", "h2": "bravo"}
	stack := func(name, host string) *store.Stack {
		return &store.Stack{ID: store.StackID(name), Name: name, Host: host}
	}
	git := stack("web", "")
	git.Git = &store.GitSource{SyncError: "fetch https://user:secret@example.test/r.git: authentication required", LastSyncAt: &synced}

	sick := pinContainer("m3", "media-indexer-1", "media", "running", "Up 2 hours")
	sick.HealthStatus = &unhealthy
	loop := pinContainer("m4", "media-cache-1", "media", "restarting", "Restarting (1) 4 seconds ago")
	loop.RestartCount = &restarts
	job := func(id, stack, name string) engine.ContainerInfo {
		c := pinContainer(id, "dill-job-"+id, "", "exited", "Exited (1) 2 minutes ago")
		c.Labels = map[string]string{"dill.job-stack": stack, "dill.job-name": name}
		return c
	}
	containers := []engine.ContainerInfo{
		pinContainer("m1", "media-web-1", "media", "running", "Up 2 hours"),
		pinContainer("m2", "media-db-1", "media", "exited", "Exited (1) 18 minutes ago"),
		sick, loop,
		pinContainer("s1", "solo-app-1", "solo", "exited", "Exited (137) 3 hours ago"),
		pinContainer("u1", "odd-app-1", "odd", "exited", "Exited"),
		pinContainer("a1", "aside-app-1.dill-previous", "aside", "exited", "Exited (0) 1 hour ago"),
		pinContainer("x1", "stray", "", "exited", "Exited (2) 1 hour ago"),
		pinContainer("x/2", "gone-web-1", "gone", "dead", "Dead"),
		pinContainer("x3", "old", "", "exited", "Exited (1) 3 weeks ago"),
		job("j1", "web", "migrate"), job("j2", "web", "init"),
	}
	var manyNames []string
	for i := range 6 + 2 {
		manyNames = append(manyNames, fmt.Sprintf("many-w-%d", i+1))
		containers = append(containers, pinContainer(fmt.Sprint("n", i), manyNames[i], "many", "exited", "Exited (1) 5 minutes ago"))
	}

	described := func(id string) *agentapi.DescribeResponse {
		return &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: id}}
	}
	host := func(id, name string, connected bool) hosts.Host {
		return hosts.Host{ID: id, Name: name, Connected: connected, Description: described("e-" + id), LastSeen: ago(time.Hour)}
	}
	refused := host("h3", "refused", true)
	refused.Refused = "Its agent runs another version."
	noUpgrade := host("h4", "upfail", true)
	noUpgrade.Refused, noUpgrade.UpgradeFailed = "Its agent runs another version.", "The upgrade did not end."
	off := host("h5", "off", false)
	old := host("h6", "old", true)
	old.Description = &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Refused: "Docker 25 is too old"}}
	noEngine := host("h7", "noengine", true)
	noEngine.Description = &agentapi.DescribeResponse{}
	noID := host("h8", "noid", true)
	noID.Description = described("")
	upgrading := host("h9", "upgrading", false)
	upgrading.Upgrading = "v9.9.9"
	checking := host("h10", "checking", true)
	checking.Checking, checking.Description = true, described("")

	read := func(at time.Duration, list ...engine.ContainerInfo) fleet.Reading {
		return fleet.Reading{State: fleet.Known, At: ago(at), Containers: list}
	}
	remoteSick := pinContainer("r2", "shop-db-1", "shop", "running", "Up 1 hour (unhealthy)")
	remoteSick.HealthStatus = &unhealthy
	many := slices.Repeat([]engine.ContainerInfo{pinContainer("q", "q", "", "running", "Up")}, webhooks.MaxObserved+1)

	acked := pinRecord("acked", "", "down", "unknown", 5*time.Hour, 'b')
	acked.Record.Acknowledged = true
	failed := pinRecord("failed", "", "up", "failed", 4*time.Hour, 'a')
	failed.Record.Result = json.RawMessage(`{"outcome":"failed","detail":"pull access denied"}`)
	told := pinRecord("web", "", hostdeploy.ActionJob, "failed", 2*time.Hour, 'c')
	told.Record.Request = []byte(`{"jobName":"init"}`)
	byBackup := pinRecord("shop", "", hostdeploy.ActionJob, "failed", 2*time.Hour, 'd')
	byBackup.Record.Request, byBackup.Record.Actor = []byte(`{"jobName":"backup"}`), deploys.BackupActor
	stuck := pinRecord("stuck", "", "up", "succeeded", 30*time.Hour, 'e')
	stuck.Record.Result = json.RawMessage(`{"resources":[{"resource":{"kind":"snapshot","service":"db","name":"snap-1"},"verb":"remove","state":"failed"},{"resource":{"kind":"snapshot","service":"kv","name":"snap-2"},"verb":"remove","state":"unknown"}]}`)
	restore := pinRecord("restored", "", "up", "unknown", 6*time.Hour, 'f')
	restore.Record.Request = []byte(`{"restore":{"db":"snap-3"}}`)
	restore.Record.Result = json.RawMessage(`{"resources":[{"resource":{"kind":"snapshot","service":"db","name":"snap-3"},"verb":"restore","state":"unknown"}]}`)

	trigger := func(job string, age time.Duration, enabled bool) webhooks.Trigger {
		return webhooks.Trigger{Enabled: enabled, Job: job, MaxAgeHours: 36, CreatedAt: ago(age), UpdatedAt: ago(age / 2)}
	}
	run := func(status webhooks.RequestStatus, outcome webhooks.Outcome, age time.Duration) *webhooks.IncomingRequest {
		return &webhooks.IncomingRequest{Status: status, Outcome: outcome, CreatedAt: ago(age)}
	}
	backups := []findings.StackBackup{
		{Stack: "local/shop", Schedule: trigger("backup", 100*time.Hour, true), Last: run("completed", "failure", 7*time.Hour)},
		{Stack: "local/moved", Schedule: trigger("dump", 90*time.Hour, true), Moved: true},
		{Stack: "local/offsched", Schedule: trigger("dump", 80*time.Hour, false)},
		{Stack: "local/never", Schedule: trigger("dump", 70*time.Hour, true)},
		{Stack: "local/skipped", Schedule: trigger("dump", 70*time.Hour, true), Last: run("completed", "skipped", 8*time.Hour)},
		{Stack: "local/lostrun", Schedule: trigger("dump", 70*time.Hour, true), Last: run("completed", "unknown", 9*time.Hour)},
		{Stack: "local/stale", Schedule: trigger("dump", 70*time.Hour, true), Last: run("completed", "success", 50*time.Hour)},
		{Stack: "local/fresh", Schedule: trigger("dump", 70*time.Hour, true), Last: run("completed", "success", time.Hour)},
	}

	in := attentionInput{Now: pinNow,
		Labels: map[string]string{"local/media": "media on This machine", "alpha/shop": "shop on alpha"},
		Drafts: []attentionItem{{Sev: attentionWarn, Title: "media", Kind: "Draft to review", Reason: "Saved by sam. It changes nothing until you accept it.",
			Href: "/drafts/d1", Action: "Review", At: ago(time.Hour), AtLabel: "saved"}},
		SwitchesDamaged: true, PeopleLow: true, PeopleFree: 3, Newcomers: []string{"robin"},
	}
	in.Facts = findings.Facts{
		PendingAfter: 10 * time.Minute, Observing: true,
		Names:     namer(func(id string) string { return cmpOr(names[id], "local") }),
		LocalName: "This machine", Machine: "This machine",
		Stacks: []*store.Stack{git, stack("media", ""), stack("solo", ""), stack("odd", ""), stack("aside", ""), stack("many", ""),
			stack("shop", "h1"), stack("auto", ""), stack("autounk", ""), stack("drift", ""), stack("parted", "h1")},
		Unreadable: []store.UnreadableStack{{Name: "broken"}},
		Containers: containers,
		Changed:    []string{"local/drift"},
		AutoDeploys: map[string]deploys.AutoDeployStatus{
			"local/auto":    {State: "refused", Reason: "data_unknown", At: ago(20 * time.Minute)},
			"local/autounk": {State: "unknown", Reason: "host_gone_quiet", At: ago(25 * time.Minute)},
		},
		Hosts: []hosts.Host{host("h1", "alpha", true), host("h2", "bravo", true), refused, noUpgrade, off, old, noEngine, noID, upgrading, checking,
			host("h11", "timedout", true), host("h12", "enginedown", true), host("h13", "readfailed", true), host("h14", "never", true), host("h15", "aged", true)},
		HostContainers: map[string]fleet.Reading{
			"h1": read(time.Minute, remoteSick, pinContainer("r1", "shop-web-1", "shop", "running", "Up 1 hour"), pinContainer("r3", "tool", "", "exited", "Exited (1) 3 minutes ago"),
				pinContainer("r4", "parted-app.dill-previous", "parted", "exited", "Exited (0) 1 hour ago"), job("r5", "shop", "seed")),
			"h2":  read(2*time.Minute, many...),
			"h11": {Why: fleet.TimedOut, FailedAt: ago(time.Minute)},
			"h12": {Why: fleet.EngineDown, FailedAt: ago(2 * time.Minute)},
			"h13": {Why: fleet.ReadFailed, FailedAt: ago(3 * time.Minute)},
			"h15": {State: fleet.OutOfDate, At: ago(time.Hour), Containers: []engine.ContainerInfo{pinContainer("z", "unseen", "", "dead", "Dead")}},
		},
		Disks: map[string]*findings.Disk{"h1": {Used: 0.93, At: ago(4 * time.Minute)}, hostdeploy.LocalHost: {Used: 0.97, At: ago(5 * time.Minute)}},
		Deploys: []findings.Deploy{failed, acked, told, byBackup, stuck, restore,
			pinRecord("lost", "", "up", "", time.Hour, 'g'), pinRecord("declined", "", "stop", "declined", 70*time.Minute, 'h'),
			pinRecord("aside", "", "up", "unknown", 80*time.Minute, 'i')},
		Noted: []findings.Noted{{Stack: "local/noted", HostName: "This machine", Host: "local", Born: ago(100 * time.Hour),
			Noted: hostdeploy.Noted{At: ago(time.Hour), Host: "local", Items: []hostdeploy.Unknown{{Service: "kv", FromHost: true, MayBeWriting: true}}}}},
		Waiting:      []findings.WaitingPlan{{Stack: "local/media", PlannedBy: "sam", At: ago(2 * time.Hour)}, {Stack: "local/web", PlannedBy: "an automatic deploy", Automatic: true, At: ago(200 * time.Hour), Expired: true}},
		Moves:        []findings.Move{{Stack: "local/solo", View: &moves.View{Move: moves.Move{State: moves.Moving, Why: &moves.Reason{Detail: "the copy stopped"}}}}},
		StackBackups: backups,
		Triggers:     []webhooks.Trigger{{Name: "past", ExpiresAt: ago(time.Hour)}, {Name: "later", ExpiresAt: time.Now().Add(1000 * time.Hour)}},
		Automation:   webhooks.Health{Incoming: "failing", Delivery: "failing"},
		Deliveries: []findings.Delivery{
			{Endpoint: "release", Status: "exhausted", Attempts: 8, HTTPStatus: 503, ErrorCategory: "server", At: ago(time.Minute)},
			{Endpoint: "chat", Status: "pending", Attempts: 2, ErrorCategory: "timeout", At: ago(2 * time.Minute)},
			{Endpoint: "bare", Status: "exhausted", Attempts: 1, At: ago(3 * time.Minute)},
			{Endpoint: "fine", Status: "delivered", At: ago(time.Minute)},
		},
		Destinations:   []webhooks.AlertDestination{{Name: "pager", Broken: true, Error: "Its secret cannot be read."}, {Name: "mail", Error: "HTTP 500", FailedAt: ago(time.Hour)}},
		AlertsLost:     true,
		Audit:          &audit.Status{State: audit.StateUnavailable, WriteFailed: true, Reason: "The audit log is damaged."},
		Backups:        []backup.Record{{Trigger: "manual", Result: backup.Succeeded, At: ago(72 * time.Hour)}, {Trigger: "schedule", Result: "failed", At: ago(10 * time.Hour)}},
		BackupInterval: 24 * time.Hour,
	}
	return in
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func pinnedUnread() map[string]attentionInput {
	crashed := []engine.ContainerInfo{pinContainer("x1", "db", "shop", "exited", "Exited (1) 1 hour ago")}
	facts := func(f findings.Facts) attentionInput { return attentionInput{Now: pinNow, Facts: f} }
	all := facts(findings.Facts{
		Machine: "nas", StacksRead: findings.Failed, ContainersRead: findings.Failed, DeploysRead: findings.Failed, DeliveriesRead: findings.Failed,
		AlertsRead: findings.Failed, BackupsRead: findings.Failed, TriggersRead: findings.Failed, StackBackupsRead: findings.Failed,
		Containers:     crashed,
		Hosts:          []hosts.Host{{ID: "h1", Name: "alpha", Connected: true}},
		HostContainers: map[string]fleet.Reading{"h1": {State: fleet.Known, At: ago(time.Minute), Containers: crashed}},
	})
	all.Newcomers = []string{"robin", "kim"}
	timedOut := facts(findings.Facts{Machine: "nas", ContainersRead: findings.Failed, Local: fleet.Reading{Why: fleet.TimedOut, FailedAt: ago(time.Minute)}})
	engineDown := facts(findings.Facts{Machine: "nas", ContainersRead: findings.Failed, Local: fleet.Reading{Why: fleet.EngineDown, FailedAt: ago(time.Minute)}})
	stacksOnly := facts(findings.Facts{StacksRead: findings.Failed, Containers: crashed})
	return map[string]attentionInput{"all": all, "timed out": timedOut, "engine down": engineDown, "stacks": stacksOnly, "nothing": {Now: pinNow}}
}

func TestPinnedAttention(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	pinned(t, "attention_everything.golden", showPinned(t, h, buildAttention(pinnedEverything())))
	var out bytes.Buffer
	unread := pinnedUnread()
	for _, name := range []string{"all", "timed out", "engine down", "stacks", "nothing"} {
		fmt.Fprintf(&out, "== %s\n%s", name, showPinned(t, h, buildAttention(unread[name])))
	}
	pinned(t, "attention_unread.golden", out.String())
}
