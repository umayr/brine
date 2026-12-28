package selfupgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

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
	go a.watch(j.ID, release)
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

// watch lets deploys start again if the helper gives up while this agent still
// runs, and gives up itself on one that does not begin, as with an image that
// does not run here.
func (a *Agent) watch(id string, release func()) {
	ctx := context.Background()
	begun := time.Now().Add(helperWait)
	for {
		time.Sleep(poll)
		j, err := readJournal(a.dir())
		switch {
		case err != nil:
			continue
		case j == nil || j.ID != id || j.Verdict == failed:
			release()
			return
		case j.Started || time.Now().Before(begun):
			continue
		}
		if err := a.Engine.ContainerStop(ctx, j.Helper, noWait()); err != nil {
			a.Logf("upgrading: stop the helper: %v", err)
			continue
		}
		// It may have begun while it was being stopped.
		if now, err := readJournal(a.dir()); err != nil || now == nil || now.Started {
			_ = a.start(ctx, j.Helper)
			continue
		}
		if err := remove(ctx, a.Engine, j.Helper); err != nil {
			a.Logf("upgrading: remove the helper: %v", err)
			continue
		}
		a.failed(j, agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED, errors.New("the helper did not begin"))
		release()
		return
	}
}

// Connected tells the helper that Brine accepted the agent it made.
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
// should connect. If not, the helper stops it.
func (a *Agent) Boot(ctx context.Context) bool {
	for {
		connect, err := a.boot(ctx)
		if err == nil {
			return connect
		}
		a.Logf("an upgrade was cut off, and cannot be looked at yet: %v", err)
		if !sleep(ctx, retry) {
			return false
		}
	}
}

func (a *Agent) boot(ctx context.Context) (connect bool, err error) {
	j, err := readJournal(a.dir())
	if err != nil {
		// What cannot be read gives no permission to change a container.
		a.Logf("upgrading: %v", err)
		return true, nil
	}
	if j == nil || a.Self == "" {
		return true, nil
	}
	if j.Detail != "" && a.Self == j.Old {
		a.Logf("upgrading: the upgrade to %s did not work: %s", j.Version, j.Detail)
	}
	if j.Done {
		if a.Self == j.Old {
			return true, remove(ctx, a.Engine, j.Helper)
		}
		return true, errors.Join(remove(ctx, a.Engine, j.Helper), removeJournal(a.dir()))
	}
	self, found, err := lookup(ctx, a.Engine, a.Self)
	if err != nil || !found {
		return false, errors.Join(err, errors.New("its own container is not found"))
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
			return false, err
		}
		return true, removeJournal(a.dir())
	}
	// Which of the two should run, by the verdict.
	connect = isOld == (j.Verdict == failed)
	_, found, err = lookup(ctx, a.Engine, j.Helper)
	if err != nil {
		return false, err
	}
	if found {
		if err = a.start(ctx, j.Helper); err != nil {
			err = errors.Join(err, remove(ctx, a.Engine, j.Helper))
		}
		return connect, err
	}
	a.Logf("an upgrade was cut off: its helper is made again")
	if err := createHelper(ctx, a.Engine, self, j, a.dir(), a.Socket); err != nil {
		if !isOld {
			a.Logf("upgrading: %v", err)
			return true, nil // this is the only agent there is
		}
		// Without a helper there is nothing to go on with: stay as before.
		a.failed(j, agentapi.UpgradeCode_UPGRADE_CODE_ENGINE_FAILED, err)
		return true, errors.Join(remove(ctx, a.Engine, j.Helper), restore(ctx, a.Engine, j))
	}
	return connect, nil
}

func (a *Agent) start(ctx context.Context, id string) error {
	return a.Engine.ContainerStart(ctx, id, startOptions())
}
