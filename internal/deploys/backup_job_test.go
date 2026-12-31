package deploys

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// The backup job is a backup while it has a schedule that is not paused, and
// where the schedules cannot be read, which is never a reason to say it is none.
func TestTheBackupJobsSchedule(t *testing.T) {
	tt := scheduled(t, monday, quarterly)
	backs := func(job string) bool {
		t.Helper()
		testutil.OK(t, tt.stacks.SetBackupJob("web", job))
		stack, err := tt.stacks.Get("web")
		testutil.OK(t, err)
		return tt.JobRunsSeen([]*store.Stack{stack}, nil)["web"].JobScheduled
	}
	if backs("") || backs("other") || !backs("backup") {
		t.Fatal("only the chosen job that has a schedule")
	}
	testutil.OK(t, tt.PauseJob(t.Context(), "web", "sam", "backup"))
	if backs("backup") {
		t.Fatal("paused")
	}
	testutil.OK(t, tt.ResumeJob(t.Context(), "web", "backup"))
	if !backs("backup") {
		t.Fatal("resumed")
	}
	broken := filepath.Join(t.TempDir(), "job-schedules.json")
	testutil.OK(t, os.WriteFile(broken, []byte("{"), 0o600))
	unread := newTimetable(t, monday, quarterly, func(d *Deps) { d.ScheduleFile = broken })
	testutil.OK(t, unread.stacks.SetBackupJob("web", "backup"))
	stack, err := unread.stacks.Get("web")
	testutil.OK(t, err)
	if !unread.JobRunsSeen([]*store.Stack{stack}, nil)["web"].JobScheduled {
		t.Fatal("unreadable schedules say there is none")
	}
}
