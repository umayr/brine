package history

// A push is taken in two steps. Git's receive-pack takes what a client sent into
// a repository made for that request, which borrows the objects of the stack's
// and starts with its main: a client never writes to the stack's repository, and
// nothing in a pushed one is carried out. Receive does that, and Take then has
// what main became there count as a version. Between the two the caller decides
// whether it may.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

const (
	// MaxPush bounds what one push sends, also once it is unpacked from gzip.
	MaxPush = 32 << 20

	// incomingPrefix starts the folder of a push below the history's, which no
	// stack's ID does.
	incomingPrefix = ".push-"

	// maxListed bounds what Git says of the files of a push.
	maxListed = 256 << 10
	// maxSaid bounds Git's answer.
	maxSaid = 1 << 20
	// listTime bounds what Git walks of a push: a tree can hold the same folder
	// so many times over that walking it never ends, with little or nothing said.
	listTime = 5 * time.Second

	zeroID = "0000000000000000000000000000000000000000"

	mainOnly = "only main is kept here, not other branches or tags"
)

var (
	// ErrBehind means a push is not on top of the newest version.
	ErrBehind = errors.New("Brine has newer files than this push: run git pull --rebase, then push again")
	// ErrNotPush means a request is not one that a push makes.
	ErrNotPush = errors.New("not a request of a push")
	// ErrCleared means the versions were cleared under a push.
	ErrCleared = errors.New("the versions were cleared while the push was received: push again")
)

// Rejected is why Git's receive-pack did not take a push.
type Rejected struct {
	Why  string
	Said []string // what Git told the client
}

func (r *Rejected) Error() string { return r.Why }

// Command is what a push asks of one branch or tag.
type Command struct{ Old, New, Ref string }

// Request is what a push asks for, as read before its objects.
type Request struct {
	Commands []Command
	Options  []string // those of git push -o
	SideBand bool     // the client shows what it is told
}

// ReadRequest reads the start of the body of a push. A request without commands
// is one that Git sends first, to see that it may send a large one.
func ReadRequest(in io.Reader) (Request, error) {
	var out Request
	options := false
	line := func() (string, bool, error) {
		head := make([]byte, 4)
		if _, err := io.ReadFull(in, head); err != nil {
			return "", false, ErrNotPush
		}
		size, err := strconv.ParseUint(string(head), 16, 32)
		switch {
		case err != nil || size > 65520 || size > 0 && size < 4:
			return "", false, ErrNotPush
		case size == 0:
			return "", true, nil
		}
		text := make([]byte, size-4)
		if _, err := io.ReadFull(in, text); err != nil {
			return "", false, ErrNotPush
		}
		return strings.TrimSuffix(string(text), "\n"), false, nil
	}
	for {
		text, flush, err := line()
		if err != nil {
			return out, err
		}
		if flush {
			break
		}
		if strings.HasPrefix(text, "shallow ") {
			continue
		}
		text, capabilities, first := strings.Cut(text, "\x00")
		if first {
			for _, c := range strings.Fields(capabilities) {
				out.SideBand = out.SideBand || c == "side-band-64k"
				options = options || c == "push-options"
			}
		}
		words := strings.Split(text, " ")
		if len(words) != 3 || !isCommit(words[0]) || !isCommit(words[1]) || len(out.Commands) >= 100 {
			return out, ErrNotPush
		}
		out.Commands = append(out.Commands, Command{words[0], words[1], words[2]})
	}
	for options && len(out.Commands) > 0 {
		text, flush, err := line()
		if err != nil || len(out.Options) >= 100 {
			return out, ErrNotPush
		}
		if flush {
			break
		}
		out.Options = append(out.Options, text)
	}
	return out, nil
}

// Main is the one command of a push that changes main and nothing else, or why it
// is refused.
func (r Request) Main() (Command, string) {
	for _, c := range r.Commands {
		if c.Ref != branch {
			return Command{}, mainOnly
		}
	}
	if len(r.Commands) != 1 {
		return Command{}, mainOnly
	}
	switch c := r.Commands[0]; {
	case c.New == zeroID:
		return Command{}, "main cannot be deleted"
	case c.Old == zeroID:
		return Command{}, ErrBehind.Error()
	default:
		return c, ""
	}
}

