package findings

import (
	"slices"
	"testing"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

func TestNoBackup(t *testing.T) {
	t.Parallel()
	writer := func(stack, name string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: name, Name: name, Stack: stack, State: "running", Status: "Up", WritesStorage: true}
	}
	quiet := engine.ContainerInfo{ID: "q", Name: "quiet-web", Stack: "quiet", State: "running", Status: "Up"}
	stopped := writer("stopped", "stopped-web")
	stopped.State, stopped.Status = "exited", "Exited (0) 1 hour ago"
	stacks := []*store.Stack{
		{ID: "a", Name: "writes"}, {ID: "b", Name: "quiet"}, {ID: "c", Name: "stopped"}, {ID: "d", Name: "bare"},
		{ID: "f", Name: "scheduled"}, {ID: "g", Name: "far", Host: "h1"},
		{ID: "i", Name: "aside"},
	}
	nas := []hosts.Host{{ID: "h1", Name: "nas", Connected: true}}
	facts := func() Facts {
		return Facts{StacksRead: Done, Stacks: stacks, ContainersRead: Done, DeploysRead: Done,
			JobRuns: map[store.StackID]deploys.StackRuns{"f": {Answered: true, Current: true, JobScheduled: true}},
			Containers: []engine.ContainerInfo{writer("writes", "writes-web"), writer("writes", "writes-db"), quiet, stopped,
				writer("scheduled", "scheduled-web"), writer("aside", "aside-web.dill-previous"),
				// Of another tool, and of a stack of the same name on another host.
				writer("", "loose"), writer("other", "other-web"), writer("far", "far-web")},
			HostsRead: Done, Hosts: nas, HostContainers: map[string]fleet.Reading{"h1": {State: fleet.Known, Containers: []engine.ContainerInfo{writer("far", "far-web")}}}}
	}
	found := func(f Facts) (at []string) {
		for _, one := range Judge(f, now).Findings {
			if one.Kind == StackNoBackup {
				if one.Severity != Warn || one.Word != "No backup" || one.Subject.StackID == "" || one.Subject.Host == "" {
					t.Errorf("%+v", one)
				}
				at = append(at, one.Subject.Stack)
			}
		}
		slices.Sort(at)
		return at
	}
	check := func(name string, f Facts, want ...string) {
		t.Helper()
		if got := found(f); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	check("all read", facts(), "h1/far", "local/stopped", "local/writes")

	// A routine backs up what no schedule of the stack's own does, paused or
	// not there.
	routine := facts()
	routine.JobRuns["a"] = deploys.StackRuns{Answered: true, Current: true}
	routine.RoutineBacked = map[store.StackID]bool{"a": true, "g": true}
	check("by a routine", routine, "local/stopped")

	for name, change := range map[string]func(*Facts){
		"stacks unread":     func(f *Facts) { f.StacksRead = Unread },
		"stacks failed":     func(f *Facts) { f.StacksRead = Failed },
		"deploys unread":    func(f *Facts) { f.DeploysRead = Unread },
		"turned off":        func(f *Facts) { f.Off = map[Kind]bool{StackNoBackup: true} },
		"none can be there": func(f *Facts) { f.Stacks = nil },
	} {
		f := facts()
		change(&f)
		check(name, f)
	}
	for name, change := range map[string]func(*Facts){
		"containers unread": func(f *Facts) { f.ContainersRead = Unread },
		"containers failed": func(f *Facts) { f.ContainersRead = Failed },
	} {
		f := facts()
		change(&f)
		check(name, f, "h1/far")
		if !slices.ContainsFunc(Judge(f, now).NotJudged, func(n NotJudged) bool { return n.Source == SourceContainers && n.Host == "local" }) {
			t.Error(name, "is not said")
		}
	}
	for name, change := range map[string]func(*Facts){
		"host's containers not read":  func(f *Facts) { f.HostContainers = nil },
		"host's newest read failed":   func(f *Facts) { r := f.HostContainers["h1"]; r.Why = fleet.TimedOut; f.HostContainers["h1"] = r },
		"host not connected":          func(f *Facts) { f.Hosts = []hosts.Host{{ID: "h1", Name: "nas"}} },
		"hosts not visible":           func(f *Facts) { f.HostsRead, f.Hosts, f.HostContainers = Unread, nil, nil },
		"host's engine is not usable": func(f *Facts) { f.Hosts = []hosts.Host{{ID: "h1", Name: "nas", Connected: true, Refused: "No."}} },
	} {
		f := facts()
		change(&f)
		check(name, f, "local/stopped", "local/writes")
	}
}

// Only what is Optional can be turned off.
func TestOnlyOptionalFindingsAreTurnedOff(t *testing.T) {
	t.Parallel()
	all := map[Kind]bool{ContainerCrashed: true, ContainersSetAside: true, DiskFull: true}
	f := Facts{Off: all, StacksRead: Done, Stacks: []*store.Stack{{ID: "a", Name: "a"}}, ContainersRead: Done, Containers: []engine.ContainerInfo{
		{ID: "1", Name: "a-web", Stack: "a", State: "exited", Status: "Exited (1) 1 hour ago"},
		{ID: "2", Name: "a-db.dill-previous", Stack: "a", State: "exited", Status: "Exited (0) 1 hour ago"}},
		Disks: map[string]*Disk{"local": {Used: 0.95, At: now}}}
	var got []Kind
	for _, one := range Judge(f, now).Findings {
		got = append(got, one.Kind)
	}
	slices.Sort(got)
	if want := []Kind{ContainerCrashed, ContainersSetAside}; !slices.Equal(got, want) {
		t.Error(got, "want", want)
	}
}
