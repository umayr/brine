package host

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// errStalled is why a copy in which nothing moves ends.
var errStalled = errors.New("nothing has moved for too long")

// progress ends a context when nothing has moved for the time stall.
type progress struct {
	ctx   context.Context
	stall time.Duration
	timer *time.Timer
}

func watch(ctx context.Context, stall time.Duration) (*progress, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	p := &progress{ctx: ctx, stall: stall, timer: time.AfterFunc(stall, func() { cancel(errStalled) })}
	return p, func() {
		p.timer.Stop()
		cancel(nil)
	}
}

func (p *progress) moved() { p.timer.Reset(p.stall) }

// writer returns w as one that does not outlast the context: the other side may
// have stopped reading.
func (p *progress) writer(w io.Writer) io.Writer {
	return writerFunc(func(data []byte) (int, error) {
		data = bytes.Clone(data) // w may still have it after the context ends
		written := make(chan error, 1)
		go func() {
			_, err := w.Write(data)
			written <- err
		}()
		select {
		case err := <-written:
			if err != nil {
				return 0, err
			}
			p.moved()
			return len(data), nil
		case <-p.ctx.Done():
			return 0, context.Cause(p.ctx)
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// copyError gives a failed copy its reason.
func copyError(ctx context.Context, err error) error {
	var failure *Error
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, errStalled):
		return moveError(ReasonCopyFailed, "nothing moved for %s", moveStall)
	case ctx.Err() != nil:
		return contextError(ctx)
	}
	return moveError(ReasonCopyFailed, "%v", err)
}

func helperName(stack string) string { return orchestrator.MoveMarkName(stack) + "-helper" }

// run runs a command with one mount at /data. The caller has the lock of
// copies, so that the name is free or a leftover.
func (c *moveCall) run(ctx context.Context, command, caps []string, mount orchestrator.HelperMount, stdin io.Reader, stdout io.Writer) error {
	image, err := c.helperImage(ctx)
	if err != nil {
		return err
	}
	mount.Target = "/data"
	if stdout == nil {
		stdout = io.Discard
	}
	return c.engine.RunHelper(ctx, orchestrator.HelperSpec{Stack: c.stack, Name: helperName(c.stack), Image: image, Command: command, CapAdd: caps,
		Mounts: []orchestrator.HelperMount{mount}}, stdin, stdout)
}

// helperImage is the local image helpers run from.
func (c *moveCall) helperImage(ctx context.Context) (string, error) {
	if c.host.moveImage == nil {
		return "", &Error{Reason: ReasonUnsupported, Detail: "this host has no image to copy data with"}
	}
	image, err := c.host.moveImage(ctx)
	if err != nil {
		return "", &Error{Reason: ReasonUnsupported, Detail: detail(err.Error(), nil)}
	}
	images, ok := c.engine.(interface {
		ImageExists(context.Context, string) (bool, error)
	})
	if !ok {
		return "", &Error{Reason: ReasonInternal}
	}
	there, err := images.ImageExists(ctx, image)
	if err != nil {
		return "", planError(ctx, err, nil)
	}
	if !there {
		return "", &missingImage{image}
	}
	return image, nil
}

// missingImage is a helper image that has to be pulled first.
type missingImage struct{ name string }

func (e *missingImage) Error() string {
	return "the image " + e.name + ", which copies the data, is not on this host"
}

// readArchive reads what is mounted, gives the archive to w and returns its hash.
func (c *moveCall) readArchive(ctx context.Context, mount orchestrator.HelperMount, w io.Writer) (MoveDataEnd, error) {
	p, stop := watch(ctx, moveStall)
	defer stop()
	pr, pw := io.Pipe()
	type result struct {
		sum []byte
		err error
	}
	summed := make(chan result, 1)
	go func() {
		sum, err := archiveSum(pr)
		pr.CloseWithError(err)
		summed <- result{sum, err}
	}()
	var end MoveDataEnd
	out := p.writer(w)
	mount.ReadOnly = true
	err := c.run(p.ctx, moveReader, moveReaderCaps, mount, nil, writerFunc(func(data []byte) (int, error) {
		if _, err := out.Write(data); err != nil {
			return 0, err
		}
		end.Bytes += uint64(len(data))
		n, err := pw.Write(data)
		p.moved()
		return n, err
	}))
	pw.CloseWithError(err)
	hashed := <-summed
	if err == nil {
		err = hashed.err
	}
	if err != nil {
		return MoveDataEnd{}, copyError(ctx, err)
	}
	end.SHA256 = hashed.sum
	return end, nil
}

// openCopy opens a call for one item of the marked move.
func (h *Host) openCopy(ctx context.Context, ref MoveRef, role MoveRole) (*moveCall, int, error) {
	c, err := h.openMove(ctx, ref.Stack, false, true)
	if err != nil {
		return nil, 0, err
	}
	i, err := c.copies(ctx, ref, role)
	if err != nil {
		c.close()
		return nil, 0, err
	}
	return c, i, nil
}

func (c *moveCall) copies(ctx context.Context, ref MoveRef, role MoveRole) (int, error) {
	r := c.record
	if r == nil {
		return 0, moveError(ReasonNotFound, "the stack has no move on record here")
	}
	if err := c.owns(ref.ID); err != nil {
		return 0, err
	}
	if r.State != MoveMarked || r.Role != role {
		return 0, moveError(ReasonMoveState, "this move is %s here, as its %s", r.State, r.Role)
	}
	i := slices.IndexFunc(r.Items, func(s MoveItemState) bool { return s.Item.Kind == ref.Kind && s.Item.Name == ref.Name })
	if i < 0 {
		return 0, moveError(ReasonNotFound, "%s %s is not part of this move", ref.Kind, ref.Name)
	}
	// Someone may have pruned the mark: it holds off dill, which has no record.
	return i, c.leaveMark(ctx)
}

// source is where an item is on the old host.
func (c *moveCall) source(ctx context.Context, item MoveItem) (orchestrator.HelperMount, error) {
	if item.Kind == Folder {
		return c.folder(item.Name)
	}
	v, err := c.engine.VolumeState(ctx, item.Name)
	switch {
	case err != nil:
		return orchestrator.HelperMount{}, planError(ctx, err, nil)
	case v == nil:
		return orchestrator.HelperMount{}, moveError(ReasonCopyFailed, "volume %s is not there", item.Name)
	}
	return orchestrator.HelperMount{Volume: item.Name}, c.unused(v)
}

// unused refuses a volume that a container could be writing to.
func (c *moveCall) unused(v *orchestrator.Stored) error {
	for _, user := range v.Users {
		if user.Name != helperName(c.stack) {
			return moveError(ReasonCopyFailed, "container %s uses volume %s", user.Name, v.Name)
		}
	}
	return nil
}

// folder is a folder in BindRoot, without a link on the way to it.
func (c *moveCall) folder(rel string) (orchestrator.HelperMount, error) {
	root, err := os.OpenRoot(c.record.BindRoot)
	if err != nil {
		return orchestrator.HelperMount{}, moveError(ReasonCopyFailed, "the stack's folder cannot be read")
	}
	defer root.Close()
	if info, err := plain(root, rel); err != nil || !info.IsDir() {
		return orchestrator.HelperMount{}, moveError(ReasonCopyFailed, "%s in the stack's folder is missing or not a folder", rel)
	}
	return orchestrator.HelperMount{Folder: filepath.Join(c.record.BindRoot, filepath.FromSlash(rel))}, nil
}

// ReadMoveData writes a tar archive of one item of the old host to w. It returns
// without an error only when all of it was read and none of it changed
// meanwhile. It changes nothing.
func (h *Host) ReadMoveData(ctx context.Context, ref MoveRef, w io.Writer) (MoveDataEnd, error) {
	c, i, err := h.openCopy(ctx, ref, MoveSource)
	if err != nil {
		return MoveDataEnd{}, err
	}
	defer c.close()
	mount, err := c.source(ctx, c.record.Items[i].Item)
	if err != nil {
		return MoveDataEnd{}, err
	}
	return c.readArchive(ctx, mount, w)
}

// WriteMoveData writes the archive that r gives into a new volume or folder.
// end is called once r has ended, for what the old host said of it. An earlier
// copy of the item that was not verified is deleted first, and so is this one
// if it fails. After an error r may still be read, until it ends. The answer has
// the item as written: only [Host.VerifyMoveData] says that it is right.
func (h *Host) WriteMoveData(ctx context.Context, ref MoveRef, r io.Reader, end func() MoveDataEnd) (MoveState, error) {
	c, i, err := h.openCopy(ctx, ref, MoveTarget)
	if err != nil {
		return MoveState{}, err
	}
	defer c.close()
	item := &c.record.Items[i]
	if item.State == MoveVerified {
		return MoveState{}, moveError(ReasonMoveState, "%s %s is already copied and verified", item.Item.Kind, item.Item.Name)
	}
	// The helper of an earlier copy may still hold the volume.
	if err := c.engine.RemoveHelper(ctx, helperName(c.stack)); err != nil {
		return MoveState{}, planError(ctx, err, nil)
	}
	if err := c.discard(ctx, i); err != nil {
		return MoveState{}, err
	}
	// Written down first, so that a copy that is cut short is known as one.
	item.State, item.MoveDataEnd = MoveWriting, MoveDataEnd{}
	if err := c.save(); err != nil {
		return MoveState{}, err
	}
	got, err := c.write(ctx, i, r, end)
	if err != nil {
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), moveCleanup)
		defer cancel()
		if c.discard(undo, i) == nil {
			item.State = MoveWaiting
			_ = c.save()
		}
		return MoveState{}, copyError(ctx, err)
	}
	item.State, item.MoveDataEnd = MoveWritten, got
	return c.state(), c.save()
}

