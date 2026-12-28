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
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/durable"
	"github.com/umayr/brine/internal/store"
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

	// maxLine is the largest encoded entry: one that names deleted volumes, or a
	// long path. Every other entry is under usualLine.
	maxLine   = 8 << 10
	usualLine = 1 << 10
	// maxObject and maxDataPath are the longest object of an entry: that of one
	// about files in a stack's data is a path.
	maxObject   = 160
	maxDataPath = 1024
	// reserve is the room kept for one entry plus a recovery marker.
	reserve = 2 * usualLine
	// anonymousShare is the largest share (percent) of a file that entries
	// without an authenticated actor may use, so unauthenticated traffic can
	// never push the others out by itself. They are also rate limited.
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
	Via    string    `json:"via,omitempty"` // cookie, bearer, key or none
	Action string    `json:"action"`
	Object string    `json:"object,omitempty"`
	// Host, Stack and Revision name what an action ran on: the paired host
	// ("local" for this machine), the stack, and the source revision a deploy
	// sent (the Git commit, or the uploaded archive's digest). Empty when the
	// request names none or was refused before it was known.
	Host  string `json:"host,omitempty"`
	Stack string `json:"stack,omitempty"`
	// StackID is the ID of the stack that had the name then.
	StackID  store.StackID `json:"stack_id,omitempty"`
	Revision string        `json:"revision,omitempty"`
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
	// Count is how many requests alike this entry stands for, when it is not
	// one alone; see Repeats.
	Count int `json:"count,omitempty"`

	// Untrusted marks an entry with no authenticated actor. Such entries are rate
	// limited and may use only part of the limit. It is not stored.
	Untrusted bool `json:"-"`
	// Below is the role of an account below owner, whose entries are kept in
	// that role's own files. Refusal limits how often its actor's entry is
	// recorded, as a failure is limited too; an action that was allowed and did
	// not fail is always written. Neither is stored.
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
	// strangers, or an account's refusals and failures that came too often.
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
	mu sync.Mutex
	// The owner's journal, and one for each role below.
	journal
	deployer, viewer, agent journal

	stacks func(host, name string) store.StackID // see SetStacks
	hostOf func(hostName string) string

	dropped, throttled int
	writeFailed        bool
	anonymous          bucket
	refusals           map[string]*bucket // by actor
	repeats            map[repeatKey]*repeat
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
	s := &Store{dir: dir, max: max, now: time.Now,
		journal:  journal{path: filepath.Join(dir, FileName)},
		deployer: journal{path: filepath.Join(dir, "audit-deployer.jsonl")},
		viewer:   journal{path: filepath.Join(dir, "audit-viewer.jsonl")},
		agent:    journal{path: filepath.Join(dir, "audit-agent.jsonl")},
	}
	s.Status() // validate once at startup so the first request does not
	return s
}

// ValidateMax reports whether a configured limit is acceptable (0 means default).
func ValidateMax(max int64) bool {
	return max == 0 || (max >= MinMaxBytes && max <= MaxMaxBytes)
}

// Path is the owner's current log file.
func (s *Store) Path() string { return s.journal.path }

// OlderPath is the file before it, which may not exist.
func (s *Store) OlderPath() string { return s.journal.olderPath() }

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
	object := maxObject
	if strings.HasPrefix(e.Action, "stack.data.") {
		object = maxDataPath
	}
	e.Via, e.Action, e.Object = clean(e.Via, 16), clean(e.Action, 64), clean(e.Object, object)
	e.Host, e.Stack, e.Revision = clean(e.Host, 64), clean(e.Stack, 128), clean(e.Revision, 80)
	e.StackID = store.StackID(clean(string(e.StackID), 128))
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
// SetStacks is startup-only: how to tell which host, by its ID or LocalHost, an
// address's host name means, and the ID of the stack that has a name on a host.
func (s *Store) SetStacks(hostOf func(hostName string) string, id func(host, name string) store.StackID) {
	s.hostOf, s.stacks = hostOf, id
}

// stackID is the ID of the stack that has the name on host, or "".
func (s *Store) stackID(host, name string) store.StackID {
	if name == "" || s.stacks == nil {
		return ""
	}
	return s.stacks(host, name)
}

// place finds the stack a request's address names.
func (s *Store) place(t *resolved) {
	if t.hostName != "" {
		t.host = t.hostName
		if s.hostOf != nil {
			t.host = s.hostOf(t.hostName)
		}
	}
	t.stackID = s.stackID(t.host, t.stack)
}

