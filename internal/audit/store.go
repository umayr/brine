// Package audit keeps Brine's bounded, append-only record of state-changing
// requests. It records who asked for what and the HTTP outcome, never request
// bodies, variable values, secrets, tokens or query strings.
//
// The log is a single private JSON-lines file. Entries are never deleted or
// rewritten. At the size limit new entries are dropped and the store reports
// itself full; requests are never blocked. A file that cannot be read or parsed
// is reported as unavailable, never as empty.
package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxBytes is the log size limit when none is configured.
	DefaultMaxBytes int64 = 4 << 20
	// MinMaxBytes and MaxMaxBytes bound the configurable limit.
	MinMaxBytes int64 = 64 << 10
	MaxMaxBytes int64 = 256 << 20

	// FileName is the log file inside the audit directory.
	FileName = "audit.jsonl"

	// maxLine is the largest encoded entry; recording stops once fewer than
	// maxLine bytes remain, so the limit is never exceeded.
	maxLine = 1024
	// nearFull is the used fraction (percent) that raises the warning.
	nearFull = 90
	// anonymousShare is the largest share (percent) of the limit that entries
	// without an authenticated actor may use, so unauthenticated traffic can
	// never exhaust the log. Anonymous entries are also rate limited.
	anonymousShare = 50
	anonymousBurst = 20
	anonymousEvery = 3 * time.Second
)

// Result values. They describe the HTTP outcome of the request, not whether the
// requested operation later succeeded.
const (
	ResultAccepted = "accepted" // 2xx or 3xx
	ResultRefused  = "refused"  // 401, 403 or 429: authentication, CSRF, role or rate refusal
	ResultInvalid  = "invalid"  // other 4xx
	ResultError    = "error"    // 5xx
)

// Anonymous is the actor of a request with no authenticated identity.
const Anonymous = "anonymous"

// Entry is one audit record.
type Entry struct {
	Time      time.Time `json:"time"`
	Actor     string    `json:"actor"`
	Via       string    `json:"via,omitempty"` // cookie, bearer, scoped, member or none
	Action    string    `json:"action"`
	Object    string    `json:"object,omitempty"`
	Result    string    `json:"result"`
	Status    int       `json:"status"`
	RequestID string    `json:"request_id,omitempty"`
	Remote    string    `json:"remote,omitempty"`
}

// State is the health of the log.
type State string

const (
	StateOK          State = "ok"
	StateNearFull    State = "near-full"
	StateFull        State = "full"
	StateUnavailable State = "unavailable"
)

// Status summarizes the log. When State is unavailable the other numbers are
// unknown, not zero.
type Status struct {
	State   State
	Used    int64
	Max     int64
	Entries int
	// Dropped counts entries not recorded since this process started because
	// the log was full or the write failed.
	Dropped int
	// Throttled counts anonymous entries not recorded since this process started.
	Throttled int
	Reason    string // a fixed, non-sensitive description when unavailable
}

// Percent is the used share of the limit.
func (s Status) Percent() int {
	if s.Max <= 0 {
		return 0
	}
	return int(s.Used * 100 / s.Max)
}

// Store is the audit log.
type Store struct {
	dir  string
	max  int64
	now  func() time.Time
	mu   sync.Mutex
	last cache

	dropped, throttled int
	writeFailed        bool
	tokens             int
	refill             time.Time
}

// cache remembers a fully validated log, so only a changed file is rescanned.
type cache struct {
	size    int64
	mod     time.Time
	valid   bool
	entries int
}

// Open returns a store rooted at dir with the given limit (0 uses the default).
// It never fails: an unusable directory is reported by Status as unavailable,
// and the server keeps running.
func Open(dir string, max int64) *Store {
	if max <= 0 {
		max = DefaultMaxBytes
	}
	_ = os.MkdirAll(dir, 0o700) // best effort; Status reports a directory that cannot be used
	return &Store{dir: dir, max: max, now: time.Now, tokens: anonymousBurst}
}

// ValidateMax reports whether a configured limit is acceptable (0 means default).
func ValidateMax(max int64) bool {
	return max == 0 || (max >= MinMaxBytes && max <= MaxMaxBytes)
}

