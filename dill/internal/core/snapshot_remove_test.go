package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func volumeMount(source, target string) config.VolumeMount {
	return config.VolumeMount{Type: "volume", Source: source, Target: target}
}

func bindMount(source, target string) config.VolumeMount {
	return config.VolumeMount{Type: "bind", Source: source, Target: target}
}

func backed(source, target string, options map[string]string) config.VolumeMount {
	m := volumeMount(source, target)
	m.Declaration = &config.VolumeDeclaration{DriverOptions: options}
	return m
}

func TestProtectLiveData(t *testing.T) {
	nfs := map[string]string{"type": "nfs", "o": "addr=nas", "device": ":/export"}
	for name, test := range map[string]struct {
		live, mount config.VolumeMount
		engine      map[string]*orchestrator.VolumeInfo
		readOnly    bool
	}{
		"the same volume":          {live: volumeMount("data", "/var/lib"), mount: volumeMount("data", "/data"), readOnly: true},
		"another volume":           {live: volumeMount("data", "/var/lib"), mount: volumeMount("backups", "/b")},
		"the same bind":            {live: bindMount("/srv/db", "/var/lib"), mount: bindMount("/srv/db/", "/data"), readOnly: true},
		"inside a bind":            {live: bindMount("/srv/db", "/var/lib"), mount: bindMount("/srv/db/wal", "/data"), readOnly: true},
		"above a bind":             {live: bindMount("/srv/db", "/var/lib"), mount: bindMount("/srv", "/data"), readOnly: true},
		"the root":                 {live: bindMount("/srv/db", "/var/lib"), mount: bindMount("/", "/host"), readOnly: true},
		"a bind beside":            {live: bindMount("/srv/db", "/var/lib"), mount: bindMount("/srv/db-backups", "/b")},
		"a volume of a bind":       {live: bindMount("/srv/db", "/var/lib"), mount: backed("v", "/data", map[string]string{"type": "none", "o": "bind", "device": "/srv/db"}), readOnly: true},
		"a bind of a volume":       {live: backed("v", "/var/lib", map[string]string{"o": "bind", "device": "/srv/db"}), mount: bindMount("/srv", "/data"), readOnly: true},
		"one network share":        {live: backed("v", "/var/lib", nfs), mount: backed("w", "/data", nfs), readOnly: true},
		"one share, other options": {live: backed("v", "/var/lib", nfs), mount: backed("w", "/data", map[string]string{"type": "nfs4", "o": "addr=10.0.0.2,ro", "device": "nas.lan:/export/"}), readOnly: true},
		"a folder of a share":      {live: backed("v", "/var/lib", nfs), mount: backed("w", "/data", map[string]string{"type": "nfs", "o": "addr=nas", "device": ":/export/copies"}), readOnly: true},
		"above a share's folder":   {live: backed("v", "/var/lib", map[string]string{"type": "cifs", "device": "//nas/Share/db"}), mount: backed("w", "/data", map[string]string{"type": "cifs", "device": "//10.0.0.2/share"}), readOnly: true},
		"a path on a server":       {live: backed("v", "/var/lib", map[string]string{"type": "nfs", "o": "addr=nas", "device": "/export"}), mount: backed("w", "/data", nfs), readOnly: true},
		"another share":            {live: backed("v", "/var/lib", nfs), mount: backed("w", "/data", map[string]string{"type": "nfs", "o": "addr=nas", "device": ":/copies"})},
		"a share is not a path":    {live: backed("v", "/var/lib", nfs), mount: bindMount("/export", "/data")},
		"two temporary files":      {live: backed("v", "/var/lib", map[string]string{"type": "tmpfs", "device": "tmpfs"}), mount: backed("w", "/data", map[string]string{"type": "tmpfs", "device": "tmpfs"})},
		"where the engine keeps it": {live: volumeMount("data", "/var/lib"), mount: bindMount("/engine/volumes/app_data/_data", "/data"),
			engine: map[string]*orchestrator.VolumeInfo{"app_data": {Mountpoint: "/engine/volumes/app_data/_data"}}, readOnly: true},
		"a volume made outside": {live: bindMount("/srv/db", "/var/lib"), mount: volumeMount("other", "/data"),
			engine: map[string]*orchestrator.VolumeInfo{"app_other": {Options: map[string]string{"o": "bind", "device": "/srv/db"}}}, readOnly: true},
	} {
		var inspect func(string) (*orchestrator.VolumeInfo, error)
		if test.engine != nil {
			inspect = func(volume string) (*orchestrator.VolumeInfo, error) { return test.engine[volume], nil }
		}
		mounts := []config.VolumeMount{test.mount}
		held, err := protect(mounts, []config.VolumeMount{test.live}, "app", inspect)
		if err != nil || mounts[0].ReadOnly != test.readOnly || (len(held) == 1) != test.readOnly {
			t.Error(name, mounts[0].ReadOnly, held, err)
		}
	}
	failed := func(string) (*orchestrator.VolumeInfo, error) { return nil, errors.New("no answer") }
	if _, err := protect([]config.VolumeMount{volumeMount("b", "/b")}, []config.VolumeMount{volumeMount("a", "/a")}, "app", failed); err == nil {
		t.Error("an engine that does not answer was taken for a volume that does not overlap")
	}
}

