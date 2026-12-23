// Package audit keeps Brine's bounded, append-only record of state-changing
// requests. It records who asked for what and the HTTP outcome, never request
// bodies, variable values, secrets, tokens or query strings.
//
// The log is two private JSON-lines files, the current one and one older one,
// each half of the size limit. When the current file is full it becomes the
// older one, which drops the oldest entries, and recording goes on. A file that
// cannot be read or parsed is reported as unavailable, never as empty.
package audit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxBytes is the size limit of both files together when none is
	// configured.
	DefaultMaxBytes int64 = 4 << 20
	// MinMaxBytes and MaxMaxBytes bound the configurable limit.
	MinMaxBytes int64 = 64 << 10
	MaxMaxBytes int64 = 32 << 20

	// FileName is the current log file inside the audit directory, and
	// OlderFileName the one before it.
	FileName      = "audit.jsonl"
	OlderFileName = FileName + ".1"

	// maxLine is the largest encoded entry: one that names deleted volumes.
	// Every other entry is under usualLine.
	maxLine   = 8 << 10
	usualLine = 1 << 10
	// reserve is the room kept for one entry plus a recovery marker.
	reserve = 2 * usualLine
	// anonymousShare is the largest share (percent) of a file that entries
	// without an authenticated actor may use, so unauthenticated traffic can
	// never push the others out by itself. They are also rate limited.
	anonymousShare = 50
	anonymousBurst = 20
	anonymousEvery = 3 * time.Second
	// deployerShare and viewerShare are the same for accounts below owner,
	// which write at will. Each role has its own, so that neither can silence
	// the other, and with the strangers' they stay short of a whole file.
	deployerShare = 25
	viewerShare   = 10
)

// belowOption starts the option that marks an entry of an account below owner,
// so that its share is still counted after a restart.
const belowOption = "as "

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
	Via    string    `json:"via,omitempty"` // cookie, bearer, key or none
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
	Options []string `json:"options,omitempty"`
	// Volumes are those a request was sent to delete, by name.
	Volumes   []string `json:"volumes,omitempty"`
	Result    string   `json:"result"`
	Status    int      `json:"status"`
	RequestID string   `json:"request_id,omitempty"`
	Remote    string   `json:"remote,omitempty"`
	// Op links the started and result entries of one operation-starting request.
	Op string `json:"op,omitempty"`

	// Untrusted marks an entry with no authenticated actor. Such entries are rate
	// limited and may use only part of the limit. It is not stored.
	Untrusted bool `json:"-"`
	// Below is the role of an account below owner, whose entries have a share of
	// the limit; Refusal limits the entry by its actor too. Below is stored as
	// an option.
	Below   string `json:"-"`
	Refusal bool   `json:"-"`
}

// State is the health of the log.
type State string

const (
	StateOK          State = "ok"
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
	// the write failed.
	Dropped int
	// Throttled counts entries a limit left out since this process started: of
	// strangers, or of a role past its share.
	Throttled int
	// WriteFailed is true when the latest attempt to record failed. The log
	// itself may still be readable; recording will be retried with the next
	// request.
	WriteFailed bool
	// Recovered is true when the log contains a torn entry that was terminated.
	Recovered bool
	Reason    string // a fixed, non-sensitive description when unavailable
}

// Store is the audit log.
type Store struct {
	dir string
	max int64
	now func() time.Time
	// mu serializes appends and guards the counters and the validated-state
	// caches. It is never held while history is read, exported or backed up.
	mu          sync.Mutex
	last, older cache

	dropped, throttled int
	writeFailed        bool
	anonymous          bucket
	refusals           map[string]*bucket // by actor
}

// bucket is what is left of a limit on how often something is recorded.
type bucket struct {
	tokens int
	refill time.Time
}

func (b *bucket) take(now time.Time) bool {
	if b.refill.IsZero() {
		b.tokens, b.refill = anonymousBurst, now
	}
	if n := int(now.Sub(b.refill) / anonymousEvery); n > 0 {
		b.tokens = min(anonymousBurst, b.tokens+n)
		b.refill = b.refill.Add(time.Duration(n) * anonymousEvery)
	}
	if b.tokens == 0 {
		return false
	}
	b.tokens--
	return true
}

