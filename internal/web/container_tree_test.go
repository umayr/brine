package web

import (
	"slices"
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

func treeNames(groups []ctrGroup) (names []string) {
	for _, g := range groups {
		names = append(names, g.Name)
	}
	return names
}

func TestContainerTreeGroupsByStackAndPutsProblemsFirst(t *testing.T) {
	t.Parallel()
	list := []engine.ContainerInfo{
		{ID: "1", Name: "a-web", Stack: "alpha", State: "running"},
		{ID: "2", Name: "z-web", Stack: "zulu", State: "running"},
		{ID: "3", Name: "z-db", Stack: "zulu", State: "exited", Status: "Exited (137) 1 minute ago"},
		{ID: "4", Name: "z-job", Stack: "zulu", State: "exited", Status: "Exited (0) 1 hour ago", Labels: map[string]string{"dill.job": "backup"}},
		{ID: "5", Name: "cli", Stack: "byhand", State: "running"},
		{ID: "6", Name: "plex", State: "exited", Status: "Exited (0) 1 hour ago", Labels: map[string]string{composeProjectLabel: "media"}},
		{ID: "7", Name: "loose", State: "running"},
		{ID: "8", Name: "far", Stack: "remote", State: "running"},
	}
	// "remote" deploys to a paired host, so what has its name here is not it.
	tree := containerTree(localGroupID, "pantry", "local", list, []*store.Stack{{ID: "alpha", Name: "alpha"}, {ID: "zulu", Name: "zulu"}, {ID: "remote", Name: "remote", Host: "h1"}}, false)
	if got := treeNames(tree.Mine); !slices.Equal(got, []string{"zulu", "alpha"}) {
		t.Fatalf("Brine's stacks: %v", got)
	}
	if got := treeNames(tree.Others); !slices.Equal(got, []string{"media", "byhand", "remote", "loose"}) {
		t.Fatalf("other tools: %v", got)
	}
	// One of no stack and no project is a row of its own, not a group.
	if loose := tree.Others[3]; !loose.Alone || len(loose.Members) != 1 || !loose.Members[0].Other {
		t.Fatalf("loose: %+v", loose)
	}
	zulu := tree.Mine[0]
	if !zulu.Open || zulu.Level != levelWrong || zulu.Href != "/stacks/local/zulu" || len(zulu.Words) != 1 || zulu.Words[0].Text != "1 killed" || zulu.Members[0].Name != "z-db" {
		t.Fatalf("zulu: %+v", zulu)
	}
	list[2].Killed = engine.KilledByStop
	zulu = containerTree(localGroupID, "pantry", "local", list, []*store.Stack{{ID: "zulu", Name: "zulu"}}, false).Mine[0]
	if zulu.Open || zulu.Level != levelOff || zulu.Words[0].Text != "1 stopped" || zulu.Members[0].Label != "Stopped" {
		t.Fatalf("zulu, stopped: %+v", zulu)
	}
	if media := tree.Others[0]; media.Open || media.Level != levelOff || media.Href != "" {
		t.Fatalf("media: %+v", media)
	}
}

// What Dill runs for a stack's jobs, probes and moves is listed with the
// stack, not among other tools' containers, and says nothing of its services.
func TestContainerTreeListsJobContainersWithTheirStack(t *testing.T) {
	t.Parallel()
	list := []engine.ContainerInfo{
		{ID: "1", Name: "a-web", Stack: "alpha", State: "running"},
		{ID: "2", Name: "dill-job-1", State: "exited", Status: "Exited (1) 1 hour ago", Labels: map[string]string{"dill.job-stack": "alpha", "dill.job-name": "backup"}},
		{ID: "3", Name: "probe", State: "created", Labels: map[string]string{"dill.probe": "alpha"}},
		{ID: "4", Name: "move", State: "running", Labels: map[string]string{"dill.move-helper": "alpha"}},
		{ID: "5", Name: "dill-job-2", State: "exited", Status: "Exited (0) 1 hour ago", Labels: map[string]string{"dill.job-stack": "quiet", "dill.job-name": "backup"}},
		{ID: "6", Name: "dill-job-3", State: "exited", Status: "Exited (0) 1 hour ago", Labels: map[string]string{"dill.job-stack": "byhand", "dill.job-name": "backup"}},
	}
	tree := containerTree(localGroupID, "pantry", "local", list, []*store.Stack{{ID: "alpha", Name: "alpha"}, {ID: "quiet", Name: "quiet"}}, false)
	if got := treeNames(tree.Mine); !slices.Equal(got, []string{"quiet", "alpha"}) {
		t.Fatalf("Brine's stacks: %v", got)
	}
	// A stack Brine does not have keeps its jobs under its own name.
	if got := treeNames(tree.Others); !slices.Equal(got, []string{"byhand"}) {
		t.Fatalf("other tools: %v", got)
	}
	if alpha := tree.Mine[1]; len(alpha.Members) != 4 || alpha.Level != levelOK || alpha.Mark != "Running" || alpha.Open {
		t.Fatalf("alpha: %+v", alpha)
	}
	if quiet := tree.Mine[0]; quiet.Level != levelOff || quiet.Mark != "No service containers" {
		t.Fatalf("a stack with only a job's container: %+v", quiet)
	}
}

func TestContainerTreeNeverShowsALastReportAsFine(t *testing.T) {
	t.Parallel()
	list := []engine.ContainerInfo{{ID: "1", Name: "web", Stack: "alpha", State: "running"}, {ID: "2", Name: "db", Stack: "alpha", State: "running"}}
	g := containerTree("h1", "attic", "attic", list, []*store.Stack{{ID: "alpha", Name: "alpha", Host: "h1"}}, true).Mine[0]
	if g.Level != levelUnknown || g.Open || g.Words[0].Text != "last reported" {
		t.Fatalf("group: %+v", g)
	}
	for _, m := range g.Members {
		if m.Level != levelUnknown || !m.Stale || m.Href != "/hosts/h1/containers/"+m.ID {
			t.Fatalf("member: %+v", m)
		}
	}
}

// A project is offered while some of it is in no stack of its host.
func TestWhatWasBroughtInIsNotOfferedAgain(t *testing.T) {
	t.Parallel()
	member := func(service string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: service, Name: "shop-" + service + "-1", State: "running",
			Labels: map[string]string{composeProjectLabel: "shop", "com.docker.compose.service": service}}
	}
	list := []engine.ContainerInfo{member("web"), member("db")}
	taken := func(host string, services ...string) *store.Stack {
		return &store.Stack{Name: "a", Host: host, BroughtFrom: &store.ComposeApp{Project: "shop", Services: services}}
	}
	for name, c := range map[string]struct {
		stacks []*store.Stack
		offers bool
	}{
		"none":                  {nil, true},
		"all of it":             {[]*store.Stack{taken("")}, false},
		"a part of it":          {[]*store.Stack{taken("", "web")}, true},
		"each part":             {[]*store.Stack{taken("", "web"), taken("", "db")}, false},
		"on another host":       {[]*store.Stack{taken("h1")}, true},
		"another project's one": {[]*store.Stack{{Name: "shop", BroughtFrom: &store.ComposeApp{Project: "blog"}}}, true},
	} {
		if got := containerTree(localGroupID, "pantry", "local", list, c.stacks, false).Others[0].Bring != ""; got != c.offers {
			t.Errorf("%s: offered %v", name, got)
		}
	}
}
