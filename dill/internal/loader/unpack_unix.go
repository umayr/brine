//go:build unix

package loader

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// lockName is the file in a version's folder that says a program unpacked it.
// Every process that runs that copy holds a shared lock on it until it exits.
const lockName = "unpacked.lock"

var (
	unpackMu sync.Mutex
	// held keeps the locks, and so the copies, of the folders this process runs.
	held = map[string]*os.File{}
)

// unpack is the path of the program packed holds, at root/<version>/pkl. The
// copy there is checked against sum once in each process and written again when
// it differs, so that a damaged or changed one is never run. Copies of older
// versions that no process runs are removed.
func unpack(ctx context.Context, root string, packed []byte, sum string) (string, error) {
	unpackMu.Lock()
	defer unpackMu.Unlock()
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("there is no folder to unpack Pkl into: set HOME or XDG_DATA_HOME, or DILL_PKL_PATH")
	}
	dir := filepath.Join(root, PklVersion)
	path := filepath.Join(dir, "pkl")
	if held[dir] != nil {
		return path, nil
	}
	lock, err := hold(dir)
	if err != nil {
		return "", fmt.Errorf("unpacking Pkl into %s (DILL_PKL_PATH names another pkl): %w", dir, err)
	}
	if got, _ := fileSum(path); got != sum || os.Chmod(path, 0o755) != nil {
		if err := write(ctx, path, packed, sum); err != nil {
			lock.Close()
			return "", err
		}
	}
	held[dir] = lock
	removeOlder(root)
	return path, nil
}

// write puts the program beside its final name, checks and runs it there, and
// renames it, so that the final name only ever holds a whole copy that ran.
// Several processes may do this at once.
func write(ctx context.Context, path string, packed []byte, sum string) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".pkl-*")
	if err != nil {
		return fmt.Errorf("unpacking Pkl: %w", err)
	}
	defer func() {
		f.Close()
		os.Remove(f.Name()) // gone already once renamed
	}()
	hash := sha256.New()
	in, err := gzip.NewReader(bytes.NewReader(packed))
	if err == nil {
		_, err = io.Copy(io.MultiWriter(f, hash), in)
	}
	if err == nil {
		err = errors.Join(f.Chmod(0o755), f.Close())
	}
	if err != nil {
		return fmt.Errorf("unpacking Pkl into %s: %w", filepath.Dir(path), err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != sum {
		return fmt.Errorf("the Pkl inside this program is not the pinned one: got %s, want %s", got, sum)
	}
	if _, err := Version(ctx, f.Name()); err != nil {
		// Named as the copy it would have been, not the passing file.
		return errors.New(strings.ReplaceAll(err.Error(), f.Name(), path))
	}
	return os.Rename(f.Name(), path)
}

// hold takes the shared lock of a version's folder, making both. A process that
// has the folder to itself first removes what one cut off left half written.
func hold(dir string) (*os.File, error) {
	name := filepath.Join(dir, lockName)
	for {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return nil, err
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			left, _ := filepath.Glob(filepath.Join(dir, ".pkl-*"))
			for _, path := range left {
				os.Remove(path)
			}
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
			f.Close()
			return nil, err
		}
		// Another program may have removed the folder before the lock was taken.
		mine, err := f.Stat()
		there, thereErr := os.Stat(name)
		if err == nil && thereErr == nil && os.SameFile(mine, there) {
			return f, nil
		}
		f.Close()
	}
}

// removeOlder removes the copies of older versions that a program unpacked and
// none holds: taking the exclusive lock shows that. Whatever fails stays for the
// next start.
func removeOlder(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !older(entry.Name(), PklVersion) {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			_ = os.RemoveAll(dir)
		}
		f.Close()
	}
}

// older reports whether name is a version below than.
func older(name, than string) bool {
	numbers := func(version string) []int {
		var out []int
		for _, part := range strings.Split(version, ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil
			}
			out = append(out, n)
		}
		return out
	}
	a := numbers(name)
	return a != nil && slices.Compare(a, numbers(than)) < 0
}