// Path is the log file.
func (s *Store) Path() string { return filepath.Join(s.dir, FileName) }

func clean(v string, n int) string {
	v = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, v)
	if len(v) > n {
		v = strings.ToValidUTF8(v[:n], "")
	}
	return v
}

// Record appends an entry. It never returns an error to the request path: a
// refusal to record is counted and surfaced through Status instead.
func (s *Store) Record(e Entry) {
	e.Actor = clean(e.Actor, 64)
	if e.Actor == "" {
		e.Actor = Anonymous
	}
	e.Via, e.Action, e.Object = clean(e.Via, 16), clean(e.Action, 64), clean(e.Object, 160)
	e.RequestID, e.Remote = clean(e.RequestID, 64), clean(e.Remote, 64)
	e.Time = e.Time.UTC().Truncate(time.Millisecond)
	line, err := json.Marshal(e)
	if err != nil || len(line) >= maxLine {
		s.mu.Lock()
		s.dropped++
		s.mu.Unlock()
		return
	}
	line = append(line, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Actor == Anonymous && !s.allowAnonymous() {
		s.throttled++
		return
	}
	if err := s.appendLocked(line, e.Actor == Anonymous); err != nil {
		s.dropped++
	}
}

func (s *Store) allowAnonymous() bool {
	now := s.now()
	if s.refill.IsZero() {
		s.refill = now
	}
	if n := int(now.Sub(s.refill) / anonymousEvery); n > 0 {
		s.tokens = min(anonymousBurst, s.tokens+n)
		s.refill = s.refill.Add(time.Duration(n) * anonymousEvery)
	}
	if s.tokens == 0 {
		return false
	}
	s.tokens--
	return true
}

var errFull = errors.New("audit log full")

func (s *Store) appendLocked(line []byte, anonymous bool) (err error) {
	defer func() { s.writeFailed = err != nil && !errors.Is(err, errFull) }()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if li, err := os.Lstat(s.Path()); err == nil && !privateFile(li) {
		return errors.New("audit file is not a private regular file")
	}
	f, err := os.OpenFile(s.Path(), os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !privateFile(info) {
		return errors.New("audit file is not private")
	}
	limit := s.max
	if anonymous {
		limit = s.max * anonymousShare / 100
	}
	if info.Size()+maxLine > limit {
		return errFull
	}
	// Never extend a log that cannot be read back: validate it first (once; the
	// result is cached and kept current by our own appends).
	if !s.known(info) {
		n, err := validate(s.Path())
		if err != nil {
			s.last = cache{}
			return errors.New("audit log is damaged")
		}
		s.last = cache{size: info.Size(), mod: info.ModTime(), valid: true, entries: n}
	}
	if n, err := f.Write(line); err != nil || n != len(line) {
		s.last = cache{}
		return errors.Join(err, errors.New("short audit write"))
	}
	if err := f.Sync(); err != nil {
		s.last = cache{}
		return err
	}
	if after, err := f.Stat(); err == nil {
		s.last = cache{size: after.Size(), mod: after.ModTime(), valid: true, entries: s.last.entries + 1}
	} else {
		s.last = cache{}
	}
	return nil
}

// Status inspects the log. It reads and validates the whole file (cached while
// the file is unchanged), so a corrupt log is reported, not assumed empty.
func (s *Store) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked()
}

func (s *Store) statusLocked() Status {
	st := Status{Max: s.max, Dropped: s.dropped, Throttled: s.throttled}
	unavailable := func(reason string) Status {
		st.State, st.Used, st.Entries, st.Reason = StateUnavailable, 0, 0, reason
		return st
	}
	info, err := os.Lstat(s.Path())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// A missing file is an empty log only if the directory itself is readable.
		if _, derr := os.Stat(s.dir); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
			return unavailable("The audit directory cannot be read.")
		}
		s.last = cache{}
		st.State = StateOK
		if s.writeFailed {
			return unavailable("The audit log cannot be written.")
		}
		return st
	case err != nil:
		return unavailable("The audit log cannot be read.")
	case !privateFile(info):
		return unavailable("The audit file is not a private regular file.")
	}
	if !s.known(info) {
		n, verr := validate(s.Path())
		if verr != nil {
			s.last = cache{}
			return unavailable("The audit log is damaged or unreadable.")
		}
		s.last = cache{size: info.Size(), mod: info.ModTime(), valid: true, entries: n}
	}
	if s.writeFailed {
		return unavailable("The audit log cannot be written.")
	}
	st.Used, st.Entries = info.Size(), s.last.entries
	switch {
	case st.Used+maxLine > s.max:
		st.State = StateFull
	case st.Used*100 >= s.max*nearFull:
		st.State = StateNearFull
	default:
		st.State = StateOK
	}
	return st
}

