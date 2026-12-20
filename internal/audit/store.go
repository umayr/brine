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
	"crypto/rand"
	"encoding/hex"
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
	MaxMaxBytes int64 = 32 << 20

	// FileName is the log file inside the audit directory.
	FileName = "audit.jsonl"

	// maxLine is the largest encoded entry; recording stops once fewer than
	// maxLine bytes remain, so the limit is never exceeded.
	maxLine = 1024
	// reserve is the room kept for one entry plus a recovery marker.
	reserve = 2 * maxLine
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
	// ResultStarted marks the entry written before an operation-starting request
	// runs, so a crash mid-operation still leaves a record. The result entry that
	// follows carries the same Op.
	ResultStarted = "started"
)

// ActionRecovered is written after a torn last line (a crash or full disk in
// the middle of an append) has been terminated. Nothing is deleted: the torn
// fragment stays in the file as one skipped line.
const ActionRecovered = "audit.recovered"

// Anonymous is the actor of a request with no authenticated identity.
const Anonymous = "anonymous"

// Entry is one audit record.
type Entry struct {
	Time   time.Time `json:"time"`
	Actor  string    `json:"actor"`
	Via    string    `json:"via,omitempty"` // cookie, bearer, scoped, member or none
	Action string    `json:"action"`
	Object string    `json:"object,omitempty"`
	// Host, Stack and Revision name what an action ran on: the paired host
	// ("local" for this machine), the stack, and the source revision a deploy
	// sent (the Git commit, or the uploaded archive's digest). Empty when the
	// request names none or was refused before it was known.
	Host     string `json:"host,omitempty"`
	Stack    string `json:"stack,omitempty"`
	Revision string `json:"revision,omitempty"`
	// Options are the consequential options a request asked for, such as
	// "emergency" or "force". Never a value a person typed.
	Options   []string `json:"options,omitempty"`
	Result    string   `json:"result"`
	Status    int      `json:"status"`
	RequestID string   `json:"request_id,omitempty"`
	Remote    string   `json:"remote,omitempty"`
	// Op links the started and result entries of one operation-starting request.
	Op string `json:"op,omitempty"`

	// Untrusted marks an entry with no authenticated actor. Such entries are rate
	// limited and may use only part of the limit. It is not stored.
	Untrusted bool `json:"-"`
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
	// Throttled counts unauthenticated entries not recorded since this process started.
	Throttled int
	// WriteFailed is true when the latest attempt to record failed (not for a
	// full log). The log itself may still be readable; recording will be retried
	// with the next request.
	WriteFailed bool
	// Recovered is true when the log contains a torn entry that was terminated.
	Recovered bool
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
	dir string
	max int64
	now func() time.Time
	// mu serializes appends and guards the counters and the validated-state
	// cache. It is never held while history is read, exported or backed up.
	mu   sync.Mutex
	last cache

	dropped, throttled int
	writeFailed        bool
	tokens             int
	refill             time.Time
}

// cache remembers a fully validated log, so only a changed file is rescanned.
type cache struct {
	size      int64
	mod       time.Time
	valid     bool
	entries   int
	recovered bool
	torn      bool
	tornValid bool // the unterminated tail parses as an entry
}

