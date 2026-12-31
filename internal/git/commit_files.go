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
	"regexp"
	"strconv"
	"strings"
)

// maxCommitFiles is the most files WriteCommit writes.
const maxCommitFiles = 10_000

var commitName = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// WriteCommit writes into dest, an empty folder, what commit of the checkout at
// repoDir holds in folder, and at the paths beside it, by their paths in the
// repository. An empty folder is the whole repository. Nothing is fetched: a
// commit the checkout does not have is an error. Submodules are left out. Files
// of more than limit bytes together are an error too, found before any is read.
func (r *Runner) WriteCommit(ctx context.Context, repoDir, commit, folder string, paths []string, dest string, limit int) error {
	if !commitName.MatchString(commit) {
		return errors.New("not a commit")
	}
	gitDir := filepath.Join(repoDir, ".git")
	args := []string{"--literal-pathspecs", "ls-tree", "-r", "-z", "-l", "--full-tree", commit, "--"}
	if folder = cleanFolder(folder); folder != "" {
		args = append(append(args, folder), paths...)
	}
	listed, err := r.Isolated(ctx, gitDir, nil, nil, args...)
	if err != nil {
		return err
	}
	type entry struct{ mode, name string }
	var entries []entry
	var objects bytes.Buffer
	total := 0
	for _, line := range split(string(listed)) {
		about, name, _ := strings.Cut(line, "\t")
		fields := strings.Fields(about) // mode, type, object, size
		if len(fields) != 4 || fields[1] != "blob" {
			continue
		}
		size, err := strconv.Atoi(fields[3])
		if err != nil {
			return errors.New("the commit cannot be read")
		}
		if total += size; total > limit || len(entries) >= maxCommitFiles {
			return errors.New("the commit holds too much to be read")
		}
		entries = append(entries, entry{fields[0], name})
		fmt.Fprintln(&objects, fields[2])
	}
	contents, err := r.Isolated(ctx, gitDir, nil, &objects, "cat-file", "--batch")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	batch := bufio.NewReader(bytes.NewReader(contents))
	var links []entry
	for _, e := range entries {
		header, err := batch.ReadString('\n')
		fields := strings.Fields(header) // object, type, size
		if err != nil || len(fields) != 3 {
			return errors.New("the commit cannot be read")
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return errors.New("the commit cannot be read")
		}
		content := make([]byte, size+1) // and the line's end
		if _, err := io.ReadFull(batch, content); err != nil {
			return errors.New("the commit cannot be read")
		}
		if err := root.MkdirAll(path.Dir(e.name), 0o700); err != nil {
			return err
		}
		if e.mode == "120000" {
			links = append(links, entry{string(content[:size]), e.name})
			continue
		}
		perm := os.FileMode(0o600)
		if e.mode == "100755" {
			perm = 0o700
		}
		if err := root.WriteFile(e.name, content[:size], perm); err != nil {
			return err
		}
	}
	// Links last, so that nothing is written through one.
	for _, l := range links {
		if err := root.Symlink(l.mode, l.name); err != nil {
			return err
		}
	}
	return nil
}
