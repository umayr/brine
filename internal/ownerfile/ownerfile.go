// Package ownerfile keeps files that only Brine's own user can read or change: a
// list of secrets, the settings of one page, or a record.
package ownerfile

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/durable"
)

// maxDocument is the largest file ReadDocument takes.
const maxDocument = 64 << 10

// ReadDocument reads the one document at path, and says whether there is a file.
// Nothing is guessed: a link, a file others may change, or one with anything doc
// has no field for is an error.
func ReadDocument(path string, doc any) (found bool, err error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return true, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxDocument {
		return true, errors.New("the file is not the owner's alone, or too large")
	}
	d := json.NewDecoder(io.LimitReader(f, maxDocument))
	d.DisallowUnknownFields()
	if d.Decode(doc) != nil || d.Decode(new(any)) != io.EOF {
		return true, errors.New("the file is not readable JSON")
	}
	return true, nil
}

// WriteDocument replaces the document at path.
func WriteDocument(path string, doc any) error {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return Replace(path, append(data, '\n'))
}

// Read returns the entries at path, none when there is no file. A file that is
// there and cannot be used, or that others may read, is an error, never none.
func Read[T any](path string) ([]T, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the file is not the owner's alone")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []T
	if json.Unmarshal(data, &entries) != nil { // whose text can quote the file
		return nil, errors.New("the file is not readable JSON")
	}
	return entries, nil
}

// Write replaces the file at path.
func Write[T any](path string, entries []T) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return Replace(path, data)
}

// Replace puts data at path in one step, for this user only (mode 0600): a crash
// leaves the old content or the new. It returns once the folder is synced too, so
// that the name lasts. A crash can leave a file whose name begins with a dot.
func Replace(path string, data []byte) error {
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	f, err := os.CreateTemp(filepath.Dir(path), "."+name+"-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, durable.Sync(f), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(durable.Sync(dir), dir.Close())
}
