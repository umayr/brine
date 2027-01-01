package deploys

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// What Brine asks before it starts or restarts an app by itself, see package
// server's keeper.

// keeperActor is who the records say started or restarted an app that needed it.
const keeperActor = "Brine (reliability)"

var (
	// ErrStoppedByPerson is a stack that was stopped, or a request of no more
	// than services that were.
	ErrStoppedByPerson = errors.New("the stack was stopped")
	errUnresolved      = errors.New("the outcome of an earlier request is not known or not settled")
	errNeverDeployed   = errors.New("Brine has no record of deploying the stack")
)

// MayKeep says why Brine may not start or restart a stack by itself now, or nil,
// and when the stack was last deployed. What cannot be read is a reason. Of a
// stack that is stopped in part it may: see Keep.
func (s *Service) MayKeep(ctx context.Context, st *store.Stack) (deployed time.Time, err error) {
	host, ok := s.Host(st)
	if !ok {
		return deployed, hostdeploy.ErrNotDeployable
	}
	read, err := s.Facts(st, host)
	if err != nil {
		return deployed, err
	}
	if read.Deploy == nil {
		return deployed, errNeverDeployed
	}
	deployed = read.Deploy.Sent()
	if read.Stopped() {
		return deployed, ErrStoppedByPerson
	}
	if unresolved, err := s.Unresolved(st.ID); err != nil || unresolved {
		return deployed, errors.Join(err, errUnresolved)
	}
	if err := s.Requests.NotMoving(ctx, st.ID); err != nil {
		return deployed, err
	}
	if err := s.Requests.AgentSourceHeld(st.ID); err != nil {
		return deployed, err
	}
	return deployed, s.Requests.Deployable(ctx, host)
}

// CheckStorage has a stack's host look at the storage its containers need.
func (s *Service) CheckStorage(ctx context.Context, st *store.Stack) (*agentapi.CheckStorageResponse, error) {
	host, ok := s.Host(st)
	if !ok {
		return nil, hostdeploy.ErrNotDeployable
	}
	client, err := s.Client(host)
	if err != nil {
		return nil, err
	}
	return client.CheckStorage(ctx, &agentapi.CheckStorageRequest{Stack: st.Name})
}

// Keep starts or restarts services of a stack as a person would, and waits for
// it. An error is anything but a success. alone leaves what they depend on as it
// is. A service a person stopped is left out, and while any is stopped the rest
// go alone, so that none is started with them.
func (s *Service) Keep(ctx context.Context, id store.StackID, action hostdeploy.Action, services []string, alone bool) error {
	st, err := s.stacks.Get(id)
	if err != nil {
		return err
	}
	host, ok := s.Host(st)
	if !ok {
		return hostdeploy.ErrNotDeployable
	}
	read, err := s.Facts(st, host)
	if err != nil {
		return err
	}
	if read.Any() {
		services, alone = slices.DeleteFunc(slices.Clone(services), read.StoppedService), true
		if len(services) == 0 {
			return ErrStoppedByPerson // none named would be all of them
		}
	}
	out, err := s.automate(ctx, id, hostdeploy.PlanInput{Actor: keeperActor, Action: action, Services: services, NoDeps: alone,
		// A broken app would never say yes.
		SendOptions: hostdeploy.SendOptions{Unasked: true}}, nil)
	if held := hostdeploy.HeldBy(out, err); held != nil {
		return held
	}
	if err == nil && (out.Record == nil || out.Record.Outcome != hostdeploy.OutcomeSucceeded) {
		err = fmt.Errorf("%s did not succeed", action)
	}
	return err
}
