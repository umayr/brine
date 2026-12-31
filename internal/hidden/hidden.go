// Package hidden keeps the messages of Needs attention that a person has hidden
// or put off. Hiding is of one occurrence of a thing: a new one, one more
// container or a higher severity shows the message again.
//
// A file that cannot be used is never read as hiding anything, and is not
// written over: nothing is hidden or shown while it is so.
package hidden

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/ownerfile"
)

// File is the name of the file, in the data folder.
const File = "hidden.json"

const (
	// maxRecords and maxSize bound the file, which ownerfile reads up to 64 KiB.
	maxRecords = 500
	maxSize    = 60 << 10
	// settle is how long containers have to have had nothing to say before their
	// hiding is forgotten: one that starts again and again says nothing for a
	// moment each time.
	settle = 10 * time.Minute
)

var (
	ErrUnreadable = errors.New("the hidden messages cannot be read, so nothing was changed")
	ErrFull       = errors.New("too much is hidden, so show something first")
	ErrNotStored  = errors.New("it could not be saved, so nothing was changed")
)

// Message is one message as it is now.
type Message struct {
	findings.Identity
	Severity   findings.Severity
	Occurrence []string
}

// ID tells the occurrence of the message's thing, and Key how bad it is too:
// what a page sends to hide exactly what it showed.
func (m Message) ID() string  { return digest(m.Identity, marks(m.Occurrence), "") }
func (m Message) Key() string { return digest(m.Identity, marks(m.Occurrence), m.Severity) }

func digest(id findings.Identity, occurrence []string, severity findings.Severity) string {
	data, _ := json.Marshal([]any{id, occurrence, severity})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:12])
}

// marks are the occurrence as it is kept: a set, each element short.
func marks(occurrence []string) []string {
	out := make([]string, 0, len(occurrence))
	for _, one := range occurrence {
		sum := sha256.Sum256([]byte(one))
		out = append(out, hex.EncodeToString(sum[:8]))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Record is one hiding.
type Record struct {
	ID string `json:"id"`
	findings.Identity
	Occurrence []string          `json:"occurrence,omitempty"`
	Severity   findings.Severity `json:"severity"`
	// Until is when it comes back by itself, or zero where it does not.
	Until time.Time `json:"until,omitzero"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
}

// Containers reports whether it hides what containers say.
func (r Record) Containers() bool { return r.Kind == findings.OfContainersKind }

func (r Record) expired(now time.Time) bool { return !r.Until.IsZero() && !now.Before(r.Until) }

// covers reports whether the message is hidden by r: the same thing, nothing of
// it new, no worse, and the time not come.
func (r Record) covers(m Message, now time.Time) bool {
	return r.Identity == m.Identity && !m.Severity.Worse(r.Severity) && !r.expired(now) && within(marks(m.Occurrence), r.Occurrence)
}

func within(a, b []string) bool {
	return !slices.ContainsFunc(a, func(one string) bool { return !slices.Contains(b, one) })
}

type document struct {
	Version int      `json:"version"`
	Hidden  []Record `json:"hidden"`
}

// Store is the hidden messages. A nil one hides nothing and takes nothing.
type Store struct {
	path string

	mu         sync.Mutex
	records    []Record
	unreadable bool
	// mended is since when containers of a record have had nothing to say.
	mended map[string]time.Time
}

// Open reads what is saved at path.
func Open(path string) *Store {
	s := &Store{path: path, mended: map[string]time.Time{}}
	s.load()
	if s.unreadable {
		log.Printf("%s cannot be used, so no message is hidden and none can be. Remove it to start over.", File)
	}
	return s
}

func (s *Store) load() {
	var doc document
	found, err := ownerfile.ReadDocument(s.path, &doc)
	bad := err != nil || found && (doc.Version != 1 || len(doc.Hidden) > maxRecords ||
		slices.ContainsFunc(doc.Hidden, func(r Record) bool { return r.ID == "" || r.Kind == "" }))
	s.unreadable = bad
	if !bad {
		s.records = doc.Hidden
	}
}

// readable reports whether the file can be used, trying again where it could
// not be. s.mu is held.
func (s *Store) readable() bool {
	if s.unreadable {
		s.load()
	}
	return !s.unreadable
}

// Unreadable reports whether the saved file cannot be used.
func (s *Store) Unreadable() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.readable()
}

// Records are what is saved, or none where it cannot be read.
func (s *Store) Records() []Record {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readable() {
		return nil
	}
	return slices.Clone(s.records)
}

// Covering are the records that hide m now: none where it is not hidden.
func (s *Store) Covering(m Message, now time.Time) []Record {
	var out []Record
	for _, r := range s.Records() {
		if r.covers(m, now) {
			out = append(out, r)
		}
	}
	return out
}

// Hide hides messages for by, until until or for good where that is zero, and
// returns the IDs that Show takes to undo it. All of them are hidden or none.
func (s *Store) Hide(messages []Message, by string, until, now time.Time) ([]string, error) {
	if s == nil {
		return nil, ErrUnreadable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readable() {
		return nil, ErrUnreadable
	}
	next := slices.DeleteFunc(slices.Clone(s.records), func(r Record) bool { return r.expired(now) })
	var ids []string
	for _, m := range messages {
		record := Record{ID: m.ID(), Identity: m.Identity, Occurrence: marks(m.Occurrence), Severity: m.Severity, Until: until, By: by, At: now}
		// What it takes the place of: the same thing, with nothing this has not.
		next = slices.DeleteFunc(next, func(r Record) bool { return r.Identity == record.Identity && within(r.Occurrence, record.Occurrence) })
		next = append(next, record)
		ids = append(ids, record.ID)
	}
	if err := s.save(next); err != nil {
		return nil, err
	}
	for _, id := range ids {
		delete(s.mended, id)
	}
	return ids, nil
}

// Show forgets the records with these IDs.
func (s *Store) Show(ids []string) error {
	if s == nil {
		return ErrUnreadable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readable() {
		return ErrUnreadable
	}
	next := slices.DeleteFunc(slices.Clone(s.records), func(r Record) bool { return slices.Contains(ids, r.ID) })
	if len(next) == len(s.records) {
		return nil
	}
	return s.save(next)
}

// Forget forgets the records whose thing is mended, as mended says of each, and
// those whose time has come. Nothing is written where nothing changes.
func (s *Store) Forget(now time.Time, mended func(Record) bool) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readable() {
		return nil
	}
	since := map[string]time.Time{}
	next := slices.DeleteFunc(slices.Clone(s.records), func(r Record) bool {
		switch {
		case r.expired(now):
			return true
		case !mended(r):
			return false
		case !r.Containers():
			return true
		}
		first, seen := s.mended[r.ID]
		if !seen {
			first = now
		}
		if now.Sub(first) >= settle {
			return true
		}
		since[r.ID] = first
		return false
	})
	s.mended = since
	if len(next) == len(s.records) {
		return nil
	}
	return s.save(next)
}

// save replaces what is saved. s.mu is held.
func (s *Store) save(records []Record) error {
	doc := document{Version: 1, Hidden: records}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return ErrNotStored
	}
	if len(records) > maxRecords || len(data) >= maxSize {
		// What takes less than before is saved, so that showing always works.
		if len(records) >= len(s.records) {
			return ErrFull
		}
	}
	if err := ownerfile.WriteDocument(s.path, doc); err != nil {
		return ErrNotStored
	}
	s.records = records
	return nil
}