// cache remembers a fully validated log, so only a changed file is rescanned.
type cache struct {
	size  int64
	mod   time.Time
	valid bool
	scanResult
}

// Open returns a store rooted at dir with the given limit (0 uses the default).
// It never fails: an unusable directory is reported by Status as unavailable,
// and the server keeps running.
func Open(dir string, max int64) *Store {
	if max <= 0 {
		max = DefaultMaxBytes
	}
	_ = os.MkdirAll(dir, 0o700) // best effort; Status reports a directory that cannot be used
	s := &Store{dir: dir, max: max, now: time.Now}
	s.Status() // validate once at startup so the first request does not
	return s
}

// ValidateMax reports whether a configured limit is acceptable (0 means default).
func ValidateMax(max int64) bool {
	return max == 0 || (max >= MinMaxBytes && max <= MaxMaxBytes)
}

// Path is the current log file.
func (s *Store) Path() string { return filepath.Join(s.dir, FileName) }

// OlderPath is the file before it, which may not exist.
func (s *Store) OlderPath() string { return filepath.Join(s.dir, OlderFileName) }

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
	e.Actor = clean(e.Actor, 128) // "token:<name> (sso:<handle>)"
	if e.Actor == "" {
		e.Actor = Anonymous
	}
	e.Via, e.Action, e.Object = clean(e.Via, 16), clean(e.Action, 64), clean(e.Object, 160)
	e.Host, e.Stack, e.Revision = clean(e.Host, 64), clean(e.Stack, 128), clean(e.Revision, 80)
	if e.Below != "" {
		e.Options = append(slices.Clip(e.Options), belowOption+e.Below)
	}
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
	volumes := make([]string, 0, len(e.Volumes))
	for _, v := range e.Volumes {
		volumes = append(volumes, clean(v, 255))
	}
	e.Volumes = volumes
	line, err := json.Marshal(e)
	// More names than one entry holds are counted, never a reason to lose it.
	for keep := len(volumes) - 1; err == nil && len(line) >= maxLine && keep >= 0; keep-- {
		e.Volumes = append(volumes[:keep:keep], fmt.Sprintf("and %d more", len(volumes)-keep))
		line, err = json.Marshal(e)
	}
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
	if (e.Untrusted && !s.anonymous.take(s.now())) || (e.Refusal && !s.allowRefusal(e.Actor)) {
		s.throttled++
		return
	}
	switch err := s.appendLocked(line, e.Untrusted, e.Below); {
	case errors.Is(err, errShare):
		s.throttled++
	case err != nil:
		s.dropped++
	}
}

// errShare means unauthenticated entries used their part of the current file.
var errShare = errors.New("unauthenticated share used")

func (s *Store) allowRefusal(actor string) bool {
	// Actors are accounts, so there are only so many; the bound is for safety.
	if s.refusals == nil || len(s.refusals) >= 1000 {
		s.refusals = map[string]*bucket{}
	}
	b := s.refusals[actor]
	if b == nil {
		b = &bucket{}
		s.refusals[actor] = b
	}
	return b.take(s.now())
}

