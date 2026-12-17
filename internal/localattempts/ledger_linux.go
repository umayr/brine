//go:build linux

package localattempts

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

var errInvalid = ErrUnavailable

const maxBytes = 1 << 20
const dataFile = "ledger.json"

type document struct {
	Version int      `json:"version"`
	Records []Record `json:"records"`
}
type Store struct {
	mu       sync.Mutex
	fd       int
	path     string
	dev      uint64
	ino      uint64
	poisoned bool
	closed   bool
}

func aclFree(fd int) bool {
	for _, n := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		if _, e := unix.Fgetxattr(fd, n, nil); e != unix.ENODATA {
			return false
		}
	}
	return true
}
func dirOK(fd int, private bool) bool {
	var s unix.Stat_t
	return unix.Fstat(fd, &s) == nil && s.Mode&unix.S_IFMT == unix.S_IFDIR && (s.Uid == 0 || s.Uid == uint32(os.Geteuid())) && s.Mode&0022 == 0 && (!private || s.Uid == uint32(os.Geteuid()) && s.Mode&07777 == 0700) && aclFree(fd)
}
func root(path string) (int, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return -1, errInvalid
	}
	fd, e := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return -1, errInvalid
	}
	if !dirOK(fd, false) {
		unix.Close(fd)
		return -1, errInvalid
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, p := range parts {
		n, e := unix.Openat(fd, p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if e != nil {
			return -1, errInvalid
		}
		fd = n
		if !dirOK(fd, i == len(parts)-1) {
			unix.Close(fd)
			return -1, errInvalid
		}
	}
	return fd, nil
}
func locked(path string) (*Store, error) {
	fd, e := root(path)
	if e != nil {
		return nil, e
	}
	if unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil {
		unix.Close(fd)
		return nil, errInvalid
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		unix.Close(fd)
		return nil, errInvalid
	}
	return &Store{fd: fd, path: path, dev: uint64(st.Dev), ino: st.Ino}, nil
}
func (s *Store) check() error {
	if s.closed || s.poisoned {
		return errInvalid
	}
	fd, e := root(s.path)
	if e != nil {
		s.poisoned = true
		return errInvalid
	}
	defer unix.Close(fd)
	var a, b unix.Stat_t
	if unix.Fstat(fd, &a) != nil || unix.Fstat(s.fd, &b) != nil || uint64(a.Dev) != s.dev || a.Ino != s.ino || uint64(b.Dev) != s.dev || b.Ino != s.ino || !dirOK(s.fd, true) {
		s.poisoned = true
		return errInvalid
	}
	return nil
}

// Initialize provisions a new ledger in an empty, already-private directory.
// It never replaces an existing ledger, even on a repeated call.
func Initialize(path string) (retErr error) {
	s, e := locked(path)
	if e != nil {
		return e
	}
	defer func() { retErr = errors.Join(retErr, s.Close()) }()
	dup, e := unix.Openat(s.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return errInvalid
	}
	f := os.NewFile(uintptr(dup), "directory")
	names, e := f.Readdirnames(1)
	if closeErr := f.Close(); closeErr != nil || e != io.EOF || len(names) != 0 {
		return errInvalid
	}
	return s.save(document{Version: 1, Records: []Record{}}, true)
}

// Open verifies existing evidence and locks out a second writer. It never initializes.
func Open(path string) (*Store, error) {
	s, e := locked(path)
	if e != nil {
		return nil, e
	}
	if _, e = s.load(); e != nil {
		s.Close()
		return nil, e
	}
	return s, nil
}
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if unix.Close(s.fd) != nil {
		return errInvalid
	}
	return nil
}
func hexstr(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func text(s string) bool {
	if len(s) == 0 || len(s) > 256 || !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if c < 32 || c == 127 {
			return false
		}
	}
	return true
}
func timestamp(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 && t.Location() == time.UTC
}
func validInput(i Input) bool {
	if !text(i.Stack) || !text(i.Actor) || !hexstr(i.TargetDigest, 64) || (i.InputsTag != "" && !hexstr(i.InputsTag, 64)) || (i.SourceRevision != "" && (i.Action != "deploy" || !hexstr(i.SourceRevision, 64))) || !timestamp(i.RegisteredAt) || !timestamp(i.SourceUpdatedAt) {
		return false
	}
	if i.Source != "workspace" && i.Source != "git" {
		return false
	}
	switch i.Action {
	case "deploy", "start", "stop", "restart", "down", "teardown":
		return true
	}
	return false
}

var operationOutcomes = []string{"succeeded", "changes", "invalid_input", "failed", "cancelled", "unknown"}
var operationEffects = []string{"none", "complete", "partial", "unknown"}