func (c *moveCall) discard(ctx context.Context, i int) error {
	if c.record.Items[i].Item.Kind == Folder {
		return c.deleteFolder(ctx, i)
	}
	return c.deleteVolume(ctx, c.record.Items[i].Item.Name)
}

// create makes the new volume or folder.
func (c *moveCall) create(ctx context.Context, i int) (orchestrator.HelperMount, error) {
	r, item := c.record, c.record.Items[i].Item
	if item.Kind == Volume {
		labels := map[string]string{orchestrator.MoveLabel: r.ID}
		if !item.External {
			maps.Copy(labels, item.Labels)
			labels["dill.managed"], labels["dill.stack"] = "true", c.stack
		}
		if err := c.engine.CreateMoveVolume(ctx, item.Name, labels); err != nil {
			return orchestrator.HelperMount{}, moveError(ReasonCopyFailed, "volume %s cannot be made: %v", item.Name, err)
		}
		v, err := c.madeHere(ctx, item.Name)
		if err != nil {
			return orchestrator.HelperMount{}, err
		}
		return orchestrator.HelperMount{Volume: item.Name}, c.unused(v)
	}
	fail := func(why string) (orchestrator.HelperMount, error) {
		return orchestrator.HelperMount{}, moveError(ReasonCopyFailed, "folder %s %s", item.Name, why)
	}
	root, err := os.OpenRoot(r.BindRoot)
	if err != nil {
		return fail("cannot be made: the stack's folder cannot be read")
	}
	defer root.Close()
	if why := occupied(root, item.Name); why != "" {
		return fail(why)
	}
	rel := r.staged(i)
	if err := root.MkdirAll(path.Dir(rel), 0o755); err != nil {
		return fail("cannot be made")
	}
	if err := root.Mkdir(rel, 0o700); err != nil {
		return fail("cannot be made")
	}
	return c.folder(rel)
}

