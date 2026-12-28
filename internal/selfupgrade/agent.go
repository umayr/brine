package selfupgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/internal/agentapi"
)

// Agent is the running agent's side of an upgrade.
type Agent struct {
	Engine Engine
	// Folders must survive the upgrade; the first is the agent's own, where
	// the journal is.
	Folders []string
	// Socket is the engine's, and Self the ID of the agent's container or "".
	Socket, Self string
	Version      string
	// Allowed is brine agent --self-upgrade.
	Allowed bool
	// Hold stops new deploys, copies and uploads from starting, and returns
	// what allows them again; false while one runs.
	Hold func() (release func(), ok bool)
	Logf func(format string, args ...any)

	mu sync.Mutex // one upgrade is started at a time
	// later runs the wait that follows a started upgrade; tests hold it back.
	later func(func())
}

func (a *Agent) dir() string { return a.Folders[0] }

// Describe is what the agent says of Upgrade.
func (a *Agent) Describe(ctx context.Context) *agentapi.SelfUpgrade {
	out := &agentapi.SelfUpgrade{Refusal: a.refusal(ctx)}
	if j, err := readJournal(a.dir()); err == nil && j != nil && j.Verdict == failed {
		out.FailedVersion, out.Failure = j.Version, j.Failure
	}
	return out
}

func (a *Agent) refusal(ctx context.Context) agentapi.UpgradeCode {
	switch {
	case !a.Allowed:
		return agentapi.UpgradeCode_UPGRADE_CODE_OFF
	case a.Self == "":
		return agentapi.UpgradeCode_UPGRADE_CODE_NO_CONTAINER
	}
	self, found, err := lookup(ctx, a.Engine, a.Self)
	switch {
	case err != nil:
		return agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED
	case !found:
		return agentapi.UpgradeCode_UPGRADE_CODE_NO_CONTAINER
	}
	return refusal(self, a.Folders)
}

// ErrVersion is an Upgrade to something that is not a later release.
var ErrVersion = errors.New("an agent upgrades only to a later release")

// Upgrade pulls the image of version and starts the helper that replaces this
// agent with it.
func (a *Agent) Upgrade(ctx context.Context, version string) (agentapi.UpgradeCode, error) {
	if code := a.refusal(ctx); code != agentapi.UpgradeCode_UPGRADE_CODE_UNSPECIFIED {
		return code, nil
	}
	if !agentapi.Older(a.Version, version) {
		return 0, ErrVersion
	}
	if !a.mu.TryLock() {
		return agentapi.UpgradeCode_UPGRADE_CODE_BUSY, nil
	}
	defer a.mu.Unlock()
	if j, err := readJournal(a.dir()); err != nil {
		return 0, err
	} else if j != nil && !j.Done && j.Verdict != failed {
		return agentapi.UpgradeCode_UPGRADE_CODE_BUSY, nil
	}
	self, found, err := lookup(ctx, a.Engine, a.Self)
	if err != nil || !found {
		return agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED, nil
	}
	repo, ok := repository(self.Config.Image)
	if !ok {
		return agentapi.UpgradeCode_UPGRADE_CODE_UNSUPPORTED, nil
	}
	name := strings.TrimPrefix(self.Name, "/")
	j := &journal{ID: newID(), Name: name, Old: self.ID, Helper: name + "-upgrade", Image: repo + ":" + version, Version: version}
	// A helper that an earlier upgrade left would have this one's name.
	if err := remove(ctx, a.Engine, j.Helper); err != nil {
		return a.failed(j, agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED, err), nil
	}
	a.Logf("upgrading: pulling %s", j.Image)
	if err := pull(ctx, a.Engine, j.Image); err != nil {
		return a.failed(j, agentapi.UpgradeCode_UPGRADE_CODE_PULL_FAILED, err), nil
	}
	release, ok := a.Hold()
	if !ok {
		return agentapi.UpgradeCode_UPGRADE_CODE_BUSY, nil
	}
	if err := errors.Join(removeJournal(a.dir()), writeJournal(a.dir(), j)); err != nil {
		release()
		return 0, err
	}
	// The call can end while the helper is made: this agent is about to stop.
	ctx = context.WithoutCancel(ctx)
	if err := createHelper(ctx, a.Engine, self, j, a.dir(), a.Socket); err != nil {
		release()
		_ = remove(ctx, a.Engine, j.Helper)
		return a.failed(j, agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED, err), nil
	}
	a.Logf("upgrading: the helper %s replaces this agent with %s", j.Helper, version)
	wait := func() {
		a.watch(context.Background(), j.ID)
		release()
	}
	if a.later != nil {
		a.later(wait)
	} else {
		go wait()
	}
	return agentapi.UpgradeCode_UPGRADE_CODE_STARTED, nil
}

