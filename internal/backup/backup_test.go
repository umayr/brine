package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (Source, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	data := filepath.Join(root, "data")
	must(t, os.MkdirAll(filepath.Join(data, "stacks", "demo", "repo"), 0700))
	must(t, os.Mkdir(filepath.Join(data, "manual-deployments.initialized"), 0700))
	must(t, os.WriteFile(filepath.Join(data, "stacks", "demo", "compose.pkl"), []byte("one"), 0600))
	must(t, os.WriteFile(filepath.Join(data, "stacks", "demo", "repo", "run.sh"), []byte("#!/bin/sh"), 0755))
	// A read-only object, as Git writes them, and a link and database in a clone.
	must(t, os.WriteFile(filepath.Join(data, "stacks", "demo", "repo", "object"), []byte("x"), 0400))
	must(t, os.WriteFile(filepath.Join(data, "stacks", "demo", "repo", "asset.db"), []byte("asset"), 0600))
	must(t, os.Symlink("run.sh", filepath.Join(data, "stacks", "demo", "repo", "link")))
	// Only Brine's own staging names are skipped.
	must(t, os.WriteFile(filepath.Join(data, "stacks", "demo", "repo", ".meta-keep"), []byte("kept"), 0600))
	must(t, os.WriteFile(filepath.Join(data, "stacks", "demo", ".meta-staging"), []byte("staging"), 0600))
	must(t, os.MkdirAll(filepath.Join(data, ".stack-new-12"), 0700))
	must(t, os.WriteFile(filepath.Join(data, ".stack-new-12", "compose.pkl"), []byte("staging"), 0600))
	// The running Brine's instance lock is not state.
	must(t, os.WriteFile(filepath.Join(data, "brine.lock"), []byte("123\n"), 0600))
	return Source{Dirs: []Dir{{Role: "data", Path: data}}}, root
}

func published(t *testing.T, destination string) []string {
	t.Helper()
	names, err := snapshots(destination)
	must(t, err)
	return names
}

func TestRestoreKeepsContentModesLinksAndEmptyDirectories(t *testing.T) {
	src, root := fixture(t)
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	target := filepath.Join(root, "restored")
	_, _, err = Restore(filepath.Join(destination, name), target)
	must(t, err)
	restored := filepath.Join(target, "data", "stacks", "demo", "repo")
	info, err := os.Stat(filepath.Join(restored, "run.sh"))
	must(t, err)
	link, err := os.Readlink(filepath.Join(restored, "link"))
	must(t, err)
	if info.Mode().Perm() != 0755 || link != "run.sh" {
		t.Fatal(info.Mode(), link)
	}
	if info, err = os.Stat(filepath.Join(target, "data", "manual-deployments.initialized")); err != nil || !info.IsDir() {
		t.Fatal("empty marker directory lost", err)
	}
	if _, err := os.Stat(filepath.Join(restored, ".meta-keep")); err != nil {
		t.Fatal("repository file dropped", err)
	}
	if _, err := os.Stat(filepath.Join(target, "data", "stacks", "demo", ".meta-staging")); !os.IsNotExist(err) {
		t.Fatal("staging file captured", err)
	}
	if _, err := os.Stat(filepath.Join(target, "data", ".stack-new-12")); !os.IsNotExist(err) {
		t.Fatal("half-made stack captured", err)
	}
	if _, err := os.Stat(filepath.Join(target, "data", "brine.lock")); !os.IsNotExist(err) {
		t.Fatal("instance lock captured", err)
	}
	if _, _, err := Restore(filepath.Join(destination, name), target); err == nil {
		t.Fatal("restored over existing files")
	}
	must(t, os.WriteFile(filepath.Join(destination, name, "files", "data", "stacks", "demo", "compose.pkl"), []byte("two"), 0600))
	if _, _, err := Restore(filepath.Join(destination, name), filepath.Join(root, "tampered")); err == nil {
		t.Fatal("tampered snapshot restored")
	}
}

