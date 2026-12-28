package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/umayr/brine/internal/ownerfile"
)

// Who changed what a plan of a stack reads is kept until a deploy that was
// approved and succeeded has read it: on the stack for what is its own, and in
// one file for what every stack reads, the global variables.

// globalChanges holds when each person last changed a global variable.
const globalChanges = "global-changes.json"

// RecordChange records that by changed what a plan of the stack reads: its
// files, variables, secret bindings, target or backup job. Nobody, "", is not
// recorded, and nothing of a missing stack. It is no change that anything is
// told of, and leaves UpdatedAt.
func (s *FSStore) RecordChange(name, by string) error {
	if by == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil // nothing to record; the write that follows says so
	}
	if err != nil {
		return err
	}
	if stack.ChangedBy == nil {
		stack.ChangedBy = map[string]time.Time{}
	}
	stack.ChangedBy[by] = time.Now().UTC()
	return s.writeMetaRaw(stack)
}

// RecordMaker records who made the stack that was made just now, under its lock.
// A second person approves only what somebody is known to have written, so when
// that fails the stack is taken back. The error says whether it is gone.
func (s *FSStore) RecordMaker(name, by string) error {
	if s.RecordChange(name, by) == nil {
		return nil
	}
	if s.Delete(name) != nil {
		return errors.New("stack created, but who made it could not be saved")
	}
	return errors.New("stack not created: who made it could not be saved")
}

// RecordGlobalChange is RecordChange for what every stack reads.
func (s *FSStore) RecordGlobalChange(by string) error {
	if by == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed, err := s.readGlobalChanges()
	if err != nil {
		return err
	}
	changed[by] = time.Now().UTC()
	data, err := json.Marshal(changed)
	if err != nil {
		return err
	}
	return ownerfile.Replace(filepath.Join(s.dataDir, globalChanges), data)
}

func (s *FSStore) readGlobalChanges() (map[string]time.Time, error) {
	changed := map[string]time.Time{}
	data, err := os.ReadFile(filepath.Join(s.dataDir, globalChanges))
	if errors.Is(err, fs.ErrNotExist) {
		return changed, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &changed); err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", globalChanges, err)
	}
	if changed == nil {
		changed = map[string]time.Time{}
	}
	return changed, nil
}

// Changers is everyone who changed what a plan of the stack reads since the
// last approved deploy, sorted.
func (s *FSStore) Changers(id StackID) ([]string, error) {
	name := string(id)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return nil, err
	}
	all, err := s.readGlobalChanges()
	if err != nil {
		return nil, err
	}
	for who, at := range stack.ChangedBy {
		if at.After(all[who]) {
			all[who] = at
		}
	}
	maps.DeleteFunc(all, func(_ string, at time.Time) bool { return !at.After(stack.ChangedThrough) })
	return slices.Sorted(maps.Keys(all)), nil
}

// ChangesDeployed records that an approved deploy which began to read the stack
// at through has succeeded: what was changed before then is deployed.
func (s *FSStore) ChangesDeployed(id StackID, through time.Time) error {
	name := string(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return err
	}
	if !through.After(stack.ChangedThrough) {
		return nil
	}
	stack.ChangedThrough = through.UTC()
	maps.DeleteFunc(stack.ChangedBy, func(_ string, at time.Time) bool { return !at.After(stack.ChangedThrough) })
	return s.writeMetaRaw(stack)
}
