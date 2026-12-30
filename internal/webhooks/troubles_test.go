package webhooks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

var (
	blog = Resource{ID: "stack-1", Name: "blog", Kind: "stack"}
	nas  = Resource{ID: "host_1", Name: "nas", Kind: "host"}
	here = Resource{ID: "local"}
)

func engineDown() Trouble {
	return Trouble{Subject: "engine", Of: TroubleEngine, Target: here, After: 5 * time.Minute}
}

func diskFull() Trouble {
	return Trouble{Subject: "disk|1", Of: TroubleDisk, State: "disk 93%", Target: nas}
}

func jobFailed(request, container string) Trouble {
	return Trouble{Subject: "job|stack-1|migrate", Of: TroubleJob, State: "failed", Stack: blog, Target: nas, Job: "migrate", Request: request, Container: container}
}

func backupOverdue() Trouble {
	return Trouble{Subject: "backup|stack-1", Of: TroubleBackup, State: "overdue", Stack: blog, Target: nas, Unless: BackupSubject(blog.ID, nas.ID)}
}

func ownOverdue() Trouble {
	return Trouble{Subject: "backup", Of: TroubleBackup, State: "overdue", Unless: BackupSubject("", "")}
}

// never and always are what over says where nothing, or all, was judged.
func never(string) bool  { return false }
func always(string) bool { return true }

// troubleService names what a trouble is of as the server does.
func troubleService(t *testing.T) (*Service, *fakeReceiver, *time.Time) {
	t.Helper()
	s, f, now := alertService(t)
	s.cfg.NameAlert = nameTroubles
	return s, f, now
}

func nameTroubles(_ context.Context, stack, target Resource) AlertName {
	out := AlertName{Stack: stack.Name, Host: "nas"}
	if stack.ID != "" {
		out.At = "nas/" + stack.Name
	}
	switch target.ID {
	case "local":
		out.Host = "brine-box"
	case "host_1":
		out.HostID = "1"
	case "":
		out.Host = ""
	}
	return out
}

func watch(t *testing.T, s *Service, over func(string) bool, troubles ...Trouble) {
	t.Helper()
	testutil.OK(t, s.WatchTroubles(context.Background(), troubles, over))
}

// told sends what is due and returns the messages of the lines sent since before.
func told(t *testing.T, s *Service, f *fakeReceiver, now *time.Time) []string {
	t.Helper()
	before := len(f.got)
	drain(t, s, now)
	var out []string
	for _, sent := range f.got[before:] {
		var m alertMessage
		testutil.OK(t, json.Unmarshal([]byte(sent.body), &m))
		for _, line := range m.Lines {
			out = append(out, line.Kind+" "+line.Text+" "+strings.TrimPrefix(line.Link, "https://brine.example.com"))
		}
	}
	return out
}

func webhookDestination(t *testing.T, s *Service, change func(*AlertInput)) AlertDestination {
	t.Helper()
	in := AlertInput{Kind: AlertWebhook, Name: "synthetic", Address: "https://alerts.example.com/in", Kinds: []string{"host", "disk_full", "job_failed", "backup_failed"}}
	if change != nil {
		change(&in)
	}
	return addDestination(t, s, in)
}

func wantTold(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("told\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

const (
	saidDisk    = "disk_full nas: disk 93% full. Free up space on the engine's disk. /hosts/1"
	saidJob     = "job_failed blog on nas: job migrate failed. Open the stack's History. /stacks/nas/blog?tab=history"
	saidUnknown = "job_failed blog on nas: job migrate outcome unknown. Check what it changed before running it again. /stacks/nas/blog?tab=history"
	saidOverdue = "backup_failed blog on nas: backup overdue. Open the stack's Backups. /stacks/nas/blog?tab=backups"
	saidMissing = "backup_failed blog on nas: no backup recorded within its limit. Open the stack's Backups. /stacks/nas/blog?tab=backups"
	saidOwn     = "backup_failed Brine's own backup is overdue. Open Settings, Backup. /settings/backup"
	saidDown    = "host brine-box: container engine unavailable for over 5 minutes. Check the engine. /containers?host=local"
	saidBack    = "host brine-box: container engine answers again. /containers?host=local"
)

func TestTroublesAreToldOnceAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "private")
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	open := func() (*Service, *fakeReceiver) {
		s := openService(t, Config{Directory: dir, Now: func() time.Time { return now }, NameAlert: nameTroubles})
		return s, receive(t, s)
	}
	all := []Trouble{diskFull(), jobFailed("r1", "c1"), backupOverdue(), ownOverdue()}
	s, f := open()
	webhookDestination(t, s, nil)
	watch(t, s, never, all...)
	wantTold(t, told(t, s, f, &now), saidDisk, saidJob, saidOverdue, saidOwn)
	watch(t, s, never, all...)
	wantTold(t, told(t, s, f, &now))
	testutil.OK(t, s.Close())
	s, f = open()
	watch(t, s, never, all...)
	wantTold(t, told(t, s, f, &now))
}

