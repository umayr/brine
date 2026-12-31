package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/stacklock"
	"github.com/umayr/brine/dill/internal/takeover"
)

// A move takes a stack and its data to another host. The caller has both hosts
// and passes the bytes; each host keeps a record in its state folder and a mark
// on its engine, and starts nothing of the stack while it has either. The new
// host's go when the move finishes; the old host's stay. Nothing here deletes a
// volume or folder that the move itself did not make.

// MoveRole is what a host is to a move.
type MoveRole string

const (
	MoveSource MoveRole = orchestrator.MoveSource // the old host
	MoveTarget MoveRole = orchestrator.MoveTarget // the new host
)

// The states of a [MoveState]. The stack can start only in the last two.
const (
	MoveMarked     = "marked"
	MoveFinishing  = "finishing"  // a FinishMove was cut short: repeat it
	MoveCancelling = "cancelling" // a CancelMove was cut short: repeat it
	MoveFinished   = "finished"
	MoveCancelled  = "cancelled"
)

// The states of a [MoveItemState] on the new host.
const (
	MoveWaiting  = "waiting"
	MoveWriting  = "writing" // being written, or cut short
	MoveWritten  = "written" // whole, but nothing has compared it
	MoveVerified = "verified"
)

// MoveItem is one volume or folder to copy.
type MoveItem struct {
	Kind ResourceKind `json:"kind"` // Volume or Folder
	// Name is the engine's of a volume, and a path in BindRoot of a folder.
	Name string `json:"name"`
	// SizeBytes is the disk space it takes, Files how many it has and MaxID
	// their highest owner or group. All are nil when unknown.
	SizeBytes *uint64 `json:"sizeBytes,omitempty"`
	Files     *uint64 `json:"files,omitempty"`
	MaxID     *uint32 `json:"maxID,omitempty"`
	// External is a volume the recipe declares as external: the new one gets no
	// label of the stack.
	External bool              `json:"external,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	Services []string          `json:"services,omitempty"`
	// Delivered are the files of a folder that Dill shipped and that are as it
	// wrote them. The new host records them as its own.
	Delivered []string `json:"delivered,omitempty"`
}

// MoveItemState is an item with how far its copy is. State is empty on the old
// host.
type MoveItemState struct {
	Item  MoveItem `json:"item"`
	State string   `json:"state,omitempty"`
	MoveDataEnd
}

// MoveDataEnd says that all of an item was read. SHA256 is of what the archive
// holds and does not depend on how it stores it.
type MoveDataEnd struct {
	SHA256 []byte `json:"sha256,omitempty"`
	Bytes  uint64 `json:"bytes,omitempty"`
}

// MoveState is a host's record of a stack's last move.
type MoveState struct {
	ID        string          `json:"id"`
	Role      MoveRole        `json:"role"`
	State     string          `json:"state"`
	OtherHost string          `json:"otherHost,omitempty"`
	Items     []MoveItemState `json:"items,omitempty"`
}

// MoveMark is what [Host.MarkMove] takes.
type MoveMark struct {
	Stack, ID string
	Role      MoveRole
	OtherHost string // what people call the other host
	Items     []MoveItem
	// BindRoot is the stack's folder on this host. Folders need it.
	BindRoot string
}

// MoveRef names an item of a move that this host is marked for.
type MoveRef struct {
	Stack, ID string
	Kind      ResourceKind
	Name      string
}

// MoveStall is how long nothing may move in a copy, whichever side is slow.
const MoveStall = 10 * time.Minute

// moveStall is shorter in tests.
var moveStall = MoveStall

const (
	maxMoveItems = 1000
	// moveLockWait is how long a call waits for the stack's lock.
	moveLockWait = 5 * time.Second
	// moveCleanup bounds undoing a copy that failed, after its call has ended.
	moveCleanup = 2 * time.Minute
)

var (
	moveIDForm     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	volumeNameForm = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)

// moveRecord is the file in the state folder.
type moveRecord struct {
	Version  int    `json:"version"`
	Stack    string `json:"stack"`
	BindRoot string `json:"bindRoot,omitempty"`
	MoveState
}

func (r *moveRecord) blocks() bool {
	return r != nil && r.State != MoveFinished && r.State != MoveCancelled
}

func (r *moveRecord) mark() orchestrator.MoveMark {
	return orchestrator.MoveMark{Stack: r.Stack, ID: r.ID, Role: string(r.Role), OtherHost: r.OtherHost}
}

func moveError(reason Reason, format string, args ...any) error {
	return &Error{Reason: reason, Detail: detail(fmt.Sprintf(format, args...), nil)}
}

func movingError(mark orchestrator.MoveMark) error {
	return &Error{Reason: ReasonStackMoving, Detail: detail((&orchestrator.MovingError{MoveMark: mark}).Error(), nil), MoveID: mark.ID}
}

func (h *Host) readMove(engineID, stack string) (*moveRecord, error) {
	data, err := h.state.ReadMove(engineID, stack)
	if err != nil {
		return nil, journalError(err)
	}
	if data == nil {
		return nil, nil
	}
	var r moveRecord
	if json.Unmarshal(data, &r) != nil || r.Version != 1 || r.Stack != stack || r.ID == "" {
		return nil, &Error{Reason: ReasonStateUnavailable, Detail: "the record of the stack's move cannot be read"}
	}
	return &r, nil
}

func (h *Host) writeMove(engineID string, r *moveRecord) error {
	data := marshal(r)
	if data == nil {
		return &Error{Reason: ReasonInternal}
	}
	if err := h.state.WriteMove(engineID, r.Stack, data); err != nil {
		return journalError(err)
	}
	return nil
}

// notMoving is asked before anything of a stack is started or its data deleted.
// The record blocks even when someone removed the mark, and the mark even when
// the state folder is new.
func (h *Host) notMoving(ctx context.Context, engine orchestrator.Engine, engineID, stack string) error {
	record, err := h.readMove(engineID, stack)
	if err != nil {
		return err
	}
	if record.blocks() {
		return movingError(record.mark())
	}
	return orchestrator.CheckNotMoving(ctx, engine, stack)
}

// moveCall is one call of a move with what it holds.
type moveCall struct {
	host     *Host
	engine   orchestrator.Engine
	engineID string
	stack    string
	record   *moveRecord
	locks    []*stacklock.Lock
}

func (c *moveCall) close() {
	for _, l := range slices.Backward(c.locks) {
		_ = l.Release()
	}
	c.engine.Close()
}

func (c *moveCall) save() error { return c.host.writeMove(c.engineID, c.record) }

// state is the answer of a call.
func (c *moveCall) state() MoveState { return c.record.MoveState }

// openMove connects and reads the record. exclusive takes the stack's lock, as
// an Apply does, and copying the lock of whoever touches its data.
func (h *Host) openMove(ctx context.Context, stack string, exclusive, copying bool) (_ *moveCall, err error) {
	if stack == "" {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "Stack is required"}
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	c := &moveCall{host: h, engine: engine, stack: stack}
	defer func() {
		if err != nil {
			c.close()
		}
	}()
	if c.engineID, err = h.identify(ctx, engine); err != nil {
		return nil, err
	}
	hold := func(l *stacklock.Lock, err error) error {
		if err == nil {
			c.locks = append(c.locks, l)
			return nil
		}
		if ctx.Err() != nil {
			return contextError(ctx)
		}
		return journalError(err)
	}
	if exclusive {
		wait, cancel := context.WithTimeout(ctx, moveLockWait)
		defer cancel()
		l, err := h.state.WaitStack(wait, c.engineID, stack, nil)
		if err != nil && wait.Err() != nil {
			err = coordination.ErrStackBusy
		}
		if err := hold(l, err); err != nil {
			return nil, err
		}
	}
	if copying {
		if err := hold(h.state.LockMove(c.engineID, stack)); err != nil {
			return nil, err
		}
	}
	c.record, err = h.readMove(c.engineID, stack)
	return c, err
}

// checkMark validates what a mark is given.
func checkMark(m MoveMark) error {
	refuse := func(format string, args ...any) error {
		return moveError(ReasonInvalidRequest, format, args...)
	}
	switch {
	case !moveIDForm.MatchString(m.ID):
		return refuse("the ID of a move is 32 hexadecimal characters")
	case m.Role != MoveSource && m.Role != MoveTarget:
		return refuse("the role of a move is unknown")
	case len(m.OtherHost) > 100 || strings.ContainsFunc(m.OtherHost, func(r rune) bool { return r < ' ' }):
		return refuse("the name of the other host is too long or not plain text")
	case len(m.Items) > maxMoveItems:
		return refuse("a move copies at most %d volumes and folders", maxMoveItems)
	case m.BindRoot != "" && (!filepath.IsAbs(m.BindRoot) || filepath.Clean(m.BindRoot) != m.BindRoot):
		return refuse("BindRoot is not an absolute path")
	}
	for i, item := range m.Items {
		switch {
		case item.Kind == Volume && !volumeNameForm.MatchString(item.Name),
			item.Kind == Folder && (!folderName(item.Name) || m.BindRoot == ""),
			item.Kind != Volume && item.Kind != Folder:
			return refuse("%s %q cannot be moved", item.Kind, item.Name)
		}
		for label := range item.Labels {
			if strings.HasPrefix(label, "dill.") {
				return refuse("volume %s has the reserved label %s", item.Name, label)
			}
		}
		if slices.ContainsFunc(item.Delivered, func(rel string) bool { return !folderName(rel) || !covers(item.Name, path.Join(item.Name, rel)) }) {
			return refuse("folder %s has a delivered file that is not in it", item.Name)
		}
		for _, other := range m.Items[:i] {
			if other.Kind == item.Kind && (other.Name == item.Name || item.Kind == Folder && (covers(other.Name, item.Name) || covers(item.Name, other.Name))) {
				return refuse("%s and %s overlap", other.Name, item.Name)
			}
		}
	}
	return nil
}

// folderName reports a plain path inside a folder, other than itself.
func folderName(rel string) bool {
	return rel != "." && path.Clean(rel) == rel && filepath.IsLocal(rel)
}

// MarkMove marks the stack as moving. From then on nothing starts it here until
// this move is finished on the new host, or cancelled. It is refused while the
// stack has containers. Repeating it with the same items is safe.
func (h *Host) MarkMove(ctx context.Context, m MoveMark) (MoveState, error) {
	if err := checkMark(m); err != nil {
		return MoveState{}, err
	}
	c, err := h.openMove(ctx, m.Stack, true, false)
	if err != nil {
		return MoveState{}, err
	}
	defer c.close()
	if r := c.record; r != nil && r.ID == m.ID {
		items := make([]MoveItem, len(r.Items))
		for i := range r.Items {
			items[i] = r.Items[i].Item
		}
		switch {
		case r.State != MoveMarked:
			return MoveState{}, moveError(ReasonMoveState, "this move is %s here", r.State)
		case r.Role != m.Role || r.BindRoot != m.BindRoot || string(marshal(items)) != string(marshal(append([]MoveItem{}, m.Items...))):
			return MoveState{}, moveError(ReasonMoveState, "this move is marked here with other volumes and folders, or for the other side")
		}
		return c.state(), c.leaveMark(ctx)
	}
	if c.record.blocks() {
		return MoveState{}, movingError(c.record.mark())
	}
	if err := c.idle(ctx, m); err != nil {
		return MoveState{}, planError(ctx, err, nil)
	}
	record := &moveRecord{Version: 1, Stack: m.Stack, BindRoot: m.BindRoot, MoveState: MoveState{ID: m.ID, Role: m.Role, State: MoveMarked, OtherHost: m.OtherHost}}
	for _, item := range m.Items {
		state := MoveItemState{Item: item}
		if m.Role == MoveTarget {
			state.State = MoveWaiting
		}
		record.Items = append(record.Items, state)
	}
	c.record = record
	if err := c.save(); err != nil {
		return MoveState{}, err
	}
	return c.state(), c.leaveMark(ctx)
}

func (c *moveCall) leaveMark(ctx context.Context) error {
	if err := orchestrator.LeaveMoveMark(ctx, c.engine, c.record.mark()); err != nil {
		return planError(ctx, err, nil)
	}
	return nil
}

// idle refuses to mark a stack that is not down, or whose data is not settled.
func (c *moveCall) idle(ctx context.Context, m MoveMark) error {
	h := c.host
	if mark, err := orchestrator.ReadMoveMark(ctx, c.engine, m.Stack); err != nil {
		return err
	} else if mark != nil && (mark.ID != m.ID || mark.Role != string(m.Role)) {
		return &orchestrator.MovingError{MoveMark: *mark}
	}
	if blocking, err := h.state.Unresolved(ctx, c.engineID, m.Stack); err != nil {
		return journalError(err)
	} else if blocking != "" {
		return &Error{Reason: ReasonStackBlocked, BlockingRequestID: blocking}
	}
	if err := h.checkKept(m.Stack); err != nil {
		return err
	}
	own, err := c.containers(ctx)
	if err != nil {
		return err
	}
	if len(own) > 0 {
		return moveError(ReasonMoveState, "the stack still has containers here: %s", strings.Join(own, ", "))
	}
	left, err := c.engine.ListSnapshotMarkers(ctx, m.Stack)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return &Error{Reason: ReasonDataUnknown, Detail: "a restore left the data of the stack unknown"}
	}
	if m.Role == MoveTarget {
		// Made by a move that ended here, they are the stack's data by now. With
		// this ID on record again, a cancel would delete them.
		made, err := c.engine.ListMoveVolumes(ctx, m.ID)
		if err != nil {
			return err
		}
		if len(made) > 0 {
			return moveError(ReasonMoveState, "volume %s was made by this move before: start a new move", made[0])
		}
		return nil
	}
	// The new host records these as its own: they must be what Dill wrote.
	for _, item := range m.Items {
		if len(item.Delivered) == 0 {
			continue
		}
		now, err := h.delivered(m.Stack, m.BindRoot, item.Name)
		if err != nil {
			return err
		}
		for _, rel := range item.Delivered {
			if !slices.Contains(now, rel) {
				return moveError(ReasonMoveState, "%s/%s has changed since the review: cancel the move and start again", item.Name, rel)
			}
		}
	}
	return nil
}

// containers names those of the stack, its jobs' and snapshots' included.
func (c *moveCall) containers(ctx context.Context) ([]string, error) {
	names, err := c.engine.ListStack(ctx, c.stack)
	if err != nil {
		return nil, err
	}
	more, err := c.engine.ListJobs(ctx, c.stack)
	if err != nil {
		return nil, err
	}
	names = append(names, more...)
	slices.Sort(names)
	return slices.Compact(names), nil
}

// delivered lists the files in a folder of BindRoot that are as Dill wrote them,
// relative to the folder.
func (h *Host) delivered(stack, bindRoot, folder string) ([]string, error) {
	ledger, err := h.readLedger(stack)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(bindRoot)
	if err != nil {
		return nil, moveError(ReasonInvalidRequest, "BindRoot cannot be read")
	}
	defer root.Close()
	var out []string
	for rel, entry := range ledger.Files {
		inside, ok := strings.CutPrefix(rel, folder+"/")
		if !ok || !filepath.IsLocal(rel) {
			continue
		}
		if info, err := plain(root, rel); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if have, err := h.hashFile(root, stack, rel); err == nil && (have == entry.Sum || have == entry.Pending) {
			out = append(out, inside)
		}
	}
	slices.Sort(out)
	return out, nil
}

// MoveStatus returns the stack's last move here, or [ReasonNotFound].
func (h *Host) MoveStatus(ctx context.Context, stack string) (MoveState, error) {
	c, err := h.openMove(ctx, stack, false, false)
	if err != nil {
		return MoveState{}, err
	}
	defer c.close()
	if err := c.adopt(ctx); err != nil {
		return MoveState{}, err
	}
	return c.state(), nil
}

// adopt makes a record from the engine's mark when the state folder has none
// that still counts. It has no items, so all it is good for is a cancel.
func (c *moveCall) adopt(ctx context.Context) error {
	if c.record.blocks() {
		return nil
	}
	mark, err := orchestrator.ReadMoveMark(ctx, c.engine, c.stack)
	if err != nil {
		return planError(ctx, err, nil)
	}
	if mark != nil {
		c.record = &moveRecord{Version: 1, Stack: c.stack, MoveState: MoveState{ID: mark.ID, Role: MoveRole(mark.Role), State: MoveMarked, OtherHost: mark.OtherHost}}
	}
	if c.record == nil {
		return moveError(ReasonNotFound, "the stack has no move on record here")
	}
	return nil
}

// owns refuses a call for another move than the one on record.
func (c *moveCall) owns(id string) error {
	switch {
	case c.record.ID == id:
		return nil
	case c.record.blocks():
		return movingError(c.record.mark())
	}
	return moveError(ReasonNotFound, "the move is not on record here")
}

// FinishMove ends the move on the new host: all of its items have to be
// verified. It puts the folders in place and removes the mark. Repeating it is
// safe.
func (h *Host) FinishMove(ctx context.Context, stack, id string) (MoveState, error) {
	c, err := h.openMove(ctx, stack, true, true)
	if err != nil {
		return MoveState{}, err
	}
	defer c.close()
	if err := c.adopt(ctx); err != nil {
		return MoveState{}, err
	}
	if err := c.owns(id); err != nil {
		return MoveState{}, err
	}
	r := c.record
	switch {
	case r.Role != MoveTarget:
		return MoveState{}, moveError(ReasonMoveState, "a move is finished on the new host: the old one keeps its mark")
	case r.State == MoveFinished:
		return c.state(), nil
	case r.State != MoveMarked && r.State != MoveFinishing:
		return MoveState{}, moveError(ReasonMoveState, "this move is %s here", r.State)
	}
	if found, err := h.readMove(c.engineID, stack); err != nil || found == nil || found.ID != id {
		return MoveState{}, moveError(ReasonMoveState, "the record of what was copied is gone from the state folder: cancel the move and start again")
	}
	for _, i := range r.Items {
		if i.State != MoveVerified {
			return MoveState{}, moveError(ReasonMoveState, "%s %s is not copied and verified", i.Item.Kind, i.Item.Name)
		}
		if i.Item.Kind == Volume {
			if _, err := c.madeHere(ctx, i.Item.Name); err != nil {
				return MoveState{}, err
			}
		}
	}
	r.State = MoveFinishing
	if err := c.save(); err != nil {
		return MoveState{}, err
	}
	for i := range r.Items {
		if r.Items[i].Item.Kind == Folder {
			if err := c.place(i); err != nil {
				return MoveState{}, err
			}
		}
	}
	return c.end(ctx, MoveFinished)
}

// end removes the mark, and only then records that the stack may start.
func (c *moveCall) end(ctx context.Context, state string) (MoveState, error) {
	if err := orchestrator.RemoveMoveMark(ctx, c.engine, c.stack, c.record.ID); err != nil {
		return MoveState{}, planError(ctx, err, nil)
	}
	c.record.State = state
	return c.state(), c.save()
}

// CancelMove ends the move here without its data. On the new host it deletes
// what the move wrote, unless the move is finished. On the old host it deletes
// nothing, and the stack can start there again. Repeating it is safe.
func (h *Host) CancelMove(ctx context.Context, stack, id string) (MoveState, error) {
	return h.cancelMove(ctx, stack, id, false)
}

// CancelMoveForAnother is [Host.CancelMove] on the old host where the stack that
// starts next is another one of the same name. The containers that take-overs
// kept of the one that moved away stay, stopped, and are no longer listed.
func (h *Host) CancelMoveForAnother(ctx context.Context, stack, id string) (MoveState, error) {
	return h.cancelMove(ctx, stack, id, true)
}

func (h *Host) cancelMove(ctx context.Context, stack, id string, another bool) (MoveState, error) {
	c, err := h.openMove(ctx, stack, true, true)
	if err != nil {
		return MoveState{}, err
	}
	defer c.close()
	if err := c.adopt(ctx); err != nil {
		return MoveState{}, err
	}
	if err := c.owns(id); err != nil {
		return MoveState{}, err
	}
	r := c.record
	switch r.State {
	case MoveCancelled:
		return c.state(), nil
	case MoveFinishing, MoveFinished:
		return MoveState{}, moveError(ReasonMoveState, "this move is %s here and cannot be cancelled", r.State)
	}
	r.State = MoveCancelling
	if err := c.save(); err != nil {
		return MoveState{}, err
	}
	if err := c.engine.RemoveHelper(ctx, helperName(stack)); err != nil {
		return MoveState{}, planError(ctx, err, nil)
	}
	if r.Role == MoveTarget {
		names, err := c.engine.ListMoveVolumes(ctx, r.ID)
		if err != nil {
			return MoveState{}, planError(ctx, err, nil)
		}
		for _, name := range names {
			if err := c.deleteVolume(ctx, name); err != nil {
				return MoveState{}, err
			}
		}
		for i, item := range r.Items {
			if item.Item.Kind == Folder {
				if err := c.deleteFolder(ctx, i); err != nil {
					return MoveState{}, err
				}
			}
		}
	}
	// Before the mark goes: a failure here leaves it to be tried again.
	if another && r.Role == MoveSource {
		if err := takeover.Forget(h.stateDir, c.engineID, stack); err != nil {
			return MoveState{}, keptError(err)
		}
	}
	return c.end(ctx, MoveCancelled)
}

// madeHere returns a volume that this move made, or an error.
func (c *moveCall) madeHere(ctx context.Context, name string) (*orchestrator.Stored, error) {
	v, err := c.engine.VolumeState(ctx, name)
	switch {
	case err != nil:
		return nil, planError(ctx, err, nil)
	case v == nil:
		return nil, moveError(ReasonMoveState, "volume %s is not there any more", name)
	case v.Labels[orchestrator.MoveLabel] != c.record.ID:
		return nil, moveError(ReasonMoveState, "volume %s exists and this move did not make it", name)
	}
	return v, nil
}

// deleteVolume deletes a volume on the new host that this move made. An absent
// one is no error.
func (c *moveCall) deleteVolume(ctx context.Context, name string) error {
	if c.record.Role != MoveTarget {
		return &Error{Reason: ReasonInternal}
	}
	v, err := c.engine.VolumeState(ctx, name)
	if err != nil {
		return planError(ctx, err, nil)
	}
	if v == nil {
		return nil
	}
	if _, err := c.madeHere(ctx, name); err != nil {
		return err
	}
	kept, err := c.engine.DeleteVolume(ctx, name)
	if err != nil {
		return planError(ctx, err, nil)
	}
	if kept != "" {
		return moveError(ReasonMoveState, "volume %s of the unfinished copy is still there: %s", name, kept)
	}
	return nil
}

// staged is where a folder is written, beside its place. Only a finished move
// has it there.
func (r *moveRecord) staged(i int) string {
	return path.Join(path.Dir(r.Items[i].Item.Name), fmt.Sprintf(".dill-move-%s-%d", r.ID, i))
}

// deleteFolder deletes what this move wrote of a folder. Its files can belong
// to users that Dill cannot act as, so a helper does it.
func (c *moveCall) deleteFolder(ctx context.Context, i int) error {
	root, err := os.OpenRoot(c.record.BindRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return moveError(ReasonMoveState, "the stack's folder cannot be read")
	}
	defer root.Close()
	rel := c.record.staged(i)
	info, err := plain(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return moveError(ReasonMoveState, "%s in the stack's folder is not the folder this move made", rel)
	}
	if err := root.Remove(rel); err == nil {
		return nil
	}
	mount := orchestrator.HelperMount{Folder: filepath.Join(c.record.BindRoot, rel)}
	if err := c.run(ctx, []string{"find", "/data", "-mindepth", "1", "-delete"}, moveWriterCaps, mount, nil, nil); err != nil {
		return copyError(ctx, err)
	}
	if err := root.Remove(rel); err != nil {
		return moveError(ReasonMoveState, "%s in the stack's folder cannot be removed", rel)
	}
	return nil
}

// place moves a verified folder to where the stack binds it, and records the
// files in it that Dill shipped.
func (c *moveCall) place(i int) error {
	r, item := c.record, c.record.Items[i].Item
	root, err := os.OpenRoot(r.BindRoot)
	if err != nil {
		return moveError(ReasonMoveState, "the stack's folder cannot be read")
	}
	defer root.Close()
	staged := r.staged(i)
	if _, err := plain(root, staged); err == nil {
		// Remove fails on a folder that is not empty.
		if err := root.Remove(item.Name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return moveError(ReasonMoveState, "folder %s exists here and is not empty", item.Name)
		}
		if err := root.Rename(staged, item.Name); err != nil {
			return moveError(ReasonMoveState, "folder %s cannot be put in place", item.Name)
		}
		if err := syncDirectory(filepath.Join(r.BindRoot, filepath.FromSlash(path.Dir(item.Name)))); err != nil {
			return moveError(ReasonMoveState, "folder %s cannot be put in place", item.Name)
		}
	} else if info, final := plain(root, item.Name); !errors.Is(err, fs.ErrNotExist) || final != nil || !info.IsDir() {
		return moveError(ReasonMoveState, "the copy of folder %s is gone", item.Name)
	}
	if len(item.Delivered) == 0 {
		return nil
	}
	ledger, err := c.host.readLedger(r.Stack)
	if err != nil {
		return err
	}
	for _, inside := range item.Delivered {
		// One that is left out is a conflict at the next up, which says so.
		rel := path.Join(item.Name, inside)
		if info, err := plain(root, rel); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if sum, err := c.host.hashFile(root, r.Stack, rel); err == nil {
			ledger.Files[rel] = bindEntry{Sum: sum}
		}
	}
	return c.host.writeLedger(ledger)
}

// sweepHelpers removes the helper containers of copies whose process has ended.
// It is one request when there are none, as almost always. A helper that stays
// is removed by name before the stack's next copy, so a failure is not reported.
// Another Dill with a state of its own can use the same engine: its helpers are
// for stacks this one never copied, and are left alone.
func (h *Host) sweepHelpers(ctx context.Context) {
	engine, err := h.connect(ctx)
	if err != nil {
		return
	}
	defer engine.Close()
	helpers, err := engine.ListHelpers(ctx)
	if err != nil || len(helpers) == 0 {
		return
	}
	engineID, err := h.identify(ctx, engine)
	if err != nil {
		return
	}
	for name, stack := range helpers {
		if !h.state.LockedMove(engineID, stack) {
			continue
		}
		if lock, err := h.state.LockMove(engineID, stack); err == nil {
			_ = engine.RemoveHelper(ctx, name)
			_ = lock.Release()
		}
	}
}