// Where a read-only mount does not cover what is mounted below it, such a mount
// is looked for.
func TestWritableBelow(t *testing.T) {
	table := "36 35 98:0 / / rw,noatime shared:1 - ext4 /dev/root rw\n" +
		"40 36 0:40 / /mnt/nas rw - nfs nas:/a rw\n" +
		"41 40 0:41 / /mnt/nas/my\\040share rw - nfs nas:/b rw\n"
	realTable, realKind := mountTable, recursiveReadOnly
	t.Cleanup(func() { mountTable, recursiveReadOnly = realTable, realKind })
	mountTable = func() (string, error) { return table, nil }
	for source, want := range map[string]string{"/mnt/nas": "/mnt/nas/my share", "/mnt/nas/my share": "", "/srv": ""} {
		mounts := []config.VolumeMount{bindMount(source, "/data")}
		for _, recursive := range []bool{false, true} {
			recursiveReadOnly = func(orchestrator.Engine) bool { return recursive }
			got, err := writableBelow(nil, mounts, []string{"/data"}, nil, "app")
			if recursive && got != "" || !recursive && got != want || err != nil {
				t.Error(source, recursive, got, err)
			}
			// A mount that stays writable anyway is not looked at.
			if got, _ := writableBelow(nil, mounts, nil, nil, "app"); got != "" {
				t.Error(source, got)
			}
		}
	}
}

// leftRemoval is an engine with the container of an earlier removal.
type leftRemoval struct {
	orchestrator.Engine
	orchestrator.JobEngine
	state   *orchestrator.JobState
	stuck   bool
	removed bool
}

func (e *leftRemoval) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	if e.state == nil {
		return orchestrator.JobState{}, orchestrator.ErrNotFound
	}
	return *e.state, nil
}
func (e *leftRemoval) StopService(context.Context, string) error {
	if !e.stuck {
		e.state.Running, e.state.Exited = false, true
	}
	return nil
}
func (e *leftRemoval) RemoveJob(context.Context, string) error {
	e.removed, e.state = true, nil
	return nil
}
func (e *leftRemoval) ListJobs(_ context.Context, stack string) ([]string, error) {
	if e.state == nil {
		return nil, nil
	}
	return []string{orchestrator.SnapshotContainerName(stack, "db")}, nil
}

type stoppedNotes struct {
	SnapshotRecorder
	told []string
}

func (n *stoppedNotes) RemovalSent(string, string) (bool, error)       { return true, nil }
func (n *stoppedNotes) RemovalsLeft(string) (map[string]string, error) { return nil, nil }
func (n *stoppedNotes) RemovalStopped(service string, _ []string) error {
	n.told = append(n.told, service)
	return nil
}

// A save and a restore get past a leftover removal only once it has stopped,
// and nothing else waits for it.
func TestSaveAndRestoreAfterARemoval(t *testing.T) {
	ctx := context.Background()
	left := func(stuck bool) *leftRemoval {
		return &leftRemoval{stuck: stuck, state: &orchestrator.JobState{ID: "helper", Running: true, Labels: map[string]string{
			orchestrator.JobStackLabel: "app", orchestrator.JobNameLabel: "snapshot:db", orchestrator.SnapshotOperationLabel: "remove"}}}
	}
	for _, restoring := range []bool{false, true} {
		engine, notes := left(false), &stoppedNotes{}
		r := &snapshotRun{engine: engine, stack: "app", recorder: notes}
		if err := r.clearEarlier(ctx, "db", restoring); err != nil || !engine.removed || !slices.Equal(notes.told, []string{"db"}) {
			t.Fatal(restoring, err, engine.removed, notes.told)
		}
		engine, notes = left(true), &stoppedNotes{}
		r = &snapshotRun{engine: engine, stack: "app", recorder: notes}
		err := r.clearEarlier(ctx, "db", restoring)
		var refused *SnapshotError
		if !errors.As(err, &refused) || refused.Writing || !strings.Contains(refused.Detail, "removal") || engine.removed || notes.told != nil {
			t.Fatal(restoring, err, engine.removed, notes.told)
		}
	}
	if err := orchestrator.CheckSnapshotIdle(ctx, left(true), "app", "db"); err != nil {
		t.Fatal("a removal holds a start back:", err)
	}
}