// What was not judged changes nothing; what is over is forgotten without a
// message, so that the next time is news.
func TestTroublesEndOnlyWhenJudgedOver(t *testing.T) {
	t.Parallel()
	s, f, now := troubleService(t)
	webhookDestination(t, s, nil)
	all := []Trouble{diskFull(), jobFailed("r1", "c1"), backupOverdue(), ownOverdue()}
	watch(t, s, never, all...)
	told(t, s, f, now)
	watch(t, s, never)
	watch(t, s, never, all...)
	wantTold(t, told(t, s, f, now))
	watch(t, s, always)
	wantTold(t, told(t, s, f, now))
	watch(t, s, never, all...)
	wantTold(t, told(t, s, f, now), saidDisk, saidJob, saidOverdue, saidOwn)

	// Only the one that is over is forgotten.
	watch(t, s, func(subject string) bool { return subject == "disk|1" })
	watch(t, s, never, all...)
	wantTold(t, told(t, s, f, now), saidDisk)
}

func TestEngineIsToldAfterItsGraceAndWhenItIsBack(t *testing.T) {
	t.Parallel()
	s, f, now := troubleService(t)
	webhookDestination(t, s, nil)
	at := *now
	minute := func(n int, over func(string) bool, troubles ...Trouble) []string {
		*now = at.Add(time.Duration(n) * time.Minute)
		watch(t, s, over, troubles...)
		sent := told(t, s, f, now)
		return sent
	}
	// Down for less than the grace, then back: nothing.
	wantTold(t, minute(0, never, engineDown()))
	wantTold(t, minute(4, never, engineDown()))
	wantTold(t, minute(5, always))
	// The time starts again.
	wantTold(t, minute(10, never, engineDown()))
	wantTold(t, minute(14, never, engineDown()))
	wantTold(t, minute(15, never, engineDown()), saidDown)
	// Not judged is not back.
	wantTold(t, minute(16, never))
	wantTold(t, minute(17, never, engineDown()))
	wantTold(t, minute(18, always), saidBack)
	wantTold(t, minute(19, always))
	// Nobody wanting it, no time runs on.
	wantTold(t, minute(20, never, engineDown()))
	s.ForgetTroubles()
	wantTold(t, minute(30, never, engineDown()))
}

func TestARunOfAJobIsToldOnce(t *testing.T) {
	t.Parallel()
	s, f, now := troubleService(t)
	webhookDestination(t, s, nil)
	run := func(request, container string) []string {
		watch(t, s, never, jobFailed(request, container))
		return told(t, s, f, now)
	}
	wantTold(t, run("r1", ""), saidJob)
	wantTold(t, run("r1", "c1")) // its container is read later
	wantTold(t, run("", "c1"))   // its record is removed
	wantTold(t, run("", "c2"), saidJob)
	wantTold(t, run("r2", "c2"))
	// Refused before it made a container: the last one's is still there.
	wantTold(t, run("r3", "c2"), saidJob)

	unknown := jobFailed("r4", "c4")
	unknown.State = "unknown"
	watch(t, s, never, unknown)
	wantTold(t, told(t, s, f, now), saidUnknown)

	// A run that is cancelled, acknowledged or a backup's is never told, also
	// once only its container is left.
	quiet := jobFailed("r5", "c5")
	quiet.Quiet = true
	watch(t, s, never, quiet)
	wantTold(t, told(t, s, f, now))
	wantTold(t, run("", "c5"))
}

func TestABackupToldAsFailedIsNotToldAsOverdue(t *testing.T) {
	t.Parallel()
	s, f, now := troubleService(t)
	webhookDestination(t, s, nil)
	failed := deployEvent("evt-backup", OutcomeFailure, "")
	failed.Action = ActionBackup
	publish(t, s, failed)
	publish(t, s, Event{ID: "evt-own", SchemaVersion: 1, Type: "brine.backup_failed", OccurredAt: *now})
	if got := told(t, s, f, now); len(got) != 2 {
		t.Fatal(got)
	}
	watch(t, s, never, backupOverdue(), ownOverdue())
	wantTold(t, told(t, s, f, now))
	// A success ends the failure, and then being overdue is news.
	succeeded := deployEvent("evt-backup-ok", OutcomeSuccess, "")
	succeeded.Action = ActionBackup
	publish(t, s, succeeded)
	publish(t, s, Event{ID: "evt-own-ok", SchemaVersion: 1, Type: "brine.backup_succeeded", OccurredAt: *now})
	watch(t, s, never, backupOverdue(), ownOverdue())
	wantTold(t, told(t, s, f, now), saidOverdue, saidOwn)

	missing := backupOverdue()
	missing.State = "missing"
	watch(t, s, always)
	watch(t, s, never, missing)
	wantTold(t, told(t, s, f, now), saidMissing)
}

