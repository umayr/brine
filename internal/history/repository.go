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
	changed int // files that differ from the version before it
	Version
}

// record is a line of the file "versions".
type record struct {
	Commit string `json:"commit"`
	Version
}

const recordsFile = "versions"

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
		if err = r.removeLeftovers(); err == nil {
			err = r.settle(ctx)
		}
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

// oneLine is text that may be anything, as one line of at most max characters
// that a terminal only prints.
func oneLine(text string, max int) string {
	text = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(text, ""), func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if runes := []rune(text); len(runes) > max {
		text = string(runes[:max]) + "…"
	}
	return text
}

// message is the commit message of a version that Brine makes: a line for
// people, which nothing reads. name is what to call whoever made it, and may be
// any text: it cannot leave the line.
func message(v Version, name string) []byte {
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
	case Proposed: // name is the author's
		summary = "Accepted a proposal"
	case Pushed: // only when the history is cleared
		summary = "Pushed"
	}
	if name = oneLine(name, maxSummaryName); name != "" {
		summary += " by " + name
	}
	return []byte(summary + "\n")
}

// write adds a version after parent with one Git command, which writes a pack,
// syncs it and then moves the branch. It does neither unless it has read
// everything, up to "done", and the branch is still at parent. The version
// counts once its line is in "versions".
func (r *repository) write(ctx context.Context, dir, parent string, v Version, files map[string]File) error {
	name := v.By
	if r.name != nil && name != "" {
		name = r.name(name)
	}
	var in bytes.Buffer
	data := func(content []byte) {
		fmt.Fprintf(&in, "data %d\n", len(content))
		in.Write(content)
		in.WriteByte('\n')
	}
	fmt.Fprintf(&in, "commit %s\nmark :1\ncommitter Brine <brine@localhost> %d +0000\n", branch, v.At.Unix())
	data(message(v, name))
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
	in.WriteString("get-mark :1\ndone\n")
	out, err := r.run(ctx, dir, &in, "fast-import", "--quiet", "--done")
	if err != nil {
		return err
	}
	return r.record(ctx, dir, parent, record{strings.TrimSpace(string(out)), v})
}

// record has a commit that main was just moved to count as a version. Where that
// fails, main goes back to parent, as far as it can; "" is a repository that is
// thrown away then.
func (r *repository) record(ctx context.Context, dir, parent string, line record) error {
	// Git syncs its files, but not the folders their names are in.
	err := errors.Join(syncDir(filepath.Join(dir, "objects/pack")), syncDir(filepath.Join(dir, "refs/heads")))
	if err == nil {
		err = appendRecord(filepath.Join(dir, recordsFile), line)
	}
	if err != nil && parent != "" {
		// Where this fails too, the next to hold the history alone does it.
		_, _ = r.run(context.WithoutCancel(ctx), dir, nil, "update-ref", branch, parent)
	}
	return err
}

// appendRecord adds a line to the file of versions and syncs it. A line that
// cannot be written whole and synced is taken out again.
func appendRecord(path string, line record) error {
	data, err := json.Marshal(line) // has no line ends
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil {
		_, err = f.Write(append(data, '\n'))
		if err == nil {
			err = durable.Sync(f)
		}
		if err != nil {
			_ = f.Truncate(info.Size())
		}
	}
	return errors.Join(err, f.Close())
}

// settle puts main back at the last recorded commit, and drops half a line: a
// crash leaves them so. It changes nothing else, and nothing of a history that is
// damaged. The caller holds the history alone.
func (r *repository) settle(ctx context.Context) error {
	if r.dir == "" {
		return nil
	}
	path := filepath.Join(r.dir, recordsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if whole := bytes.LastIndexByte(data, '\n') + 1; whole > 0 && whole < len(data) {
		if err := os.Truncate(path, int64(whole)); err != nil {
			return err
		}
		if err := syncDir(path); err != nil {
			return err
		}
		data = data[:whole]
	}
	records, err := parseRecords(data)
	if err != nil {
		return nil
	}
	last := records[len(records)-1].Commit
	if main := r.main(); main == last || !r.furtherOn(ctx, last, main) {
		return nil
	}
	if _, err := r.run(ctx, r.dir, nil, "update-ref", branch, last); err != nil {
		return err
	}
	return syncDir(filepath.Join(r.dir, "refs/heads"))
}

// main is the commit the branch is at, "" when that cannot be told.
func (r *repository) main() string {
	data, err := os.ReadFile(filepath.Join(r.dir, branch))
	if err != nil || !isCommit(strings.TrimSpace(string(data))) {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// furtherOn is whether the commit main comes after last.
func (r *repository) furtherOn(ctx context.Context, last, main string) bool {
	if main == "" {
		return false
	}
	_, err := r.run(ctx, r.dir, nil, "merge-base", "--is-ancestor", last, main)
	return err == nil
}

func isCommit(id string) bool {
	return len(id) == 40 && strings.Trim(id, "0123456789abcdef") == ""
}

// parseRecords reads the whole lines of the file of versions, oldest first. A
// version has one line, or more where commits that changed nothing were pushed:
// the last says which commit it is.
func parseRecords(data []byte) (records []record, err error) {
	damaged := fmt.Errorf("%w: a version is not recorded as Brine does", ErrUnreadable)
	for line := range bytes.Lines(data) {
		if line[len(line)-1] != '\n' {
			break
		}
		var next record
		if json.Unmarshal(line, &next) != nil || next.Number < 1 || !isCommit(next.Commit) {
			return nil, damaged
		}
		if n := len(records); n > 0 {
			switch last := records[n-1]; {
			case next.Number == last.Number && next.Digest == last.Digest:
				records[n-1] = next
				continue
			case next.Number != last.Number+1:
				return nil, damaged
			}
		}
		records = append(records, next)
	}
	if len(records) == 0 {
		return nil, damaged
	}
	return records, nil
}

// records are the versions of the repository, oldest first.
func (r *repository) records(ctx context.Context) ([]record, error) {
	data, err := os.ReadFile(filepath.Join(r.dir, recordsFile))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	records, err := parseRecords(data)
	if err != nil {
		return nil, err
	}
	last := records[len(records)-1].Commit
	if main := r.main(); main != last && !r.furtherOn(ctx, last, main) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: its branch is not at the newest version", ErrUnreadable)
	}
	return records, nil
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
	records, err := r.records(ctx)
	if err != nil {
		return nil, err
	}
	var commits []commit
	var asked bytes.Buffer
	for i := len(records) - 1 - skip; i >= 0 && len(commits) != limit; i-- {
		commits = append(commits, commit{id: records[i].Commit, Version: records[i].Version})
		asked.WriteString(records[i].Commit)
		if i > 0 {
			asked.WriteString(" " + records[i-1].Commit)
		}
		asked.WriteByte('\n')
	}
	if len(commits) == 0 {
		return nil, nil
	}
	// A line with the commit, then one for each file that differs from the other.
	// A commit that is not there has none of either.
	out, err := r.read(ctx, &asked, "diff-tree", "--stdin", "--always", "--root", "-r", "--no-renames")
	if err != nil {
		return nil, err
	}
	at := -1
	for line := range bytes.Lines(out) {
		switch {
		case line[0] != ':':
			at++
		case at >= 0 && at < len(commits):
			commits[at].changed++
		}
	}
	if at != len(commits)-1 {
		return nil, fmt.Errorf("%w: the commit of a version is missing", ErrUnreadable)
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