// failed records why j did not work, for Describe to report, and returns code.
func (a *Agent) failed(j *journal, code agentapi.UpgradeCode, err error) agentapi.UpgradeCode {
	a.Logf("upgrading to %s did not work: %v", j.Version, err)
	j.Verdict, j.Failure, j.Done = failed, code, true
	if err := writeJournal(a.dir(), j); err != nil {
		a.Logf("upgrading: %v", err)
	}
	return code
}

// watch is the old agent's wait to be stopped by the helper of the upgrade id.
// It returns true once this agent is the one to run after all: the helper gave
// up, or was given up, as one that does not begin (an image that does not run
// here) or does not get on. False means ctx ended.
func (a *Agent) watch(ctx context.Context, id string) bool {
	since := time.Now()
	for sleep(ctx, poll) {
		j, err := readJournal(a.dir())
		switch {
		case err != nil:
			continue
		case j == nil || j.ID != id || j.Verdict == failed:
			return true
		}
		limit := helperWait
		if j.Started {
			limit = stuckWait
		}
		// An accepted new agent is the one to run: this one is only removed.
		if j.Verdict == accepted || a.wasAccepted(id) || time.Since(since) < limit {
			continue
		}
		if a.giveUp(ctx, j) {
			return true
		}
	}
	return false
}

// giveUp stops the helper of j and, unless it got on meanwhile, takes the
// upgrade back.
func (a *Agent) giveUp(ctx context.Context, j *journal) bool {
	if err := a.Engine.ContainerStop(ctx, j.Helper, noWait()); err != nil && !cerrdefs.IsNotFound(err) {
		a.Logf("upgrading: stop the helper: %v", err)
		return false
	}
	now, err := readJournal(a.dir())
	if err != nil || now == nil || now.Started != j.Started || now.Verdict != j.Verdict || a.wasAccepted(j.ID) {
		_ = a.start(ctx, j.Helper)
		return false
	}
	a.Logf("upgrading: the helper %s did not do its work, so this agent stays", j.Helper)
	return a.takeBack(ctx, now)
}

// takeBack ends an upgrade from the side of the old agent, which is running: it
// removes the helper and leaves this agent as the only one. It returns only once
// the new one is gone, so that the two never both connect. False means ctx
// ended.
func (a *Agent) takeBack(ctx context.Context, j *journal) bool {
	if j.Verdict != failed {
		j.Verdict, j.Failure = failed, agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED
	}
	for {
		_ = a.Engine.ContainerStop(ctx, j.Helper, noWait()) // the removal says what is wrong
		err := remove(ctx, a.Engine, j.Helper)
		if err == nil {
			// Before anything else: a new agent that starts now stays away.
			err = writeJournal(a.dir(), j)
		}
		if err == nil {
			err = restore(ctx, a.Engine, j)
		}
		if err == nil {
			break
		}
		a.Logf("upgrading: taking it back: %v", err)
		if !sleep(ctx, retry) {
			return false
		}
	}
	j.Done = true
	if err := writeJournal(a.dir(), j); err != nil {
		a.Logf("upgrading: %v", err)
	}
	return true
}

func (a *Agent) wasAccepted(id string) bool {
	data, err := os.ReadFile(filepath.Join(a.dir(), acceptedFile))
	return err == nil && string(data) == id
}

