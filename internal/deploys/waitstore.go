package deploys

import (
	"context"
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

// Held is automatic work that waits for runs of jobs, or to ask again after a
// "not now": what was to be done and for whom, never a plan or a variable's
// value. It is made again from the start.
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
	// NotNow says services said no, and Said which, as far as the host said.
	NotNow bool                `json:"not_now,omitempty"`
	Said   []hostdeploy.NotNow `json:"said,omitempty"`
	// Asked is when it was first asked for, which says which of two is newer.
	Asked time.Time `json:"asked"`
	Since time.Time `json:"since"`
}

// Over is h as it waits for what held refused it for.
func (h Held) Over(held *hostdeploy.HeldError) Held {
	h.Runs, h.NotNow, h.Said = held.Runs, held.NotNow, held.Asked
	return h
}

// Job is the name of the first job h waits for, or "".
func (h *Held) Job() string {
	if len(h.Runs) == 0 {
		return ""
	}
	return h.Runs[0].Job
}

// Words are why h waits, where a service said not now: what the one app said,
// or how many said no. It is empty for what waits for a job.
func (h *Held) Words() string {
	switch {
	case !h.NotNow:
		return ""
	case len(h.Said) == 1:
		return h.Said[0].Words()
	case len(h.Said) > 1:
		return hostdeploy.NotNowTitle(h.Said)
	}
	return "not now"
}

// stackWaits is what waits at one stack: a person's review and a deploy.
type stackWaits struct {
	Review string `json:"review,omitempty"` // the request ID of the record
	Deploy *Held  `json:"deploy,omitempty"`
	// Skip is the commit whose wait someone cancelled.
	Skip string `json:"skip,omitempty"`
}

func (w stackWaits) waits() bool { return w.Review != "" || w.Deploy != nil }

// waitStore keeps what waits, by stack. One that cannot be read is never
// written, and nothing is done from it.
type waitStore struct {
	mu     sync.Mutex
	path   string // empty: in memory only
	stacks map[store.StackID]stackWaits
	broken error
	// lists has a lock for each stack, apart from mu: see listing.
	lists map[store.StackID]chan struct{}
}

var ErrWaitsUnread = hostdeploy.Named("state_unavailable", hostdeploy.NewNotSent("what waits for jobs cannot be read"))

func openWaitStore(path string) *waitStore {
	s := &waitStore{path: path, stacks: map[store.StackID]stackWaits{}, lists: map[store.StackID]chan struct{}{}}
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
		s.broken, s.stacks = ErrWaitsUnread, map[store.StackID]stackWaits{}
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

// listing has one review of a stack at a time be marked and then listed, so that
// an older mark never takes a newer one's place. Marking waits for the stack's
// lock, so mu is not held meanwhile.
func (s *waitStore) listing(ctx context.Context, id store.StackID) (unlock func(), err error) {
	l := s.list(id)
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// tryListing is listing for the loop, which waits for no stack.
func (s *waitStore) tryListing(id store.StackID) (unlock func(), ok bool) {
	l := s.list(id)
	select {
	case l <- struct{}{}:
		return func() { <-l }, true
	default:
		return nil, false
	}
}

func (s *waitStore) list(id store.StackID) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lists[id] == nil {
		s.lists[id] = make(chan struct{}, 1)
	}
	return s.lists[id]
}

// change saves what f makes of a stack's waits. Nothing changes where f fails or
// the result cannot be saved. f only changes: mu is every stack's, so it takes
// no lock, calls no host and reads no record.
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