// Open returns a store rooted at dir with the given limit (0 uses the default).
// It never fails: an unusable directory is reported by Status as unavailable,
// and the server keeps running.
func Open(dir string, max int64) *Store {
	if max <= 0 {
		max = DefaultMaxBytes
	}
	_ = os.MkdirAll(dir, 0o700) // best effort; Status reports a directory that cannot be used
	s := &Store{dir: dir, max: max, now: time.Now, tokens: anonymousBurst}
	s.Status() // validate once at startup so the first request does not
	return s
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

// NewOp returns an identifier linking the started and result entries of one request.
func NewOp() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

func encode(e Entry) ([]byte, error) {
	e.Actor = clean(e.Actor, 64)
	if e.Actor == "" {
		e.Actor = Anonymous
	}
	e.Via, e.Action, e.Object = clean(e.Via, 16), clean(e.Action, 64), clean(e.Object, 160)
	e.Host, e.Stack, e.Revision = clean(e.Host, 64), clean(e.Stack, 128), clean(e.Revision, 80)
	options := make([]string, 0, len(e.Options))
	for _, o := range e.Options {
		options = append(options, clean(o, 16))
	}
	e.Options = options
	if len(options) == 0 {
		e.Options = nil
	}
	e.RequestID, e.Remote, e.Op = clean(e.RequestID, 64), clean(e.Remote, 64), clean(e.Op, 16)
	e.Time = e.Time.UTC().Truncate(time.Millisecond)
	line, err := json.Marshal(e)
	if err != nil || len(line) >= maxLine {
		return nil, errors.New("entry too large")
	}
	return append(line, '\n'), nil
}

// Record appends an entry. It never returns an error to the request path: a
// refusal to record is counted and surfaced through Status instead.
func (s *Store) Record(e Entry) {
	line, err := encode(e)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.dropped++
		return
	}
	if e.Untrusted && !s.allowUntrusted() {
		s.throttled++
		return
	}
	if err := s.appendLocked(line, e.Untrusted); err != nil {
		s.dropped++
	}
}

func (s *Store) allowUntrusted() bool {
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

func (s *Store) appendLocked(line []byte, untrusted bool) (err error) {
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
		return errors.New("audit file is not a private regular file")
	}
	limit := s.max
	if untrusted {
		limit = s.max * anonymousShare / 100
	}
	// Room for the entry and, if needed, the recovery marker.
	if info.Size()+reserve > limit {
		return errFull
	}
	// Never extend a log that cannot be read back: validate it first (once; the
	// result is cached and kept current by our own appends).
	if !s.known(info) {
		res, err := scanFile(s.Path(), info.Size(), nil)
		if err != nil {
			s.last = cache{}
			return errors.New("audit log is damaged")
		}
		s.last = cache{size: info.Size(), mod: info.ModTime(), valid: true, entries: res.entries, recovered: res.recovered, torn: res.torn, tornValid: res.tornValid}
	}
	payload, added, recovered := line, 1, s.last.recovered
	if s.last.torn {
		// A crash or full disk left an unterminated last line. Terminate it so it
		// is one skipped line, and say so. Nothing is deleted.
		marker, merr := encode(Entry{Time: s.now(), Actor: "brine", Action: ActionRecovered, Result: ResultAccepted, Status: 200})
		if merr != nil {
			return merr
		}
		payload = append(append([]byte("\n"), marker...), line...)
		added, recovered = 2, true
		if s.last.tornValid {
			added++ // the fragment was a complete entry missing only its newline
		}
	}
	if n, err := f.Write(payload); err != nil || n != len(payload) {
		s.last = cache{}
		return errors.Join(err, errors.New("short audit write"))
	}
	if err := f.Sync(); err != nil {
		s.last = cache{}
		return err
	}
	after, err := f.Stat()
	if err != nil {
		s.last = cache{}
		return nil
	}
	s.last = cache{size: after.Size(), mod: after.ModTime(), valid: true, entries: s.last.entries + added, recovered: recovered}
	return nil
}

// Status inspects the log. It validates the whole file (cached while the file is
// unchanged), so a corrupt log is reported, not assumed empty.
func (s *Store) Status() Status {
	st, _, _ := s.snapshot(true)
	return st
}

