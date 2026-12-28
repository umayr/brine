package deploys

import (
	"context"
	"errors"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// Why a stack does not get another target. None of them changed anything.
var (
	// ErrHasContainers is a stack with containers where it is. A change of target
	// removes nothing, so they would be left behind with nobody to manage them.
	ErrHasContainers = errors.New("the stack has containers on its target")
	// ErrContainersUnread and ErrHostUnreached mean it is not known whether it has.
	ErrContainersUnread = errors.New("the containers on the stack's target cannot be read")
	ErrHostUnreached    = errors.New("the stack's host is not connected")
	// The rest refuse LeaveLostHost.
	ErrNoHost        = errors.New("the stack is on no paired host")
	ErrHostConnected = errors.New("the stack's host is connected")
	ErrConfirmName   = errors.New("the stack's name was not typed")
)

// SetTarget has a stack without containers deploy to another host from now on:
// a paired one by its ID, or Brine's own machine as "".
func (s *Service) SetTarget(ctx context.Context, stack *store.Stack, to string) error {
	return s.Requests.SetTarget(ctx, stack.ID, func() error {
		if err := s.noContainers(ctx, stack); err != nil {
			return err
		}
		return s.stacks.SetHost(stack.ID, to)
	})
}

func (s *Service) noContainers(ctx context.Context, stack *store.Stack) error {
	if stack.Host == "" {
		if s.here == nil {
			return ErrContainersUnread
		}
		all, err := s.here(ctx)
		if err != nil {
			return ErrContainersUnread
		}
		for _, c := range all {
			if c.Stack == stack.Name {
				return ErrHasContainers
			}
		}
		return nil
	}
	c, err := s.Client(stack.Host)
	if err != nil {
		return ErrHostUnreached
	}
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return ErrContainersUnread
	}
	for _, c := range list.GetContainers() {
		if c.GetStack() == stack.Name {
			return ErrHasContainers
		}
	}
	return nil
}

// LeaveLostHost has a stack whose host cannot be reached deploy to another one,
// keeping its recipe and files, once its name was typed. What runs on the old
// host stays unknown and nothing is sent anywhere. Git auto-deploy is turned off
// first, which paused reports, so that a person reviews the next deploy.
func (s *Service) LeaveLostHost(ctx context.Context, stack *store.Stack, to, confirm string) (paused bool, err error) {
	if stack.Host == "" {
		return false, ErrNoHost
	}
	host, paired := s.hosts.Paired.Get(stack.Host)
	if paired && host.Connected && host.Refused == "" {
		return false, ErrHostConnected
	}
	if confirm != stack.Name {
		return false, ErrConfirmName
	}
	change := func() error {
		// Refused before auto-deploy is touched.
		if err := s.stacks.NameFree(to, stack.Name, stack.ID); err != nil {
			return err
		}
		if stack.Git != nil && stack.Git.AutoDeploy {
			if err := s.PauseAutoDeploy(stack.ID); err != nil {
				return err
			}
			paused = true
		}
		return s.stacks.SetHost(stack.ID, to)
	}
	if paired {
		// It may come back and answer.
		err = s.Requests.SetTarget(ctx, stack.ID, change)
	} else {
		err = s.Requests.LeaveHost(ctx, stack.ID, stack.Host, change)
	}
	return paused, err
}
