package secretfiles

// Every access is relative to a directory descriptor reached one component at
// a time with O_NOFOLLOW, so no symlink is followed anywhere in the path.
// os.Root is not used: it follows symlinks that stay inside the root.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	markerDir  = ".managed"
	tempPrefix = ".tmp-"
	dirMode    = 0711
	markerMode = 0700
	helperMode = 0755
)

func reason(err error) Error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return Missing
	case errors.Is(err, unix.ELOOP):
		return Symlink
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return Unreadable
	}
	return Unavailable
}

func stat(dir int, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

func kind(st unix.Stat_t) uint32 { return uint32(st.Mode) & unix.S_IFMT }

// child opens one directory below parent, creating it with mode when create is
// set. A created directory gets exactly mode, whatever the umask.
func child(parent int, name string, mode uint32, create bool) (int, error) {
	fd, err := unix.Openat(parent, name, searchFlags|unix.O_NOFOLLOW, 0)
	if errors.Is(err, unix.ENOENT) && create {
		made := unix.Mkdirat(parent, name, mode)
		if made != nil && !errors.Is(made, unix.EEXIST) {
			return -1, Unavailable
		}
		if made == nil {
			created, err := readable(parent, name)
			if err != nil {
				return -1, Unavailable
			}
			defer unix.Close(created)
			if unix.Fchmod(created, mode) != nil || syncDir(parent) != nil {
				return -1, Unavailable
			}
		}
		fd, err = unix.Openat(parent, name, searchFlags|unix.O_NOFOLLOW, 0)
	}
	if err == nil {
		return fd, nil
	}
	if st, statErr := stat(parent, name); statErr == nil {
		switch kind(st) {
		case unix.S_IFLNK:
			return -1, Symlink
		case unix.S_IFDIR:
		default:
			return -1, NotRegular
		}
	}
	return -1, reason(err)
}

// readable reopens a directory for operations a search descriptor refuses.
func readable(parent int, name string) (int, error) {
	return unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

func syncDir(dir int) error {
	fd, err := readable(dir, ".")
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fsync(fd)
}

// safeDir reports whether only root and euid can change what a directory holds.
func safeDir(st unix.Stat_t, euid int) bool {
	return uint32(st.Mode)&0022 == 0 && (st.Uid == 0 || int(st.Uid) == euid)
}

func checkDir(fd int) error {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return Unavailable
	}
	if !safeDir(st, os.Geteuid()) {
		return UnsafeDirectory
	}
	return nil
}

// stack opens <root>/<stack>.
func (r Root) stack(stack string, create bool) (int, error) {
	fd, err := unix.Open(string(os.PathSeparator), searchFlags, 0)
	if err != nil {
		return -1, Unavailable
	}
	parts := append(strings.Split(strings.TrimPrefix(r.path, "/"), "/"), stack)
	for i, part := range parts {
		next, err := child(fd, part, dirMode, create)
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
		// The directories above the root are the operator's to protect.
		if i >= len(parts)-2 {
			if err := checkDir(fd); err != nil {
				unix.Close(fd)
				return -1, err
			}
		}
	}
	return fd, nil
}

// marked reports whether name has a marker. It fails only for a marker
// directory that others can change.
func marked(stack int, name string) (bool, error) {
	dir, err := child(stack, markerDir, markerMode, false)
	if err != nil {
		return false, nil
	}
	defer unix.Close(dir)
	if err := checkDir(dir); err != nil {
		return false, err
	}
	st, err := stat(dir, name)
	return err == nil && kind(st) == unix.S_IFREG, nil
}

// Inspect reports whether a secret carries the managed marker and, when its
// file does not satisfy grant, the reason.
func (r Root) Inspect(stack, name string, grant Grant) (managed bool, err error) {
	data, _, managed, err := r.read(stack, name, grant)
	clear(data)
	return managed, err
}

// Read returns the content of a valid secret file and its revision.
func (r Root) Read(stack, name string, grant Grant) ([]byte, string, error) {
	data, rev, _, err := r.read(stack, name, grant)
	return data, rev, err
}

// Stamp changes whenever the file is replaced or written, and says nothing of
// its content.
func (r Root) Stamp(stack, name string) (string, error) {
	if _, err := r.Path(stack, name); err != nil {
		return "", InvalidRequest
	}
	dir, err := r.stack(stack, false)
	if err != nil {
		return "", err
	}
	defer unix.Close(dir)
	st, err := stat(dir, name)
	if err != nil {
		return "", Unavailable
	}
	return fmt.Sprintf("%d-%d.%09d", st.Ino, st.Ctim.Sec, st.Ctim.Nsec), nil
}

func (r Root) read(stack, name string, grant Grant) ([]byte, string, bool, error) {
	if _, err := r.Path(stack, name); err != nil || !grant.valid() {
		return nil, "", false, InvalidRequest
	}
	dir, err := r.stack(stack, false)
	if err != nil {
		return nil, "", false, err
	}
	defer unix.Close(dir)
	managed, err := marked(dir, name)
	if err != nil {
		return nil, "", false, err
	}
	data, err := readFile(dir, name, grant)
	if err != nil {
		return nil, "", managed, err
	}
	return data, revision(data), managed, nil
}

func readFile(dir int, name string, grant Grant) ([]byte, error) {
	// Nonblocking so that a FIFO cannot stall the caller.
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if st, statErr := stat(dir, name); statErr == nil {
			switch kind(st) {
			case unix.S_IFLNK:
				return nil, Symlink
			case unix.S_IFREG:
			default:
				return nil, NotRegular
			}
		}
		return nil, reason(err)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return nil, Unreadable
	}
	mode := uint32(st.Mode) & 07777
	switch {
	case kind(st) != unix.S_IFREG:
		return nil, NotRegular
	case st.Size == 0:
		return nil, Empty
	case st.Size > MaxSize:
		return nil, TooLarge
	case mode&0022 != 0:
		return nil, UnsafeMode
	case int64(st.Uid) != grant.UID || int64(st.Gid) != grant.GID:
		return nil, OwnerMismatch
	case int64(mode) != grant.Mode:
		return nil, ModeMismatch
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxSize+1))
	switch {
	case err != nil:
		err = Unreadable
	case len(data) == 0:
		err = Empty
	case len(data) > MaxSize:
		err = TooLarge
	default:
		return data, nil
	}
	clear(data)
	return nil, err
}

