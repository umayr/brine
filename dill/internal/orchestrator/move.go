package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// A move takes a stack and its data to another host. While it runs, and on the
// old host afterwards too, each host has a mark: an empty volume, one for each
// stack, that stops everything that would start the stack. Like the marker of a
// restore it has none of the stack's own labels, so it is in no list of its
// volumes.
const (
	MoveMarkLabel = "dill.move-mark" // the stack
	MoveRoleLabel = "dill.move-role" // MoveSource or MoveTarget
	MoveHostLabel = "dill.move-host" // what people call the other host
	// MoveLabel is the move's ID, on its mark and on each volume it made.
	MoveLabel = "dill.move"
	// MoveHelperLabel is on a helper container and names the stack.
	MoveHelperLabel = "dill.move-helper"

	MoveSource = "source"
	MoveTarget = "target"
)

// ErrStackMoving refuses to start a stack that is marked by a move.
var ErrStackMoving = errors.New("the stack is being moved to another host, or was")

// MoveMark is what a mark says.
type MoveMark struct{ Stack, ID, Role, OtherHost string }

// MovingError is ErrStackMoving with the mark.
type MovingError struct{ MoveMark }

func (e *MovingError) Is(target error) bool { return target == ErrStackMoving }

func (e *MovingError) Error() string {
	other := e.OtherHost
	if other == "" {
		other = "another host"
	}
	if e.Role == MoveTarget {
		return fmt.Sprintf("stack %q is being moved here from %s and its data may be incomplete; nothing starts it until Brine finishes or cancels the move (move %s)", e.Stack, other, e.ID)
	}
	return fmt.Sprintf("stack %q was moved to %s, or is being moved there; nothing starts it here, so that it never runs twice, until Brine cancels the move or returns to this copy (move %s)", e.Stack, other, e.ID)
}

// MoveMarkName is the volume a stack's mark is.
func MoveMarkName(stack string) string {
	sum := sha256.Sum256([]byte("dill.move-mark/1\x00" + stack))
	return "dill-move-" + hex.EncodeToString(sum[:8])
}

func (m MoveMark) labels() map[string]string {
	return map[string]string{MoveMarkLabel: m.Stack, MoveLabel: m.ID, MoveRoleLabel: m.Role, MoveHostLabel: m.OtherHost}
}

// ReadMoveMark returns the mark of a stack, or nil when there is none.
func ReadMoveMark(ctx context.Context, engine any, stack string) (*MoveMark, error) {
	markers, ok := Unwrap(engine).(SnapshotMarkerEngine)
	if !ok {
		return nil, nil
	}
	v, err := markers.InspectVolume(ctx, MoveMarkName(stack))
	if err != nil {
		return nil, fmt.Errorf("look for the mark of a move: %w", err)
	}
	if v == nil || v.Labels[MoveMarkLabel] != stack {
		return nil, nil
	}
	return &MoveMark{Stack: stack, ID: v.Labels[MoveLabel], Role: v.Labels[MoveRoleLabel], OtherHost: v.Labels[MoveHostLabel]}, nil
}

// CheckNotMoving is called before anything of a stack is started.
func CheckNotMoving(ctx context.Context, engine any, stack string) error {
	mark, err := ReadMoveMark(ctx, engine, stack)
	if err == nil && mark != nil {
		err = &MovingError{*mark}
	}
	return err
}

// LeaveMoveMark leaves the mark. The same one may be there already; that of
// another move is a [MovingError]. The caller holds the stack's lock.
func LeaveMoveMark(ctx context.Context, engine any, mark MoveMark) error {
	markers, ok := Unwrap(engine).(SnapshotMarkerEngine)
	if !ok {
		return errors.New("this engine cannot hold the mark of a move")
	}
	name := MoveMarkName(mark.Stack)
	live, err := markers.InspectVolume(ctx, name)
	if err != nil {
		return err
	}
	if live == nil {
		if err := markers.CreateSnapshotMarker(ctx, name, mark.labels()); err != nil {
			return err
		}
		// Docker answers a create of a name that is taken with what has it.
		if live, err = markers.InspectVolume(ctx, name); err != nil {
			return err
		}
	}
	switch {
	case live == nil:
		return fmt.Errorf("volume %s was not made", name)
	case live.Labels[MoveMarkLabel] != mark.Stack:
		return fmt.Errorf("volume %s exists and is not the mark of a move", name)
	case live.Labels[MoveLabel] != mark.ID || live.Labels[MoveRoleLabel] != mark.Role:
		return CheckNotMoving(ctx, engine, mark.Stack)
	}
	return nil
}

// RemoveMoveMark removes the mark of this move, and no other. An absent one is
// no error.
func RemoveMoveMark(ctx context.Context, engine any, stack, id string) error {
	mark, err := ReadMoveMark(ctx, engine, stack)
	if err != nil || mark == nil {
		return err
	}
	if mark.ID != id {
		return &MovingError{*mark}
	}
	return Unwrap(engine).(SnapshotMarkerEngine).RemoveSnapshotMarker(ctx, MoveMarkName(stack))
}

// HelperMount is what a helper container has of the host: a named volume, a
// folder, or with neither an anonymous volume that goes with the container.
type HelperMount struct {
	Volume, Folder string
	Target         string
	ReadOnly       bool
}

// HelperSpec is a short-lived container that reads or writes a stack's data.
// It runs as root of its namespace without network, on a read-only file system
// and with CapAdd as its only capabilities.
type HelperSpec struct {
	Stack   string
	Name    string
	Image   string   // a local image; it is not pulled
	Command []string // replaces the image's entrypoint
	CapAdd  []string
	Mounts  []HelperMount
	// Memory, in bytes, and Processes are limits. Zero is none.
	Memory, Processes int64
}

// HelperError is a helper that ended with another exit code than 0. Text is the
// end of what it wrote to its standard error.
type HelperError struct {
	ExitCode int64
	Text     string
}

func (e *HelperError) Error() string {
	return fmt.Sprintf("the helper container ended with code %d: %s", e.ExitCode, e.Text)
}

// tail keeps the end of what is written to it.
type tail struct{ data []byte }

const maxTail = 2048

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if extra := len(t.data) - maxTail; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(p), nil
}
