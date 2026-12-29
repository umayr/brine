package web

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

var attentionNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func summarize(items []attentionItem) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.Sev + ":" + item.Title + ":" + item.Kind
	}
	return out
}

func runningRows(n int) []engine.ContainerInfo {
	return slices.Repeat([]engine.ContainerInfo{{ID: "1", Name: "web", State: "running", Status: "Up"}}, n)
}

func TestBuildAttention(t *testing.T) {
	t.Parallel()
	stack := func(name string) *store.Stack { return &store.Stack{ID: store.StackID(name), Name: name} }
	unhealthy := "unhealthy"
	syncedAt := attentionNow.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		in   attentionInput
		want []string
	}{
		{name: "nothing observed is calm", in: attentionInput{Now: attentionNow}},
		{
			name: "a host with more containers than are observed",
			in: attentionInput{Now: attentionNow, Observing: true, LocalName: "This machine", Containers: runningRows(webhooks.MaxObserved),
				Hosts:          []hosts.Host{{ID: "h1", Name: "nas", Connected: true}},
				HostContainers: map[string]fleet.Reading{"h1": {State: fleet.Known, Containers: runningRows(webhooks.MaxObserved + 1)}}},
			want: []string{"unknown:nas:Containers are not observed"},
		},
		{
			name: "healthy running containers are not flagged",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("a")},
				Containers: []engine.ContainerInfo{{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "a"}}},
		},
		{
			name: "unmanaged exited 0 is a finished job, not a problem",
			in: attentionInput{Now: attentionNow, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "job", State: "exited", Status: "Exited (0) 2 hours ago"}}},
		},
		{
			name: "unmanaged exited non-zero, dead, restarting and unhealthy are flagged, each at its own severity",
			in: attentionInput{Now: attentionNow, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "crashed", State: "exited", Status: "Exited (1) 1 hour ago"},
				{ID: "2", Name: "gone", State: "dead", Status: "Dead"},
				{ID: "3", Name: "loop", State: "restarting", Status: "Restarting (1) 4 seconds ago"},
				{ID: "4", Name: "sick", State: "running", Status: "Up 1 hour (unhealthy)", HealthStatus: &unhealthy},
			}},
			want: []string{"err:crashed:crashed", "err:gone:crashed", "warn:loop:restarting", "warn:sick:unhealthy"},
		},
		{
			name: "an exit with no reported code is unknown, never failed or fine",
			in:   attentionInput{Now: attentionNow, Containers: []engine.ContainerInfo{{ID: "1", Name: "odd", State: "exited", Status: "Exited"}}},
			want: []string{"unknown:odd:unknown"},
		},
		{
			name: "managed containers roll up into one stack item at the worst severity",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "media"},
				{ID: "2", Name: "indexer", State: "exited", Status: "Exited (137) 18 minutes ago", Stack: "media"},
				{ID: "3", Name: "cache", State: "restarting", Status: "Restarting", Stack: "media"},
			}},
			want: []string{"err:media:2 down"},
		},
		{
			name: "a kill is wrong unless it was the end of a stop",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "wealthfolio-old", State: "exited", Status: "Exited (137) 3 hours ago", Killed: engine.KilledByStop},
				{ID: "2", Name: "asked", State: "exited", Status: "Exited (143) 3 hours ago"},
				{ID: "3", Name: "stray", State: "exited", Status: "Exited (137) 3 hours ago"},
				{ID: "4", Name: "big", State: "exited", Status: "Exited (137) 3 hours ago", Killed: engine.KilledByMemory},
				{ID: "5", Name: "jellyfin", State: "exited", Status: "Exited (137) 3 hours ago", Stack: "media", Killed: engine.KilledByStop}}},
			want: []string{"err:big:crashed", "err:stray:killed"},
		},
		{
			name: "another tool's crash is told for a week, and longer when its time is not known",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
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
			in: attentionInput{Now: attentionNow, StacksUnavailable: true, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "old", State: "exited", Status: "Exited (1) 3 weeks ago"}}},
			want: []string{"err:Stacks:Inventory unavailable", "err:old:crashed"},
		},
		{
			name: "a managed stack that was stopped is no news",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "jellyfin", State: "exited", Status: "Exited (0) 2 hours ago", Stack: "media"}}},
			want: []string{},
		},
		{
			name: "a container whose stack is not registered stays its own item",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("a")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "stray", State: "exited", Status: "Exited (2) 1 hour ago", Stack: "gone"}}},
			want: []string{"err:stray:crashed"},
		},
		{
			name: "containers that were not read are not known, and no item is made of them",
			in: attentionInput{Now: attentionNow, Machine: "nas", ContainersUnavailable: true, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "ghost", State: "dead"}}},
			want: []string{"unknown:nas:Containers not read"},
		},
		{
			name: "an engine that does not answer is wrong, as a paired host's is",
			in:   attentionInput{Now: attentionNow, Machine: "nas", ContainersUnavailable: true, Local: fleet.Reading{Why: fleet.EngineDown}},
			want: []string{"err:nas:Engine unavailable"},
		},
		{
			name: "a read that timed out is not known",
			in:   attentionInput{Now: attentionNow, Machine: "nas", ContainersUnavailable: true, Local: fleet.Reading{Why: fleet.TimedOut}},
			want: []string{"unknown:nas:Containers not read"},
		},
		{
			name: "every inventory failure is its own error",
			in:   attentionInput{Now: attentionNow, Machine: "nas", StacksUnavailable: true, ContainersUnavailable: true},
			want: []string{"err:Stacks:Inventory unavailable", "unknown:nas:Containers not read"},
		},
		{
			name: "git sync errors are warnings carrying the reported text",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{
				{ID: "app", Name: "app", Git: &store.GitSource{SyncError: "authentication required", LastSyncAt: &syncedAt}}, {ID: "ok", Name: "ok", Git: &store.GitSource{}}}},
			want: []string{"warn:app:Git sync failed"},
		},
		{
			name: "only the latest deploy record per stack counts; error and unknown stay separate",
			in: attentionInput{Now: attentionNow, PendingAfter: 10 * time.Minute, Deploys: []stackDeploy{
				deployAt("a", "this machine", "up", "failed", 3*time.Hour),
				deployAt("a", "this machine", "up", "succeeded", 2*time.Hour), // later success clears it
				deployAt("b", "this machine", "up", "failed", time.Hour),
				deployAt("c", "this machine", "up", "unknown", time.Hour),
			}},
			want: []string{"err:b:Deploy failed", "unknown:c:Deploy outcome unknown"},
		},
		{
			name: "a request without an outcome is unknown only once it is overdue",
			in: attentionInput{Now: attentionNow, PendingAfter: 10 * time.Minute, Deploys: []stackDeploy{
				deployAt("fresh", "this machine", "up", "", time.Minute),
				deployAt("stale", "this machine", "up", "", time.Hour),
			}},
			want: []string{"unknown:stale:Deploy outcome unknown"},
		},
		{
			name: "webhooks: exhausted and retrying are warnings; delivered and fresh pending are silent",
			in: attentionInput{Now: attentionNow, Hooks: []hookOutcome{
				{Endpoint: "release", Status: "exhausted", Attempts: 8, HTTPStatus: 503, At: attentionNow},
				{Endpoint: "chat", Status: "pending", Attempts: 2, ErrorCategory: "timeout", At: attentionNow},
				{Endpoint: "audit", Status: "pending", At: attentionNow},
				{Endpoint: "ops", Status: "delivered", At: attentionNow},
				{Endpoint: "old", Status: "exhausted", Attempts: 8, At: attentionNow.Add(-time.Hour)},
				{Endpoint: "old", Status: "delivered", At: attentionNow},
			}},
			want: []string{"warn:release:Webhook delivery failed", "warn:chat:Webhook retrying"},
		},
		{
			name: "unreadable recorded outcomes are unknown, not silently fine",
			in:   attentionInput{Now: attentionNow, DeploysUnavailable: true, HooksUnavailable: true},
			want: []string{"unknown:Deploy records:Unavailable", "unknown:Webhook delivery history:Unavailable"},
		},
		{
			name: "a healthy audit log is not flagged",
			in:   attentionInput{Now: attentionNow, Audit: &audit.Status{State: audit.StateOK, Used: 1, Max: 100}},
			want: nil,
		},
		{
			name: "audit log unreadable is unknown, not empty",
			in:   attentionInput{Now: attentionNow, Audit: &audit.Status{State: audit.StateUnavailable, Reason: "The audit log is damaged or unreadable."}},
			want: []string{"unknown:Audit log:Unavailable"},
		},
		{
			name: "order is wrong, not known, waiting; then newest",
			in: attentionInput{Now: attentionNow, PendingAfter: time.Minute,
				Stacks:  []*store.Stack{{ID: "git-old", Name: "git-old", Git: &store.GitSource{SyncError: "x", LastSyncAt: &syncedAt}}},
				Hooks:   []hookOutcome{{Endpoint: "hook-new", Status: "exhausted", At: attentionNow}},
				Deploys: []stackDeploy{deployAt("deploy-unknown", "this machine", "up", "unknown", 5*time.Hour), deployAt("deploy-err", "this machine", "up", "failed", 6*time.Hour)},
				Containers: []engine.ContainerInfo{
					{ID: "1", Name: "no-time-err", State: "dead", Status: "Dead"},
				}},
			want: []string{"err:deploy-err:Deploy failed", "err:no-time-err:crashed", "warn:hook-new:Webhook delivery failed", "warn:git-old:Git sync failed", "unknown:deploy-unknown:Deploy outcome unknown"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarize(buildAttention(tc.in))
			if len(tc.want) == 0 && len(got) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("items\n got %v\nwant %v", got, tc.want)
			}
		})
	}
}