// lock serializes writers and removers of one stack and returns the readable
// marker directory that holds the lock.
func lock(stack int, create bool) (int, error) {
	dir, err := child(stack, markerDir, markerMode, create)
	if err != nil {
		return -1, err
	}
	defer unix.Close(dir)
	if err := checkDir(dir); err != nil {
		return -1, err
	}
	fd, err := readable(dir, ".")
	if err != nil {
		return -1, Unavailable
	}
	if unix.Flock(fd, unix.LOCK_EX) != nil {
		unix.Close(fd)
		return -1, Unavailable
	}
	return fd, nil
}

// sweep removes temporary files left by an interrupted writer. The caller
// holds the stack lock.
func sweep(stack int) error {
	fd, err := readable(stack, ".")
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), ".")
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if strings.HasPrefix(name, tempPrefix) {
			if err := unix.Unlinkat(stack, name, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

// Write atomically creates or replaces a managed secret file, creating the
// directories it needs. It never overwrites an external file, and leaves one
// that has this value and grant already.
func (r Root) Write(stack, name string, grant Grant, value []byte) error {
	if _, err := r.Path(stack, name); err != nil || !grant.valid() || len(value) == 0 || len(value) > MaxSize {
		return InvalidRequest
	}
	dir, err := r.stack(stack, true)
	if err != nil {
		return Unavailable
	}
	defer unix.Close(dir)
	markers, err := lock(dir, true)
	if err != nil {
		return Unavailable
	}
	defer unix.Close(markers)
	if sweep(dir) != nil {
		return Unavailable
	}

	existing, err := stat(dir, name)
	exists := err == nil
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return Unavailable
	}
	if exists {
		managed, err := marked(dir, name)
		if err != nil {
			return Unavailable
		}
		if kind(existing) != unix.S_IFREG || !managed {
			return External
		}
		// One that is as asked stays: a job that runs has this very file, and with
		// another in its place its log could not be kept.
		kept, err := readFile(dir, name, grant)
		same := err == nil && bytes.Equal(kept, value)
		clear(kept)
		if same {
			return nil
		}
	}

	temp := tempPrefix + rand.Text()
	fd, err := unix.Openat(dir, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return Unavailable
	}
	// Gone already after a successful rename.
	defer unix.Unlinkat(dir, temp, 0)
	file := os.NewFile(uintptr(fd), temp)
	_, err = file.Write(value)
	if err == nil {
		err = unix.Fchown(fd, int(grant.UID), int(grant.GID))
	}
	if err == nil {
		err = unix.Fchmod(fd, uint32(grant.Mode))
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return Unavailable
	}

	if exists {
		err = unix.Renameat(dir, temp, dir, name)
	} else {
		// A link, unlike a rename, fails if someone else created the name.
		err = unix.Linkat(dir, temp, dir, name, 0)
	}
	if errors.Is(err, unix.EEXIST) {
		return External
	}
	if err != nil {
		return Unavailable
	}
	// The marker follows the file: a crash in between leaves a file Dill
	// refuses to touch, never an external file it would overwrite.
	marker, err := unix.Openat(markers, name, unix.O_WRONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		if !exists {
			_ = unix.Unlinkat(dir, name, 0)
		}
		return Unavailable
	}
	unix.Close(marker)
	if unix.Fsync(markers) != nil || syncDir(dir) != nil {
		return Unavailable
	}
	return nil
}

// Remove deletes a managed secret file and its marker, and the stack's folder
// once nothing is left in it. It reports false when there was no file.
func (r Root) Remove(stack, name string) (bool, error) {
	if _, err := r.Path(stack, name); err != nil {
		return false, InvalidRequest
	}
	dir, err := r.stack(stack, false)
	if errors.Is(err, Missing) {
		return false, nil
	}
	if err != nil {
		return false, Unavailable
	}
	defer unix.Close(dir)
	markers, err := lock(dir, false)
	if errors.Is(err, Missing) {
		// Without the marker directory Dill did not make the folder, or has
		// taken its own part back: it stays.
		markers = -1
	} else if err != nil {
		return false, Unavailable
	} else {
		defer unix.Close(markers)
	}
	existing, err := stat(dir, name)
	exists := err == nil
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return false, Unavailable
	}
	if exists {
		managed, err := marked(dir, name)
		if err != nil {
			return false, Unavailable
		}
		if kind(existing) != unix.S_IFREG || !managed {
			return false, External
		}
		if unix.Unlinkat(dir, name, 0) != nil || syncDir(dir) != nil {
			return false, Unavailable
		}
	}
	if markers >= 0 {
		err := unix.Unlinkat(markers, name, 0)
		if err != nil && !errors.Is(err, unix.ENOENT) || unix.Fsync(markers) != nil {
			return false, Unavailable
		}
		r.removeEmpty(dir, stack)
	}
	return exists, nil
}