// Refusal answers a push that nothing was changed by: every command is refused
// for why, and said is shown to the person.
func (r Request) Refusal(why string, said ...string) []byte {
	why = oneLine(why, 200)
	var report bytes.Buffer
	report.WriteString(pktLine("unpack ok\n"))
	for _, c := range r.Commands {
		report.WriteString(pktLine("ng " + oneLine(c.Ref, 200) + " " + why + "\n"))
	}
	report.WriteString("0000")
	if !r.SideBand {
		return report.Bytes()
	}
	out := r.Said(said...)
	for data := report.Bytes(); len(data) > 0; {
		n := min(len(data), 65515)
		out = append(out, pktLine("\x01"+string(data[:n]))...)
		data = data[n:]
	}
	return append(out, "0000"...)
}

// Said is lines for the person who pushes, which Git prints after "remote:", to
// put before the end of an answer. A client without a side band shows none.
func (r Request) Said(lines ...string) (out []byte) {
	if !r.SideBand {
		return nil
	}
	for _, line := range lines {
		out = append(out, pktLine("\x02"+oneLine(line, 1000)+"\n")...)
	}
	return out
}

// SplitAnswer parts Git's answer from the flush that ends it, so that lines can
// be said between the two.
func SplitAnswer(answer []byte) (body, end []byte) {
	if rest, ok := bytes.CutSuffix(answer, []byte("0000")); ok {
		return rest, []byte("0000")
	}
	return answer, nil
}

func pktLine(text string) string { return fmt.Sprintf("%04x%s", len(text)+4, text) }

// AdvertiseReceive is what a client that pushes is told first. It holds the
// history alone, so that main is where the versions say.
func (h *History) AdvertiseReceive(ctx context.Context, stack *store.Stack, protocol string) ([]byte, error) {
	var out bytes.Buffer
	err := h.locked(ctx, stack, unix.LOCK_EX, func(ctx context.Context, r *repository) error {
		if r.dir == "" {
			return ErrNoHistory
		}
		if _, err := r.newest(ctx); err != nil {
			return err
		}
		return h.git.ReceivePack(ctx, r.dir, r.lock, protocol, true, MaxPush, nil, &out)
	})
	return out.Bytes(), err
}

// Item is one thing in the tree of a push.
type Item struct {
	Name string
	Mode string // as Git writes it, such as "100644"
	Size int64  // 0 of what is no file
}

// Incoming is a push that Git has taken into a repository of its own. Nothing of
// the stack's is changed yet.
type Incoming struct {
	// Items are what the newest commit of the push holds, and Files their content,
	// unless there are more than a stack may have: then both may be short.
	Items []Item
	Files map[string]File
	// Between are the names of the files that any of the pushed commits adds or
	// changes, also those that a later one takes away again.
	Between []string
	Answer  []byte // Git's answer to the client, for once the push is taken

	command      Command
	repository   string // the stack's, as it was
	folder       string // of this push
	subject      string
	latestDigest string
}

// Close removes what the push brought.
func (in *Incoming) Close() { _ = os.RemoveAll(in.folder) }

// Changes is whether the files or the entrypoint differ from the newest version.
func (in *Incoming) Changes(entrypoint string) bool {
	return digest(entrypoint, in.Files) != in.latestDigest
}

