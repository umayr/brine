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
	// Before holds, for every file changed so since a person last applied a plan
	// of the stack, the SourceMark of what it was before the first such change.
	// It is empty once a person has applied one.
	Before map[string]string `json:"before,omitempty"`
}

// AgentSources keeps AgentSource.
type AgentSources interface {
	// CreateAgentFiles is CreateFiles of files an agent wrote.
	CreateAgentFiles(name, entrypoint string, files map[string]string) (*Stack, error)
	MarkAgentSource(name string, before map[string]string) error
	AgentUnseen(name string) (bool, error)
	AgentSourceSeen(name string, through time.Time) error
}

// SourceMark is what AgentSource keeps of a file: a digest of its text, or ""
// where there is no such file.
func SourceMark(text string, there bool) string {
	if !there {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// agentWrote marks the files in before, which holds their SourceMark before the
// change. What an earlier mark holds stays: that is what a person last saw.
func (s *Stack) agentWrote(before map[string]string) {
	if s.Agent == nil {
		s.Agent = &AgentSource{}
	}
	s.Agent.At = time.Now().UTC()
	for name, mark := range before {
		if _, ok := s.Agent.Before[name]; ok {
			continue
		}
		if s.Agent.Before == nil {
			s.Agent.Before = map[string]string{}
		}
		s.Agent.Before[name] = mark
	}
}

// CreateAgentFiles implements [AgentSources]. The stack is never there unmarked.
func (s *FSStore) CreateAgentFiles(name, entrypoint string, files map[string]string) (*Stack, error) {
	return s.createFiles(name, entrypoint, files, true, nil)
}

// MarkAgentSource records that an agent's text takes the place of the files in
// before, which holds their SourceMark until then. It is called before the files
// change, and again once they have, so that a plan which read them in between is
// not taken for one of the new text.
func (s *FSStore) MarkAgentSource(name string, before map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return err
	}
	stack.agentWrote(before)
	return s.writeMetaRaw(stack)
}

// AgentUnseen reports whether the stack's source holds what an agent wrote and
// nobody has applied a plan of since. It does not once every such file is again
// as it was. With an error it is not known.
func (s *FSStore) AgentUnseen(name string) (bool, error) {
	stack, err := s.Get(name)
	if err != nil {
		return false, err
	}
	if stack.Agent == nil || len(stack.Agent.Before) == 0 {
		return false, nil
	}
	if stack.Git != nil { // another source by now, which nobody has seen either
		return true, nil
	}
	files, err := s.SourceFiles(name)
	if err != nil {
		return false, err
	}
	for path, was := range stack.Agent.Before {
		text, there := "", slices.Contains(files, path)
		if there {
			if text, err = s.ReadSourceFile(name, path); err != nil {
				return false, fmt.Errorf("read %s: %w", path, err)
			}
		}
		if SourceMark(text, there) != was {
			return true, nil
		}
	}
	return false, nil
}

// AgentSourceSeen records that a person applied a plan which began to read the
// stack at through. A mark made since then stays.
func (s *FSStore) AgentSourceSeen(name string, through time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return err
	}
	if stack.Agent == nil || len(stack.Agent.Before) == 0 || !through.After(stack.Agent.At) {
		return nil
	}
	stack.Agent.Before = nil
	return s.writeMetaRaw(stack)
}