func TestInterruptedSnapshotIsFailedAndNeverCounted(t *testing.T) {
	src, root := fixture(t)
	runner := Runner{Destination: filepath.Join(root, "backups"), Keep: 1, Source: src}
	first, err := runner.Run(context.Background(), "manual")
	must(t, err)

	runner.Source.copied = func(string) error { return errors.New("injected write failure") }
	failed, err := runner.Run(context.Background(), "manual")
	must(t, err)
	if first.Result != Succeeded || failed.Result != Failed || failed.Snapshot != "" || !strings.Contains(failed.Reason, "injected") {
		t.Fatal(first, failed)
	}
	if got := published(t, runner.Destination); !slices.Equal(got, []string{first.Snapshot}) {
		t.Fatal("partial snapshot published or retention ran", got)
	}
	// What a crash leaves behind: a staging directory, never a published name.
	stale := filepath.Join(runner.Destination, ".partial-crashed")
	must(t, os.MkdirAll(filepath.Join(stale, "files"), 0700))
	_, _, err = prune(runner.Destination, 1, map[string]time.Time{})
	must(t, err)
	if _, err := Verify(filepath.Join(runner.Destination, first.Snapshot)); err != nil {
		t.Fatal("verified snapshot lost", err)
	}
	runner.Source.copied = nil
	_, err = runner.Run(context.Background(), "manual")
	must(t, err)
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatal("abandoned staging kept", err)
	}
	records, err := History(runner.Destination)
	must(t, err)
	if len(records) != 3 || records[1].Result != Failed {
		t.Fatal(records)
	}
}

func TestWritesDuringCaptureRetryThenFail(t *testing.T) {
	src, root := fixture(t)
	changing := filepath.Join(src.Dirs[0].Path, "stacks", "demo", "compose.pkl")
	writes := 0
	src.copied = func(name string) error {
		if name == "data/stacks/demo/compose.pkl" && writes == 0 {
			writes++
			return os.WriteFile(changing, []byte("after"), 0600)
		}
		return nil
	}
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	got, err := os.ReadFile(filepath.Join(destination, name, "files", "data", "stacks", "demo", "compose.pkl"))
	must(t, err)
	if string(got) != "after" {
		t.Fatalf("kept a stale copy: %s", got)
	}
	src.copied = func(name string) error {
		if name == "data/stacks/demo/compose.pkl" {
			writes++
			return os.WriteFile(changing, []byte(strings.Repeat("x", writes)), 0600)
		}
		return nil
	}
	if _, err := Take(context.Background(), destination, src); !errors.Is(err, errChanged) {
		t.Fatal("constantly changing state was published", err)
	}
	if len(published(t, destination)) != 1 {
		t.Fatal("failed capture published")
	}
}

func TestRetention(t *testing.T) {
	src, root := fixture(t)
	destination := filepath.Join(root, "backups")
	var names []string
	for range 4 {
		name, err := Take(context.Background(), destination, src)
		must(t, err)
		names = append(names, name)
	}
	if _, _, err := prune(destination, 0, map[string]time.Time{}); err == nil {
		t.Fatal("retention of zero accepted")
	}
	removed, _, err := prune(destination, 9, map[string]time.Time{})
	must(t, err)
	if len(removed) != 0 {
		t.Fatal(removed)
	}
	// The newest is damaged: it must not count, and the newest verified stays.
	must(t, os.Remove(filepath.Join(destination, names[3], manifestName)))
	removed, unverified, err := prune(destination, 2, map[string]time.Time{})
	must(t, err)
	if !slices.Equal(removed, names[:1]) || !slices.Equal(unverified, names[3:]) {
		t.Fatal(removed, unverified)
	}
	_, _, err = prune(destination, 1, map[string]time.Time{})
	must(t, err)
	if got := published(t, destination); !slices.Equal(got, []string{names[3], names[2]}) {
		t.Fatal(got)
	}
}