// Receive has Git take a push of command, whose body is request, into a new
// repository. It gives ErrBehind, ErrCleared or a *Rejected, where nothing was
// taken. The caller closes what it returns.
//
// The history is held only to read where it is, so that a save does not wait
// for a slow push. A new version or a clearing meanwhile can break what Git
// does with the objects it borrows: that ends as one of these errors, and Take
// looks again under the lock.
func (h *History) Receive(ctx context.Context, stack *store.Stack, protocol string, command Command, request io.Reader) (*Incoming, error) {
	dir, newest, err := h.current(ctx, stack)
	if err != nil {
		return nil, err
	}
	if newest.id != command.Old {
		return nil, ErrBehind
	}
	folder, err := os.MkdirTemp(h.dir, incomingPrefix+"*")
	if err != nil {
		return nil, err
	}
	in := &Incoming{command: command, repository: dir, folder: folder, latestDigest: newest.Digest}
	if err = in.receive(ctx, &repository{git: h.git, dir: dir}, protocol, request); err == nil {
		return in, nil
	}
	in.Close()
	switch now, latest, again := h.current(context.WithoutCancel(ctx), stack); {
	case again != nil:
	case now != dir:
		return nil, ErrCleared
	case latest.id != command.Old:
		return nil, ErrBehind
	}
	return nil, err
}

// current is the repository of a stack's history and its newest version.
func (h *History) current(ctx context.Context, stack *store.Stack) (dir string, newest commit, err error) {
	err = h.served(ctx, stack, func(ctx context.Context, r *repository) error {
		dir = r.dir
		newest, err = r.newest(ctx)
		return err
	})
	return dir, newest, err
}

func (in *Incoming) receive(ctx context.Context, r *repository, protocol string, request io.Reader) error {
	dir := filepath.Join(in.folder, "git")
	if _, err := r.run(ctx, dir, nil, "init", "--quiet", "--bare", "--template=", "--initial-branch=main"); err != nil {
		return err
	}
	objects, err := filepath.Abs(filepath.Join(r.dir, "objects"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "objects/info/alternates"), []byte(objects+"\n"), 0o600); err != nil {
		return err
	}
	if _, err := r.run(ctx, dir, nil, "update-ref", branch, in.command.Old); err != nil {
		return err
	}
	answer := &limitedBuffer{left: maxSaid}
	err = r.git.ReceivePack(ctx, dir, r.lock, protocol, false, MaxPush, request, answer)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	in.Answer = answer.Bytes()
	copied := &repository{git: r.git, dir: dir}
	if main := copied.main(); main != in.command.New {
		// Git was not given the memory for an object that no stack can keep.
		if git.OverMemory(in.Answer, err) {
			return tooMuch()
		}
		return rejected(in.Answer, err)
	}
	if err != nil {
		return err
	}

	listing, done := context.WithTimeout(ctx, listTime)
	defer done()
	err = in.read(listing, copied)
	if listing.Err() != nil && ctx.Err() == nil {
		return &Rejected{Why: "the push holds too many folders to read"}
	}
	return err
}

// tooMuch refuses a push whose commits bring more than a stack's files may be.
func tooMuch() error {
	return &Rejected{Why: store.ErrSourceLimit.Error(), Said: []string{"All commits of a push count together: push fewer at once, or squash them."}}
}

// bounded refuses a push whose new objects are larger than a stack's files may
// be: all file contents together, and all trees and commits together. So no one
// object is larger either. It asks only for sizes.
func (in *Incoming) bounded(ctx context.Context, copied *repository) error {
	listed, over, err := copied.list(ctx, "rev-list", "--objects", "--no-object-names", in.command.New, "^"+in.command.Old)
	if err != nil {
		return err
	}
	if over {
		return tooMuch()
	}
	sizes, err := copied.read(ctx, bytes.NewReader(listed), "cat-file", "--batch-check=%(objecttype) %(objectsize)")
	if err != nil {
		return err
	}
	var content, rest int64
	for line := range strings.Lines(string(sizes)) {
		kind, text, _ := strings.Cut(strings.TrimSpace(line), " ")
		size, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return fmt.Errorf("the size of an object of the push cannot be told: %q", line)
		}
		total := &rest
		if kind == "blob" {
			total = &content
		}
		if *total += size; *total > store.MaxFileBytes {
			return tooMuch()
		}
	}
	return nil
}

