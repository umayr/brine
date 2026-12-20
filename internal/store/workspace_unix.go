//go:build unix

package store

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// Workspace components are opened relative to trusted directory descriptors;
// repositories may contain symlinks, but editor paths must never follow them.
func (s *FSStore) stackFD(name string) (int, error) {
	if ValidateStackName(name) != nil {
		return -1, fmt.Errorf("invalid stack")
	}
	root, err := unix.Open(s.dataDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer unix.Close(root)
	stacks, err := unix.Openat(root, "stacks", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer unix.Close(stacks)
	return unix.Openat(stacks, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}
func (s *FSStore) workspaceFD(name string, git *GitSource) (int, error) {
	fd, err := s.stackFD(name)
	if err != nil {
		return -1, err
	}
	if git == nil {
		return fd, nil
	}
	if validateFolder(git.Folder) != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("invalid folder")
	}
	parts := []string{"repo"}
	if git.Folder != "" {
		parts = append(parts, strings.Split(filepath.Clean(git.Folder), string(filepath.Separator))...)
	}
	for _, p := range parts {
		next, e := unix.Openat(fd, p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if e != nil {
			return -1, e
		}
		fd = next
	}
	return fd, nil
}
func openWorkspaceFile(dir int, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		unix.Close(fd)
		return nil, fmt.Errorf("unsafe workspace file")
	}
	return os.NewFile(uintptr(fd), name), nil
}
func readWorkspaceFile(dir int, name string) ([]byte, error) {
	f, err := openWorkspaceFile(dir, name, unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// writeWorkspaceMetadata durably replaces metadata, including deployed Git
// intents. Source selection must never roll back through a partial write.
func writeWorkspaceMetadata(dir int, data []byte) error {
	return replaceWorkspaceMetadata(dir, "meta.json", data)
}

func replaceWorkspaceMetadata(dir int, dest string, data []byte) error {
	if old, err := openWorkspaceFile(dir, dest, unix.O_RDONLY); err == nil {
		if err := old.Close(); err != nil {
			return err
		}
	} else if !errors.Is(err, unix.ENOENT) {
		return err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	name := fmt.Sprintf(".meta-%x", id)
	f, err := openWorkspaceFile(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(dir, name, 0)
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := unix.Renameat(dir, name, dir, dest); err != nil {
		return err
	}
	return unix.Fsync(dir)
}

// ErrNotKept is a name in a workspace stack's folder that its editor did not
// make, such as a file a container wrote there.
var ErrNotKept = errors.New("not one of this stack's files")

func errNotKept(filename string) error {
	return fmt.Errorf("%s is %w; Brine leaves it alone", filename, ErrNotKept)
}

// ErrTooManyEntries is a folder of the stack that holds too many entries to be
// searched for Pkl modules, and holds one.
var ErrTooManyEntries = errors.New("a folder of the stack holds more entries than can be searched for Pkl modules")

// checkSourceWrite refuses a write of size bytes to filename that would touch
// something Brine does not keep, or leave the stack with more files or bytes than
// its retained source may hold. The folder is read once: a name that is there as
// a folder, as a file Brine did not make (a container's ./acme.json), or as a
// different spelling in case is refused, and what capture would count is counted
// the way capture counts it.
func checkSourceWrite(dir int, stack *Stack, filename string, size int, plain bool) error {
	fd, err := unix.Dup(dir)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), "workspace")
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	files, total := 1, int64(size)
	for _, e := range entries {
		n := e.Name()
		switch {
		case n != filename && strings.EqualFold(n, filename):
			return fmt.Errorf("%s differs only in case from %s, which is already in this stack's folder", filename, n)
		case n == filename && e.IsDir():
			return fmt.Errorf("%s is a folder in this stack; move or remove it first", filename)
		case n == filename && plain && !stack.kept(n):
			return fmt.Errorf("%s already exists in this stack's folder and is not one of its files; Brine leaves it alone", filename)
		case n == filename || strings.EqualFold(n, "meta.json"):
		case e.IsDir():
			c, b, err := countSource(dir, n, 1)
			if err != nil {
				return err
			}
			files += c
			total += b
		case isPklName(n) || stack.kept(n):
			var st unix.Stat_t
			if err := unix.Fstatat(dir, n, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
			files++
			total += st.Size
		}
	}
	if files > maxSourceFiles || total > maxSourceSize {
		return fmt.Errorf("a stack keeps at most %d files and %d MiB of source", maxSourceFiles, maxSourceSize>>20)
	}
	return nil
}

// countSource counts the Pkl files below a folder, as capture does: nothing else
// below the top level is source.
func countSource(parent int, name string, depth int) (files int, bytes int64, err error) {
	if depth > 16 {
		return 0, 0, nil
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, 0, err
	}
	d := os.NewFile(uintptr(fd), name)
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		switch {
		case e.IsDir():
			c, b, err := countSource(fd, e.Name(), depth+1)
			if err != nil {
				return 0, 0, err
			}
			files += c
			bytes += b
		case isPklName(e.Name()):
			var st unix.Stat_t
			if err := unix.Fstatat(fd, e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return 0, 0, err
			}
			files++
			bytes += st.Size
		}
	}
	return files, bytes, nil
}

func writeWorkspaceFile(dir int, name string, data []byte) error {
	f, err := openWorkspaceFile(dir, name, unix.O_WRONLY|unix.O_CREAT)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = unix.Fchmod(int(f.Fd()), 0600); err != nil {
		return err
	}
	if err = unix.Ftruncate(int(f.Fd()), 0); err != nil {
		return err
	}
	_, err = f.Write(data)
	return err
}

// maxNestedEntries bounds how many names are looked at in each folder below the
// top level (with everything under it) to find Pkl modules. A folder a container
// fills with data can hold more. One that reaches the bound before a module was
// found in it is data and is skipped, with a note; one that reaches it after is
// an error, since the upload could be missing a module.
const maxNestedEntries = 10000

type nestedWalk struct {
	seen, modules int
}

var errNestedBound = errors.New("bound reached")

// nestedSource lists the Pkl modules (.pkl files and PklProject) in the folder
// rel of the workspace, the way capture names them: every component a plain
// name, no more than 16 deep, never through a link. A folder that cannot be
// opened is left alone, as it can be data a container made. A module that is a
// link or cannot be opened is an error, and so is one where the upload would not
// look: in a folder whose name is not a plain name, below the depth capture
// keeps, or under a name capture does not accept. plain is false inside such a
// folder, where nothing is listed and any module found is an error.
func nestedSource(parent int, rel string, depth int, plain bool, w *nestedWalk) ([]string, error) {
	fd, err := unix.Openat(parent, path.Base(rel), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil
	}
	d := os.NewFile(uintptr(fd), rel)
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil, nil
	}
	// In name order, so that what a search finds before its bound does not depend
	// on the file system.
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var out []string
	for _, e := range entries {
		if w.seen++; w.seen > maxNestedEntries {
			return nil, errNestedBound
		}
		n := e.Name()
		p := rel + "/" + n
		if e.IsDir() {
			if n == ".git" {
				continue
			}
			sub, err := nestedSource(fd, p, depth+1, plain && depth < 15 && sourceComponent.MatchString(n), w)
			if err != nil {
				return nil, err
			}
			out = append(out, sub...)
			continue
		}
		if !isPklName(n) {
			continue
		}
		if !plain || !sourceComponent.MatchString(n) {
			return nil, fmt.Errorf("%s is a Pkl module where the upload does not look for one (a folder or file name that is not a plain name, or too deep); move it", p)
		}
		f, err := openWorkspaceFile(fd, n, unix.O_RDONLY)
		if err != nil {
			return nil, fmt.Errorf("%s cannot be read", p)
		}
		f.Close()
		w.modules++
		out = append(out, p)
	}
	return out, nil
}

// readNestedSource reads a module below the top level by the path nestedSource
// names it: each component is opened without following a link.
func readNestedSource(root int, rel string) ([]byte, error) {
	parts := strings.Split(rel, "/")
	if len(parts) < 2 || len(parts) > 16 || !isPklName(parts[len(parts)-1]) {
		return nil, fmt.Errorf("invalid module path")
	}
	for _, p := range parts {
		if !sourceComponent.MatchString(p) {
			return nil, fmt.Errorf("invalid module path")
		}
	}
	fd, err := unix.Dup(root)
	if err != nil {
		return nil, err
	}
	for _, p := range parts[:len(parts)-1] {
		next, err := unix.Openat(fd, p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	defer unix.Close(fd)
	return readWorkspaceFile(fd, parts[len(parts)-1])
}
