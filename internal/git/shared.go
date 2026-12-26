package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Limits on the Pkl files of one repository.
const (
	maxPklFiles = 4000
	maxPklBytes = 16 << 20
)

// WritePkl writes the .pkl files that Git tracks at revision of the checkout at
// repoDir into the folder dest, but for those in except. Links and the files of
// submodules are not among them.
func (r *Runner) WritePkl(ctx context.Context, repoDir, revision, except, dest string) error {
	repoDir = filepath.Join(repoDir, ".git")
	listed, err := r.Isolated(ctx, repoDir, nil, nil, "ls-tree", "-r", "-z", "--full-tree", revision)
	if err != nil {
		return err
	}
	var names []string
	var objects bytes.Buffer
	for _, entry := range split(string(listed)) {
		about, name, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(about) // mode, type, object
		if len(fields) != 3 || !strings.HasPrefix(fields[0], "100") || path.Ext(name) != ".pkl" || except != "" && strings.HasPrefix(name, except+"/") {
			continue
		}
		names = append(names, name)
		fmt.Fprintln(&objects, fields[2])
	}
	if len(names) > maxPklFiles {
		return fmt.Errorf("the repository has more than %d Pkl files", maxPklFiles)
	}
	contents, err := r.Isolated(ctx, repoDir, nil, &objects, "cat-file", "--batch")
	if err != nil {
		return err
	}
	if len(contents) > maxPklBytes {
		return fmt.Errorf("the repository's Pkl files are over %d MB", maxPklBytes>>20)
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	batch := bufio.NewReader(bytes.NewReader(contents))
	for _, name := range names {
		header, err := batch.ReadString('\n')
		fields := strings.Fields(header) // object, type, size
		if err != nil || len(fields) != 3 {
			return errors.New("the repository's Pkl files cannot be read")
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return errors.New("the repository's Pkl files cannot be read")
		}
		content := make([]byte, size+1) // and the line's end
		if _, err := io.ReadFull(batch, content); err != nil {
			return errors.New("the repository's Pkl files cannot be read")
		}
		if err := errors.Join(root.MkdirAll(path.Dir(name), 0o700), root.WriteFile(name, content[:size], 0o600)); err != nil {
			return fmt.Errorf("%s cannot be copied", name)
		}
	}
	return nil
}

// sharedFiles are those Runner.Shared named for a copy when its files were tree.
type sharedFiles struct {
	tree  string
	names []string
}

// SharedSame reports whether the files that the recipe of a stack's copy at
// repoDir imports from outside its folder are at revision of source as they are
// in the copy at its HEAD. Where that cannot be told, they are not.
func (r *Runner) SharedSame(ctx context.Context, repoDir, source, revision string) bool {
	if r.Shared == nil {
		return true
	}
	mine, err := r.tree(ctx, repoDir, "HEAD", ".")
	if err != nil {
		return false
	}
	if theirs, err := r.tree(ctx, source, revision, "."); err == nil && mine == theirs {
		return true
	}
	known, _ := r.shared.Load(repoDir)
	files, ok := known.(sharedFiles)
	if !ok || files.tree != mine {
		names, err := r.Shared(ctx, repoDir)
		if err != nil {
			return false
		}
		files = sharedFiles{mine, names}
		r.shared.Store(repoDir, files)
	}
	if len(files.names) == 0 {
		return true
	}
	at := func(dir, revision string) (string, error) {
		return r.output(ctx, dir, append([]string{"--git-dir=.git", "--literal-pathspecs", "ls-tree", "--full-tree", revision, "--"}, files.names...)...)
	}
	have, err := at(repoDir, "HEAD")
	if err != nil {
		return false
	}
	now, err := at(source, revision)
	return err == nil && have == now
}

// ImportsShared reports whether the recipe of a stack's copy imports from outside
// its folder, or that this cannot be told.
func (r *Runner) ImportsShared(ctx context.Context, repoDir string) bool {
	if r.Shared == nil {
		return false
	}
	names, err := r.Shared(ctx, repoDir)
	return err != nil || len(names) > 0
}
