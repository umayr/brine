package deploys

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Going back: to saved data, and to the files of an earlier deploy. Each is
// asked for by a person or by a call that carries the stack's name; no trigger
// and no Git deploy does it.

// Restore puts one snapshot back. pause turns Git auto-deploy off before
// anything is sent.
func (s *Service) Restore(ctx context.Context, id store.StackID, by, service, snapshot, confirm string, unrecorded, pause bool, takeOver ...string) (hostdeploy.AutomateResult, error) {
	in, stack, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionUp, SendOptions: hostdeploy.SendOptions{Confirm: confirm}, TakeOverVolumes: takeOver})
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.Restore = map[string]string{service: snapshot}
	if unrecorded {
		in.RestoreUnrecorded = []string{snapshot}
	}
	if pause && s.AutoDeploys(stack) {
		in.BeforeSend = func() error { return s.PauseAutoDeploy(id) }
	}
	return s.Requests.Automate(ctx, in, nil)
}

// SavedData lists what a stack's host has saved of its data, and which
// images that host has, nil when they could not be read.
func (s *Service) SavedData(ctx context.Context, id store.StackID) ([]*agentapi.DataSnapshot, hostdeploy.ImagePresence, error) {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return nil, nil, err
	}
	host, ok := s.Host(stack)
	if !ok {
		return nil, nil, hostdeploy.ErrNotDeployable
	}
	items, err := s.Requests.Snapshots(ctx, id, host)
	if err != nil || len(items) == 0 {
		return items, nil, err
	}
	return items, s.Requests.HostImages(ctx, host), nil
}

// ErrMayBeWriting refuses, over the API, accepting data while a restore command
// may still be writing it, unless the caller says that it knows.
var ErrMayBeWriting = hostdeploy.NamedForAPI("restore_may_still_be_writing", hostdeploy.NewNotSent("the restore command may still be writing; check the host, then send may_be_writing"))

// DataUnknown lists the stack's services with unknown data, from its records and
// what its host last said. It asks no host.
func (s *Service) DataUnknown(stack *store.Stack) []hostdeploy.Unknown {
	host, ok := s.Host(stack)
	if !ok {
		return nil
	}
	records, err := s.Requests.Store.ListSince(stack.ID, stack.CreatedAt)
	noted, unread := s.Requests.Store.Noted(stack.ID)
	if err != nil || unread != nil {
		return nil
	}
	return noted.With(hostdeploy.DataUnknown(records, host), records, host, stack.CreatedAt)
}

// Accept runs services on data a restore left unknown. fresh saves nothing of
// it first.
func (s *Service) Accept(ctx context.Context, id store.StackID, by string, services []string, confirm string, mayBeWriting, fresh bool, takeOver ...string) (hostdeploy.AutomateResult, error) {
	in, stack, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionUp, SendOptions: hostdeploy.SendOptions{Confirm: confirm}, TakeOverVolumes: takeOver})
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	in.AcceptData = services
	if fresh {
		in.SkipSnapshots = services
	}
	known := s.DataUnknown(stack)
	// Of a stack made again, Brine knows nothing until the host says it.
	if slices.ContainsFunc(services, func(service string) bool {
		return !slices.ContainsFunc(known, func(u hostdeploy.Unknown) bool { return u.Service == service })
	}) {
		if err := s.Requests.AskUnknown(ctx, in); err != nil {
			return hostdeploy.AutomateResult{}, err
		}
		known = s.DataUnknown(stack)
	}
	for _, u := range known {
		if !slices.Contains(services, u.Service) {
			continue
		}
		if u.MayBeWriting && !mayBeWriting {
			return hostdeploy.AutomateResult{}, ErrMayBeWriting
		}
		if fresh && u.ServiceCreated {
			return hostdeploy.AutomateResult{}, fmt.Errorf("%w: %s has a container that may have written, so it cannot start fresh", hostdeploy.ErrDataRequest, u.Service)
		}
	}
	return s.Requests.Automate(ctx, in, nil)
}

// GoBackResult is what a go back made over the API did besides the deploy.
type GoBackResult struct {
	hostdeploy.AutomateResult
	Paused bool
	// Changed names the variables that differ from that deploy, and Known is
	// false when Brine cannot tell.
	Changed []string
	Known   bool
}

// GoBack plans and applies a go back to the deploy with the request
// ID earlier, as the review page does, with rollback where the host supports it.
// pause turns Git auto-deploy off before anything is sent.
func (s *Service) GoBack(ctx context.Context, id store.StackID, by, earlier string, pause bool, takeOver ...string) (GoBackResult, error) {
	var out GoBackResult
	in, stack, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, DeployOptions: hostdeploy.DeployOptions{GoBack: earlier, Rollback: hostdeploy.IfSupported}, TakeOverVolumes: takeOver})
	if err != nil {
		return out, err
	}
	if pause && s.AutoDeploys(stack) {
		in.BeforeSend = func() error {
			err := s.PauseAutoDeploy(id)
			out.Paused = err == nil
			return err
		}
	}
	out.AutomateResult, err = s.Requests.Automate(ctx, in, nil)
	if out.Record != nil {
		out.Changed, out.Known = s.ChangedSince(out.Record)
	}
	return out, err
}

// ChangedSince names the variables that differ between a go back and the deploy
// it goes back to.
func (s *Service) ChangedSince(rec *hostdeploy.Record) ([]string, bool) {
	earlier, err := s.Requests.Store.Load(rec.StackID, rec.GoBack)
	if err != nil {
		return nil, false
	}
	names, known := s.Requests.Store.ChangedVariables(earlier, rec)
	// As the Variables pages name them.
	for i, name := range names {
		names[i] = strings.TrimPrefix(name, configvars.Prefix)
	}
	return names, known
}