// snapshot returns the status and the number of bytes that make up the log at
// this moment. Appends only add bytes, so a reader may read [0, size) without
// holding the lock. With validate, an unparseable log is unavailable.
func (s *Store) snapshot(validate bool) (Status, int64, error) {
	var (
		st      Status
		info    fs.FileInfo
		missing bool
		known   bool
		failure string
		c       cache
		wrote   bool
	)
	func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		st = Status{Max: s.max, Dropped: s.dropped, Throttled: s.throttled}
		fi, err := os.Lstat(s.Path())
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// A missing file is an empty log only if the directory itself is readable.
			if _, derr := os.Stat(s.dir); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
				failure = "The audit directory cannot be read."
			}
			missing = true
			s.last = cache{}
		case err != nil:
			failure = "The audit log cannot be read."
		case !privateFile(fi):
			failure = "The audit file is not a private regular file."
		default:
			info, known, c = fi, s.known(fi), s.last
		}
		wrote = s.writeFailed
	}()
	fail := func(reason string) (Status, int64, error) {
		st.State, st.Used, st.Entries, st.Reason = StateUnavailable, 0, 0, reason
		return st, 0, ErrUnavailable
	}
	switch {
	case failure != "":
		return fail(failure)
	case missing:
		st.State, st.WriteFailed = StateOK, wrote
		return st, 0, nil
	}
	size := info.Size()
	if !known && validate {
		res, err := scanFile(s.Path(), size, nil)
		s.mu.Lock()
		if err != nil {
			s.last = cache{}
		} else {
			c = cache{size: size, mod: info.ModTime(), valid: true, entries: res.entries, recovered: res.recovered, torn: res.torn, tornValid: res.tornValid}
			s.last = c
		}
		s.mu.Unlock()
		if err != nil {
			return fail("The audit log is damaged or unreadable.")
		}
	}
	st.Used, st.Entries, st.Recovered, st.WriteFailed = size, c.entries, c.recovered || c.torn, wrote
	switch {
	case st.Used+reserve > s.max:
		st.State = StateFull
	case st.Used*100 >= s.max*nearFull:
		st.State = StateNearFull
	default:
		st.State = StateOK
	}
	return st, size, nil
}

// privateFile reports a regular file that only its owner can access, and can.
func privateFile(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm() == 0o600
}

func (s *Store) known(info fs.FileInfo) bool {
	return s.last.valid && s.last.size == info.Size() && s.last.mod.Equal(info.ModTime())
}

type scanResult struct {
	entries   int
	recovered bool // a torn line was terminated and marked earlier
	torn      bool // the file ends in an unterminated line
	tornValid bool // ...and that line parses as an entry (it is not counted)
}

func decode(line []byte) (Entry, bool) {
	var e Entry
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if dec.Decode(&e) != nil || e.Action == "" || e.Time.IsZero() {
		return e, false
	}
	return e, true
}

var errCorrupt = errors.New("audit log damaged")

// scanFile validates the first size bytes, calling each for every valid entry in
// order. An unparseable line is tolerated only as a terminated torn fragment
// that is followed by a recovery marker, and an unterminated final line is a
// torn tail; anything else is damage.
func scanFile(path string, size int64, each func(Entry) bool) (scanResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return scanResult{}, err
	}
	defer f.Close()
	var res scanResult
	r := bufio.NewReaderSize(io.NewSectionReader(f, 0, size), 64<<10)
	bad := false
	for {
		line, rerr := r.ReadBytes('\n')
		if rerr != nil && rerr != io.EOF {
			return res, rerr
		}
		if len(line) == 0 {
			break
		}
		if len(line) > maxLine+1 {
			return res, errCorrupt
		}
		e, ok := decode(line)
		if rerr == io.EOF { // unterminated final line
			res.torn, res.tornValid = true, ok // an unterminated tail is skipped, not counted
			return res, nil
		}
		if !ok {
			bad = true
			continue
		}
		if bad {
			if e.Action != ActionRecovered {
				return res, errCorrupt
			}
			bad, res.recovered = false, true
		}
		res.entries++
		if each != nil && !each(e) {
			return res, nil
		}
	}
	if bad {
		return res, errCorrupt
	}
	return res, nil
}

// Page is a newest-first slice of the log.
type Page struct {
	Status  Status
	Entries []Entry // newest first
	Total   int     // entries matching the filter
}

// ErrUnavailable is returned when the log cannot be trusted.
var ErrUnavailable = errors.New("audit log unavailable")

func (e Entry) matches(filter string) bool {
	return strings.Contains(strings.ToLower(e.Actor+" "+e.Action+" "+e.Object+" "+e.Host+" "+e.Stack+" "+e.Revision+" "+e.Result+" "+e.Via), filter)
}