func TestRefusesUnsafeState(t *testing.T) {
	for name, prepare := range map[string]func(*Source, string) string{
		"database without an online copy": func(src *Source, root string) string {
			must(t, os.WriteFile(filepath.Join(src.Dirs[0].Path, "other.db"), []byte("db"), 0600))
			return filepath.Join(root, "backups")
		},
		"destination inside state": func(src *Source, root string) string {
			return filepath.Join(src.Dirs[0].Path, "snapshots")
		},
		"shared destination": func(src *Source, root string) string {
			shared := filepath.Join(root, "shared")
			must(t, os.Mkdir(shared, 0755))
			return shared
		},
	} {
		t.Run(name, func(t *testing.T) {
			src, root := fixture(t)
			destination := prepare(&src, root)
			if _, err := Take(context.Background(), destination, src); err == nil {
				t.Fatal("accepted")
			}
			if names, _ := snapshots(destination); len(names) != 0 {
				t.Fatal("published", names)
			}
		})
	}
}

func TestScheduleFollowsNewestSnapshot(t *testing.T) {
	src, root := fixture(t)
	destination := filepath.Join(root, "backups")
	if due(destination, time.Hour) != 0 {
		t.Fatal("first run is not immediate")
	}
	_, err := Take(context.Background(), destination, src)
	must(t, err)
	if wait := due(destination, time.Hour); wait < 59*time.Minute || wait > time.Hour {
		t.Fatal(wait)
	}
	// The schedule stops when its context ends, even in the middle of a snapshot,
	// which is then not published. So the test ends it when the second snapshot
	// is there, and the time it is given only decides when to give up, however
	// slowly a loaded machine takes the snapshot.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&Runner{Destination: destination, Keep: 9, Source: src}).Schedule(ctx, every(100*time.Millisecond))
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for len(published(t, destination)) < 2 {
		select {
		case <-ctx.Done():
			t.Fatal("schedule did not run")
		case <-tick.C:
		}
	}
	cancel()
	<-stopped
	records, err := History(destination)
	must(t, err)
	// A run the end cuts short may be recorded after it, so any success will do.
	if !slices.ContainsFunc(records, func(r Record) bool { return r.Trigger == "schedule" && r.Result == Succeeded }) {
		t.Fatalf("no scheduled run was recorded as a success: %+v", records)
	}
}

// A stack that is busy at the backup hour must not cost the day's backup.
func TestAFailedScheduledSnapshotIsTriedAgainSoon(t *testing.T) {
	src, root := fixture(t)
	destination := filepath.Join(root, "backups")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		start, failures := time.Now(), 4
		var tries []time.Duration
		src.Lock = func(context.Context) (func(), error) {
			tries = append(tries, time.Since(start).Round(time.Minute))
			if len(tries) <= failures {
				return nil, errors.New("stack demo is busy")
			}
			if len(tries) == failures+2 {
				cancel()
			}
			return func() {}, nil
		}
		(&Runner{Destination: destination, Keep: 9, Source: src}).Schedule(ctx, every(time.Hour))
		want := []time.Duration{0, 10 * time.Minute, 30 * time.Minute, 70 * time.Minute, 130 * time.Minute, 190 * time.Minute}
		if !slices.Equal(tries, want) {
			t.Errorf("tried after %v, want %v", tries, want)
		}
	})
}

// Retention reads the kept snapshots again only once in a while, but looks at
// each of them every time.
func TestRetentionReadsAKeptSnapshotOnceInAWhile(t *testing.T) {
	src, root := fixture(t)
	runner := Runner{Destination: filepath.Join(root, "backups"), Keep: 2, Source: src}
	run := func() Record {
		t.Helper()
		record, err := runner.Run(t.Context(), "schedule")
		must(t, err)
		return record
	}
	first, second := run(), run()
	file := filepath.Join(runner.Destination, second.Snapshot, "files", "data", "stacks", "demo", "compose.pkl")
	content, err := os.ReadFile(file)
	must(t, err)
	content[0]++
	must(t, os.WriteFile(file, content, 0600))
	runner.read[first.Snapshot] = time.Now().Add(-recheck)
	runner.read[second.Snapshot] = time.Now().Add(-recheck)
	third := run()
	if len(third.Removed) != 0 || !strings.Contains(third.Reason, second.Snapshot) {
		t.Fatal("a damaged snapshot counted as kept", third)
	}
	if time.Since(runner.read[first.Snapshot]) > time.Minute {
		t.Error("the snapshot that was read is not remembered")
	}
	// Read a moment ago, so only looked at: a missing or cut file still shows.
	must(t, os.Truncate(filepath.Join(runner.Destination, third.Snapshot, "files", "data", "stacks", "demo", "compose.pkl"), 1))
	fourth := run()
	if len(fourth.Removed) != 0 || !strings.Contains(fourth.Reason, third.Snapshot) {
		t.Fatal("a cut snapshot counted as kept", fourth)
	}
	if fifth := run(); !slices.Equal(fifth.Removed, []string{first.Snapshot}) {
		t.Fatal("the oldest is not removed once two newer ones are good", fifth)
	}
}

