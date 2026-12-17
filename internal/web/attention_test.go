package web

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

var attentionNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func summarize(items []attentionItem) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.Sev + ":" + item.Title + ":" + item.Kind
	}
	return out
}

func TestBuildAttention(t *testing.T) {
	stack := func(name string) *store.Stack { return &store.Stack{Name: name} }
	unhealthy := "unhealthy"
	attempt := func(stack string, state localattempts.State, started time.Time) stackAttempt {
		r := localattempts.Record{State: state, StartedAt: started, Input: localattempts.Input{Stack: stack, Action: "deploy", Actor: "admin"}}
		if state == localattempts.ReturnedOK || state == localattempts.ReturnedError {
			r.FinishedAt = started.Add(time.Minute)
		}
		return stackAttempt{Stack: stack, Record: r}
	}
	syncedAt := attentionNow.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		in   attentionInput
		want []string
	}{
		{name: "nothing observed is calm", in: attentionInput{Now: attentionNow}},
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
			want: []string{"err:crashed:Exited", "err:gone:Dead", "warn:loop:Restarting", "warn:sick:Unhealthy"},
		},
		{
			name: "an exit with no reported code is unknown, never failed or fine",
			in:   attentionInput{Now: attentionNow, Containers: []engine.ContainerInfo{{ID: "1", Name: "odd", State: "exited", Status: "Exited"}}},
			want: []string{"unknown:odd:Exit code unknown"},
		},
		{
			name: "managed containers roll up into one stack item at the worst severity",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "media"},
				{ID: "2", Name: "indexer", State: "exited", Status: "Exited (137) 18 minutes ago", Stack: "media"},
				{ID: "3", Name: "cache", State: "restarting", Status: "Restarting", Stack: "media"},
			}},
			want: []string{"err:media:Degraded"},
		},
		{
			name: "a managed stack with nothing running is not running, an observed state at warning level",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("media")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "jellyfin", State: "exited", Status: "Exited (0) 2 hours ago", Stack: "media"}}},
			want: []string{"warn:media:Not running"},
		},
		{
			name: "a container whose stack is not registered stays its own item",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{stack("a")}, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "stray", State: "exited", Status: "Exited (2) 1 hour ago", Stack: "gone"}}},
			want: []string{"err:stray:Exited"},
		},
		{
			name: "an unreadable container list is one error and invents no container items",
			in: attentionInput{Now: attentionNow, ContainersUnavailable: true, Containers: []engine.ContainerInfo{
				{ID: "1", Name: "ghost", State: "dead"}}},
			want: []string{"err:Containers:Inventory unavailable"},
		},
		{
			name: "every inventory failure is its own error",
			in:   attentionInput{Now: attentionNow, StacksUnavailable: true, ContainersUnavailable: true, ImagesUnavailable: true},
			want: []string{"err:Containers:Inventory unavailable", "err:Images:Inventory unavailable", "err:Stacks:Inventory unavailable"},
		},
		{
			name: "git sync errors are warnings carrying the reported text",
			in: attentionInput{Now: attentionNow, Stacks: []*store.Stack{
				{Name: "app", Git: &store.GitSource{SyncError: "authentication required", LastSyncAt: &syncedAt}}, {Name: "ok", Git: &store.GitSource{}}}},
			want: []string{"warn:app:Git sync failed"},
		},
		{
			name: "only the latest attempt per stack counts; error and unknown stay separate",
			in: attentionInput{Now: attentionNow, PendingAfter: 10 * time.Minute, Attempts: []stackAttempt{
				attempt("a", localattempts.ReturnedError, attentionNow.Add(-3*time.Hour)),
				attempt("a", localattempts.ReturnedOK, attentionNow.Add(-2*time.Hour)), // later success clears it
				attempt("b", localattempts.ReturnedError, attentionNow.Add(-time.Hour)),
				attempt("c", localattempts.Unknown, attentionNow.Add(-time.Hour)),
			}},
			want: []string{"err:b:Deploy returned an error", "unknown:c:Deploy outcome unknown"},
		},
		{
			name: "a pending attempt is unknown only once it is overdue",
			in: attentionInput{Now: attentionNow, PendingAfter: 10 * time.Minute, Attempts: []stackAttempt{
				attempt("fresh", localattempts.Pending, attentionNow.Add(-time.Minute)),
				attempt("stale", localattempts.Pending, attentionNow.Add(-time.Hour)),
			}},
			want: []string{"unknown:stale:Deploy outcome unknown"},
		},
		{
			name: "secret outcomes: newest per stack, unknown and failed apart, success silent",
			in: attentionInput{Now: attentionNow, Secrets: []secretOutcome{
				{Stack: "a", Kind: "Secret deployment", Status: "failed", At: attentionNow.Add(-2 * time.Hour)},
				{Stack: "a", Kind: "Secret deployment", Status: "succeeded", At: attentionNow.Add(-time.Hour)},
				{Stack: "b", Kind: "Secret deployment", Status: "unknown", At: attentionNow},
				{Stack: "c", Kind: "Secret retirement", Status: "failed", At: attentionNow},
			}},
			want: []string{"err:c:Secret retirement failed", "unknown:b:Secret deployment outcome unknown"},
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
			want: []string{"warn:chat:Webhook retrying", "warn:release:Webhook delivery failed"},
		},
		{
			name: "unreadable recorded outcomes are unknown, not silently fine",
			in:   attentionInput{Now: attentionNow, AttemptsUnavailable: true, SecretsUnavailable: true, HooksUnavailable: true},
			want: []string{"unknown:Local attempt history:Unavailable", "unknown:Secret deployment history:Unavailable", "unknown:Webhook delivery history:Unavailable"},
		},
		{
			name: "a healthy audit log is not flagged",
			in:   attentionInput{Now: attentionNow, Audit: &audit.Status{State: audit.StateOK, Used: 1, Max: 100}},
			want: nil,
		},
		{
			name: "audit log near full warns",
			in:   attentionInput{Now: attentionNow, Audit: &audit.Status{State: audit.StateNearFull, Used: 92, Max: 100}},
			want: []string{"warn:Audit log:Nearly full"},
		},
		{
			name: "audit log full is an error",
			in:   attentionInput{Now: attentionNow, Audit: &audit.Status{State: audit.StateFull, Used: 100, Max: 100}},
			want: []string{"err:Audit log:Full"},
		},
		{
			name: "audit log unreadable is unknown, not empty",
			in:   attentionInput{Now: attentionNow, Audit: &audit.Status{State: audit.StateUnavailable, Reason: "The audit log is damaged or unreadable."}},
			want: []string{"unknown:Audit log:Unavailable"},
		},
		{
			name: "order is severity first, then newest",
			in: attentionInput{Now: attentionNow, PendingAfter: time.Minute,
				Stacks:   []*store.Stack{{Name: "git-old", Git: &store.GitSource{SyncError: "x", LastSyncAt: &syncedAt}}},
				Hooks:    []hookOutcome{{Endpoint: "hook-new", Status: "exhausted", At: attentionNow}},
				Attempts: []stackAttempt{attempt("deploy-unknown", localattempts.Unknown, attentionNow.Add(-5*time.Hour)), attempt("deploy-err", localattempts.ReturnedError, attentionNow.Add(-6*time.Hour))},
				Containers: []engine.ContainerInfo{
					{ID: "1", Name: "no-time-err", State: "dead", Status: "Dead"},
				}},
			want: []string{"err:deploy-err:Deploy returned an error", "err:no-time-err:Dead", "unknown:deploy-unknown:Deploy outcome unknown", "warn:hook-new:Webhook delivery failed", "warn:git-old:Git sync failed"},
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
	items := buildAttention(attentionInput{Now: attentionNow, Stacks: []*store.Stack{{Name: "media"}}, Containers: []engine.ContainerInfo{
		{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "media"},
		{ID: "2", Name: "indexer", State: "exited", Status: "Exited (137) 18 minutes ago", Stack: "media"},
		{ID: "3", Name: "cache", State: "restarting", Status: "Restarting", Stack: "media"},
	}})
	if len(items) != 1 {
		t.Fatalf("items %v", summarize(items))
	}
	got := items[0]
	if got.Reason != "indexer: Exited (137) 18 minutes ago (+1 more)" || got.Meta != "1/3 running" || got.Href != "/stacks/media" || got.Action != "Open" {
		t.Fatalf("item %+v", got)
	}
}

