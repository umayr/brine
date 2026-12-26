package web

import (
	"maps"
	"strings"
	"testing"
	"time"

	agentapi "github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// A host that takes 5 s holds no page: what Brine knows is shown at once, the
// host as being read, and the request that waits for all of it has its answer.
func TestASlowHostHoldsNoPage(t *testing.T) {
	rig := newGroupsRig(t)
	slow := hosttest.NewEngine("es", stackContainer("shop", "web", "running", "Up"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, slow)
	stacks := testutil.Stacks(t, "")
	useStacks(t, rig.handler, stacks)
	testutil.Create(t, stacks, "shop", "x")
	testutil.OK(t, stacks.SetHost("shop", id))
	rig.handler.fleet.engines.timeout = 10 * time.Second
	slow.SetListDelay(5 * time.Second)

	for _, path := range []string{"/web/dashboard", "/web/stacks", "/hosts"} {
		started := time.Now()
		body := rig.get(path).Body.String()
		if took := time.Since(started); took > 2*time.Second {
			t.Errorf("%s waited %v for the slow host", path, took)
		}
		if path == "/hosts" {
			continue // it asks the paired hosts nothing
		}
		for _, want := range []string{"shop", "data-still-reading", `data-level="reading"`, ">reading<"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %q: %s", path, want, body)
			}
		}
		for _, unwanted := range []string{"fine", "need you", "needs you", `data-stack="shop" data-level="ok"`, `data-level="wrong"`, "data-attention=\"err", "data-attention=\"warn", "data-attention=\"unknown"} {
			if strings.Contains(body, unwanted) {
				t.Errorf("%s: unexpected %q while reading: %s", path, unwanted, body)
			}
		}
		if path == "/web/dashboard" && !strings.Contains(body, "Reading alpha") {
			t.Errorf("headline: %s", body)
		}
	}

	all := maps.Clone(rig.session)
	all[waitHeader] = "all"
	body := rig.do("GET", "/web/dashboard", all, nil).Body.String()
	if strings.Contains(body, "data-still-reading") || strings.Contains(body, `data-level="reading"`) || !strings.Contains(body, `data-level="ok"`) {
		t.Errorf("the request that waits: %s", body)
	}
}

// Brine's own engine says nothing of a list with other hosts in it.
func TestEngineIsNamedOnlyWithOneHostShown(t *testing.T) {
	t.Parallel()
	down := engineState{Tone: "err", Label: "Unavailable", Why: "It cannot be reached."}
	many := []scopeChoice{{Name: "All hosts", Selected: true}, {ID: localGroupID, Name: "this host"}, {ID: "h1", Name: "alpha"}}
	for _, tc := range []struct {
		scope hostScope
		state engineState
		shown bool
	}{
		{hostScope{}, down, true},
		{hostScope{}, engineState{Tone: "ok", Label: "Working"}, false},
		{hostScope{Choices: many}, down, false},
		{hostScope{ID: localGroupID, Choices: many}, down, true},
	} {
		body := renderShellPage(t, "dashboard.html", &dashboardData{pageData: pageData{Page: "dashboard", RuntimeEngine: "docker", Scope: tc.scope, EngineState: tc.state}})
		if strings.Contains(body, "shell-engine") != tc.shown {
			t.Errorf("%+v, %s: the engine shown is not %v", tc.scope, tc.state.Label, tc.shown)
		}
	}
}

// A host that connects but cannot list its containers is not shown as fine.
func TestAHostWhoseContainersFailIsNotFine(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e")
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	rig.handler.fleet.engines.timeout = 50 * time.Millisecond
	eng.SetListDelay(time.Second)
	all := maps.Clone(rig.session)
	all[waitHeader] = "all"
	rig.do("GET", "/web/dashboard", all, nil)
	for _, path := range []string{"/hosts", "/web/dashboard"} {
		body := rig.get(path).Body.String()
		i := strings.Index(body, `data-host="`+id+`"`)
		if i < 0 || !strings.Contains(body[i:min(len(body), i+1200)], `containers not read`) {
			t.Errorf("%s: the host looks fine: %s", path, body)
		}
	}
}
