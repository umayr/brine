package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
)

func TestHostWatcherNeedsPairedHosts(t *testing.T) {
	t.Parallel()
	if (newHandler(t, Deps{})).HostWatcher(nil) != nil {
		t.Fatal("a watcher with paired hosts off")
	}
}

func TestAttentionShowsAProblemNoPageHasRead(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	eng := hosttest.NewEngine("e", unhealthy("sick"))
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, eng)
	if body := rig.get("/attention").Body.String(); strings.Contains(body, "sick") || eng.Lists() != 0 {
		t.Fatalf("before the watcher: %d reads", eng.Lists())
	}
	watch := rig.handler.HostWatcher(nil)
	watch.Pass(t.Context())
	watch.Wait()
	body := rig.get("/attention").Body.String()
	for _, want := range []string{"sick", `href="/hosts/` + id + `/containers/`, "unhealthy"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	if eng.Lists() != 1 {
		t.Errorf("reads: %d", eng.Lists())
	}
}
