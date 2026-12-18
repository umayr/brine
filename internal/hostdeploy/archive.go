package hostdeploy

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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

// ArchiveDir packs the folder as the agent expects. A top-level .git folder is
// left out. Links are packed as links, and the agent refuses one that points
// outside the project, so nothing here follows them. Anything that is not a
// file, folder or link is refused.
func ArchiveDir(root string) (io.ReadCloser, error) {
	f, err := os.CreateTemp("", "brine-project-*.tar")
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(f)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		if rel == ".git" {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(path); err != nil {
				return err
			}
		case !info.Mode().IsRegular() && !info.IsDir():
			return fmt.Errorf("%s is not a file, folder or link", filepath.ToSlash(rel))
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			src, err := os.Open(path)
			if err != nil {
				return err
			}
			defer src.Close()
			if _, err := io.Copy(tw, src); err != nil {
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
			err = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg})
		}
		if err == nil {
			_, err = io.WriteString(tw, content)
		}
		if err != nil {
			f.Close()
			os.Remove(f.Name())
			return nil, err
		}
	}
	return finish(f, tw)
}
