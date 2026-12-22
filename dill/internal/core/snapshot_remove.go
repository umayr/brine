package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// RemovalState is how the removal of a stored snapshot ended.
type RemovalState string

// The states of a removal.
const (
	RemovalDone RemovalState = "removed"
	// RemovalNotStarted is a command that provably never ran.
	RemovalNotStarted RemovalState = "not_started"
	// RemovalFailed is a command that may have removed part of the copy, of
	// which nothing runs any more.
	RemovalFailed RemovalState = "failed"
	// RemovalUnknown is a command that may still be running.
	RemovalUnknown RemovalState = "unknown"
)

// Removal is one stored snapshot to delete with a service's remove command.
type Removal struct {
	Stack, Service, SnapshotID string
	// RunID tells this attempt from others, and RequestID is the request's.
	RunID, RequestID string
	// Starting is called once the command is about to run. An error from it
	// keeps the command from running.
	Starting func() error
}

// RemovalResult is how a removal ended. Detail says why it did not succeed.
type RemovalResult struct {
	State  RemovalState
	Detail string
}

// removalRecorder is a [SnapshotRecorder] that also notes removals.
type removalRecorder interface {
	// RemovalStopped is told that nothing of an earlier removal of a service's
	// snapshots still runs.
	RemovalStopped(service string) error
}

// RemovalRunID is the ID of the run that a request removes a snapshot with.
func RemovalRunID(requestID, service, snapshotID string) string {
	sum := sha256.Sum256([]byte(requestID + "\x00" + service + "\x00remove\x00" + snapshotID))
	return hex.EncodeToString(sum[:16])
}

type volumeInspector interface {
	InspectVolume(context.Context, string) (*orchestrator.VolumeInfo, error)
}

// storage is what Dill knows of where a mount's data is.
type storage struct {
	volume string   // the engine's name of a volume
	paths  []string // on the engine's host
	share  string   // the folder of a network export a volume mounts
	device string   // what else a volume's driver mounts, when not a path
}

func storageOf(m config.VolumeMount, stack string) storage {
	var s storage
	switch m.Type {
	case "bind":
		s.paths = []string{m.Source}
	case "volume":
		s.volume = m.EngineName(stack)
		if d := m.Declaration; d != nil {
			s.backing(d.Driver, d.DriverOptions)
		}
	}
	return s
}

// backing adds what a volume's options say it mounts.
func (s *storage) backing(driver string, options map[string]string) {
	kind := options["type"]
	switch device := options["device"]; {
	case device == "" || kind == "tmpfs":
	case strings.HasPrefix(kind, "nfs") || kind == "cifs" || strings.HasPrefix(kind, "smb") ||
		strings.HasPrefix(device, "//") || !strings.HasPrefix(device, "/") && strings.Contains(device, ":"):
		s.share = shareOf(device)
	case strings.HasPrefix(device, "/"):
		s.paths = append(s.paths, device)
	default:
		if driver == "" {
			driver = "local"
		}
		s.device = strings.Join([]string{driver, kind, options["o"], device}, "\x00")
	}
}