// Connected tells the helper that the agent it made has answered Brine.
func (a *Agent) Connected() {
	j, err := readJournal(a.dir())
	if err != nil || j == nil || j.Done || a.Self == "" || a.Self == j.Old {
		return
	}
	if err := os.WriteFile(filepath.Join(a.dir(), acceptedFile), []byte(j.ID), 0o600); err != nil {
		a.Logf("upgrading: %v", err)
	}
}

// Boot is called when the agent starts, before it connects. It sets an upgrade
// that was cut off going again, and reports whether this agent is the one that
// should connect. If not, it waits to be stopped, and reports true only if the
// helper is given up.
func (a *Agent) Boot(ctx context.Context) bool {
	for {
		connect, waiting, err := a.boot(ctx)
		if err == nil {
			if waiting != "" {
				return a.watch(ctx, waiting)
			}
			return connect
		}
		a.Logf("an upgrade was cut off, and cannot be looked at yet: %v", err)
		if !sleep(ctx, retry) {
			return false
		}
	}
}

// boot also returns the ID of the upgrade whose helper this agent, the old one,
// has to wait for, if any.
func (a *Agent) boot(ctx context.Context) (connect bool, waiting string, err error) {
	j, err := readJournal(a.dir())
	if err != nil {
		// What cannot be read gives no permission to change a container.
		a.Logf("upgrading: %v", err)
		return true, "", nil
	}
	if j == nil || a.Self == "" {
		return true, "", nil
	}
	if j.Detail != "" && a.Self == j.Old {
		a.Logf("upgrading: the upgrade to %s did not work: %s", j.Version, j.Detail)
	}
	if j.Done {
		if a.Self == j.Old {
			return true, "", remove(ctx, a.Engine, j.Helper)
		}
		return true, "", errors.Join(remove(ctx, a.Engine, j.Helper), removeJournal(a.dir()))
	}
	self, found, err := lookup(ctx, a.Engine, a.Self)
	if err != nil || !found {
		return false, "", errors.Join(err, errors.New("its own container is not found"))
	}
	isOld, isNew := self.ID == j.Old, self.Config.Labels[label] == j.ID
	if !isOld && !isNew {
		// Someone put another agent here, which is the one to run.
		a.Logf("an upgrade was cut off and this agent was started since: it is cleared away")
		errs := []error{remove(ctx, a.Engine, j.Helper), remove(ctx, a.Engine, j.Old)}
		if left, found, err := made(ctx, a.Engine, j.ID); err != nil {
			errs = append(errs, err)
		} else if found {
			errs = append(errs, remove(ctx, a.Engine, left.ID))
		}
		if err := errors.Join(errs...); err != nil {
			return false, "", err
		}
		return true, "", removeJournal(a.dir())
	}
	if isOld && j.Verdict == failed {
		// This agent runs, so it finishes what is left itself.
		return a.takeBack(ctx, j), "", nil
	}
	// Which of the two should run, by the verdict.
	connect = isOld == (j.Verdict == failed)
	if isOld {
		waiting = j.ID
	}
	_, found, err = lookup(ctx, a.Engine, j.Helper)
	if err != nil {
		return false, "", err
	}
	if found {
		if err = a.start(ctx, j.Helper); err != nil {
			err = errors.Join(err, remove(ctx, a.Engine, j.Helper))
		}
		return connect, waiting, err
	}
	a.Logf("an upgrade was cut off: its helper is made again")
	if err := createHelper(ctx, a.Engine, self, j, a.dir(), a.Socket); err != nil {
		a.Logf("upgrading: %v", err)
		if !isOld {
			return true, "", nil // this is the only agent there is
		}
		// Without a helper there is nothing to go on with: stay as before.
		return a.takeBack(ctx, j), "", nil
	}
	return connect, waiting, nil
}

func (a *Agent) start(ctx context.Context, id string) error {
	return a.Engine.ContainerStart(ctx, id, startOptions())
}
