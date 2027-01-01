package deploys

// What Stop all and Bring back ask of a stack.

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/store"
)

// Containers are all containers on a host, read now, by stack name, those of no
// stack under "".
func (s *Service) Containers(ctx context.Context, host string) (map[string][]engine.ContainerInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	list, err := hostengine.New(s.Requests.Dir, host).ListContainers(ctx)
	if err != nil {
		return nil, err
	}
	return byStack(list), nil
}

// Running are the services of a stack that run, and whether every service that
// has a container does. list are the containers of the stack's name.
func Running(stack string, list []engine.ContainerInfo) (services []string, all bool) {
	has := map[string]bool{}
	for _, c := range ServiceContainers(stack, list) {
		if engine.SetAside(c) || ofJob(c) {
			continue
		}
		service := ServiceOf(c, stack)
		has[service] = has[service] || c.State == "running" || c.State == "restarting"
	}
	for service, runs := range has {
		if runs {
			services = append(services, service)
		}
	}
	slices.Sort(services)
	return services, len(services) == len(has)
}

// StartedOrStopped reports whether anything but the request since was sent for the
// stack after it that starts or stops what runs: a person's Start or Stop, a
// deploy, a down.
func (s *Service) StartedOrStopped(st *store.Stack, since string, at time.Time) (bool, error) {
	host, ok := s.Host(st)
	if !ok {
		return false, hostdeploy.ErrNotDeployable
	}
	// A record that many later requests pushed out leaves its time.
	switch from, err := s.Requests.Store.Load(st.ID, since); {
	case err == nil:
		at = from.Sent()
	case !errors.Is(err, hostdeploy.ErrNotFound) || at.IsZero():
		return false, err
	}
	records, err := s.Records(st.ID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(records, func(r *hostdeploy.Record) bool {
		if r.RequestID == since || r.Host != host || r.State == hostdeploy.StateReviewed || r.Fenced ||
			r.Outcome == hostdeploy.OutcomeDeclined || !r.Sent().After(at) {
			return false
		}
		switch r.ActionName() {
		case hostdeploy.ActionStart, hostdeploy.ActionStop, hostdeploy.ActionRestart:
			return true
		case hostdeploy.ActionUp, hostdeploy.ActionUpdate, hostdeploy.ActionDown, hostdeploy.ActionTeardown, hostdeploy.ActionRecover:
			return mayHaveChanged(r)
		}
		return false
	}), nil
}

// maintained reports whether the stack is stopped for maintenance, so that its
// scheduled jobs are left out.
func (s *Service) maintained(st *store.Stack) bool {
	return s.Maintained != nil && s.Maintained(st)
}