func (s *Store) appendLocked(line []byte, untrusted bool, below string) (err error) {
	defer func() { s.writeFailed = err != nil && !errors.Is(err, errShare) }()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	f, info, err := s.openCurrent()
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
	}()
	// Never extend or set aside a log that cannot be read back: validate it
	// first (once; the result is cached and kept current by our own appends).
	if !s.last.matches(info) {
		res, err := scanFile(f, info.Size(), nil)
		if err != nil {
			s.last = cache{}
			return errors.New("audit log is damaged")
		}
		s.last = cache{size: info.Size(), mod: info.ModTime(), valid: true, scanResult: res}
	}
	limit := s.max / 2
	// A torn line is terminated where it is, before the file is set aside.
	if info.Size()+reserve+int64(max(0, len(line)-usualLine)) > limit && !s.last.torn {
		if err := f.Close(); err != nil {
			f = nil
			return err
		}
		f = nil
		if err := os.Rename(s.Path(), s.OlderPath()); err != nil {
			return err
		}
		s.older, s.last = s.last, cache{}
		if f, info, err = s.openCurrent(); err != nil {
			return err
		}
		if err := syncDir(s.dir); err != nil {
			return err
		}
		s.last = cache{size: info.Size(), mod: info.ModTime(), valid: true}
	}
	size := int64(len(line))
	if (untrusted && s.last.anonymous+size > limit*anonymousShare/100) ||
		(below == "deployer" && s.last.deployer+size > limit*deployerShare/100) ||
		(below == "viewer" && s.last.viewer+size > limit*viewerShare/100) {
		return errShare
	}
	payload, added := line, s.last.scanResult
	added.entries++
	if untrusted {
		added.anonymous += size
	}
	added.count(below, size)
	if s.last.torn {
		// A crash or full disk left an unterminated last line. Terminate it so it
		// is one skipped line, and say so. Nothing is deleted.
		marker, merr := encode(Entry{Time: s.now(), Actor: "brine", Action: ActionRecovered, Result: ResultAccepted, Status: 200})
		if merr != nil {
			return merr
		}
		payload = append(append([]byte("\n"), marker...), line...)
		added.entries++
		if s.last.tornValid {
			added.entries++ // the fragment was a complete entry missing only its newline
		}
		added.recovered, added.torn, added.tornValid = true, false, false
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
	s.last = cache{size: after.Size(), mod: after.ModTime(), valid: true, scanResult: added}
	return nil
}