func (s *Store) Record(e Entry) {
	line, err := encode(e)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.dropped++
		return
	}
	if e.Untrusted && !s.anonymous.take(s.now()) {
		s.throttled++
		return
	}
	failed := e.Below != "" && (e.Result == ResultInvalid || e.Result == ResultError)
	// A request that started an operation was let run, so how it ended is kept;
	// it still uses up the limit.
	if (e.Refusal || failed) && !s.allowRefusal(e.Actor) && (e.Refusal || e.Op == "") {
		s.throttled++
		return
	}
	switch err := s.appendLocked(s.journalOf(e.Below), line, e.Untrusted); {
	case errors.Is(err, errShare):
		s.throttled++
	case err != nil:
		s.dropped++
	}
}

// errShare means unauthenticated entries used their part of the current file.
var errShare = errors.New("unauthenticated share used")

// limited reports whether actor has used up what is kept of its refusals and
// failures for now.
func (s *Store) limited(actor string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.refusals[actor]
	if b == nil {
		return false
	}
	peek := *b
	return !peek.take(s.now())
}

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

func (s *Store) appendLocked(j *journal, line []byte, untrusted bool) (err error) {
	defer func() { s.writeFailed = err != nil && !errors.Is(err, errShare) }()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	f, info, err := j.openCurrent()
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
	if !j.last.matches(info) {
		res, err := scanFile(f, info.Size(), nil)
		if err != nil {
			j.last = cache{}
			return errors.New("audit log is damaged")
		}
		j.last = cache{size: info.Size(), mod: info.ModTime(), valid: true, scanResult: res}
	}
	limit := s.max / 2
	// A torn line is terminated where it is, before the file is set aside.
	if info.Size()+reserve+int64(max(0, len(line)-usualLine)) > limit && !j.last.torn {
		if err := f.Close(); err != nil {
			f = nil
			return err
		}
		f = nil
		if err := os.Rename(j.path, j.olderPath()); err != nil {
			return err
		}
		j.older, j.last = j.last, cache{}
		if f, info, err = j.openCurrent(); err != nil {
			return err
		}
		if err := syncDir(s.dir); err != nil {
			return err
		}
		j.last = cache{size: info.Size(), mod: info.ModTime(), valid: true}
	}
	if untrusted && j.last.anonymous+int64(len(line)) > limit*anonymousShare/100 {
		return errShare
	}
	payload, added := line, j.last.scanResult
	added.entries++
	if untrusted {
		added.anonymous += int64(len(line))
	}
	if j.last.torn {
		// A crash or full disk left an unterminated last line. Terminate it so it
		// is one skipped line, and say so. Nothing is deleted.
		marker, merr := encode(Entry{Time: s.now(), Actor: "brine", Action: ActionRecovered, Result: ResultAccepted, Status: 200})
		if merr != nil {
			return merr
		}
		payload = append(append([]byte("\n"), marker...), line...)
		added.entries++
		if j.last.tornValid {
			added.entries++ // the fragment was a complete entry missing only its newline
		}
		added.recovered, added.torn, added.tornValid = true, false, false
	}
	if n, err := f.Write(payload); err != nil || n != len(payload) {
		j.last = cache{}
		return errors.Join(err, errors.New("short audit write"))
	}
	if err := durable.Sync(f); err != nil {
		j.last = cache{}
		return err
	}
	after, err := f.Stat()
	if err != nil {
		j.last = cache{}
		return nil
	}
	j.last = cache{size: after.Size(), mod: after.ModTime(), valid: true, scanResult: added}
	return nil
}

