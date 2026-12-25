package web

import (
	"bufio"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Logs are what a container printed: untrusted text. It is read line by line,
// cut at a length and stripped of everything that could move a line or pass
// for another one.
const (
	maxLogLine = 8 << 10
	logCut     = " … [line cut at 8 KiB]"
	// What waits for a browser that does not keep up. More than the page keeps
	// is of no use to it.
	maxQueuedLines = 5000
	maxQueuedBytes = 4 << 20
)

type logLine struct {
	src  int
	at   time.Time // the engine's time, or the arrival time where it gives none
	text string
	// timed is set when at is the engine's, note when text is Brine's own.
	timed, note bool
	arrived     time.Time
}

// readLogLine reads the next line, at most maxLogLine of it; the rest of a
// longer one is read and dropped. The buffer of r holds a line and its time.
func readLogLine(r *bufio.Reader, timed bool) (at time.Time, text string, err error) {
	raw, err := r.ReadSlice('\n')
	if len(raw) == 0 && err != nil {
		return at, "", err
	}
	line := strings.TrimRight(string(raw), "\r\n")
	cut := false
	for errors.Is(err, bufio.ErrBufferFull) {
		cut = true
		_, err = r.ReadSlice('\n')
	}
	if timed {
		if stamp, rest, _ := strings.Cut(line, " "); stamp != "" {
			if t, perr := time.Parse(time.RFC3339Nano, stamp); perr == nil {
				at, line = t.UTC(), rest
			}
		}
	}
	if len(line) > maxLogLine {
		end := maxLogLine
		for end > 0 && !utf8.RuneStart(line[end]) {
			end--
		}
		line, cut = line[:end], true
	}
	text = cleanLogText(line)
	if cut {
		text += logCut
	}
	// The last line need not end in a newline; the error comes with the next read.
	return at, text, nil
}

// cleanLogText drops terminal escape sequences and every character that ends a
// line, moves the cursor or turns the direction of text.
func cleanLogText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == 0x1b:
			i += escapeLength(s[i:])
		case r == '\t':
			out.WriteRune(r)
		case r == '\r' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			out.WriteByte(' ')
		case unicode.IsControl(r), r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// escapeLength is how much of s belongs to the escape sequence before it.
func escapeLength(s string) int {
	if s == "" {
		return 0
	}
	switch s[0] {
	case '[': // ends at the first byte from @ to ~
		for i := 1; i < len(s); i++ {
			if s[i] >= 0x40 && s[i] <= 0x7e {
				return i + 1
			}
		}
		return len(s)
	case ']': // ends at BEL or ESC \
		for i := 1; i < len(s); i++ {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
		}
		return len(s)
	}
	if s[0] >= 0x20 && s[0] <= 0x7e {
		return 1
	}
	return 0
}

// logQueue holds the lines read and not yet sent, for a moment to put them in
// time order, and never more than a fixed amount: the oldest go first and are
// counted.
type logQueue struct {
	mu             sync.Mutex
	lines          []logLine
	bytes, skipped int
	// backlogAt is when a line written before the stream began last arrived.
	backlogAt time.Time
}

func (q *logQueue) push(l logLine, started time.Time) {
	l.arrived = time.Now()
	if !l.timed {
		l.at = l.arrived.UTC()
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if l.timed && l.at.Before(started) {
		q.backlogAt = l.arrived
	}
	q.lines = append(q.lines, l)
	q.bytes += len(l.text)
	for len(q.lines) > maxQueuedLines || q.bytes > maxQueuedBytes {
		q.bytes -= len(q.lines[0].text)
		q.lines[0] = logLine{}
		q.lines = q.lines[1:]
		q.skipped++
	}
}

// take gives the lines that have been held for hold, in time order, with any
// that are older than one of them, and how many were dropped. all gives
// everything.
func (q *logQueue) take(now time.Time, hold time.Duration, all bool) (ready []logLine, skipped int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	held := func(l logLine) bool { return all || now.Sub(l.arrived) >= hold }
	var newest time.Time
	for _, l := range q.lines {
		if held(l) && l.at.After(newest) {
			newest = l.at
		}
	}
	rest := q.lines[:0]
	for _, l := range q.lines {
		if held(l) || !l.at.After(newest) {
			ready = append(ready, l)
			q.bytes -= len(l.text)
		} else {
			rest = append(rest, l)
		}
	}
	clear(q.lines[len(rest):])
	q.lines = rest
	slices.SortStableFunc(ready, func(a, b logLine) int { return a.at.Compare(b.at) })
	skipped, q.skipped = q.skipped, 0
	return ready, skipped
}

func (q *logQueue) backlogQuiet(now time.Time, quiet time.Duration) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return now.Sub(q.backlogAt) >= quiet
}