func TestBuildAttentionCarriesReportedText(t *testing.T) {
	t.Parallel()
	items := buildAttention(attentionInput{Now: attentionNow, Stacks: []*store.Stack{{ID: "media", Name: "media"}}, Containers: []engine.ContainerInfo{
		{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "media"},
		{ID: "2", Name: "indexer", State: "exited", Status: "Exited (137) 18 minutes ago", Stack: "media"},
		{ID: "3", Name: "cache", State: "restarting", Status: "Restarting", Stack: "media"},
	}})
	if len(items) != 1 {
		t.Fatalf("items %v", summarize(items))
	}
	got := items[0]
	if got.Reason != "indexer: Exited (137) 18 minutes ago. cache: Restarting. 1 of 3 running." || got.Meta != "" || got.Since != "" || got.Href != "/stacks/local/media" || got.Action != "Open" {
		t.Fatalf("item %+v", got)
	}
}

func TestTriggerAttention(t *testing.T) {
	t.Parallel()
	now := time.Now()
	items := triggerAttention(attentionInput{Now: now, Triggers: []webhooks.Trigger{
		{Name: "past", ExpiresAt: now.Add(-time.Hour)},
		{Name: "later", ExpiresAt: now.Add(time.Hour)},
		{Name: "forever", NoEndDate: true},
	}})
	if len(items) != 1 || items[0].Title != "past" || items[0].Kind != "Trigger expired" {
		t.Fatalf("%+v", items)
	}
	items = triggerAttention(attentionInput{Now: now, TriggersUnavailable: true})
	if len(items) != 1 || items[0].Sev != attentionUnknown {
		t.Fatalf("%+v", items)
	}
}