// openCurrent opens the current file for appending, making it if need be.
func (s *Store) openCurrent() (*os.File, fs.FileInfo, error) {
	notPrivate := errors.New("audit file is not a private regular file")
	if li, err := os.Lstat(s.Path()); err == nil && !privateFile(li) {
		return nil, nil, notPrivate
	}
	f, err := os.OpenFile(s.Path(), os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !privateFile(info) {
		err = notPrivate
	}
	if err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, info, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Status inspects the log. It validates both files (cached while a file is
// unchanged), so a corrupt log is reported, not assumed empty.
func (s *Store) Status() Status {
	st, parts, _ := s.snapshot(true)
	closeParts(parts)
	return st
}

// part is one file of the log as it was at a moment: appends only add bytes and
// a rotation only renames, so f can be read up to size without the lock.
type part struct {
	f     *os.File
	info  fs.FileInfo
	older bool
	cache cache
}

func (p part) section() *io.SectionReader { return io.NewSectionReader(p.f, 0, p.info.Size()) }

func closeParts(parts []part) {
	for _, p := range parts {
		p.f.Close()
	}
}

// snapshot returns the status and the files that make up the log at this
// moment, oldest first, for the caller to close. With validate, an unparseable
// log is unavailable.
func (s *Store) snapshot(validate bool) (Status, []part, error) {
	var (
		st      Status
		parts   []part
		failure string
	)
	func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		st = Status{Max: s.max, Dropped: s.dropped, Throttled: s.throttled, WriteFailed: s.writeFailed}
		for _, file := range []struct {
			path  string
			last  *cache
			older bool
		}{{s.OlderPath(), &s.older, true}, {s.Path(), &s.last, false}} {
			info, err := os.Lstat(file.path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				// A missing file is an empty log only if the directory itself is readable.
				if _, derr := os.Stat(s.dir); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
					failure = "The audit directory cannot be read."
				}
				*file.last = cache{}
				continue
			case err != nil:
				failure = "The audit log cannot be read."
				continue
			case !privateFile(info):
				failure = "The audit file is not a private regular file."
				continue
			}
			f, err := os.Open(file.path)
			if err != nil {
				failure = "The audit log cannot be read."
				continue
			}
			c := cache{}
			if file.last.matches(info) {
				c = *file.last
			}
			parts = append(parts, part{f, info, file.older, c})
		}
	}()
	fail := func(reason string) (Status, []part, error) {
		closeParts(parts)
		st.State, st.Used, st.Entries, st.WriteFailed, st.Reason = StateUnavailable, 0, 0, false, reason
		return st, nil, ErrUnavailable
	}
	if failure != "" {
		return fail(failure)
	}
	for i, p := range parts {
		if !p.cache.valid && validate {
			res, err := scanFile(p.f, p.info.Size(), nil)
			if err != nil {
				return fail("The audit log is damaged or unreadable.")
			}
			// Kept for the file's size and time, so one set aside meanwhile is
			// only scanned again.
			c := cache{size: p.info.Size(), mod: p.info.ModTime(), valid: true, scanResult: res}
			parts[i].cache = c
			s.mu.Lock()
			if p.older {
				s.older = c
			} else {
				s.last = c
			}
			s.mu.Unlock()
		}
		st.Used += p.info.Size()
		st.Entries += parts[i].cache.entries
		st.Recovered = st.Recovered || parts[i].cache.recovered || parts[i].cache.torn
	}
	st.State = StateOK
	return st, parts, nil
}

// privateFile reports a regular file that only its owner can access, and can.
func privateFile(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm() == 0o600
}

func (c cache) matches(info fs.FileInfo) bool {
	return c.valid && c.size == info.Size() && c.mod.Equal(info.ModTime())
}

type scanResult struct {
	entries   int
	recovered bool  // a torn line was terminated and marked earlier
	torn      bool  // the file ends in an unterminated line
	tornValid bool  // ...and that line parses as an entry (it is not counted)
	anonymous int64 // bytes of entries without an authenticated actor
	// deployer and viewer are the bytes of entries of those roles.
	deployer, viewer int64
}

func (r *scanResult) count(below string, size int64) {
	switch below {
	case "deployer":
		r.deployer += size
	case "viewer":
		r.viewer += size
	}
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
func scanFile(f io.ReaderAt, size int64, each func(Entry) bool) (scanResult, error) {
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
		if e.Actor == Anonymous {
			res.anonymous += int64(len(line))
		}
		for _, o := range e.Options {
			if role, ok := strings.CutPrefix(o, belowOption); ok {
				res.count(role, int64(len(line)))
			}
		}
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
// It reads a snapshot of the files without blocking appends.
func (s *Store) Read(filter string, offset, limit int) (Page, error) {
	st, parts, err := s.snapshot(true)
	if err != nil {
		return Page{Status: st}, ErrUnavailable
	}
	defer closeParts(parts)
	page := Page{Status: st}
	filter = strings.ToLower(strings.TrimSpace(filter))
	lower := []byte(filter)
	matched, more := 0, true
	for i := len(parts) - 1; i >= 0 && more; i-- {
		err = reverseLines(parts[i].f, parts[i].info.Size(), func(line []byte) bool {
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
			more = filter != "" || len(page.Entries) < limit // unfiltered: the total is known
			return more
		})
		if err != nil {
			st.State, st.Reason = StateUnavailable, "The audit log cannot be read."
			return Page{Status: st}, ErrUnavailable
		}
	}
	page.Total = matched
	if filter == "" {
		page.Total = st.Entries
	}
	return page, nil
}

// Snapshot returns a reader over the whole log as it is now, oldest first, for
// export. An unavailable log is refused rather than exported as an empty file.
// Entries appended afterwards are not included.
func (s *Store) Snapshot() (io.ReadCloser, error) {
	_, parts, err := s.snapshot(true)
	if err != nil {
		return nil, ErrUnavailable
	}
	var readers []io.Reader
	for _, p := range parts {
		readers = append(readers, p.section())
	}
	return partsReader{io.MultiReader(readers...), parts}, nil
}

type partsReader struct {
	io.Reader
	parts []part
}

func (r partsReader) Close() error {
	closeParts(r.parts)
	return nil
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

// BackupTo writes a copy of the whole log, both files in one, as of one append
// boundary to destination, without blocking appends. A missing log is captured
// as an empty file. The log is copied as bytes even if damaged, so evidence is
// preserved, but never a file that is not private and regular.
func (s *Store) BackupTo(ctx context.Context, destination string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, parts, err := s.snapshot(false)
	if err != nil {
		return err
	}
	defer closeParts(parts)
	var readers []io.Reader
	for _, p := range parts {
		readers = append(readers, p.section())
	}
	return writeCopy(destination, io.MultiReader(readers...))
}

// BackupOlderTo stands for the older file in a backup: BackupTo holds its
// entries, so that a restore does not have them twice.
func (s *Store) BackupOlderTo(_ context.Context, destination string) error {
	return writeCopy(destination, strings.NewReader(""))
}

func writeCopy(destination string, from io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, from); err != nil {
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