// occupied says why a folder cannot be put at rel. A missing or empty one can be
// replaced.
func occupied(root *os.Root, rel string) string {
	info, err := plain(root, rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case err != nil || !info.IsDir():
		return "exists here and is not a plain folder"
	}
	dir, err := root.Open(rel)
	if err != nil {
		return "exists here and cannot be read"
	}
	defer dir.Close()
	if _, err := dir.Readdirnames(1); err != io.EOF {
		return "exists here and is not empty"
	}
	return ""
}

func (c *moveCall) write(ctx context.Context, i int, r io.Reader, end func() MoveDataEnd) (MoveDataEnd, error) {
	mount, err := c.create(ctx, i)
	if err != nil {
		return MoveDataEnd{}, err
	}
	p, stop := watch(ctx, moveStall)
	defer stop()
	in := &countingReader{r: r}
	ended := false
	if err := c.run(p.ctx, moveWriter, moveWriterCaps, mount, readerFunc(func(data []byte) (int, error) {
		n, err := in.Read(data)
		p.moved()
		ended = err == io.EOF
		return n, err
	}), nil); err != nil {
		return MoveDataEnd{}, err
	}
	// tar has read an archive to its end. The other host says whether that was
	// all of it.
	if !ended {
		return MoveDataEnd{}, errors.New("the archive goes on after its end")
	}
	got := end()
	if got.Bytes != uint64(in.n) || len(got.SHA256) != 32 {
		return MoveDataEnd{}, errArchiveCut
	}
	return got, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// VerifyMoveData reads an item back on the new host. It is verified if the hash
// is that of the old host; otherwise it is deleted and the error is
// [ReasonCopyDiffers]. read, if set, is told how much was read so far.
func (h *Host) VerifyMoveData(ctx context.Context, ref MoveRef, read func(uint64)) (MoveState, error) {
	c, i, err := h.openCopy(ctx, ref, MoveTarget)
	if err != nil {
		return MoveState{}, err
	}
	defer c.close()
	item := &c.record.Items[i]
	switch item.State {
	case MoveVerified:
		return c.state(), nil
	case MoveWritten:
	default:
		return MoveState{}, moveError(ReasonMoveState, "%s %s is not copied yet", item.Item.Kind, item.Item.Name)
	}
	var mount orchestrator.HelperMount
	if item.Item.Kind == Folder {
		mount, err = c.folder(c.record.staged(i))
	} else {
		var v *orchestrator.Stored
		if v, err = c.madeHere(ctx, item.Item.Name); err == nil {
			mount, err = orchestrator.HelperMount{Volume: item.Item.Name}, c.unused(v)
		}
	}
	if err != nil {
		return MoveState{}, err
	}
	var total uint64
	got, err := c.readArchive(ctx, mount, writerFunc(func(data []byte) (int, error) {
		total += uint64(len(data))
		if read != nil {
			read(total)
		}
		return len(data), nil
	}))
	if err != nil {
		return MoveState{}, err
	}
	if !bytes.Equal(got.SHA256, item.SHA256) {
		item.State, item.MoveDataEnd = MoveWriting, MoveDataEnd{}
		if err := c.save(); err != nil {
			return MoveState{}, err
		}
		if err := c.discard(ctx, i); err != nil {
			return MoveState{}, err
		}
		item.State = MoveWaiting
		if err := c.save(); err != nil {
			return MoveState{}, err
		}
		return MoveState{}, moveError(ReasonCopyDiffers, "the copy of %s %s is not what the old host sent, and was deleted", item.Item.Kind, item.Item.Name)
	}
	item.State = MoveVerified
	return c.state(), c.save()
}

// used is what the files of an item come to.
type used struct {
	bytes, files uint64
	maxID        uint32
	device       string // a device node in it
	nested       string // another file system mounted in it
}

// moveMeasure lists each file with owner, group, type, blocks, links and device.
var moveMeasure = []string{"find", "/data", "-ignore_readdir_race", "-printf", `%U %G %y %b %n %D %P\0`}

// lines gives each part of what is written to it, ended by a zero byte, to f.
type lines struct {
	rest []byte
	f    func(string) error
}

func (l *lines) Write(p []byte) (int, error) {
	l.rest = append(l.rest, p...)
	for {
		i := bytes.IndexByte(l.rest, 0)
		if i < 0 {
			if len(l.rest) > 64<<10 {
				return 0, errors.New("a file name is too long")
			}
			return len(p), nil
		}
		if err := l.f(string(l.rest[:i])); err != nil {
			return 0, err
		}
		l.rest = l.rest[i+1:]
	}
}

func numbers(texts ...string) ([]uint64, error) {
	out := make([]uint64, len(texts))
	for i, text := range texts {
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

func (c *moveCall) measure(ctx context.Context, mount orchestrator.HelperMount, so func(used)) (used, error) {
	p, stop := watch(ctx, moveStall)
	defer stop()
	var u used
	var blocks float64
	device := ""
	mount.ReadOnly = true
	parse := &lines{f: func(line string) error {
		p.moved()
		f := strings.SplitN(line, " ", 7)
		if len(f) != 7 {
			return errors.New("the list of files cannot be read")
		}
		n, err := numbers(f[0], f[1], f[3], f[4])
		if err != nil || n[3] == 0 {
			return errors.New("the list of files cannot be read")
		}
		u.maxID = max(u.maxID, uint32(n[0]), uint32(n[1]))
		if f[2] == "d" {
			n[3] = 1 // its links are the folders in it
		}
		// A file with several names is in the list as often.
		blocks += float64(n[2]) / float64(n[3])
		u.bytes = uint64(blocks * 512)
		if device == "" {
			device = f[5]
		} else {
			u.files++
		}
		if f[2] == "b" || f[2] == "c" {
			u.device = f[6]
		}
		if f[5] != device && u.nested == "" {
			u.nested = f[6]
		}
		if so != nil && u.files%10000 == 1 {
			so(u)
		}
		return nil
	}}
	if err := c.run(p.ctx, moveMeasure, moveReaderCaps, mount, nil, parse); err != nil {
		return used{}, copyError(ctx, err)
	}
	if device == "" || len(parse.rest) > 0 {
		return used{}, moveError(ReasonCopyFailed, "the list of files is not complete")
	}
	return u, nil
}