// shareOf is the folder a network device names, without the server: a name and
// an address can be the same machine.
func shareOf(device string) string {
	device = strings.ReplaceAll(device, `\`, "/")
	if rest, ok := strings.CutPrefix(device, "//"); ok {
		_, folder, _ := strings.Cut(rest, "/")
		// Names on such a share do not differ by case.
		return path.Clean("/" + strings.ToLower(folder))
	}
	return path.Clean("/" + device[strings.LastIndex(device, ":")+1:])
}

func inside(child, parent string) bool {
	child, parent = path.Clean(child), path.Clean(parent)
	return child == parent || strings.HasPrefix(child, strings.TrimSuffix(parent, "/")+"/")
}

// shares reports that writing to one can change what the other holds.
func (s storage) shares(o storage) bool {
	if s.volume != "" && s.volume == o.volume || s.device != "" && s.device == o.device {
		return true
	}
	if s.share != "" && o.share != "" && (inside(s.share, o.share) || inside(o.share, s.share)) {
		return true
	}
	for _, a := range s.paths {
		for _, b := range o.paths {
			if inside(a, b) || inside(b, a) {
				return true
			}
		}
	}
	return false
}

// mountTable is the mounts of this machine, which tests replace.
var mountTable = func() (string, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	return string(data), err
}

// mountedBelow is a mount strictly below one of the paths, from a mount table
// in the form of /proc/self/mountinfo, or "".
func mountedBelow(table string, paths []string) string {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.Lines(table) {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		point := unescape.Replace(fields[4])
		for _, p := range paths {
			if inside(point, p) && path.Clean(point) != path.Clean(p) {
				return point
			}
		}
	}
	return ""
}

// recursiveReadOnly reports that a read-only mount covers what is mounted
// below it. Podman applies it to the top mount only, and its API takes no
// recursive one. A variable for tests.
var recursiveReadOnly = func(engine orchestrator.Engine) bool {
	_, podman := engine.(*orchestrator.PodmanEngine)
	return !podman
}

// writableBelow is a mount that a read-only mount would leave writable, of
// those Dill can see: it has the mount table of its own machine only.
func writableBelow(engine orchestrator.Engine, mounts []config.VolumeMount, held []string,
	volume func(string) (*orchestrator.VolumeInfo, error), stack string) (string, error) {
	if recursiveReadOnly(engine) {
		return "", nil
	}
	var paths []string
	for _, m := range mounts {
		switch {
		case !slices.Contains(held, m.Target):
		case m.Type == "bind":
			paths = append(paths, m.Source)
		case m.Type == "volume":
			v, err := volume(m.EngineName(stack))
			if err != nil {
				return "", err
			}
			if v != nil && v.Mountpoint != "" {
				paths = append(paths, v.Mountpoint)
			}
		}
	}
	// No mount table is a machine where there is nothing to see.
	table, err := mountTable()
	if err != nil {
		return "", nil
	}
	return mountedBelow(table, paths), nil
}

// protect makes read-only the mounts of a remove command that reach the
// service's own data, and returns their targets. inspect adds what the engine
// says of a volume; nil takes what the recipe says.
func protect(mounts, live []config.VolumeMount, stack string, inspect func(string) (*orchestrator.VolumeInfo, error)) ([]string, error) {
	read := func(m config.VolumeMount) (storage, error) {
		s := storageOf(m, stack)
		if s.volume == "" || inspect == nil {
			return s, nil
		}
		v, err := inspect(s.volume)
		if err != nil || v == nil {
			return s, err
		}
		if v.Mountpoint != "" {
			s.paths = append(s.paths, v.Mountpoint)
		}
		s.backing(v.Driver, v.Options)
		return s, nil
	}
	var data []storage
	for _, m := range live {
		s, err := read(m)
		if err != nil {
			return nil, err
		}
		data = append(data, s)
	}
	var out []string
	for i, m := range mounts {
		if m.Type == "tmpfs" {
			continue
		}
		s, err := read(m)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(data, s.shares) {
			mounts[i].ReadOnly = true
			out = append(out, m.Target)
		}
	}
	return out, nil
}

// RemovalKeepsInData reports that everything a service's remove command mounts
// is the service's own data, and so read-only to it.
func RemovalKeepsInData(cfg *Config, stack, service string) bool {
	svc := cfg.Services[service]
	mounts, err := svc.Snapshot.Workload().NormalizedVolumes()
	if err != nil {
		return false
	}
	live, err := svc.NormalizedVolumes()
	if err != nil {
		return false
	}
	stored := 0
	for _, m := range mounts {
		if m.Type != "tmpfs" {
			stored++
		}
	}
	held, err := protect(mounts, live, stack, nil)
	return err == nil && stored > 0 && len(held) == stored
}

// RemoveSnapshot runs a service's remove command once, in the container its
// saves run in, so that the engine lets only one of the three run. It does not
// stop the service. The command ends when ctx or the block's timeout does.
func RemoveSnapshot(ctx context.Context, engine orchestrator.Engine, cfg *Config, removal Removal) RemovalResult {
	name, stack := removal.Service, removal.Stack
	svc := cfg.Services[name]
	spec := svc.Snapshot
	not := func(format string, args ...any) RemovalResult {
		return RemovalResult{State: RemovalNotStarted, Detail: fmt.Sprintf(format, args...)}
	}
	jobs, ok := engine.(orchestrator.JobEngine)
	volumes, isVolumes := engine.(volumeInspector)
	if !ok || !isVolumes {
		return not("the engine cannot run the command")
	}
	if ctx.Err() != nil {
		return not("there was no time left to run it")
	}
	workload := config.SnapshotWorkload(name)
	mounts, secrets, err := jobStorage(ctx, workload, &config.Job{Mounts: spec.Mounts, Secrets: spec.Secrets,
		DeclaredVolumes: spec.DeclaredVolumes, BaseDir: spec.BaseDir})
	if err != nil {
		return not("%v", err)
	}
	live, err := svc.NormalizedVolumes()
	if err != nil {
		return not("%v", err)
	}
	mounts = slices.Clone(mounts)
	inspect := func(volume string) (*orchestrator.VolumeInfo, error) { return volumes.InspectVolume(ctx, volume) }
	held, err := protect(mounts, live, stack, inspect)
	if err != nil {
		return not("cannot tell which of its mounts are the service's data: %v", err)
	}
	switch below, err := writableBelow(engine, mounts, held, inspect, stack); {
	case err != nil:
		return not("cannot tell what is mounted below its read-only mounts: %v", err)
	case below != "":
		return not("%s is mounted below a read-only mount and Podman would leave it writable", below)
	}
	j := snapshotJob(spec)
	exists, err := engine.ImageExists(ctx, j.Image)
	if err == nil && pullsJob(j, exists) {
		err = engine.PullImage(ctx, j.Image, io.Discard)
	}
	if err != nil {
		return not("its image could not be pulled")
	}
	// Storage that is not mounted would leave the command nothing to find, and
	// it would report the copy gone.
	only, err := spec.Workload().ExpectedStorage()
	if err == nil && only != nil {
		err = storageAs(engine.ProbeService(ctx, workload, only, stack), orchestrator.StorageOfSnapshot, name)
	}
	if err != nil {
		return not("%v", err)
	}
	container := orchestrator.SnapshotContainerName(stack, name)
	switch left, err := jobs.InspectJob(ctx, container); {
	case errors.Is(err, orchestrator.ErrNotFound):
	case err != nil:
		return not("cannot look for an earlier snapshot container: %v", err)
	case left.Running || left.Labels[orchestrator.JobStackLabel] != stack || left.Labels[orchestrator.JobNameLabel] != workload:
		return not("container %s is in the way", container)
	default:
		if err := jobs.RemoveJob(ctx, left.ID); err != nil {
			return not("cannot remove the earlier snapshot container %s: %v", container, err)
		}
	}
	env := []string{"DILL_SNAPSHOT_ID=" + removal.SnapshotID, "DILL_SNAPSHOT_OPERATION=" + string(SnapshotOperationRemove),
		"DILL_SNAPSHOT_STACK=" + stack, "DILL_SNAPSHOT_SERVICE=" + name}
	for _, k := range slices.Sorted(maps.Keys(spec.Environment)) {
		env = append(env, k+"="+spec.Environment[k])
	}
	sort.Strings(env)
	created, err := jobs.CreateJob(ctx, orchestrator.JobSpec{Name: container, Image: spec.Image, Command: spec.Remove, Env: env,
		User: spec.User, Network: stack, Stack: stack, Mounts: mounts, Secrets: secrets, Labels: map[string]string{
			orchestrator.JobStackLabel:          stack,
			orchestrator.JobNameLabel:           workload,
			orchestrator.JobStartedLabel:        time.Now().UTC().Format(time.RFC3339Nano),
			orchestrator.SnapshotOperationLabel: string(SnapshotOperationRemove),
			orchestrator.SnapshotRunLabel:       removal.RunID,
			orchestrator.SnapshotRequestLabel:   removal.RequestID,
			orchestrator.SnapshotIDLabel:        removal.SnapshotID,
		}})
	if err != nil {
		return not("cannot create its container: %v", err)
	}
	discard := func() {
		cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
		defer done()
		_ = jobs.RemoveJob(cleanup, created)
	}
	// After the create, so that a record that says a removal runs has a
	// container to show for it.
	if err := removal.Starting(); err != nil {
		discard()
		return not("cannot record it: %v", err)
	}
	r := &snapshotRun{engine: engine, stack: stack}
	wait, cancel := r.within(ctx, spec)
	defer cancel()
	var result orchestrator.JobResult
	if err = wait.Err(); err == nil {
		if err = jobs.StartJob(wait, created); err == nil {
			result, err = jobs.WaitJob(wait, created)
		}
	}
	readOnly := ""
	if len(held) > 0 {
		readOnly = "; the service's own data was mounted read-only (" + strings.Join(held, ", ") + "), so copies kept there cannot be removed"
	}
	switch {
	case err == nil && result.Known && result.ExitCode == 0:
		discard()
		return RemovalResult{State: RemovalDone}
	case err == nil && result.Known:
		discard()
		return RemovalResult{State: RemovalFailed, Detail: fmt.Sprintf("the command exited %d", result.ExitCode) + readOnly}
	}
	detail := "how the command ended is not known"
	switch {
	case errors.Is(wait.Err(), context.DeadlineExceeded):
		detail = "the command timed out"
	case wait.Err() != nil:
		detail = "it was cancelled"
	}
	check, done := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer done()
	// The engine may yet act on the start. Only once the container is removed,
	// which is not forced, can it not run.
	if state, err := jobs.InspectJob(check, created); err == nil && state.Created && !state.Running && !state.Exited &&
		jobs.RemoveJob(check, created) == nil {
		return not("the command never started")
	}
	unknown := RemovalResult{State: RemovalUnknown, Detail: detail + ", and its container may still be running: " + container}
	if !r.stop(ctx, jobs, created) {
		return unknown
	}
	cleanup, cleaned := context.WithTimeout(context.WithoutCancel(ctx), snapshotStopTimeout)
	defer cleaned()
	if jobs.RemoveJob(cleanup, created) != nil {
		if _, err := jobs.InspectJob(cleanup, created); !errors.Is(err, orchestrator.ErrNotFound) {
			return unknown
		}
	}
	return RemovalResult{State: RemovalFailed, Detail: detail + readOnly}
}

// SettleRemoval gets past what an earlier removal of a service's stored
// snapshots left, under the stack's lock, and records what it came to. Its
// container is stopped and has to be removed.
func SettleRemoval(ctx context.Context, engine orchestrator.Engine, recorder SnapshotRecorder, stack, service string) error {
	name := orchestrator.SnapshotContainerName(stack, service)
	if jobs, ok := engine.(orchestrator.JobEngine); ok {
		switch left, err := jobs.InspectJob(ctx, name); {
		case errors.Is(err, orchestrator.ErrNotFound):
		case err != nil:
			return fmt.Errorf("cannot look for an earlier snapshot container: %w", err)
		case left.Labels[orchestrator.SnapshotOperationLabel] == string(SnapshotOperationRemove) &&
			left.Labels[orchestrator.JobStackLabel] == stack && left.Labels[orchestrator.JobNameLabel] == config.SnapshotWorkload(service):
			r := &snapshotRun{engine: engine, stack: stack}
			if left.Running && !r.stop(ctx, jobs, left.ID) {
				return fmt.Errorf("an earlier removal of a snapshot is still running: %s", name)
			}
			// An exit code of 0 does not say that it succeeded: an earlier
			// request may have told it to stop, and it can then have removed
			// part. Removing again does no harm.
			if err := jobs.RemoveJob(ctx, left.ID); err != nil {
				return fmt.Errorf("cannot remove the container of an earlier removal %s: %w", name, err)
			}
		}
	}
	if notes, noted := recorder.(removalRecorder); noted {
		if err := notes.RemovalStopped(service); err != nil {
			return fmt.Errorf("cannot record what an earlier removal came to: %w", err)
		}
	}
	return nil
}
