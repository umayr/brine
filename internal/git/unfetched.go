package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var lfsPointer = []byte("version https://git-lfs.github.com/spec/")

// Unfetched refuses when the files Git tracks under folder include something
// Brine does not fetch, a submodule or a Git LFS file, so that it is never
// deployed as an empty folder or as the pointer's text.
func (r *Runner) Unfetched(ctx context.Context, repoDir, folder string) error {
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "--literal-pathspecs", "ls-files", "-z", "--stage", "--", path.Clean(filepath.ToSlash(folder)))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, entry := range split(out) {
		// "<mode> <object> <stage>\t<path>"
		meta, name, _ := strings.Cut(entry, "\t")
		if strings.HasPrefix(meta, "160000 ") {
			return fmt.Errorf("%s is a Git submodule, which Brine does not fetch", name)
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