func TestTroublesKeepToADestinationsStacks(t *testing.T) {
	t.Parallel()
	s, f, now := troubleService(t)
	webhookDestination(t, s, func(in *AlertInput) { in.Stacks = []string{"stack-1"} })
	other := jobFailed("r9", "c9")
	other.Subject, other.Job = "job|stack-marker-9d21|marker-job-9d21", "marker-job-9d21"
	other.Stack = Resource{ID: "stack-marker-9d21", Name: "marker-stack-9d21", Kind: "stack"}
	s.cfg.GroupStacks = func(string) ([]string, error) { return nil, nil }
	watch(t, s, never, other, jobFailed("r1", "c1"), backupOverdue(), ownOverdue(), diskFull(), engineDown())
	*now = now.Add(5 * time.Minute)
	watch(t, s, never, other, jobFailed("r1", "c1"), backupOverdue(), ownOverdue(), diskFull(), engineDown())
	wantTold(t, told(t, s, f, now), saidJob, saidOverdue)
	for _, sent := range f.got {
		if strings.Contains(sent.body, "marker") {
			t.Fatal(sent.body)
		}
	}
}

// A destination saved before there were these kinds keeps what it has, and is
// told only of what it chose.
func TestSavedDestinationsKeepTheirKinds(t *testing.T) {
	t.Parallel()
	s, f, now := troubleService(t)
	old := []string{"deploy_failed", "app_broke", "rollback", "host", "backup_failed", "snapshot_failed", "schedule_skipped", "auto_deploy_waiting"}
	webhookDestination(t, s, func(in *AlertInput) { in.Kinds = old })
	watch(t, s, never, jobFailed("r1", "c1"), diskFull(), backupOverdue())
	wantTold(t, told(t, s, f, now), saidOverdue)
	saved, err := s.AlertDestinations(context.Background())
	testutil.OK(t, err)
	if !slices.Equal(saved[0].Kinds, old) {
		t.Fatal(saved[0].Kinds)
	}
	for _, k := range AlertKinds() {
		if (k.ID == "job_failed" || k.ID == "disk_full") && !k.Default {
			t.Fatal("not on for a new destination:", k.ID)
		}
	}
	// Ticked later, what is wrong already is news.
	_, err = s.SaveAlertDestination(context.Background(), AlertInput{ID: saved[0].ID, Name: saved[0].Name, Origin: "https://brine.example.com", Kinds: append(old, "job_failed", "disk_full")})
	testutil.OK(t, err)
	watch(t, s, never, jobFailed("r1", "c1"), diskFull(), backupOverdue())
	wantTold(t, told(t, s, f, now), saidJob, saidDisk)
}

func TestTroublesAreWantedOnlyByTheirKinds(t *testing.T) {
	t.Parallel()
	s, _, _ := troubleService(t)
	wants := func() bool {
		t.Helper()
		got, err := s.WantsTroubles(context.Background())
		testutil.OK(t, err)
		return got
	}
	if wants() {
		t.Fatal("wanted with no destination")
	}
	d := webhookDestination(t, s, func(in *AlertInput) { in.Kinds = []string{"deploy_failed", "app_broke"} })
	if wants() {
		t.Fatal("wanted by none of its kinds")
	}
	_, err := s.SaveAlertDestination(context.Background(), AlertInput{ID: d.ID, Name: d.Name, Kinds: []string{"disk_full"}})
	testutil.OK(t, err)
	if !wants() {
		t.Fatal("not wanted")
	}
}

func TestARunLeadsToTheJobsTab(t *testing.T) {
	t.Parallel()
	s, f, now := troubleService(t)
	webhookDestination(t, s, nil)
	failed, unknown := jobFailed("r1", "c1"), jobFailed("r2", "c2")
	failed.Run, unknown.Run = true, true
	unknown.State, unknown.Subject = "unknown", unknown.Subject+"2"
	watch(t, s, never, failed, unknown)
	wantTold(t, told(t, s, f, now),
		"job_failed blog on nas: job migrate failed. Open the stack's Jobs. /stacks/nas/blog?tab=jobs",
		"job_failed blog on nas: job migrate outcome unknown. Check what it changed before running it again. /stacks/nas/blog?tab=jobs")
}
