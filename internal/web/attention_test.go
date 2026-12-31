package web

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

var attentionNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func summarize(items []attentionItem) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.Sev + ":" + item.Title + ":" + item.Kind
	}
	return out
}

// The queue is wrong, then not known, then waiting; then newest.
func TestAttentionOrder(t *testing.T) {
	t.Parallel()
	syncedAt := attentionNow.Add(-time.Hour)
	got := summarize(buildAttention(attentionInput{Now: attentionNow, Facts: findings.Facts{PendingAfter: time.Minute, Stacks: []*store.Stack{{ID: "git-old", Name: "git-old", Git: &store.GitSource{SyncError: "x", LastSyncAt: &syncedAt}}}, Deliveries: []findings.Delivery{{Endpoint: "hook-new", Status: "exhausted", At: attentionNow}}, Deploys: []findings.Deploy{deployAt("deploy-unknown", "this machine", "up", "unknown", 5*time.Hour), deployAt("deploy-err", "this machine", "up", "failed", 6*time.Hour)}, Containers: []engine.ContainerInfo{
		{ID: "1", Name: "no-time-err", State: "dead", Status: "Dead"},
	}}}))
	want := []string{"err:deploy-err:Deploy failed", "err:no-time-err:crashed", "warn:hook-new:Webhook delivery failed", "warn:git-old:Git sync failed", "unknown:deploy-unknown:Deploy outcome unknown"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("items\n got %v\nwant %v", got, want)
	}
}

func TestBuildAttentionCarriesReportedText(t *testing.T) {
	t.Parallel()
	items := buildAttention(attentionInput{Now: attentionNow, Facts: findings.Facts{Stacks: []*store.Stack{{ID: "media", Name: "media"}}, Containers: []engine.ContainerInfo{
		{ID: "1", Name: "web", State: "running", Status: "Up", Stack: "media"},
		{ID: "2", Name: "indexer", State: "exited", Status: "Exited (137) 18 minutes ago", Stack: "media"},
		{ID: "3", Name: "cache", State: "restarting", Status: "Restarting", Stack: "media"},
	}}})
	if len(items) != 1 {
		t.Fatalf("items %v", summarize(items))
	}
	got := items[0]
	if got.Reason != "indexer: Exited (137) 18 minutes ago. cache: Restarting. 1 of 3 running." || got.Meta != "" || got.Since != "" || got.Href != "/stacks/local/media" || got.Action != "Open" {
		t.Fatalf("item %+v", got)
	}
}

// containerItems are the items that these containers of one stack make.
func containerItems(list []engine.ContainerInfo, stack string) []attentionItem {
	in := attentionInput{Now: attentionNow}
	in.Stacks, in.Containers = []*store.Stack{{ID: store.StackID(stack), Name: stack}}, list
	return buildAttention(in)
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

func TestDashboardNamesTheHostOnce(t *testing.T) {
	row := stackRow{At: "pi/ddns"}
	row.HostName = "pi"
	for title, want := range map[string]string{"ddns on pi": "", "ddns": "on pi"} {
		alerts, _, _, _, _ := dashboardNews([]attentionItem{{Title: title, Href: stackHref("pi/ddns")}}, nil, []stackRow{row}, true, may{})
		if len(alerts) != 1 || alerts[0].On != want {
			t.Errorf("%q: %+v, want it on %q", title, alerts, want)
		}
	}
}

// What is said of a job leads to the stack's jobs.
func TestAttentionOfAJobLeadsToTheJobs(t *testing.T) {
	t.Parallel()
	for _, kind := range []findings.Kind{findings.JobNotStarted, findings.JobOverdue} {
		href, action := linkOf(findings.Finding{Kind: kind, Subject: findings.Subject{Host: "local", Stack: "local/web"}})
		if !strings.HasSuffix(href, "/web?tab=jobs") || action != "Open" {
			t.Errorf("%s: %q %q", kind, href, action)
		}
	}
}