// privateFile reports a regular file that only its owner can access, and can.
func privateFile(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm() == 0o600
}

func (s *Store) known(info fs.FileInfo) bool {
	return s.last.valid && s.last.size == info.Size() && s.last.mod.Equal(info.ModTime())
}

func validate(path string) (int, error) {
	n := 0
	err := scan(path, func(Entry) bool { n++; return true })
	return n, err
}

// scan decodes every line in order and fails on the first bad one.
func scan(path string, each func(Entry) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			if len(line) != 0 {
				return errors.New("incomplete last entry")
			}
			return nil
		}
		if err != nil {
			return err
		}
		if len(line) > maxLine+1 {
			return errors.New("oversized entry")
		}
		var e Entry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if dec.Decode(&e) != nil || e.Action == "" || e.Time.IsZero() {
			return errors.New("invalid entry")
		}
		if !each(e) {
			return nil
		}
	}
}

// Page is a newest-first slice of the log.
type Page struct {
	Status  Status
	Entries []Entry // newest first
	Total   int     // entries matching the filter
}

// ErrUnavailable is returned when the log cannot be trusted.
var ErrUnavailable = errors.New("audit log unavailable")

// Read returns entries newest first, skipping offset and returning at most
// limit, after an optional case-insensitive filter over actor, action, object
// and result. An unavailable log returns ErrUnavailable and no entries.
func (s *Store) Read(filter string, offset, limit int) (Page, error) {
	s.mu.Lock()
	st := s.statusLocked()
	if st.State == StateUnavailable {
		s.mu.Unlock()
		return Page{Status: st}, ErrUnavailable
	}
	var all []Entry
	err := scan(s.Path(), func(e Entry) bool { all = append(all, e); return true })
	s.mu.Unlock()
	if errors.Is(err, fs.ErrNotExist) {
		err = nil // no request has been recorded yet; the directory was checked above
	}
	if err != nil {
		st.State, st.Reason = StateUnavailable, "The audit log is damaged or unreadable."
		return Page{Status: st}, ErrUnavailable
	}
	filter = strings.ToLower(strings.TrimSpace(filter))
	page := Page{Status: st}
	for i := len(all) - 1; i >= 0; i-- {
		e := all[i]
		if filter != "" && !strings.Contains(strings.ToLower(e.Actor+" "+e.Action+" "+e.Object+" "+e.Result+" "+e.Via), filter) {
			continue
		}
		if page.Total >= offset && len(page.Entries) < limit {
			page.Entries = append(page.Entries, e)
		}
		page.Total++
	}
	return page, nil
}

// Export streams the raw JSON lines, oldest first, after validating the log.
func (s *Store) Export(w io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.statusLocked(); st.State == StateUnavailable {
		return ErrUnavailable
	}
	if _, err := os.Lstat(s.Path()); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	f, err := os.Open(s.Path())
	if err != nil {
		return ErrUnavailable
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

// BackupTo writes a consistent copy of the log to destination, holding the
// append lock only while copying. A missing log is captured as an empty file.
func (s *Store) BackupTo(ctx context.Context, destination string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	in, err := os.Open(s.Path())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errors.Join(out.Sync(), out.Close())
	case err != nil:
		return errors.Join(err, out.Close())
	}
	defer in.Close()
	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}
	return errors.Join(out.Sync(), out.Close())
}
