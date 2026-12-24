// Package ownerfile keeps a list of secrets in one file that only Brine's own
// user can read.
package ownerfile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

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
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	f, err := os.CreateTemp(filepath.Dir(path), "."+name+"-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
