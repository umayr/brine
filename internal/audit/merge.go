package audit

import (
	"bufio"
	"bytes"
	"io"
	"iter"
	"slices"
	"strings"
	"time"
)

// journal is one rotating pair of files: the current one and the one before it.
// The owner's holds everything but what accounts below owner did; deployers,
// viewers and the tokens of agents have one each, so that what one of them sends pushes out only older
// entries of its own role.
type journal struct {
	path string // the current file; the older one adds ".1"
	// The fully validated state of each file, so only a changed one is rescanned.
	last, older cache
}

func (j *journal) olderPath() string { return j.path + ".1" }

// journals are the logs, the owner's first.
func (s *Store) journals() []*journal {
	return []*journal{&s.journal, &s.deployer, &s.viewer, &s.agent}
}

// journalOf is where an entry of an account of role below belongs.
func (s *Store) journalOf(below string) *journal {
	switch below {
	case "deployer":
		return &s.deployer
	case "viewer":
		return &s.viewer
	case "propose":
		return &s.agent
	}
	return &s.journal
}

// byTime reads several sequences, each in its own order, as one: of their next
// items, the one that comes first, and of equals the earlier sequence's.
func byTime[T any](sequences []iter.Seq[T], first func(a, b T) bool) iter.Seq[T] {
	return func(yield func(T) bool) {
		type head struct {
			value T
			ok    bool
			next  func() (T, bool)
		}
		heads := make([]head, len(sequences))
		for i, sequence := range sequences {
			next, stop := iter.Pull(sequence)
			defer stop()
			heads[i].next = next
			heads[i].value, heads[i].ok = next()
		}
		for {
			best := -1
			for i, h := range heads {
				if h.ok && (best < 0 || first(h.value, heads[best].value)) {
					best = i
				}
			}
			if best < 0 || !yield(heads[best].value) {
				return
			}
			heads[best].value, heads[best].ok = heads[best].next()
		}
	}
}

// newest is the entries of one journal's parts, newest first. filter, when given,
// is what a line must hold to be decoded at all.
func newest(parts []part, filter string, failed *error) iter.Seq[Entry] {
	return func(yield func(Entry) bool) {
		for _, part := range slices.Backward(parts) {
			more := true
			err := reverseLines(part.f, part.info.Size(), func(line []byte) bool {
				if filter != "" && !strings.Contains(strings.ToLower(string(line)), filter) {
					return true
				}
				if e, ok := decode(line); ok {
					more = yield(e)
				}
				return more
			})
			if err != nil {
				*failed = err
			}
			if err != nil || !more {
				return
			}
		}
	}
}

// stamped is bytes of a log that stay together, and when.
type stamped struct {
	at    time.Time
	bytes []byte
}

// never sorts after every entry: an unterminated last line goes at the end.
var never = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// oldest is one journal's parts as they are on disk, oldest first. A line that
// is no entry stays with the one after it, which says it was set aside.
func oldest(parts []part, failed *error) iter.Seq[stamped] {
	return func(yield func(stamped) bool) {
		var held []byte
		for _, p := range parts {
			r := bufio.NewReaderSize(p.section(), 64<<10)
			for {
				line, err := r.ReadBytes('\n')
				if err != nil && err != io.EOF {
					*failed = err
					return
				}
				held = append(held, line...)
				if e, ok := decode(line); ok && err == nil {
					if !yield(stamped{e.Time, held}) {
						return
					}
					held = nil
				}
				if err == io.EOF {
					break
				}
			}
		}
		if len(held) > 0 {
			yield(stamped{never, held})
		}
	}
}

// merged reads stamped pieces as one stream, a line each.
type merged struct {
	next    func() (stamped, bool)
	stop    func()
	failed  *error
	parts   []part
	left    []byte
	midLine bool
}

func (m *merged) Read(p []byte) (int, error) {
	for len(m.left) == 0 {
		piece, ok := m.next()
		if !ok {
			if *m.failed != nil {
				return 0, *m.failed
			}
			return 0, io.EOF
		}
		m.left = piece.bytes
		if m.midLine {
			m.left = append([]byte("\n"), m.left...)
		}
		m.midLine = !bytes.HasSuffix(m.left, []byte("\n"))
	}
	n := copy(p, m.left)
	m.left = m.left[n:]
	return n, nil
}

func (m *merged) Close() error {
	m.stop()
	closeParts(m.parts)
	return nil
}
