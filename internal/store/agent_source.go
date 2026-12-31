package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"
)

// AgentSource says that an agent wrote source of a stack, which a person
// accepted without having seen its plan on the host. It is kept on the stack, so
// it outlives Brine's process, and automation deploys nothing while it holds.
type AgentSource struct {
	// At is when a draft was last accepted, or source restored since.
	At time.Time `json:"at"`
	// Held is set by either, and ends once an apply of the stack by a person has
	// succeeded. It is of the whole stack: whatever becomes of the files that were
	// changed, it stays.
	Held bool `json:"held,omitempty"`
	// Before is the SourceDigest of what the stack was before the first such
	// change, or "" where there is nothing to go back to.
	Before string `json:"before,omitempty"`
	// Moved says that it is held for the new address, branch or folder of its
	// repository, and not for an agent. See MoveGitSource.
	Moved bool `json:"moved,omitempty"`
	// Restored says that it is held because an earlier version of the files was
	// restored, and not for an agent's draft.
	Restored bool `json:"restored,omitempty"`
	// Proposed says that it is held because a person's proposal was accepted,
	// and not for an agent's draft.
	Proposed bool `json:"proposed,omitempty"`
}

// agentWrote marks the stack, whose SourceDigest was before until then. What an
// earlier mark holds stays: that is what a person last deployed.
func (s *Stack) agentWrote(before string) {
	if s.Agent == nil {
		s.Agent = &AgentSource{}
	}
	s.Agent.At, s.Agent.Moved, s.Agent.Restored, s.Agent.Proposed = time.Now().UTC(), false, false, false
	if !s.Agent.Held {
		s.Agent.Held, s.Agent.Before = true, before
	}
}

// CreateAgentFiles is CreateFiles of files an agent wrote. The stack is never
// there unmarked.
func (s *FSStore) CreateAgentFiles(host, name, entrypoint string, files map[string]string) (*Stack, error) {
	return s.createFiles(host, name, entrypoint, files, true, nil)
}

// SourceDigest is a digest of everything a deploy sends of the stack: which file
// is its entrypoint, and every file's name and text.
func (s *FSStore) SourceDigest(id StackID) (string, error) {
	stack, err := s.Get(id)
	if err != nil {
		return "", err
	}
	files, err := s.SourceFiles(id)
	if err != nil {
		return "", err
	}
	slices.Sort(files)
	all := sha256.New()
	fmt.Fprintf(all, "%q\n", stack.EffectiveEntrypoint())
	for _, file := range files {
		text, err := s.ReadSourceFile(id, file)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", file, err)
		}
		fmt.Fprintf(all, "%q %x\n", file, sha256.Sum256([]byte(text)))
	}
	return hex.EncodeToString(all.Sum(nil)), nil
}

// MarkAgentSource records that an agent's text takes the place of source whose
// SourceDigest is before. It is called before the files change, and again once
// they have, so that a plan which read them in between is not taken for one of
// the new text.
func (s *FSStore) MarkAgentSource(id StackID, before string) error {
	return s.mark(id, func(stack *Stack) { stack.agentWrote(before) })
}

// MarkRestored is MarkAgentSource for an earlier version of the stack's files. It
// may hold an agent's text, and nobody has seen its plan since.
func (s *FSStore) MarkRestored(id StackID, before string) error {
	return s.mark(id, func(stack *Stack) {
		agents := stack.Agent != nil && stack.Agent.Held && !stack.Agent.Restored && !stack.Agent.Proposed
		stack.agentWrote(before)
		stack.Agent.Restored = !agents
	})
}

// MarkProposed is MarkAgentSource for a person's proposal that an owner
// accepted. Where an agent's text is held already, that is still what is said.
func (s *FSStore) MarkProposed(id StackID, before string) error {
	return s.mark(id, func(stack *Stack) {
		agents := stack.Agent != nil && stack.Agent.Held && !stack.Agent.Restored && !stack.Agent.Proposed && !stack.Agent.Moved
		stack.agentWrote(before)
		stack.Agent.Proposed = !agents
	})
}

// SourceProposed is whether what AgentUnseen reports is AgentSource.Proposed.
func (s *FSStore) SourceProposed(id StackID) (bool, error) {
	stack, err := s.Get(id)
	return err == nil && stack.Agent != nil && stack.Agent.Held && stack.Agent.Proposed, err
}

func (s *FSStore) mark(id StackID, how func(*Stack)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return err
	}
	how(stack)
	return s.writeMetaRaw(stack)
}

// SourceRestored is whether what AgentUnseen reports is AgentSource.Restored.
func (s *FSStore) SourceRestored(id StackID) (bool, error) {
	stack, err := s.Get(id)
	return err == nil && stack.Agent != nil && stack.Agent.Held && stack.Agent.Restored, err
}

// AgentUnseen reports whether the stack's source holds what an agent wrote and
// no person has deployed since. It does not while all of the source is again as
// it was before. With an error it is not known.
func (s *FSStore) AgentUnseen(id StackID) (bool, error) {
	stack, err := s.Get(id)
	if err != nil {
		return false, err
	}
	if stack.Agent == nil || !stack.Agent.Held {
		return false, nil
	}
	// A Git stack has another source by now, which nobody has seen either.
	if stack.Git != nil || stack.Agent.Before == "" {
		return true, nil
	}
	now, err := s.SourceDigest(id)
	return now != stack.Agent.Before, err
}

// AgentSourceSeen records that a person's apply succeeded, of a plan which began
// to read the stack at through. A mark made since then stays.
func (s *FSStore) AgentSourceSeen(id StackID, through time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return err
	}
	if stack.Agent == nil || !stack.Agent.Held || !through.After(stack.Agent.At) {
		return nil
	}
	stack.Agent.Held, stack.Agent.Before, stack.Agent.Moved, stack.Agent.Restored, stack.Agent.Proposed = false, "", false, false, false
	return s.writeMetaRaw(stack)
}
