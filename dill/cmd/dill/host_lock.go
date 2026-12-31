package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// hostLockOutput receives the note printed while waiting for a host deploy.
var hostLockOutput io.Writer = os.Stderr

// openHostState opens a marker's folder. Tests replace it.
var openHostState = coordination.OpenExisting

// lockHostStack makes a command that changes a stack share the stack lock of
// Dill's host package. A program that deploys through that package, such as the
// Brine agent, leaves a state marker on the engine naming its state folder.
// Without a marker this does nothing, as before. With one, it waits for the
// stack's lock in that folder, and refuses when it cannot open the folder.
// The caller defers the returned release.
func lockHostStack(ctx context.Context, opts commandOptions, engine orchestrator.Engine, kind, stack string) (func(), error) {
	held, err := lockHostState(ctx, opts, engine, kind, stack)
	if err != nil {
		return nil, err
	}
	return held.release, nil
}

// hostStack is the lock of a stack in the host's state folder. state is nil when
// the engine has no marker.
type hostStack struct {
	release  func()
	state    *coordination.State
	engineID string
	dir      string // the state folder
}

// noteImages tells the state folder which images the stack's recipe names, so
// that Brine does not remove one. deployed says its up succeeded.
func (h hostStack) noteImages(ctx context.Context, stack string, cfg *config.DillConfig, deployed bool) error {
	if h.state == nil {
		return nil
	}
	if err := h.state.NoteImages(ctx, stack, cfg.ImageRefs(), deployed); err != nil {
		return fmt.Errorf("note the images of stack %s in %s: %w", stack, h.dir, err)
	}
	return nil
}

// recordedJobs is ctx that knows what the state folder records of the stack's
// jobs, as a deploy through the host package does. The folder is read only once
// h holds one.
func (h *hostStack) recordedJobs(ctx context.Context, stack string) context.Context {
	return host.RecordedJobs(ctx, stack, func() string { return h.engineID },
		func(engineID, stack string) ([]byte, error) { return h.state.ReadJobs(engineID, stack) })
}

// lockHostState is lockHostStack with the folder.
func lockHostState(ctx context.Context, opts commandOptions, engine orchestrator.Engine, kind, stack string) (hostStack, error) {
	none := hostStack{release: func() {}}
	if opts.DryRun {
		return none, nil
	}
	found, marker, err := openHostFolder(ctx, engine, kind, stack)
	if err != nil {
		return hostStack{}, err
	}
	state, engineID := found.state, found.engineID
	if state == nil {
		return none, nil
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	lock, err := state.WaitStack(wait, engineID, stack, func() {
		fmt.Fprintf(hostLockOutput, "Waiting for another deploy of stack %s on this engine to finish (lock in %s)...\n", stack, marker.Dir)
	})
	if err != nil {
		state.Close()
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return hostStack{}, fmt.Errorf("gave up after %s: another deploy of stack %s on this engine still holds its lock in %s", timeout, stack, marker.Dir)
		}
		if ctx.Err() != nil {
			return hostStack{}, ctx.Err()
		}
		return hostStack{}, fmt.Errorf("take the lock of stack %s in %s: %w", stack, marker.Dir, err)
	}
	// Nor does Brine remove an image this command may need.
	images, err := state.ShareImages(wait, func() {
		fmt.Fprintf(hostLockOutput, "Waiting for an image removal to finish (lock in %s)...\n", marker.Dir)
	})
	if err != nil {
		lock.Release()
		state.Close()
		return hostStack{}, fmt.Errorf("take the image lock in %s: %w", marker.Dir, err)
	}
	switch id, err := state.Unresolved(ctx, engineID, stack); {
	case err != nil:
		fmt.Fprintf(hostLockOutput, "Warning: could not read the host deploy records of stack %s in %s: %v\n", stack, marker.Dir, err)
	case id != "":
		fmt.Fprintf(hostLockOutput, "Warning: an earlier host deploy of stack %s (request %s) ended with an unknown outcome. Brine refuses new deploys of this stack until someone acknowledges it there; this command goes ahead.\n", stack, id)
	}
	return hostStack{release: func() { images(); lock.Release(); state.Close() }, state: state, engineID: engineID, dir: marker.Dir}, nil
}

