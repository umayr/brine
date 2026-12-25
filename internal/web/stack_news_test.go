package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

func renderDetail(t *testing.T, data *stackDetailData) string {
	t.Helper()
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := templates.pages["stacks/detail.html"].Execute(&out, data); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestUndeployedAlert(t *testing.T) {
	// The alert that says the source is ahead, and no other part of the page.
	ahead := func(data *stackDetailData) string {
		data.News = (&Handler{}).pageNews(data, data.Stack)
		_, rest, _ := strings.Cut(renderDetail(t, data), `id="stack-ahead"`)
		alert, _, _ := strings.Cut(rest, `id="stack-service-news"`)
		return alert
	}
	stack := &store.Stack{Name: "demo"}
	if got := ahead(&stackDetailData{Stack: stack, HostDeploy: true, Undeployed: true}); !strings.Contains(got, "Not deployed: the saved source differs") || !strings.Contains(got, `hx-post="/web/stacks/demo/host/plan"`) {
		t.Errorf("ahead alert offers no Plan: %s", got)
	}
	// With Plan disabled the ahead text is not a dead link.
	got := ahead(&stackDetailData{Stack: stack, HostDeploy: true, Undeployed: true, EngineAlignment: engineAlignment{Blocked: true}})
	if strings.Contains(got, "data-host-plan-button") || !strings.Contains(got, "Not deployed") {
		t.Errorf("ahead text must not offer a disabled Plan: %s", got)
	}
}

func TestRestartCountPlumbing(t *testing.T) {
	zero, three := uint64(0), uint64(3)
	if restartCount(nil) != "" || restartCount(&zero) != "0" || restartCount(&three) != "3" {
		t.Fatal("unknown must stay empty and a reported zero must stay 0")
	}
	view := newContainerView(engine.ContainerInfo{ID: "a", Name: "a", State: "running", RestartCount: &zero}, "s")
	if view.Restarts != "0" {
		t.Fatalf("zero lost: %q", view.Restarts)
	}
	if newContainerView(engine.ContainerInfo{ID: "b", Name: "b", State: "running"}, "s").Restarts != "" {
		t.Fatal("unknown became a number")
	}
}

func TestAttentionReasonCarriesRestartCount(t *testing.T) {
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
		p, ok := problemOf(c, false)
		if !ok || p.Status != tc.want {
			t.Errorf("count %v: %q (%v), want %q", tc.count, p.Status, ok, tc.want)
		}
	}
	// A running container that restarted in the past is not a new problem.
	if _, ok := problemOf(engine.ContainerInfo{ID: "b", Name: "web", State: "running", Status: "Up 3 hours", RestartCount: &five}, false); ok {
		t.Error("a past restart count alone must not raise attention")
	}
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }
func newRequest() *http.Request               { return httptest.NewRequest(http.MethodGet, "/", nil) }
