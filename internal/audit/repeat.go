package audit

import (
	"context"
	"time"

	"github.com/umayr/brine/internal/store"
)

// repeatEvery is how far apart the entries of requests that are alike are.
const repeatEvery = time.Hour

// maxRepeats bounds what is counted at once; anything beyond is recorded each
// time.
const maxRepeats = 1000

// repeatKey is what makes requests alike.
type repeatKey struct {
	actor, action, object, host, stack string
	id                                 store.StackID
}

type repeat struct {
	last  Entry
	count int // since the last entry
	timer *time.Timer
}

// Repeats has the request being audited, if it is accepted, counted with those
// like it: the first is recorded at once, and those of each hour after it in one
// entry with their number. It is for reading the same thing many times over. A
// refusal or a failure is recorded as any other. Outside an audited request it
// does nothing.
func Repeats(ctx context.Context) {
	n, ok := ctx.Value(objectNoteKey{}).(*objectNote)
	if !ok {
		return
	}
	n.mu.Lock()
	n.repeated = true
	n.mu.Unlock()
}

func (n *objectNote) repeats() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.repeated
}

func (s *Store) recordRepeat(e Entry) {
	key := repeatKey{e.Actor, e.Action, e.Object, e.Host, e.Stack, e.StackID}
	s.mu.Lock()
	if r := s.repeats[key]; r != nil {
		r.last = e
		r.count++
		s.mu.Unlock()
		return
	}
	if len(s.repeats) < maxRepeats {
		if s.repeats == nil {
			s.repeats = map[repeatKey]*repeat{}
		}
		s.repeats[key] = &repeat{timer: time.AfterFunc(repeatEvery, func() { s.hourOver(key) })}
	}
	s.mu.Unlock()
	s.Record(e)
}

// hourOver records what was counted, and begins another hour if anything was.
func (s *Store) hourOver(key repeatKey) {
	s.mu.Lock()
	r := s.repeats[key]
	if r == nil {
		s.mu.Unlock()
		return
	}
	e, counted := r.take()
	if counted {
		r.timer.Reset(repeatEvery)
	} else {
		delete(s.repeats, key)
	}
	s.mu.Unlock()
	if counted {
		s.Record(e)
	}
}

func (r *repeat) take() (Entry, bool) {
	if r.count == 0 {
		return Entry{}, false
	}
	e := r.last
	e.Count, r.count = r.count, 0
	return e, true
}

// Flush records what is counted so far, before the process ends.
func (s *Store) Flush() {
	s.mu.Lock()
	var out []Entry
	for key, r := range s.repeats {
		r.timer.Stop()
		if e, counted := r.take(); counted {
			out = append(out, e)
		}
		delete(s.repeats, key)
	}
	s.mu.Unlock()
	for _, e := range out {
		s.Record(e)
	}
}