func member(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// validOperation also ties the recorded state to what Dill reported: a clean
// success is ReturnedOK only, a reported failure is ReturnedError only when
// its effects are known, and anything else is Unknown.
func validOperation(o *Operation, state State) bool {
	if o == nil {
		return true
	}
	known := o.Outcome != "unknown" && o.Effects != "unknown"
	clean := o.Outcome == "succeeded" && (o.Effects == "none" || o.Effects == "complete")
	switch state {
	case ReturnedOK:
		if !clean {
			return false
		}
	case ReturnedError:
		if !known || o.Outcome == "succeeded" {
			return false
		}
	case Pending:
		return false
	}
	if o.ID != "" && !(len(o.ID) == 35 && strings.HasPrefix(o.ID, "op_") && hexstr(o.ID[3:], 32)) {
		return false
	}
	return member(o.Outcome, operationOutcomes) && member(o.Effects, operationEffects) && (o.Outcome != "unknown" || o.Effects == "unknown")
}
func validDoc(d document) bool {
	if d.Version != 1 || d.Records == nil || len(d.Records) > maxRecords {
		return false
	}
	ids := map[string]bool{}
	for _, r := range d.Records {
		if !hexstr(r.ID, 32) || ids[r.ID] || !validInput(r.Input) || !timestamp(r.StartedAt) {
			return false
		}
		ids[r.ID] = true
		if !validOperation(r.Operation, r.State) {
			return false
		}
		switch r.State {
		case Pending:
			if !r.FinishedAt.IsZero() {
				return false
			}
		case ReturnedOK, ReturnedError, Unknown:
			if !timestamp(r.FinishedAt) || r.FinishedAt.Before(r.StartedAt) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
func (s *Store) load() (document, error) {
	var d document
	if s.check() != nil {
		return d, errInvalid
	}
	fd, e := unix.Openat(s.fd, dataFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if e != nil {
		s.poisoned = true
		return d, errInvalid
	}
	f := os.NewFile(uintptr(fd), "ledger")
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 || st.Size < 1 || st.Size > maxBytes || !aclFree(fd) {
		s.poisoned = true
		return d, errInvalid
	}
	b, e := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if e != nil || len(b) > maxBytes {
		s.poisoned = true
		return d, errInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || !validDoc(d) {
		s.poisoned = true
		return d, errInvalid
	}
	canonical, e := json.Marshal(d)
	if e != nil || !bytes.Equal(b, canonical) {
		s.poisoned = true
		return d, errInvalid
	}
	return d, nil
}
func (s *Store) save(d document, initialize bool) error {
	if s.check() != nil || !validDoc(d) {
		return errInvalid
	}
	b, e := json.Marshal(d)
	if e != nil || len(b) > maxBytes {
		return errInvalid
	}
	var nonce [16]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		return errInvalid
	}
	name := ".ledger-" + hex.EncodeToString(nonce[:])
	fd, e := unix.Openat(s.fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if e != nil {
		s.poisoned = true
		return errInvalid
	}
	f := os.NewFile(uintptr(fd), "temporary")
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		s.poisoned = true
		return errInvalid
	}
	if s.check() != nil {
		return errInvalid
	}
	var publishErr error
	if initialize {
		publishErr = unix.Renameat2(s.fd, name, s.fd, dataFile, unix.RENAME_NOREPLACE)
	} else {
		publishErr = unix.Renameat(s.fd, name, s.fd, dataFile)
	}
	if publishErr != nil || unix.Fsync(s.fd) != nil {
		s.poisoned = true
		return errInvalid
	}
	return s.check()
}
func (s *Store) Begin(i Input, now time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i.RegisteredAt = i.RegisteredAt.UTC()
	i.SourceUpdatedAt = i.SourceUpdatedAt.UTC()
	now = now.UTC()
	if !validInput(i) || !timestamp(now) {
		return "", errInvalid
	}
	d, e := s.load()
	if e != nil {
		return "", errInvalid
	}
	if len(d.Records) >= maxRecords {
		return "", ErrCapacity
	}
	var id [16]byte
	if _, e = rand.Read(id[:]); e != nil {
		return "", errInvalid
	}
	v := hex.EncodeToString(id[:])
	for _, r := range d.Records {
		if r.ID == v {
			return "", errInvalid
		}
	}
	d.Records = append(d.Records, Record{ID: v, Input: i, State: Pending, StartedAt: now})
	if s.save(d, false) != nil {
		return "", errInvalid
	}
	return v, nil
}
func (s *Store) Finish(id string, state State, now time.Time) error {
	return s.FinishOperation(id, state, now, nil)
}

// FinishOperation is Finish with the operation result Dill reported, if any.
func (s *Store) FinishOperation(id string, state State, now time.Time, op *Operation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = now.UTC()
	if !hexstr(id, 32) || !timestamp(now) || (state != ReturnedOK && state != ReturnedError && state != Unknown) || !validOperation(op, state) {
		return errInvalid
	}
	d, e := s.load()
	if e != nil {
		return errInvalid
	}
	for j := range d.Records {
		r := &d.Records[j]
		if r.ID == id {
			if r.State != Pending || now.Before(r.StartedAt) {
				return errInvalid
			}
			r.State = state
			r.FinishedAt = now
			r.Operation = op
			return s.save(d, false)
		}
	}
	return errInvalid
}
func (s *Store) List(stack string, registeredAt time.Time) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	registeredAt = registeredAt.UTC()
	if !text(stack) || !timestamp(registeredAt) {
		return nil, errInvalid
	}
	d, e := s.load()
	if e != nil {
		return nil, errInvalid
	}
	out := []Record{}
	for j := len(d.Records) - 1; j >= 0; j-- {
		r := d.Records[j]
		if r.Input.Stack == stack && r.Input.RegisteredAt.Equal(registeredAt) {
			out = append(out, r)
		}
	}
	return out, nil
}

// ListAll loads and verifies the ledger once and returns every record, newest
// first. Callers group by stack and registration themselves.
func (s *Store) ListAll() ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.load()
	if e != nil {
		return nil, errInvalid
	}
	out := make([]Record, 0, len(d.Records))
	for j := len(d.Records) - 1; j >= 0; j-- {
		out = append(out, d.Records[j])
	}
	return out, nil
}

const maxRecords = MaxRecords
