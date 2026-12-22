//go:build linux || darwin

package prepared

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"golang.org/x/sys/unix"
)

const maxStoredRecords = 128
const pendingName = ".candidate-pending"

var ErrStore = errors.New("prepared candidate store unavailable; inspect private state")
var ErrCapacity = errors.New("prepared candidate store capacity reached")

// Store is private candidate byte storage, not operation admission. It must
// never be used to determine whether a request has already been admitted.
// Open it on a pre-existing private directory with trusted stable ancestors.
// Expiry does not delete records; unexpected files and interrupted publication
// fail closed. Runtime use is not enabled by this package.
type Store struct {
	mu       sync.Mutex
	dir      *os.File
	path     string
	poisoned bool
}

func OpenStore(path string) (*Store, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, ErrStore
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrStore
	}
	s := &Store{dir: os.NewFile(uintptr(fd), "candidate directory"), path: path}
	if unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil || !s.current() {
		_ = s.Close()
		return nil, ErrStore
	}
	if _, err := s.scan(); err != nil || s.dir.Sync() != nil {
		_ = s.Close()
		return nil, ErrStore
	}
	return s, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == nil {
		return nil
	}
	err := s.dir.Close()
	s.dir = nil
	if err != nil {
		return ErrStore
	}
	return nil
}

func (s *Store) current() bool {
	if s.dir == nil || s.poisoned {
		return false
	}
	bound, err := s.dir.Stat()
	actual, pathErr := os.Lstat(s.path)
	if err != nil || pathErr != nil || !actual.IsDir() || actual.Mode().Perm() != 0700 || !os.SameFile(bound, actual) {
		return false
	}
	var st unix.Stat_t
	return unix.Fstat(int(s.dir.Fd()), &st) == nil && st.Uid == uint32(os.Geteuid())
}

func filename(digest string) string { return strings.TrimPrefix(digest, "sha256:") + ".json" }

// scan verifies capacity and the file namespace. A retained pending file is
// not an invitation to retry or remove evidence, even after process restart.
func (s *Store) scan() (int, error) {
	fd, err := unix.Openat(int(s.dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, ErrStore
	}
	d := os.NewFile(uintptr(fd), "candidate scan")
	defer d.Close()
	entries, err := d.ReadDir(maxStoredRecords + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(entries) > maxStoredRecords {
		return 0, ErrStore
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !preflight.ValidID(name) || !e.Type().IsRegular() {
			return 0, ErrStore
		}
		// Inspect the directory entry without opening an unexpected FIFO or device.
		var stat unix.Stat_t
		if unix.Fstatat(int(s.dir.Fd()), e.Name(), &stat, unix.AT_SYMLINK_NOFOLLOW) != nil || !privateCandidate(stat) {
			return 0, ErrStore
		}
	}
	return len(entries), nil
}

func privateCandidate(st unix.Stat_t) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&07777 == 0600 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1 && st.Size > 0 && st.Size <= MaxRecordBytes
}

// Publish returns a digest only after a new record and its directory entry are
// synced. No name is overwritten. A failure after creating the pending file
// poisons this handle; retain the exact store for inspection.
func (s *Store) Publish(r Record, now time.Time) (string, error) {
	body, id, err := EncodeRecord(r)
	if err != nil {
		return "", err
	}
	if _, err = DecodeRecord(body, id, now); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.current() {
		return "", ErrStore
	}
	n, err := s.scan()
	if err != nil {
		return "", err
	}
	if n == maxStoredRecords {
		return "", ErrCapacity
	}
	fd := int(s.dir.Fd())
	var existing unix.Stat_t
	if err = unix.Fstatat(fd, filename(id), &existing, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		return "", ErrStore
	}
	pending, err := unix.Openat(fd, pendingName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return "", ErrStore
	}
	s.poisoned = true
	f := os.NewFile(uintptr(pending), "pending candidate")
	_, writeErr := f.Write(body)
	if errors.Join(writeErr, f.Sync(), f.Close()) != nil || s.dir.Sync() != nil {
		return "", ErrStore
	}
	if unix.Linkat(fd, pendingName, fd, filename(id), 0) != nil || s.dir.Sync() != nil {
		return "", ErrStore
	}
	if unix.Unlinkat(fd, pendingName, 0) != nil || s.dir.Sync() != nil {
		return "", ErrStore
	}
	s.poisoned = false
	if !s.current() {
		s.poisoned = true
		return "", ErrStore
	}
	return id, nil
}

// Unexpired returns the records that could still be applied, for maintenance
// of the stages they name. Any unreadable or invalid record is an error, even
// an expired one.
func (s *Store) Unexpired(now time.Time) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.current() {
		return nil, ErrStore
	}
	if _, err := s.scan(); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(s.dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrStore
	}
	d := os.NewFile(uintptr(fd), "candidate scan")
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, ErrStore
	}
	var records []Record
	for _, name := range names {
		id := "sha256:" + strings.TrimSuffix(name, ".json")
		body, err := s.read(id)
		if err != nil {
			return nil, err
		}
		var r Record
		if json.Unmarshal(body, &r) != nil {
			return nil, ErrRecord
		}
		// Validate as of issue time: expiry is the caller's question.
		if r, err = DecodeRecord(body, id, r.IssuedAt); err != nil {
			return nil, err
		}
		if now.Before(r.ExpiresAt) {
			records = append(records, r)
		}
	}
	return records, nil
}

func (s *Store) Read(id string, now time.Time) (Record, error) {
	if !preflight.ValidDigest(id) {
		return Record{}, ErrRecord
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.current() {
		return Record{}, ErrStore
	}
	body, err := s.read(id)
	if err != nil {
		return Record{}, err
	}
	return DecodeRecord(body, id, now)
}

// read returns the exact stored bytes for a digest. The caller holds s.mu.
func (s *Store) read(id string) ([]byte, error) {
	fd, err := unix.Openat(int(s.dir.Fd()), filename(id), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrStore
	}
	f := os.NewFile(uintptr(fd), "candidate record")
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || !privateCandidate(st) {
		return nil, ErrStore
	}
	body, err := io.ReadAll(io.LimitReader(f, MaxRecordBytes+1))
	if err != nil || int64(len(body)) != st.Size || !s.current() {
		return nil, ErrStore
	}
	if operation.Digest(RecordVersion+"\x00"+string(body)) != id {
		return nil, ErrStore
	}
	return body, nil
}