// removeEmpty removes the folder of a stack, open as dir, if it holds nothing
// but an empty marker directory, which says that Dill wrote into it. The engine
// refuses to remove a directory that has something in it, so whatever else is
// there stays, and so does the folder. It is best effort: the secret is gone.
func (r Root) removeEmpty(dir int, stack string) {
	// The root itself, which the walk to a stack's folder has checked.
	root, err := r.stack(".", false)
	if err != nil {
		return
	}
	defer unix.Close(root)
	fd, err := readable(dir, ".")
	if err != nil {
		return
	}
	folder := os.NewFile(uintptr(fd), ".")
	names, err := folder.Readdirnames(2)
	folder.Close()
	if err != nil || len(names) != 1 || names[0] != markerDir {
		return
	}
	if unix.Unlinkat(dir, markerDir, unix.AT_REMOVEDIR) == nil && unix.Unlinkat(root, stack, unix.AT_REMOVEDIR) == nil {
		_ = syncDir(root)
	}
}

// HelperDir is the folder of the helpers, beside the stacks. No stack can have the name.
const HelperDir = ".helpers"

// WriteHelper puts a program that containers mount into the secrets directory,
// under a name made from its content, and returns its path. A container runs
// it as its own user, so anyone may read and run it and only its owner write it.
func (r Root) WriteHelper(data []byte) (string, error) {
	sum := sha256.Sum256(data)
	name := "env-" + hex.EncodeToString(sum[:16])
	path := filepath.Join(r.path, HelperDir, name)
	dir, err := r.stack(HelperDir, true)
	if err != nil {
		return "", err
	}
	defer unix.Close(dir)
	if fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0); err == nil {
		file := os.NewFile(uintptr(fd), name)
		defer file.Close()
		var st unix.Stat_t
		if unix.Fstat(fd, &st) == nil && kind(st) == unix.S_IFREG && uint32(st.Mode)&07777 == helperMode {
			if found, err := io.ReadAll(io.LimitReader(file, int64(len(data))+1)); err == nil && bytes.Equal(found, data) {
				return path, nil
			}
		}
	}
	temp := tempPrefix + rand.Text()
	fd, err := unix.Openat(dir, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return "", reason(err)
	}
	// Gone already after a successful rename.
	defer unix.Unlinkat(dir, temp, 0)
	file := os.NewFile(uintptr(fd), temp)
	_, err = file.Write(data)
	if err == nil {
		err = unix.Fchmod(fd, helperMode)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return "", Unavailable
	}
	if unix.Renameat(dir, temp, dir, name) != nil || syncDir(dir) != nil {
		return "", Unavailable
	}
	return path, nil
}
