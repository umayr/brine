package history

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/durable"
	"github.com/umayr/brine/internal/git"
)

const (
	branch = "refs/heads/main"

	// Each save adds a pack. This many are made into one.
	maxPacks = 50
)

// repository is a stack's folder while it is held.
type repository struct {
	git    *git.Runner
	folder string
	lock   *os.File
	number int
	dir    string // the repository of that number, "" when there is none yet
	name   func(by string) string
}

type commit struct {
	id      string
	changed int // files that differ from the commit before it
	Version
}

// hold locks a stack's folder, waiting for whoever has it: another call, or a Git
// that outlived the Brine that started it. With LOCK_EX it also removes what a
// crash left. A folder that is not there is fs.ErrNotExist.
func (h *History) hold(ctx context.Context, folder string, how int) (*repository, error) {
	lock, err := os.OpenFile(filepath.Join(folder, "lock"), os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	r := &repository{git: h.git, folder: folder, lock: lock, name: h.Name}
	for {
		err := unix.Flock(int(lock.Fd()), how|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			r.release()
			return nil, err
		}
		select {
		case <-ctx.Done():
			r.release()
			return nil, fmt.Errorf("the stack's history is in use: %w", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	entries, err := os.ReadDir(folder)
	for _, e := range entries {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > r.number {
			r.number, r.dir = n, filepath.Join(folder, e.Name())
		}
	}
	if err == nil && how == unix.LOCK_EX {
		err = r.removeLeftovers()
	}
	if err != nil {
		r.release()
		return nil, err
	}
	return r, nil
}

// release gives up the lock, once no Git still has it.
func (r *repository) release() { _ = r.lock.Close() }

// removeLeftovers removes an unfinished repository, those that were cleared, and
// what a Git that was stopped leaves in the current one: it is held, so nobody
// is using them.
func (r *repository) removeLeftovers() error {
	entries, err := os.ReadDir(r.folder)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == "lock" || r.dir != "" && e.Name() == filepath.Base(r.dir) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(r.folder, e.Name())); err != nil {
			return fmt.Errorf("old history could not be removed: %w", err)
		}
	}
	if r.dir == "" {
		return nil
	}
	for _, pattern := range []string{"*.lock", "refs/heads/*.lock", "fast_import_crash_*", "objects/pack/tmp_*", "objects/pack/.tmp-*", "objects/pack/*.keep"} {
		names, err := fs.Glob(os.DirFS(r.dir), pattern)
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := os.Remove(filepath.Join(r.dir, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *repository) run(ctx context.Context, dir string, in io.Reader, args ...string) ([]byte, error) {
	return r.git.Isolated(ctx, dir, r.lock, in, args...)
}

// read is run for the repository as it is, where any failure means that it is
// damaged.
func (r *repository) read(ctx context.Context, in io.Reader, args ...string) ([]byte, error) {
	out, err := r.run(ctx, r.dir, in, args...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	return out, nil
}

// create makes the next repository, with one version, and has it take over.
func (r *repository) create(ctx context.Context, v Version, files map[string]File) error {
	unfinished := filepath.Join(r.folder, "new")
	if _, err := r.run(ctx, unfinished, nil, "init", "--quiet", "--bare", "--template=", "--initial-branch=main"); err != nil {
		return err
	}
	if err := r.write(ctx, unfinished, "", v, files); err != nil {
		return err
	}
	// Git syncs what it writes later, but not what init makes.
	err := filepath.WalkDir(unfinished, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return syncDir(path)
	})
	if err != nil {
		return err
	}
	next := filepath.Join(r.folder, strconv.Itoa(r.number+1))
	if err := os.Rename(unfinished, next); err != nil {
		return err
	}
	r.number, r.dir = r.number+1, next
	// The names above it can be new too.
	history := filepath.Dir(r.folder)
	return errors.Join(syncDir(r.folder), syncDir(history), syncDir(filepath.Dir(history)))
}

// quoted is a name as fast-import reads it between quotes.
var quoted = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// maxSummaryName bounds the name in a commit's first line, in characters.
const maxSummaryName = 64

// message is a version's commit message: a line for people, an empty line, and
// the version as JSON on the last line, which is what is read. name is what to
// call whoever made it, and may be any text: it cannot leave the first line.
func message(v Version, name string) ([]byte, error) {
	data, err := json.Marshal(v) // has no line ends
	if err != nil {
		return nil, err
	}
	summary := string(v.How)
	switch v.How {
	case Browser:
		summary = "Saved in the browser"
	case API:
		summary = "Saved through the API"
	case Agent:
		summary = "An agent's draft, accepted"
	case UpdateRule:
		summary = "Changed by the update rule"
	case Restore:
		summary = "Version " + strconv.Itoa(v.From) + " restored"
	case Outside:
		summary = "Changed outside Brine"
	}
	name = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(name, ""), func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if runes := []rune(name); len(runes) > maxSummaryName {
		name = string(runes[:maxSummaryName]) + "…"
	}
	if name != "" {
		summary += " by " + name
	}
	return fmt.Appendf(nil, "%s\n\n%s\n", summary, data), nil
}

// write adds a version after parent with one Git command, which writes a pack,
// syncs it and then moves the branch. It does neither unless it has read
// everything, up to "done", and the branch is still at parent.
func (r *repository) write(ctx context.Context, dir, parent string, v Version, files map[string]File) error {
	name := v.By
	if r.name != nil && name != "" {
		name = r.name(name)
	}
	text, err := message(v, name)
	if err != nil {
		return err
	}
	var in bytes.Buffer
	data := func(content []byte) {
		fmt.Fprintf(&in, "data %d\n", len(content))
		in.Write(content)
		in.WriteByte('\n')
	}
	fmt.Fprintf(&in, "commit %s\ncommitter Brine <brine@localhost> %d +0000\n", branch, v.At.Unix())
	data(text)
	if parent != "" {
		fmt.Fprintf(&in, "from %s\ndeleteall\n", parent)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		mode := "100644"
		if files[name].Executable {
			mode = "100755"
		}
		fmt.Fprintf(&in, "M %s inline \"%s\"\n", mode, quoted.Replace(name))
		data(files[name].Content)
	}
	in.WriteString("done\n")
	if _, err := r.run(ctx, dir, &in, "fast-import", "--quiet", "--done"); err != nil {
		return err
	}
	// Git syncs its files, but not the folders their names are in.
	return errors.Join(syncDir(filepath.Join(dir, "objects/pack")), syncDir(filepath.Join(dir, "refs/heads")))
}

// repack makes one pack of many. The version is kept whether or not that works,
// and the next one tries again.
func (r *repository) repack(ctx context.Context) {
	packs, err := fs.Glob(os.DirFS(r.dir), "objects/pack/*.pack")
	if err == nil && len(packs) > maxPacks {
		_, err = r.run(ctx, r.dir, nil, "repack", "-a", "-d", "-q", "-n", "--no-write-bitmap-index")
	}
	if err != nil {
		slog.Warn("a stack's history could not be repacked", "history", filepath.Base(r.folder), "error", err)
	}
}

// log lists versions, newest first.
func (r *repository) log(ctx context.Context, skip, limit int) ([]commit, error) {
	// A NUL, which neither a message nor a listed file holds, ends the two parts
	// of each commit: its ID with its message, and the files that changed.
	out, err := r.read(ctx, nil, "log", "--raw", "--no-renames", "--format=%x00%H%n%B%x00", "--skip="+strconv.Itoa(skip), "--max-count="+strconv.Itoa(limit), branch)
	if err != nil {
		return nil, err
	}
	var commits []commit
	for parts := bytes.Split(out, []byte{0})[1:]; len(parts) > 1; parts = parts[2:] {
		id, message, _ := bytes.Cut(parts[0], []byte("\n"))
		c := commit{id: string(id)}
		// The version is the last line, which in an older message is the only one.
		message = bytes.TrimRight(message, "\n")
		message = message[bytes.LastIndexByte(message, '\n')+1:]
		if json.Unmarshal(message, &c.Version) != nil || c.Number < 1 {
			return nil, fmt.Errorf("%w: a version is not described as Brine does", ErrUnreadable)
		}
		for line := range bytes.Lines(parts[1]) {
			if line[0] == ':' {
				c.changed++
			}
		}
		commits = append(commits, c)
	}
	return commits, nil
}

func (r *repository) newest(ctx context.Context) (commit, error) {
	commits, err := r.log(ctx, 0, 1)
	if err != nil || len(commits) == 0 {
		return commit{}, cmp.Or(err, ErrUnreadable)
	}
	return commits[0], nil
}

func (r *repository) find(ctx context.Context, number int) (commit, error) {
	if r.dir == "" {
		return commit{}, ErrNoVersion
	}
	newest, err := r.newest(ctx)
	if err != nil || newest.Number == number {
		return newest, err
	}
	if number > newest.Number {
		return commit{}, ErrNoVersion
	}
	commits, err := r.log(ctx, newest.Number-number, 1)
	if err != nil || len(commits) == 0 {
		return commit{}, cmp.Or(err, ErrNoVersion)
	}
	return commits[0], nil
}

// files reads what a version holds, and checks it against what was kept.
func (r *repository) files(ctx context.Context, c commit) (map[string]File, error) {
	tree, err := r.read(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", c.id)
	if err != nil {
		return nil, err
	}
	var entries [][]string
	var ids bytes.Buffer
	for entry := range strings.SplitSeq(string(tree), "\x00") {
		// <mode> blob <id><tab><path>
		about, path, found := strings.Cut(entry, "\t")
		if e := strings.Fields(about); found && len(e) == 3 {
			entries = append(entries, []string{e[0], path})
			ids.WriteString(e[2] + "\n")
		}
	}
	// Of each file, a line with its size, its content and a line end.
	contents, err := r.read(ctx, &ids, "cat-file", "--batch=%(objectsize)")
	if err != nil {
		return nil, err
	}
	files := map[string]File{}
	for _, e := range entries {
		line, rest, _ := bytes.Cut(contents, []byte("\n"))
		size, err := strconv.Atoi(string(line))
		if err != nil || size >= len(rest) {
			return nil, fmt.Errorf("%w: the content of %q is missing", ErrUnreadable, e[1])
		}
		files[e[1]] = File{Content: rest[:size:size], Executable: e[0] == "100755"}
		contents = rest[size+1:]
	}
	if digest(c.Entrypoint, files) != c.Digest {
		return nil, fmt.Errorf("%w: version %d is not as it was kept", ErrUnreadable, c.Number)
	}
	return files, nil
}

// syncDir has the disk hold what is at path, a folder's names or a file.
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(durable.Sync(f), f.Close())
}