func attentionHandler(t *testing.T, containers []engine.ContainerInfo, stacks ...*store.Stack) *Handler {
	return newHandler(t, Deps{Stacks: testutil.Stacks(t, "", stacks...), Agent: agent.NewLocalAgent(dashboardEngine{containers: containers}, nil)})
}

func TestAttentionCountFragment(t *testing.T) {
	t.Parallel()
	problems := []engine.ContainerInfo{
		{ID: "1", Name: "crashed", State: "exited", Status: "Exited (1) now", Stack: "a"},
		{ID: "2", Name: "slow", State: "restarting", Status: "Restarting", Stack: "b"},
	}
	others := []engine.ContainerInfo{
		{ID: "3", Name: "alpine", State: "exited", Status: "Exited (1) now"},
		{ID: "4", Name: "stray", State: "exited", Status: "Exited (1) now", Stack: "gone"},
	}
	for _, tc := range []struct {
		name       string
		containers []engine.ContainerInfo
		want       []string
		notWanted  []string
	}{
		{"errors use the wrong mark", problems, []string{`id="attention-pill"`, `data-level="wrong"`, "ui-mark-wrong", `data-count="2"`, `aria-label="2 need attention"`}, []string{" hidden"}},
		{"a restarting container alone is wrong too", problems[1:], []string{`data-count="1"`, `aria-label="1 needs attention"`, `data-level="wrong"`}, []string{" hidden"}},
		{"a container of another tool is not counted", others, []string{`data-count="0"`, " hidden>"}, []string{"ui-mark-wrong"}},
		{"nor beside a stack's", append(others, problems[1]), []string{`data-count="1"`}, nil},
		{"nothing to report hides the pill", nil, []string{`id="attention-pill"`, `data-count="0"`, " hidden>"}, []string{"ui-mark-wrong"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			attentionHandler(t, tc.containers, &store.Stack{ID: "a", Name: "a"}, &store.Stack{ID: "b", Name: "b"}).home.attentionCount(w, httptest.NewRequest(http.MethodGet, "/web/attention/count", nil))
			body := w.Body.String()
			if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status %d, cache %q", w.Code, w.Header().Get("Cache-Control"))
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q in %s", want, body)
				}
			}
			for _, unwanted := range tc.notWanted {
				if strings.Contains(body, unwanted) {
					t.Errorf("unexpected %q in %s", unwanted, body)
				}
			}
		})
	}
}