func TestSummarizeAttention(t *testing.T) {
	got := summarizeAttention([]attentionItem{{Sev: attentionErr}, {Sev: attentionUnknown}, {Sev: attentionUnknown}, {Sev: attentionWarn}})
	if got != (attentionSummary{Err: 1, Unknown: 2, Warn: 1}) {
		t.Fatalf("summary %+v", got)
	}
}

func TestRecentAttempts(t *testing.T) {
	mk := func(stack string, state localattempts.State, age time.Duration) stackAttempt {
		return stackAttempt{Stack: stack, Record: localattempts.Record{State: state, StartedAt: attentionNow.Add(-age), Input: localattempts.Input{Action: "deploy", Actor: "admin"}}}
	}
	rows := recentAttempts([]stackAttempt{
		mk("old", localattempts.ReturnedOK, 3*time.Hour), mk("new", localattempts.Pending, time.Minute),
		mk("lost", localattempts.Pending, 2*time.Hour), mk("bad", localattempts.ReturnedError, time.Hour),
	}, attentionNow, 10*time.Minute, 3)
	var got []string
	for _, r := range rows {
		got = append(got, r.Stack+":"+r.Tone)
	}
	if want := []string{"new:run", "bad:err", "lost:unknown"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("recent %v, want %v", got, want)
	}
}

