package deploys

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// The kinds of automatic work that wait.
const (
	HeldRequest = "request" // a trigger's or a schedule's
	HeldGit     = "git"     // Git auto-deploy's
)

// Held is automatic work that waits for runs of jobs: what was to be done and
// for whom, never a plan or a variable's value. It is made again from the start.
type Held struct {
	Kind string `json:"kind"`
	Host string `json:"host"`
	// Action is what was to be done, and For who asked for it.
	Action string `json:"action"`
	For    string `json:"for"`
	// Request is the trigger's or schedule's request, Commit what Git was at.
	Request string               `json:"request,omitempty"`
	Commit  string               `json:"commit,omitempty"`
	Runs    []hostdeploy.HeldRun `json:"runs,omitempty"`
	// Asked is when it was first asked for, which says which of two is newer.
	Asked time.Time `json:"asked"`
	Since time.Time `json:"since"`
}

// stackWaits is what waits at one stack: a person's review, a deploy and a save
// of data, which a deploy does not replace.
type stackWaits struct {
	Review string `json:"review,omitempty"` // the request ID of the record
	Deploy *Held  `json:"deploy,omitempty"`
	Save   *Held  `json:"save,omitempty"`
	// Skip is the commit whose wait someone cancelled.
	Skip string `json:"skip,omitempty"`
}

func (w stackWaits) waits() bool { return w.Review != "" || w.Deploy != nil || w.Save != nil }

// waitStore keeps what waits, by stack. One that cannot be read is never
// written, and nothing is done from it.
type waitStore struct {
	mu     sync.Mutex
	path   string // empty: in memory only
	stacks map[store.StackID]stackWaits
	broken error
}

var errWaitsUnread = hostdeploy.Named("state_unavailable", hostdeploy.NewNotSent("what waits for jobs cannot be read"))

func openWaitStore(path string) *waitStore {
	s := &waitStore{path: path, stacks: map[store.StackID]stackWaits{}}
	if path == "" {
		return s
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s
	}
	if err == nil {
		err = json.Unmarshal(data, &s.stacks)
	}
	if err != nil {
		log.Printf("what waits for jobs cannot be read, so nothing waits until it can: %v", err)
		s.broken, s.stacks = errWaitsUnread, map[store.StackID]stackWaits{}
	}
	return s
}

func (s *waitStore) get(id store.StackID) (stackWaits, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stacks[id], s.broken
}

func (s *waitStore) all() map[store.StackID]stackWaits {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.stacks)
}

// change saves what f makes of a stack's waits. Nothing changes where f fails or
// the result cannot be saved.
func (s *waitStore) change(id store.StackID, f func(*stackWaits) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken != nil {
		return s.broken
	}
	before := s.stacks[id]
	now := before
	if err := f(&now); err != nil {
		return err
	}
	if now == before {
		return nil
	}
	next := maps.Clone(s.stacks)
	if now == (stackWaits{}) {
		delete(next, id)
	} else {
		next[id] = now
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.stacks = next
	return nil
}

// save replaces the file whole.
func (s *waitStore) save(stacks map[store.StackID]stackWaits) error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(stacks)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".waits-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone already once renamed
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}