func TestDashboardAttentionLimitAndAllClear(t *testing.T) {
	t.Parallel()
	var many []engine.ContainerInfo
	var stacks []*store.Stack
	for i := range 8 {
		name := "crashed-" + string(rune('a'+i))
		many = append(many, engine.ContainerInfo{ID: string(rune('a' + i)), Name: name, State: "exited", Status: "Exited (1) now", Stack: name})
		stacks = append(stacks, &store.Stack{ID: store.StackID(name), Name: name})
	}
	w := httptest.NewRecorder()
	attentionHandler(t, many, stacks...).home.dashboardBody(w, httptest.NewRequest(http.MethodGet, "/web/dashboard", nil))
	body := w.Body.String()
	if n := strings.Count(body, `data-attention="err"`); n != attentionPanelLimit {
		t.Errorf("dashboard shows %d items, want %d", n, attentionPanelLimit)
	}
	for _, want := range []string{"8 need you", "2 more", `href="/attention"`, ">show all<"} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}

	w = httptest.NewRecorder()
	attentionHandler(t, many, stacks...).home.attentionPage(w, httptest.NewRequest(http.MethodGet, "/attention", nil))
	body = w.Body.String()
	if n := strings.Count(body, `data-attention="`); n != 8 || strings.Contains(body, "show all") {
		t.Errorf("attention page shows %d items (want 8, no show-all link)", n)
	}

	w = httptest.NewRecorder()
	attentionHandler(t, nil).home.attentionPage(w, httptest.NewRequest(http.MethodGet, "/attention", nil))
	if body := w.Body.String(); !strings.Contains(body, "Nothing needs you") || strings.Contains(body, "data-attention=") {
		t.Errorf("empty attention page: %s", body)
	}
}

