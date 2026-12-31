package web

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func renderDetail(t *testing.T, data *stackDetailData) string {
	t.Helper()
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	testutil.OK(t, templates["stacks/detail.html"].Execute(&out, data))
	return out.String()
}

func TestUndeployedAlert(t *testing.T) {
	t.Parallel()
	// The alert that says the source is ahead, and no other part of the page.
	ahead := func(data *stackDetailData) string {
		data.News = newHandler(t, Deps{Stacks: testutil.Stacks(t, "", data.Stack)}).stacks.pageNews(context.Background(), data, data.Stack)
		_, rest, _ := strings.Cut(renderDetail(t, data), `id="stack-ahead"`)
		alert, _, _ := strings.Cut(rest, `id="stack-host-news"`)
		return alert
	}
	stack := &store.Stack{ID: "demo", Name: "demo"}
	if got := ahead(&stackDetailData{Ref: "local/demo", Stack: stack, HostDeploy: true, Undeployed: true}); !strings.Contains(got, "Changes not deployed") || !strings.Contains(got, `hx-post="/web/stacks/local/demo/host/plan"`) {
		t.Errorf("ahead alert offers no Plan: %s", got)
	}
	// With Plan disabled the ahead text is not a dead link.
	got := ahead(&stackDetailData{Ref: "local/demo", Stack: stack, HostDeploy: true, Undeployed: true, EngineAlignment: engineAlignment{Blocked: true}})
	if strings.Contains(got, "data-host-plan-button") || !strings.Contains(got, "Changes not deployed") {
		t.Errorf("ahead text must not offer a disabled Plan: %s", got)
	}
}

func TestRestartCountPlumbing(t *testing.T) {
	t.Parallel()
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
