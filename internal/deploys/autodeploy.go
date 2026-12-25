package deploys

import (
	"errors"
	"log"

	"github.com/umayr/brine/internal/store"
)

// ErrPauseAutoDeploy means Git auto-deploy could not be turned off, so the go
// back that asked for it was not sent.
var ErrPauseAutoDeploy = errors.New("Git auto-deploy could not be paused")

// PauseAutoDeploy turns Git auto-deploy off.
func (s *Service) PauseAutoDeploy(name string) error {
	stack, err := s.stacks.Get(name)
	if err == nil && stack.Git == nil {
		err = errors.New("the stack is not Git-backed")
	}
	if err == nil {
		src := *stack.Git
		src.AutoDeploy = false
		err = s.stacks.UpdateGitSource(name, &src)
	}
	if err != nil {
		log.Printf("stack %s: auto-deploy could not be paused: %v", name, err)
		return ErrPauseAutoDeploy
	}
	return nil
}

// AutoDeploys reports whether a stack takes part in Git auto-deploy: a Git
// stack with auto-deploy on that deploys through an agent, Brine's own or a
// paired host's.
func (s *Service) AutoDeploys(stack *store.Stack) bool {
	if stack == nil || stack.Git == nil || !stack.Git.AutoDeploy {
		return false
	}
	_, ok := s.Host(stack)
	return ok
}
