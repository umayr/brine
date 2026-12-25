package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
)

var lfsPointer = []byte("version https://git-lfs.github.com/spec/")

// Unfetched refuses when the files Git tracks under folder include something
// that is not there, a submodule or a Git LFS file, so that it is never deployed
// as an empty folder or as the pointer's text.
func (r *Runner) Unfetched(ctx context.Context, repoDir, folder string) error {
	files, err := r.tracked(ctx, repoDir, folder)
	if err != nil {
		return err
	}
	modules, err := r.Submodules(repoDir, folder)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, file := range files {
		name := file.path
		if file.mode == "160000" {
			if slices.ContainsFunc(modules, func(m Submodule) bool { return m.Path == name && m.Commit == file.object && m.Error == "" }) {
				continue
			}
			return fmt.Errorf("%s is a Git submodule whose files are not fetched; turn on submodules, or pull again", name)
		}
		// A link or a missing file is for the archive to judge.
		if info, err := root.Lstat(name); err != nil || !info.Mode().IsRegular() || info.Size() > 1024 {
			continue
		}
		f, err := root.Open(name)
		if err != nil {
			return fmt.Errorf("%s cannot be read: %w", name, err)
		}
		start := make([]byte, len(lfsPointer))
		_, err = io.ReadFull(f, start)
		_ = f.Close()
		if err == nil && bytes.Equal(start, lfsPointer) {
			return fmt.Errorf("%s is a Git LFS pointer; Brine does not fetch LFS files", name)
		}
	}
	return nil
}
