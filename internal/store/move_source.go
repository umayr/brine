package store

import (
	"fmt"
	"path/filepath"
	"time"
)

// MoveGitSource gives a stack of a connected repository its source at the
// repository's new place. With same, its files there are those it had, and it goes
// on as it is. Else whatever deploys it by itself is held until a person has
// applied a plan: see AgentSource. Repeating it is fine.
func (s *FSStore) MoveGitSource(id StackID, to GitSource, same *SameFiles) error {
	if err := validateFolder(to.Folder); err != nil {
		return err
	}
	return s.updateRepositoryStack(id, func(stack *Stack) error {
		if stack.Git.Repository != to.Repository {
			return fmt.Errorf("stack %q is of another repository", stack.Name)
		}
		to.ReadOnly, to.AutoDeploy, to.AutoDeployOn = stack.Git.ReadOnly, stack.Git.AutoDeploy, stack.Git.AutoDeployOn
		stack.Git = &to
		stack.PklPath = filepath.Join(s.filesDir(id, &to), stack.EffectiveEntrypoint())
		if stack.SameFiles = same; same != nil {
			return nil
		}
		agents := stack.Agent != nil && stack.Agent.Held && !stack.Agent.Moved && !stack.Agent.Proposed
		stack.agentWrote("")
		stack.Agent.Moved = !agents
		return nil
	})
}

// SetPollInterval gives a stack of a connected repository its interval.
func (s *FSStore) SetPollInterval(id StackID, interval string) error {
	return s.updateRepositoryStack(id, func(stack *Stack) error {
		stack.Git.PollInterval = interval
		return nil
	})
}

func (s *FSStore) updateRepositoryStack(id StackID, change func(*Stack) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return err
	}
	if stack.Git == nil || stack.Git.Repository == "" {
		return fmt.Errorf("stack %q is of no connected repository", stack.Name)
	}
	if err := change(stack); err != nil {
		return err
	}
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// SourceMoved is whether what AgentUnseen reports is AgentSource.Moved.
func (s *FSStore) SourceMoved(id StackID) (bool, error) {
	stack, err := s.Get(id)
	return err == nil && stack.Agent != nil && stack.Agent.Held && stack.Agent.Moved, err
}
