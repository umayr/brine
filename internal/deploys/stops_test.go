package deploys

import (
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// twoServices is a deployed stack of web and db on a paired host, and what
// Brine asks of it.
type twoServices struct {
	*rig
	t *testing.T
	// verbs is what the host's plan says of each service, none where unset.
	verbs map[string]string
}

func newTwoServices(t *testing.T) *twoServices {
	t.Helper()
	s := &twoServices{rig: storageRig(t), t: t, verbs: map[string]string{}}
	s.host.Answer = func(*agentapi.DeployRequest) (out []*agentapi.PlannedChange) {
		for _, service := range []string{"db", "web"} {
			verb := s.verbs[service]
			if verb == "" {
				verb = "none"
			}
			out = append(out, &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-" + service, Service: service}})
		}
		return out
	}
	// A first deploy creates: containers that were there would be taken over.
	s.verbs["db"], s.verbs["web"] = "create", "create"
	s.deploy(t)
	clear(s.verbs)
	return s
}

// send sends an action on the services named, or on the whole stack.
func (s *twoServices) send(action hostdeploy.Action, services ...string) {
	s.t.Helper()
	if _, err := s.RunServices(s.t.Context(), "web", "admin", action, services); err != nil {
		s.t.Fatal(action, services, err)
	}
}

// reports sets what the host's next results say of each service's container.
func (s *twoServices) reports(states map[string]string) {
	s.host.Resources = nil
	for service, state := range states {
		s.host.Resources = append(s.host.Resources, &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-" + service, Service: service}, Verb: "start", State: state})
	}
}

// stopped is the services whose kill Brine reads as its own stop.
func (s *twoServices) stopped() (out []string) {
	var list []engine.ContainerInfo
	for _, service := range []string{"db", "web"} {
		list = append(list, engine.ContainerInfo{Name: "web-" + service, Stack: "web", State: "exited", Status: "Exited (137) 1 minute ago", Labels: map[string]string{"dill.service": service}})
	}
	for _, c := range s.Marked(s.stack(s.t), list) {
		if c.Killed == engine.KilledByStop {
			out = append(out, ServiceOf(c, "web"))
		}
	}
	return out
}

func (s *twoServices) want(what string, services ...string) {
	s.t.Helper()
	if got := s.stopped(); !slices.Equal(got, services) {
		s.t.Errorf("%s: stopped %q, want %q", what, got, services)
	}
	_, err := s.MayKeep(s.t.Context(), s.stack(s.t))
	if all := len(services) == 2; errors.Is(err, ErrStoppedByPerson) != all {
		s.t.Errorf("%s: may keep: %v", what, err)
	}
}

func TestWhatIsStoppedFollowsEveryRequest(t *testing.T) {
	t.Parallel()
	s := newTwoServices(t)
	s.want("deployed")
	s.send(hostdeploy.ActionStop, "db")
	s.want("one stopped", "db")
	s.send(hostdeploy.ActionRestart, "web")
	s.want("the other restarted", "db")
	s.send(hostdeploy.ActionStop, "web")
	s.want("both stopped", "db", "web")
	s.send(hostdeploy.ActionStart, "db")
	s.want("one started", "web")
	s.send(hostdeploy.ActionStart)
	s.want("all started")
	s.send(hostdeploy.ActionStop)
	s.want("all stopped", "db", "web")
	s.send(hostdeploy.ActionStart, "web")
	s.want("one started of all", "db")
	s.send(hostdeploy.ActionStop)
	s.reports(map[string]string{"db": "done", "web": "done"})
	s.send(hostdeploy.ActionStart, "web")
	s.want("started with what it depends on")
}

func TestWhatARequestLeavesStopped(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		outcome, db string
		action      hostdeploy.Action
		want        []string
	}{
		"a declined start":                  {"declined", "", hostdeploy.ActionStart, []string{"db", "web"}},
		"a failed start":                    {"failed", "not_attempted", hostdeploy.ActionStart, []string{"db"}},
		"an unknown start":                  {"unknown", "", hostdeploy.ActionStart, []string{"db"}},
		"an unknown start with db":          {"unknown", "unknown", hostdeploy.ActionStart, nil},
		"a start that failed at db":         {"failed", "failed", hostdeploy.ActionStart, nil},
		"a failed deploy that did nothing":  {"failed", "not_attempted", hostdeploy.ActionUp, []string{"db", "web"}},
		"a failed deploy that changed some": {"failed", "done", hostdeploy.ActionUp, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTwoServices(t)
			s.send(hostdeploy.ActionStop)
			s.host.Outcome = hostdeploy.Outcome(c.outcome)
			if c.db != "" {
				s.reports(map[string]string{"db": c.db})
			}
			var services []string
			if c.action == hostdeploy.ActionStart {
				services = []string{"web"}
			}
			_, _ = s.RunServices(t.Context(), "web", "admin", c.action, services)
			if got := s.stopped(); !slices.Equal(got, c.want) {
				t.Errorf("stopped %q, want %q", got, c.want)
			}
		})
	}
}

// A stop whose outcome is not known, or that failed, is taken as a stop.
func TestAStopThatDidNotSucceedIsAStop(t *testing.T) {
	t.Parallel()
	for _, outcome := range []hostdeploy.Outcome{"failed", "unknown"} {
		s := newTwoServices(t)
		s.host.Outcome = outcome
		_, _ = s.RunServices(t.Context(), "web", "admin", hostdeploy.ActionStop, []string{"db"})
		if got := s.stopped(); !slices.Equal(got, []string{"db"}) {
			t.Errorf("%s: stopped %q", outcome, got)
		}
	}
}

// A stop after a deploy that failed on the way is a stop too.
func TestAStopAfterAFailedDeployHolds(t *testing.T) {
	t.Parallel()
	s := newTwoServices(t)
	s.host.Outcome = "failed"
	s.reports(map[string]string{"db": "done"})
	_, _ = s.RunServices(t.Context(), "web", "admin", hostdeploy.ActionUp, nil)
	s.host.Outcome = ""
	s.send(hostdeploy.ActionStop)
	s.want("stopped", "db", "web")
}

// Brine never starts by itself what a person stopped, and goes on for the rest.
func TestKeepLeavesWhatAPersonStopped(t *testing.T) {
	t.Parallel()
	s := newTwoServices(t)
	keep := func(action hostdeploy.Action, services []string, sent []string, alone bool) {
		t.Helper()
		applies := s.host.Applies
		err := s.Keep(t.Context(), "web", action, services, false)
		if sent == nil {
			if !errors.Is(err, ErrStoppedByPerson) || s.host.Applies != applies {
				t.Errorf("%s %q: sent, or %v", action, services, err)
			}
			return
		}
		if err != nil || s.host.Applies != applies+1 {
			t.Fatal(action, services, err)
		}
		req := s.host.Applied.GetRequest()
		if !slices.Equal(req.GetServices(), sent) || req.GetNoDeps() != alone {
			t.Errorf("%s %q: sent %q, alone %v", action, services, req.GetServices(), req.GetNoDeps())
		}
	}
	keep(hostdeploy.ActionRestart, []string{"web"}, []string{"web"}, false)
	s.send(hostdeploy.ActionStop, "db")
	keep(hostdeploy.ActionRestart, []string{"web"}, []string{"web"}, true)
	keep(hostdeploy.ActionStart, []string{"db", "web"}, []string{"web"}, true)
	keep(hostdeploy.ActionStart, []string{"db"}, nil, false)
	s.send(hostdeploy.ActionStop)
	keep(hostdeploy.ActionStart, []string{"db", "web"}, nil, false)
}

// A stopped service that does not run is no change outside Brine. Anything else
// still is, and a stack that is stopped as a whole is not checked.
func TestDriftOfAStackWithAStoppedService(t *testing.T) {
	t.Parallel()
	s := newTwoServices(t)
	check := func(what, running, unchecked string) {
		t.Helper()
		v := s.Drift(t.Context(), s.stack(t), "h1", true)
		if v.Running != running || v.Unchecked != unchecked {
			t.Errorf("%s: %q %q %v", what, v.Running, v.Unchecked, v.Err)
		}
	}
	s.send(hostdeploy.ActionStop, "db")
	s.verbs["db"] = "start"
	check("the stopped one", "matches", "")
	s.verbs["web"] = "start"
	check("another is down", "changed", "")
	s.verbs["web"], s.verbs["db"] = "", "recreate"
	check("the stopped one was changed", "changed", "")
	s.verbs["db"] = "start"
	s.send(hostdeploy.ActionStop, "web")
	check("each was stopped", "unchecked", "stopped through Brine")
	s.send(hostdeploy.ActionStop)
	check("all were stopped", "unchecked", "stopped through Brine")
}