// read is what the newest commit of a push holds, and what the ones between do.
func (in *Incoming) read(ctx context.Context, copied *repository) error {
	// Before anything reads an object, or copies one.
	if err := in.bounded(ctx, copied); err != nil {
		return err
	}
	// A tree can hold the same folder many times over, so what is listed of it is
	// bounded. Folders are listed too: empty ones would be walked without a word.
	listed, over, err := copied.list(ctx, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", in.command.New)
	if err != nil {
		return err
	}
	if over {
		return &Rejected{Why: fmt.Sprintf("a stack has at most %d files", maxFiles)}
	}
	var ids bytes.Buffer
	size, folders := int64(0), 0
	for entry := range strings.SplitSeq(string(listed), "\x00") {
		// <mode> <type> <id> <size or -><tab><path>
		about, path, found := strings.Cut(entry, "\t")
		e := strings.Fields(about)
		if !found || len(e) != 4 {
			continue
		}
		if e[1] == "tree" {
			if folders++; folders > maxFiles {
				return &Rejected{Why: fmt.Sprintf("a stack has at most %d folders", maxFiles)}
			}
			continue
		}
		item := Item{Name: path, Mode: e[0]}
		if e[1] == "blob" {
			if item.Size, err = strconv.ParseInt(e[3], 10, 64); err != nil {
				return err
			}
			ids.WriteString(e[2] + "\n")
		}
		size += item.Size
		in.Items = append(in.Items, item)
	}
	if len(in.Items) <= maxFiles && size <= store.MaxFileBytes {
		if in.Files, err = copied.contents(ctx, in.Items, &ids); err != nil {
			return err
		}
	}
	names, over, err := copied.list(ctx, "log", "-z", "--format=", "--name-only", "--no-renames", "--diff-merges=separate", "--diff-filter=d", in.command.Old+".."+in.command.New)
	if err != nil {
		return err
	}
	if over {
		return &Rejected{Why: "the commits of this push change too many files"}
	}
	for name := range strings.SplitSeq(string(names), "\x00") {
		if name = strings.TrimLeft(name, "\n"); name != "" {
			in.Between = append(in.Between, name)
		}
	}
	subject, _, err := copied.list(ctx, "log", "-1", "--format=%s", in.command.New)
	if err != nil {
		return err
	}
	in.subject = oneLine(string(subject), maxSummaryName)
	return nil
}

// list is what Git prints, or that it is more than maxListed.
func (r *repository) list(ctx context.Context, args ...string) (out []byte, over bool, err error) {
	// Cancelled once it has said too much, so that it is stopped.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	said := &limitedBuffer{left: maxListed, full: cancel}
	err = r.git.IsolatedTo(ctx, r.dir, r.lock, said, args...)
	if said.over {
		return nil, true, nil
	}
	return said.Bytes(), false, err
}

// contents reads the files among items, of which ids are those of the blobs, in
// their order.
func (r *repository) contents(ctx context.Context, items []Item, ids io.Reader) (map[string]File, error) {
	out, err := r.read(ctx, ids, "cat-file", "--batch=%(objectsize)")
	if err != nil {
		return nil, err
	}
	files := map[string]File{}
	for _, item := range items {
		if !strings.HasPrefix(item.Mode, "100") && item.Mode != "120000" {
			continue // a submodule has no content here
		}
		line, rest, _ := bytes.Cut(out, []byte("\n"))
		size, err := strconv.Atoi(string(line))
		if err != nil || size >= len(rest) {
			return nil, fmt.Errorf("the content of %q is missing", item.Name)
		}
		files[item.Name] = File{Content: rest[:size:size], Executable: item.Mode == "100755"}
		out = rest[size+1:]
	}
	return files, nil
}

// rejected is why receive-pack did not move main, from its answer.
func rejected(answer []byte, err error) error {
	out := &Rejected{}
	var report []byte
	for len(answer) >= 4 {
		size, bad := strconv.ParseUint(string(answer[:4]), 16, 32)
		if bad != nil || size > uint64(len(answer)) {
			break
		}
		if size <= 4 {
			answer = answer[4:]
			continue
		}
		switch data := answer[4:size]; data[0] {
		case 1:
			report = append(report, data[1:]...)
		case 2, 3:
			for line := range strings.Lines(string(data[1:])) {
				if line = oneLine(line, 500); line != "" && len(out.Said) < 20 {
					out.Said = append(out.Said, line)
				}
			}
		}
		answer = answer[size:]
	}
	why := ""
	for _, line := range strings.Split(string(report), "\n") {
		// Each line has the length of its pkt-line before it.
		if len(line) < 4 {
			continue
		}
		line = line[4:]
		if status, ok := strings.CutPrefix(line, "unpack "); ok && status != "ok" {
			why = "Git could not read what was pushed: " + status
		} else if refused, ok := strings.CutPrefix(line, "ng "+branch+" "); ok && why == "" {
			why = refused
		}
	}
	switch why {
	case "":
		if err == nil {
			err = errors.New("Git did not take the push")
		}
		return err
	case "non-fast-forward":
		why = "a forced push is not taken, only one on top of what Brine has"
	}
	out.Why = why
	return out
}

// limitedBuffer keeps at most left bytes.
type limitedBuffer struct {
	bytes.Buffer
	left int
	over bool
	full func()
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.left {
		b.over = true
		if b.full != nil {
			b.full()
		}
		return 0, errors.New("too much output")
	}
	b.left -= len(p)
	return b.Buffer.Write(p)
}

// Take has a push that was received count as the stack's newest version, made by
// by, and returns it. Under the stack's lock, which the caller holds and which
// keeps others from changing the files, it takes the objects over, has save make
// the stack's files those of the push, and records the version. Where the files
// are the same ones, save is given nil, only to say whether the push may still
// be taken, and no version is made: the newest one is at the pushed commit from
// then on. ErrBehind means the newest version is no
// longer what was pushed on. After any error the files are as they were: save
// returns undo, which puts them back, and where that fails its error is among
// those returned.
func (h *History) Take(ctx context.Context, stack *store.Stack, in *Incoming, by string, save func(files map[string]File) (undo func() error, err error)) (v Version, err error) {
	err = h.locked(ctx, stack, unix.LOCK_EX, func(ctx context.Context, r *repository) error {
		if r.dir != in.repository {
			return ErrCleared
		}
		newest, err := r.newest(ctx)
		if err != nil {
			return err
		}
		if newest.id != in.command.Old {
			return ErrBehind
		}
		entrypoint := stack.EffectiveEntrypoint()
		if err := check(entrypoint, in.Files); err != nil {
			return err
		}
		if err := r.takeObjects(ctx, filepath.Join(in.folder, "git"), in.command); err != nil {
			return err
		}
		v = newest.Version
		var changed map[string]File
		if in.Changes(entrypoint) {
			changed = in.Files
			v = Version{Number: newest.Number + 1, Digest: digest(entrypoint, in.Files), Entrypoint: entrypoint,
				By: by, How: Pushed, Subject: in.subject}
		}
		undo, err := save(changed)
		if err != nil {
			return err
		}
		if changed != nil {
			v.At = time.Now().UTC()
		}
		if _, err = r.run(ctx, r.dir, nil, "update-ref", branch, in.command.New, in.command.Old); err == nil {
			err = r.record(ctx, r.dir, in.command.Old, record{in.command.New, v})
		}
		if err != nil {
			return errors.Join(undo(), err)
		}
		r.repack(ctx)
		return nil
	})
	return v, err
}

// takeObjects copies into the repository what the pushed commit has and the one
// before it has not, as one pack, which Git syncs.
func (r *repository) takeObjects(ctx context.Context, from string, command Command) error {
	pack, err := filepath.Abs(filepath.Join(r.dir, "objects/pack/pack"))
	if err != nil {
		return err
	}
	if _, err := r.run(ctx, from, strings.NewReader(command.New+"\n^"+command.Old+"\n"), "pack-objects", "--revs", "--quiet", pack); err != nil {
		return err
	}
	return syncDir(filepath.Dir(pack))
}