// The restore inventory says whether Brine's own agent's state and identity key
// are in the backup, and says nothing for a Brine that never started it.
func TestInventoryNamesBrinesOwnAgent(t *testing.T) {
	data := t.TempDir()
	if got := localAgentInventory(data); got != nil {
		t.Fatalf("listed without a local-agent folder: %v", got)
	}
	state := filepath.Join(data, "local-agent", "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(localAgentInventory(data), ", "); got != "state folder present, identity key missing" {
		t.Fatalf("without a key: %q", got)
	}
	if err := os.WriteFile(filepath.Join(state, "identity.key"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(localAgentInventory(data), ", "); got != "state folder present, identity key present" {
		t.Fatalf("with a key: %q", got)
	}
}

// What a container keeps in its bind mounts under Brine's own agent is the
// container's: it is neither captured, so a database file there does not refuse
// the backup, nor restored, while the agent's state beside it still is.
func TestBackupLeavesContainerDataOut(t *testing.T) {
	src, root := fixture(t)
	data := filepath.Join(root, "data")
	stacks := filepath.Join(data, "local-agent", "stacks", "app", "pgdata")
	must(t, os.MkdirAll(stacks, 0o700))
	must(t, os.WriteFile(filepath.Join(stacks, "base.db"), []byte("rows"), 0o600))
	must(t, os.MkdirAll(filepath.Join(data, "local-agent", "state"), 0o700))
	must(t, os.WriteFile(filepath.Join(data, "local-agent", "state", "journal"), []byte("j"), 0o600))
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	target := filepath.Join(root, "restored")
	_, _, err = Restore(filepath.Join(destination, name), target)
	must(t, err)
	if _, err := os.Stat(filepath.Join(target, "data", "local-agent", "state", "journal")); err != nil {
		t.Fatalf("the agent's state was left out: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(target, "data", "local-agent", "stacks")); !os.IsNotExist(err) {
		t.Fatalf("container data was captured: %v", err)
	}
}

// The agent's copy of a project is that project's files: a database file it
// tracks is captured, as in the stack's own folder. An upload that is only half
// there is not.
func TestProjectCopiesAreCapturedLikeStackFiles(t *testing.T) {
	src, root := fixture(t)
	copies := filepath.Join(src.Dirs[0].Path, "local-agent", "snapshots")
	must(t, os.MkdirAll(filepath.Join(copies, "demo", "abc"), 0700))
	must(t, os.MkdirAll(filepath.Join(copies, ".incoming", "unpack-1"), 0700))
	must(t, os.WriteFile(filepath.Join(copies, "demo", "abc", "seed.db"), []byte("seed"), 0600))
	must(t, os.WriteFile(filepath.Join(copies, ".incoming", "unpack-1", "half"), []byte("half"), 0600))
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	kept := filepath.Join(destination, name, "files", "data", "local-agent", "snapshots")
	got, err := os.ReadFile(filepath.Join(kept, "demo", "abc", "seed.db"))
	must(t, err)
	if string(got) != "seed" {
		t.Fatal(string(got))
	}
	if _, err := os.Lstat(filepath.Join(kept, ".incoming")); !os.IsNotExist(err) {
		t.Fatal("half an upload was captured", err)
	}
	// A database anywhere else is still refused.
	must(t, os.WriteFile(filepath.Join(src.Dirs[0].Path, "local-agent", "other.db"), []byte("x"), 0600))
	if _, err := Take(context.Background(), destination, src); err == nil {
		t.Fatal("an unowned database was captured")
	}
}

// The Pkl Brine unpacks from itself is not its state.
func TestBackupLeavesUnpackedPklOut(t *testing.T) {
	src, root := fixture(t)
	unpacked := filepath.Join(src.Dirs[0].Path, "pkl", "0.31.1")
	must(t, os.MkdirAll(unpacked, 0o755))
	must(t, os.WriteFile(filepath.Join(unpacked, "pkl"), []byte("program"), 0o755))
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	if _, err := os.Lstat(filepath.Join(destination, name, "files", "data", "pkl")); !os.IsNotExist(err) {
		t.Fatal("Pkl was captured", err)
	}
}

// What agents proposed is left out, and so are the MCP server's settings: a
// restored Brine has it off.
func TestBackupLeavesAgentsOut(t *testing.T) {
	src, root := fixture(t)
	data := filepath.Join(root, "data")
	must(t, os.MkdirAll(filepath.Join(data, "drafts"), 0o700))
	must(t, os.WriteFile(filepath.Join(data, "drafts", strings.Repeat("a", 32)+".json"), []byte("{}"), 0o600))
	must(t, os.WriteFile(filepath.Join(data, "agents.json"), []byte(`{"version":1,"on":true,"tools":[]}`), 0o600))
	must(t, os.WriteFile(filepath.Join(data, "files.json"), []byte(`{"version":1,"on":true,"max_bytes":1,"hosts":[]}`), 0o600))
	must(t, os.WriteFile(filepath.Join(data, ".agents-1"), []byte("half"), 0o600))
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	target := filepath.Join(root, "restored")
	_, _, err = Restore(filepath.Join(destination, name), target)
	must(t, err)
	for _, left := range []string{"drafts", "agents.json", ".agents-1", "files.json"} {
		if _, err := os.Lstat(filepath.Join(target, "data", left)); !os.IsNotExist(err) {
			t.Errorf("%s was captured: %v", left, err)
		}
	}
}

// The provider connections' credential file is never captured; the non-secret
// part is, so a restore shows the connection as needing its credential again.
func TestBackupLeavesProviderCredentialsOut(t *testing.T) {
	src, root := fixture(t)
	data := filepath.Join(root, "data")
	must(t, os.WriteFile(filepath.Join(data, "provider-connections.json"), []byte(`[{"id":"vault","kind":"vault","endpoint":"https://vault.example","mount":"kv","path_prefix":"app"}]`), 0600))
	must(t, os.WriteFile(filepath.Join(data, "provider-credentials.json"), []byte(`[{"id":"vault","token":"synthetic-token"}]`), 0600))
	must(t, os.WriteFile(filepath.Join(data, ".provider-credentials-1"), []byte("half"), 0600))
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	target := filepath.Join(root, "restored")
	_, _, err = Restore(filepath.Join(destination, name), target)
	must(t, err)
	if _, err := os.Stat(filepath.Join(target, "data", "provider-connections.json")); err != nil {
		t.Fatal("the non-secret connections were not restored", err)
	}
	for _, left := range []string{"provider-credentials.json", ".provider-credentials-1"} {
		if _, err := os.Lstat(filepath.Join(target, "data", left)); !os.IsNotExist(err) {
			t.Errorf("%s was captured: %v", left, err)
		}
	}
}

func every(interval time.Duration) func() (time.Duration, <-chan struct{}) {
	return func() (time.Duration, <-chan struct{}) { return interval, nil }
}

// The folder backups go to unless another is named is in the data folder. No
// snapshot holds it, whether or not it is where this one goes.
func TestOwnFolderInDataIsAcceptedAndLeftOut(t *testing.T) {
	src, root := fixture(t)
	own := filepath.Join(src.Dirs[0].Path, "backups")
	first, err := Take(context.Background(), own, src)
	must(t, err)
	for _, destination := range []string{own, filepath.Join(root, "elsewhere")} {
		taken, err := Take(context.Background(), destination, src)
		must(t, err)
		if _, err := os.Lstat(filepath.Join(destination, taken, filesName, "data", "backups")); !os.IsNotExist(err) {
			t.Fatal("a snapshot holds the backups", first, err)
		}
	}
}
