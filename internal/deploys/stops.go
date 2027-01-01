package deploys

// What of a stack a person stopped.

import (
	"slices"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Stops is what the starts, stops and restarts since a stack's last deploy left
// stopped.
type Stops struct {
	// all is a stop of the whole stack, which names no services, so that other,
	// the services that are not as all says, can be "all but these".
	all   bool
	other map[string]bool
}

// Stopped reports that the whole stack is stopped.
func (s Stops) Stopped() bool { return s.all && len(s.other) == 0 }

// StoppedService reports that a service is stopped.
func (s Stops) StoppedService(name string) bool { return s.all != s.other[name] }

// Any reports that the stack or some of it is stopped.
func (s Stops) Any() bool { return s.all || len(s.other) > 0 }

// set notes a stop or start of the services named, or of all when none is.
func (s *Stops) set(stopped bool, services []string) {
	if len(services) == 0 {
		*s = Stops{all: stopped}
		return
	}
	for _, name := range services {
		if stopped == s.all {
			delete(s.other, name)
			continue
		}
		if s.other == nil {
			s.other = map[string]bool{}
		}
		s.other[name] = true
	}
}

// of settles s against the services a deploy made: all of them stopped is the
// stack stopped, and none of them is nothing stopped.
func (s Stops) of(services map[string]bool) Stops {
	stopped := 0
	for name := range services {
		if s.StoppedService(name) {
			stopped++
		}
	}
	switch {
	case len(services) == 0:
		return s
	case stopped == len(services):
		return Stops{all: true}
	case stopped == 0:
		return Stops{}
	}
	return s
}

// stopsOf goes through the requests sent to host, oldest first. One that was
// declined or fenced changed nothing. A stop is a stop however it ended, so that
// Brine never starts what a person meant to be down. A start or restart, however
// it ended, takes out the services it names, which a person asked to be up, and
// those its result says it went to start with them. A deploy, down, teardown or
// recover starts over, unless it failed and changed nothing.
func stopsOf(mine []*hostdeploy.Record, host string) Stops {
	recs := slices.DeleteFunc(slices.Clone(mine), func(r *hostdeploy.Record) bool {
		return r.Host != host || r.State == hostdeploy.StateReviewed || r.Fenced || r.Outcome == hostdeploy.OutcomeDeclined
	})
	slices.SortStableFunc(recs, func(a, b *hostdeploy.Record) int { return a.Sent().Compare(b.Sent()) })
	var s Stops
	for _, rec := range recs {
		switch rec.ActionName() {
		case hostdeploy.ActionStop:
			s.set(true, rec.Services())
		case hostdeploy.ActionStart, hostdeploy.ActionRestart:
			services := rec.Services()
			if len(services) > 0 && s.Any() {
				services = append(append(services, startedBy(rec)...), rec.NotStopped...)
			}
			s.set(false, services)
		default:
			// A job is no attempt, and leaves what is stopped as it is.
			if s.Any() && mayHaveChanged(rec) {
				s = Stops{}
			}
		}
	}
	return s
}

// mayHaveChanged reports a deploy, down, teardown or recover that did not fail
// without changing anything.
func mayHaveChanged(rec *hostdeploy.Record) bool {
	a := hostAttempts([]*hostdeploy.Record{rec}, rec.Host)
	return len(a) == 1 && (a[0].State != attemptError || a[0].Effects != "none")
}

// startedBy are the services whose containers the result of a start or restart
// says it went to start: those named and what they depend on.
func startedBy(rec *hostdeploy.Record) (out []string) {
	for _, r := range hostdeploy.ResultOf(rec).GetResources() {
		if r.GetResource().GetKind() != "container" {
			continue
		}
		switch r.GetState() {
		case "done", "failed", "unknown":
			out = append(out, r.GetResource().GetService())
		}
	}
	return out
}

// PlanServices are the services with a container in the record's plan, or none
// when there is no plan to read.
func PlanServices(r *hostdeploy.Record) map[string]bool {
	var plan agentapi.DeployPlan
	if r == nil || protojson.Unmarshal(r.Plan, &plan) != nil {
		return nil
	}
	out := map[string]bool{}
	for _, c := range plan.GetChanges() {
		if c.GetResource().GetKind() == "container" && c.GetVerb() != "remove" && c.GetResource().GetService() != "" {
			out[c.GetResource().GetService()] = true
		}
	}
	return out
}

// Stops is what of the stack is stopped. Records that cannot be read say
// nothing.
func (s *Service) Stops(st *store.Stack) Stops {
	host, ok := s.Host(st)
	if !ok {
		return Stops{}
	}
	read, err := s.Facts(st, host)
	if err != nil {
		return Stops{}
	}
	return read.Stops
}