// A failed container of another tool is listed under its own heading, on both
// pages, and nothing is said to need the reader.
func TestOtherContainersAreListedApart(t *testing.T) {
	t.Parallel()
	var list []engine.ContainerInfo
	for i := range attentionPanelLimit + 2 {
		list = append(list, engine.ContainerInfo{ID: string(rune('a' + i)), Name: "tool-" + string(rune('a'+i)), State: "exited", Status: "Exited (1) now"})
	}
	h := attentionHandler(t, list, &store.Stack{ID: "mine", Name: "mine"})
	page := func(show http.HandlerFunc) string {
		w := httptest.NewRecorder()
		show(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w.Body.String()
	}
	body := page(h.home.dashboardBody)
	if strings.Contains(body, "What needs you") || strings.Contains(body, "need you") || !strings.Contains(body, "2 more") || strings.Count(body, `data-attention="err"`) != attentionPanelLimit {
		t.Errorf("dashboard: %s", body)
	}
	if _, apart, ok := strings.Cut(body, "Other containers"); !ok || !strings.Contains(apart, "tool-a") {
		t.Error("the dashboard does not list the containers under their heading")
	}
	body = page(h.home.attentionPage)
	if clear, apart, ok := strings.Cut(body, "Other containers"); !ok || !strings.Contains(clear, "Nothing needs you") || strings.Count(apart, "data-attention=") != len(list) {
		t.Errorf("attention page: %s", body)
	}
}

// While the stacks cannot be read, no container is said to be another tool's.
func TestUnreadStacksKeepEveryContainerCounted(t *testing.T) {
	t.Parallel()
	crashed := []engine.ContainerInfo{{ID: "1", Name: "db", State: "exited", Status: "Exited (1) now", Stack: "shop"}}
	for name, in := range map[string]attentionInput{
		"no stack could be listed":    {Now: attentionNow, StacksUnavailable: true, Containers: crashed},
		"the stack's data is damaged": {Now: attentionNow, Unreadable: []store.UnreadableStack{{Name: "shop"}}, Containers: crashed},
	} {
		for _, item := range buildAttention(in) {
			if item.Other {
				t.Errorf("%s: %+v", name, item)
			}
		}
	}
}

// An unhealthy container's reason says so whether the engine put the health
// in Status (Docker) or reported it apart (Podman), and says it once.
func TestUnhealthyReasonCarriesTheHealth(t *testing.T) {
	t.Parallel()
	unhealthy := "unhealthy"
	for status, want := range map[string]string{
		"Up 42 seconds":             "Up 42 seconds (unhealthy)",
		"Up 21 seconds (unhealthy)": "Up 21 seconds (unhealthy)",
	} {
		p, ok := problemOf(engine.ContainerInfo{Name: "api", State: "running", Status: status, HealthStatus: &unhealthy})
		if !ok || p.Kind != "Unhealthy" || p.Status != want {
			t.Errorf("%q: %+v", status, p)
		}
	}
}

func TestAttentionNamesTheHostOnce(t *testing.T) {
	for _, tt := range []struct{ title, meta, want string }{
		{"ddns on pi", "on pi", ""},
		{"ddns on pi", "pi", ""},
		{"ddns", "on pi", "on pi"},
		{"ddns on pi", "attempt 2", "attempt 2"},
		{"ddns", "", ""},
	} {
		item := attentionItem{Title: tt.title, Meta: tt.meta}
		if got := item.On(); got != tt.want {
			t.Errorf("%q with %q says %q, want %q", tt.title, tt.meta, got, tt.want)
		}
		if got := alertOf(item).On; got != tt.want {
			t.Errorf("the Dashboard says %q for %q with %q, want %q", got, tt.title, tt.meta, tt.want)
		}
	}
}