// openCurrent opens the current file for appending, making it if need be.
func (j *journal) openCurrent() (*os.File, fs.FileInfo, error) {
	notPrivate := errors.New("audit file is not a private regular file")
	if li, err := os.Lstat(j.path); err == nil && !privateFile(li) {
		return nil, nil, notPrivate
	}
	f, err := os.OpenFile(j.path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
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
	return errors.Join(durable.Sync(d), d.Close())
}

// Status inspects the log. It validates every file (cached while a file is
// unchanged), so a corrupt log is reported, not assumed empty.
func (s *Store) Status() Status {
	st, parts, _ := s.snapshot(true)
	closeParts(parts)
	return st
}

// part is one file of the log as it was at a moment: appends only add bytes and
// a rotation only renames, so f can be read up to size without the lock.
type part struct {
	f       *os.File
	info    fs.FileInfo
	journal *journal
	older   bool
	cache   cache
}

func (p part) section() *io.SectionReader { return io.NewSectionReader(p.f, 0, p.info.Size()) }

func closeParts(parts []part) {
	for _, p := range parts {
		p.f.Close()
	}
}

// snapshot returns the status and the files that make up the log at this
// moment, journal by journal and in each oldest first, for the caller to close. With validate, an unparseable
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
		var files []part
		for _, j := range s.journals() {
			files = append(files, part{journal: j, older: true}, part{journal: j})
		}
		for _, file := range files {
			path, last := file.journal.path, &file.journal.last
			if file.older {
				path, last = file.journal.olderPath(), &file.journal.older
			}
			info, err := os.Lstat(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				// A missing file is an empty log only if the directory itself is readable.
				if _, derr := os.Stat(s.dir); derr != nil && !errors.Is(derr, fs.ErrNotExist) {
					failure = "The audit directory cannot be read."
				}
				*last = cache{}
				continue
			case err != nil:
				failure = "The audit log cannot be read."
				continue
			case !privateFile(info):
				failure = "The audit file is not a private regular file."
				continue
			}
			f, err := os.Open(path)
			if err != nil {
				failure = "The audit log cannot be read."
				continue
			}
			c := cache{}
			if last.matches(info) {
				c = *last
			}
			file.f, file.info, file.cache = f, info, c
			parts = append(parts, file)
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
				p.journal.older = c
			} else {
				p.journal.last = c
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

// oldDeploy is what a deploy from the browser was called up to 0.39. A search for
// either name finds both.
const deploy, oldDeploy = "stack.deploy", "stack.host_deploy"

func searchable(text string) string {
	return strings.ReplaceAll(strings.ToLower(text), oldDeploy, oldDeploy+" "+deploy)
}

func (e Entry) matches(filter string) bool {
	return strings.Contains(searchable(e.Actor+" "+e.Action+" "+e.Object+" "+e.Host+" "+e.Stack+" "+e.Revision+" "+e.Result+" "+e.Via), filter)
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
	if filter = strings.ToLower(strings.TrimSpace(filter)); filter == oldDeploy {
		filter = deploy
	}
	var failed error
	var logs []iter.Seq[Entry]
	for _, j := range s.journals() {
		logs = append(logs, newest(of(parts, j), filter, &failed))
	}
	matched := 0
	for e := range byTime(logs, func(a, b Entry) bool { return a.Time.After(b.Time) }) {
		if filter != "" && !e.matches(filter) {
			continue
		}
		if matched >= offset && len(page.Entries) < limit {
			page.Entries = append(page.Entries, e)
		}
		matched++
		if filter == "" && len(page.Entries) >= limit { // unfiltered: the total is known
			break
		}
	}
	if failed != nil {
		st.State, st.Reason = StateUnavailable, "The audit log cannot be read."
		return Page{Status: st}, ErrUnavailable
	}
	page.Total = matched
	if filter == "" {
		page.Total = st.Entries
	}
	return page, nil
}

// of are the parts of one journal, oldest first.
func of(parts []part, j *journal) []part {
	var out []part
	for _, p := range parts {
		if p.journal == j {
			out = append(out, p)
		}
	}
	return out
}

// Snapshot returns a reader over the whole log as it is now, oldest first, for
// export. An unavailable log is refused rather than exported as an empty file.
// Entries appended afterwards are not included.
func (s *Store) Snapshot() (io.ReadCloser, error) {
	_, parts, err := s.snapshot(true)
	if err != nil {
		return nil, ErrUnavailable
	}
	failed := new(error)
	var logs []iter.Seq[stamped]
	for _, j := range s.journals() {
		logs = append(logs, oldest(of(parts, j), failed))
	}
	next, stop := iter.Pull(byTime(logs, func(a, b stamped) bool { return a.at.Before(b.at) }))
	return &merged{next: next, stop: stop, failed: failed, parts: parts}, nil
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

// Backups says how to copy each file of the log, by its path. A journal's two
// files are copied as one, in the place of the current one, and the older one is
// copied empty, so that a restore does not have its entries twice.
func (s *Store) Backups() map[string]func(context.Context, string) error {
	out := map[string]func(context.Context, string) error{}
	for _, j := range s.journals() {
		out[j.path] = func(ctx context.Context, destination string) error { return s.backup(ctx, j, destination) }
		out[j.olderPath()] = func(_ context.Context, destination string) error {
			return writeCopy(destination, strings.NewReader(""))
		}
	}
	return out
}

// BackupTo writes a copy of the owner's journal, both files in one, as of one
// append boundary to destination, without blocking appends. A missing log is
// captured as an empty file. The log is copied as bytes even if damaged, so
// evidence is preserved, but never a file that is not private and regular.
func (s *Store) BackupTo(ctx context.Context, destination string) error {
	return s.backup(ctx, &s.journal, destination)
}

func (s *Store) backup(ctx context.Context, j *journal, destination string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, parts, err := s.snapshot(false)
	if err != nil {
		return err
	}
	defer closeParts(parts)
	var readers []io.Reader
	for _, p := range of(parts, j) {
		readers = append(readers, p.section())
	}
	return writeCopy(destination, io.MultiReader(readers...))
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
	return errors.Join(durable.Sync(out), out.Close())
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
