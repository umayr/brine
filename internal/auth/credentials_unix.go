//go:build linux || darwin

package auth

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const maxCredentialDocumentBytes = 64 * 1024

var errCredentialState = errors.New("unsafe or unavailable credential state")

// startupLockWait bounds how long startup waits for the data folder's lock.
var startupLockWait = 5 * time.Second

// Linux and macOS support these descriptor-relative primitives. Do not substitute
// path-based chmod/read/write or EvalSymlinks: those reopen a link-following race.
// Like secretbindings.Store, we reject writable ancestors (even sticky /tmp) and
// symlink aliases (including macOS /var). Provision a canonical private state path.
// A directory flock serializes cooperating Brine processes, including first use
// and missing-secret fill. This is not containment of hostile same-UID writers.
type credentialState struct {
	name   string // fixed internal basename, never taken from a request
	dir    *os.File
	loaded *unix.Stat_t
}

func credentialDirSafe(fd int, private bool) bool {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return false
	}
	if st.Uid != 0 && st.Uid != uint32(os.Geteuid()) {
		return false
	}
	return st.Mode&0022 == 0 && (!private || (st.Uid == uint32(os.Geteuid()) && st.Mode&07777 == 0700)) && credentialACLSafe(fd)
}

func openCredentialState(path string) (*credentialState, error) {
	return lockCredentialState(path, true)
}

// Live requests never create credential state or wait for another process's lock.
func lockCredentialState(path string, startup bool) (*credentialState, error) {
	abs, err := filepath.Abs(path)
	if err != nil || abs == "/" {
		return nil, errCredentialState
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errCredentialState
	}
	if !credentialDirSafe(fd, false) {
		unix.Close(fd)
		return nil, errCredentialState
	}
	parts := strings.Split(strings.TrimPrefix(abs, "/"), "/")
	for i, part := range parts {
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if startup && e == unix.ENOENT {
			if e = unix.Mkdirat(fd, part, 0700); e == nil || e == unix.EEXIST {
				next, e = unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			}
		}
		unix.Close(fd)
		if e != nil {
			return nil, errCredentialState
		}
		fd = next
		if !credentialDirSafe(fd, i == len(parts)-1) {
			unix.Close(fd)
			return nil, errCredentialState
		}
	}
	// Lock the already validated descriptor, not a path or attacker-planted lock
	// file. Closing it releases the lock, including all failure paths. Startup
	// waits a few seconds for a brief holder, such as a password reset, and then
	// says another process holds it rather than wait without a word.
	deadline := time.Now().Add(startupLockWait)
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !startup || err != unix.EWOULDBLOCK {
			unix.Close(fd)
			return nil, errCredentialState
		}
		if time.Now().After(deadline) {
			unix.Close(fd)
			return nil, ErrDataLocked
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !credentialDirSafe(fd, true) {
		unix.Close(fd)
		return nil, errCredentialState
	}
	return &credentialState{name: "credentials.json", dir: os.NewFile(uintptr(fd), "credential state")}, nil
}

// selectAPIKeys reuses the held directory lock for a second independent document.
func (s *credentialState) selectMembers() { s.name, s.loaded = "members.json", nil }
func (s *credentialState) selectAPIKeys() { s.name, s.loaded = "api-keys.json", nil }

func (s *credentialState) close() { s.dir.Close() }

func credentialFileSafe(st *unix.Stat_t) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&07777 == 0600 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1
}

func (s *credentialState) read() ([]byte, bool, error) {
	if !credentialDirSafe(int(s.dir.Fd()), true) {
		return nil, false, errCredentialState
	}
	fd, err := unix.Openat(int(s.dir.Fd()), s.name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, errCredentialState
	}
	f := os.NewFile(uintptr(fd), "credentials")
	defer f.Close()
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || !credentialFileSafe(&before) || !credentialACLSafe(fd) {
		return nil, false, errCredentialState
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCredentialDocumentBytes+1))
	if err != nil || len(data) > maxCredentialDocumentBytes || unix.Fstat(fd, &after) != nil || !credentialFileSafe(&after) || before.Size != after.Size || before.Mtim != after.Mtim || !credentialACLSafe(fd) {
		return nil, false, errCredentialState
	}
	s.loaded = &after
	if !s.unchanged() {
		return nil, false, errCredentialState
	}
	return data, true, nil
}

func (s *credentialState) unchanged() bool {
	var st unix.Stat_t
	err := unix.Fstatat(int(s.dir.Fd()), s.name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if s.loaded == nil {
		return err == unix.ENOENT
	}
	if err != nil || !credentialFileSafe(&st) || st.Dev != s.loaded.Dev || st.Ino != s.loaded.Ino || st.Size != s.loaded.Size || st.Mtim != s.loaded.Mtim {
		return false
	}
	fd, err := unix.Openat(int(s.dir.Fd()), s.name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	var opened unix.Stat_t
	return unix.Fstat(fd, &opened) == nil && credentialFileSafe(&opened) && opened.Dev == st.Dev && opened.Ino == st.Ino && credentialACLSafe(fd)
}

func (s *credentialState) write(data []byte) error {
	if len(data) > maxCredentialDocumentBytes || !credentialDirSafe(int(s.dir.Fd()), true) {
		return errCredentialState
	}
	n, err := randomSecret(18)
	if err != nil {
		return errCredentialState
	}
	name := ".credentials-" + n
	dir := int(s.dir.Fd())
	fd, err := unix.Openat(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return errCredentialState
	}
	f := os.NewFile(uintptr(fd), "credential temporary file")
	defer f.Close()
	defer unix.Unlinkat(dir, name, 0)
	if writeCredentialTemporary(f, data) != nil || !s.unchanged() {
		return errCredentialState
	}
	if s.loaded == nil {
		// linkat is a portable atomic no-clobber publish; a competing entry is
		// never overwritten. Remove the temporary second link before returning.
		if unix.Linkat(dir, name, dir, s.name, 0) != nil || unix.Unlinkat(dir, name, 0) != nil {
			return errCredentialState
		}
	} else if unix.Renameat(dir, name, dir, s.name) != nil {
		return errCredentialState
	}
	if unix.Fsync(dir) != nil {
		return errCredentialDurability
	}
	return nil
}

// Called only for an exclusively-created private temporary descriptor. Check
// inherited ACLs BEFORE any sensitive bytes, not only after publish/chmod. We
// never strip existing ACLs or repair a preexisting/external credential target.
func writeCredentialTemporary(f *os.File, data []byte) error {
	fd := int(f.Fd())
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 || !credentialACLSafe(fd) {
		return errCredentialState
	}
	// Only this new descriptor may be chmodded to accommodate a restrictive
	// umask. Chmod does not remove Darwin/default-inherited ACL grants.
	if unix.Fchmod(fd, 0600) != nil || unix.Fstat(fd, &st) != nil || !credentialFileSafe(&st) || !credentialACLSafe(fd) {
		return errCredentialState
	}
	if _, err := f.Write(data); err != nil || f.Sync() != nil {
		return errCredentialState
	}
	return nil
}