// Read returns entries newest first, skipping offset and returning at most
// limit, after an optional case-insensitive filter over actor, action, object,
// via and result. An unavailable log returns ErrUnavailable and no entries.
// It reads a snapshot of the file without blocking appends.
func (s *Store) Read(filter string, offset, limit int) (Page, error) {
	st, size, err := s.snapshot(true)
	if err != nil {
		return Page{Status: st}, ErrUnavailable
	}
	page := Page{Status: st}
	if size == 0 {
		return page, nil
	}
	f, err := os.Open(s.Path())
	if err != nil {
		st.State, st.Reason = StateUnavailable, "The audit log cannot be read."
		return Page{Status: st}, ErrUnavailable
	}
	defer f.Close()
	filter = strings.ToLower(strings.TrimSpace(filter))
	lower := []byte(filter)
	matched := 0
	err = reverseLines(f, size, func(line []byte) bool {
		if filter != "" && !bytes.Contains(bytes.ToLower(line), lower) {
			return true // cheap pre-filter on the raw line
		}
		e, ok := decode(line)
		if !ok || (filter != "" && !e.matches(filter)) {
			return true
		}
		if matched >= offset && len(page.Entries) < limit {
			page.Entries = append(page.Entries, e)
		}
		matched++
		return filter != "" || len(page.Entries) < limit // unfiltered: the total is known
	})
	if err != nil {
		st.State, st.Reason = StateUnavailable, "The audit log cannot be read."
		return Page{Status: st}, ErrUnavailable
	}
	page.Total = matched
	if filter == "" {
		page.Total = st.Entries
	}
	return page, nil
}

// Snapshot returns a reader over the log as it is now, for export. An
// unavailable log is refused rather than exported as an empty file. Entries
// appended afterwards are not included.
func (s *Store) Snapshot() (io.ReadCloser, error) { return s.open(true) }

func (s *Store) open(validate bool) (io.ReadCloser, error) {
	_, size, err := s.snapshot(validate)
	if err != nil && validate {
		return nil, ErrUnavailable
	}
	if err != nil {
		// Backup keeps even a damaged log, but never a file that is not private or regular.
		li, lerr := os.Lstat(s.Path())
		if lerr != nil || !privateFile(li) {
			return nil, ErrUnavailable
		}
		size = li.Size()
	}
	f, ferr := os.Open(s.Path())
	if errors.Is(ferr, fs.ErrNotExist) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if ferr != nil {
		return nil, ErrUnavailable
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(f, 0, size), f}, nil
}

// Export streams the raw JSON lines, oldest first, after validating the log.
func (s *Store) Export(w io.Writer) error {
	rc, err := s.Snapshot()
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.Copy(w, rc)
	return err
}

// BackupTo writes a copy of the log as of one append boundary to destination,
// without blocking appends. A missing log is captured as an empty file. The log
// is copied as bytes even if damaged, so evidence is preserved.
func (s *Store) BackupTo(ctx context.Context, destination string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rc, err := s.open(false)
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		return errors.Join(err, out.Close())
	}
	return errors.Join(out.Sync(), out.Close())
}

// reverseLines calls fn for each complete line of the first size bytes, newest
// first, reading the file backwards in chunks so a page of recent entries does
// not load the whole log. A final unterminated line (a torn tail) is skipped.
func reverseLines(f io.ReaderAt, size int64, fn func(line []byte) bool) error {
	const chunk = 128 << 10
	var buf []byte
	pos := size
	first := true // the segment after the last newline is the tail, empty unless torn
	for {
		for {
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 {
				break
			}
			seg := buf[i+1:]
			buf = buf[:i]
			if first {
				first = false
				continue
			}
			if len(seg) > 0 && !fn(seg) {
				return nil
			}
		}
		if pos == 0 {
			if !first && len(buf) > 0 {
				fn(buf)
			}
			return nil
		}
		if len(buf) > 2*maxLine {
			return errCorrupt
		}
		n := min(int64(chunk), pos)
		next := make([]byte, n, n+int64(len(buf)))
		if _, err := f.ReadAt(next, pos-n); err != nil {
			return err
		}
		buf = append(next, buf...)
		pos -= n
	}
}
