package hostdeploy

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
)

// tempFile is a read-only view of an archive that is removed when closed.
type tempFile struct{ *os.File }

func (t tempFile) Close() error {
	err := t.File.Close()
	if rerr := os.Remove(t.File.Name()); err == nil {
		err = rerr
	}
	return err
}

func finish(f *os.File, tw *tar.Writer) (io.ReadCloser, error) {
	if err := tw.Close(); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return tempFile{f}, nil
}

// beforeOpen runs between looking at a file and opening it; tests use it to
// swap the file for a link.
var beforeOpen func(path string)

// ArchiveDir packs the named files of a folder of a checkout as the agent
// expects. files are paths relative to folder with forward slashes, such as the
// files Git tracks there: anything else in the folder, such as what a container
// wrote to a relative bind mount, is neither read nor packed, and a folder that
// holds none of the files is not opened. The folder is reached one component at
// a time and none may be a link, then everything is read through a root that
// cannot leave it, so a committed link or a file swapped for one never makes
// Brine pack anything from outside the folder. A .git folder or file, at any
// depth, is left out. Links are packed as links, and the agent refuses one that
// points outside the project. A named file that is not a file or link is
// refused; a named file that is gone is left out.
//
// modules are what the recipe imports from the rest of the repository, by their
// path in it. With any, the archive has the folder and them where they are in the
// repository, and says which folder is the project.
func ArchiveDir(repo, folder string, files []string, modules map[string][]byte) (io.ReadCloser, error) {
	base, err := os.OpenRoot(repo)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	dir := ""
	for _, part := range strings.Split(filepath.ToSlash(folder), "/") {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return nil, errors.New("the folder leaves the repository")
		}
		dir = path.Join(dir, part)
		info, err := base.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("the folder %q goes through a link, which is not followed", dir)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("the folder %q is not a folder", dir)
		}
	}
	root := base
	if dir != "" {
		if root, err = base.OpenRoot(dir); err != nil {
			return nil, err
		}
		defer root.Close()
	}
	// The named files, and the folders on the way to them.
	named, ways := map[string]bool{}, map[string]bool{}
	for _, name := range files {
		name = path.Clean(name)
		if !fs.ValidPath(name) || name == "." {
			continue // not a path inside the folder
		}
		named[name] = true
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			ways[dir] = true
		}
	}
	f, err := os.CreateTemp("", "brine-project-*.tar")
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(f)
	within := ""
	if len(modules) > 0 {
		within = dir
		err = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{agentapi.ArchiveFolder: dir}})
		for _, name := range slices.Sorted(maps.Keys(modules)) {
			err = errors.Join(err, addFile(tw, name, modules[name]))
		}
		if err != nil {
			f.Close()
			os.Remove(f.Name())
			return nil, err
		}
	}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if p != "." && !named[p] && !ways[p] {
			// Not the project's: never read, so an unreadable folder or a socket
			// a container left there changes nothing.
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		// Git's own data is left out at any depth: a submodule's .git is a file, and
		// a nested checkout's is a folder.
		if path.Base(p) == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := root.Lstat(p)
		if err != nil {
			return err
		}
		if !named[p] && !info.IsDir() {
			return nil // on the way to a named file, but no longer a folder
		}
		link := ""
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			// The agent refuses a link that is absolute, leaves the project, points
			// at nothing or loops, and with it the whole archive. Say so here, naming
			// only the file in the stack, so that a stack that cannot be sent is a
			// stack whose source cannot be read: stop and down then run by labels.
			if _, err := root.Stat(p); err != nil {
				return fmt.Errorf("%s is a link that is absolute, leaves the project, loops or points at nothing", p)
			}
			if link, err = root.Readlink(p); err != nil {
				return err
			}
		case !info.Mode().IsRegular() && !info.IsDir():
			return fmt.Errorf("%s is not a file, folder or link", p)
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = path.Join(within, p)
		if info.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			if beforeOpen != nil {
				beforeOpen(p)
			}
			src, err := root.Open(p)
			if err != nil {
				return err
			}
			defer src.Close()
			// The file opened is the file that was looked at.
			opened, err := src.Stat()
			if err != nil {
				return err
			}
			if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
				return fmt.Errorf("%s changed while it was packed", p)
			}
			if _, err := io.Copy(tw, io.LimitReader(src, info.Size())); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return finish(f, tw)
}

func addFile(tw *tar.Writer, name string, content []byte) error {
	err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg})
	if err == nil {
		_, err = tw.Write(content)
	}
	return err
}

// ArchiveFiles packs named files of a workspace, which are all at its root.
func ArchiveFiles(names []string, read func(name string) (string, error)) (io.ReadCloser, error) {
	f, err := os.CreateTemp("", "brine-project-*.tar")
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(f)
	names = append([]string(nil), names...)
	sort.Strings(names)
	for _, name := range names {
		content, err := read(name)
		if err == nil {
			err = addFile(tw, name, []byte(content))
		}
		if err != nil {
			f.Close()
			os.Remove(f.Name())
			return nil, err
		}
	}
	return finish(f, tw)
}