// openHostFolder opens the state folder the engine's marker names, without
// taking a lock, as a dry run that only reads it does. state is nil when the
// engine has no marker; a caller that gets one closes it.
func openHostFolder(ctx context.Context, engine orchestrator.Engine, kind, stack string) (hostStack, orchestrator.StateMarker, error) {
	var none orchestrator.StateMarker
	markers, err := engine.StateMarkers(ctx)
	if err != nil {
		return hostStack{}, none, fmt.Errorf("look for a Dill state marker on the engine: %w", err)
	}
	if len(markers) == 0 {
		return hostStack{}, none, nil
	}
	marker := markers[0]
	for _, other := range markers[1:] {
		if other.Dir != marker.Dir {
			names := make([]string, len(markers))
			for i, m := range markers {
				names[i] = fmt.Sprintf("%s (folder %s)", m.Name, m.Dir)
			}
			return hostStack{}, none, fmt.Errorf("refusing to change stack %s: this engine has state markers for several folders: %s. Remove the volumes no host agent uses any more with `%s volume rm`", stack, strings.Join(names, ", "), kind)
		}
	}
	state, err := openMarked(ctx, marker, kind, stack)
	if err != nil {
		return hostStack{}, none, err
	}
	engineID, err := engineIdentity(ctx, engine, kind)
	if err != nil {
		state.Close()
		return hostStack{}, none, err
	}
	return hostStack{state: state, engineID: engineID}, marker, nil
}

// openMarked opens the folder a marker names, and checks that it is that very
// folder and not one at the same path on another machine.
func openMarked(ctx context.Context, m orchestrator.StateMarker, kind, stack string) (*coordination.State, error) {
	refuse := func(why string) error {
		return fmt.Errorf("refusing to change stack %s: deploys on this engine go through the Dill state folder %s (named by volume %s), and %s", stack, m.Dir, m.Name, why)
	}
	owner := "the user that owns it"
	if m.UID >= 0 {
		owner = fmt.Sprintf("the user that owns it (uid %d)", m.UID)
	}
	info, err := os.Stat(m.Dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, refuse(fmt.Sprintf("that folder does not exist here. Run dill on the engine's host as %s, or deploy through Brine. If no host agent uses this engine any more, remove the marker with `%s volume rm %s`", owner, kind, m.Name))
	case errors.Is(err, fs.ErrPermission):
		return nil, refuse(fmt.Sprintf("this user cannot open it. Run dill as %s", owner))
	case err != nil:
		return nil, refuse(fmt.Sprintf("it cannot be read: %v", err))
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return nil, refuse(fmt.Sprintf("it belongs to uid %d. Run dill as that user", st.Uid))
	}
	// Opening waits briefly for another process that holds the folder's
	// bootstrap lock.
	opening, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	state, err := openHostState(opening, m.Dir)
	if err != nil {
		return nil, refuse(fmt.Sprintf("it cannot be opened: %v", err))
	}
	if state.MarkerToken() != m.Token {
		state.Close()
		return nil, refuse("the folder at that path here is not the one the marker names. Run dill on the engine's host, or deploy through Brine")
	}
	return state, nil
}

// engineIdentity is the engine ID the host package locks a stack under.
func engineIdentity(ctx context.Context, engine orchestrator.Engine, kind string) (string, error) {
	daemonID, graphRoot, uid, err := engine.Identity(ctx)
	if err != nil {
		return "", fmt.Errorf("ask the engine which it is: %w", err)
	}
	return host.EngineIdentity(host.EngineKind(kind), daemonID, graphRoot, uid)
}