func attentionHandler(containers []engine.ContainerInfo, stacks ...*store.Stack) *Handler {
	return &Handler{store: dashboardStore{stacks: stacks}, agent: agent.NewLocalAgent(dashboardEngine{containers: containers}, nil)}
}

func TestAttentionCountFragment(t *testing.T) {
	problems := []engine.ContainerInfo{
		{ID: "1", Name: "crashed", State: "exited", Status: "Exited (1) now"},
		{ID: "2", Name: "slow", State: "restarting", Status: "Restarting"},
	}
	for _, tc := range []struct {
		name       string
		containers []engine.ContainerInfo
		want       []string
		notWanted  []string
	}{
		{"errors use the error pill", problems, []string{`id="attention-pill"`, "ui-attention-pill-err", `data-count="2"`, `aria-label="2 need attention"`}, []string{" hidden"}},
		{"warnings only keep the warning pill", problems[1:], []string{`data-count="1"`, `aria-label="1 needs attention"`}, []string{"ui-attention-pill-err", " hidden"}},
		{"nothing to report hides the pill", nil, []string{`id="attention-pill"`, `data-count="0"`, " hidden>"}, []string{"ui-attention-pill-err"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			attentionHandler(tc.containers).attentionCount(w, httptest.NewRequest(http.MethodGet, "/web/attention/count", nil))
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
	var many []engine.ContainerInfo
	for i := 0; i < 8; i++ {
		many = append(many, engine.ContainerInfo{ID: string(rune('a' + i)), Name: "crashed-" + string(rune('a'+i)), State: "exited", Status: "Exited (1) now"})
	}
	w := httptest.NewRecorder()
	attentionHandler(many).dashboard(w, httptest.NewRequest(http.MethodGet, "/", nil))
	body := w.Body.String()
	if n := strings.Count(body, `class="ui-attention-item `); n != attentionPanelLimit {
		t.Errorf("dashboard shows %d items, want %d", n, attentionPanelLimit)
	}
	for _, want := range []string{"8 need attention", "2 more", `href="/attention"`, ">show all<"} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}

	w = httptest.NewRecorder()
	attentionHandler(many).attentionPage(w, httptest.NewRequest(http.MethodGet, "/attention", nil))
	body = w.Body.String()
	if n := strings.Count(body, `class="ui-attention-item `); n != 8 || strings.Contains(body, "show all") {
		t.Errorf("attention page shows %d items (want 8, no show-all link)", n)
	}

	w = httptest.NewRecorder()
	attentionHandler(nil).attentionPage(w, httptest.NewRequest(http.MethodGet, "/attention", nil))
	if body := w.Body.String(); !strings.Contains(body, "All clear") || strings.Contains(body, "ui-attention-item") {
		t.Errorf("empty attention page: %s", body)
	}
}

func TestAttentionStatesReportedEffectsOfAFailedAttempt(t *testing.T) {
	r := localattempts.Record{State: localattempts.ReturnedError, StartedAt: attentionNow.Add(-time.Hour), FinishedAt: attentionNow.Add(-59 * time.Minute),
		Input:     localattempts.Input{Stack: "app", Action: "deploy", Actor: "admin"},
		Operation: &localattempts.Operation{Outcome: "failed", Effects: "partial"}}
	items := buildAttention(attentionInput{Now: attentionNow, PendingAfter: time.Minute, Attempts: []stackAttempt{{Stack: "app", Record: r}}})
	if len(items) != 1 || !strings.Contains(items[0].Reason, "some changes were applied") {
		t.Fatalf("partial effects not stated: %+v", items)
	}
}
