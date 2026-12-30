package web

import (
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/internal/hostdeploy"
)

// jobDialog is the job-dialog partial: what a deploy asks while jobs that it is
// in the way of run.
type jobDialog struct {
	Title, Replaces string
	Jobs            []jobDialogJob
	// Count is the number of jobs, which may be less than that of their runs.
	Count int
	// Restart is whether the runs may be stopped. Stop is the word for that:
	// after a stop, down or teardown nothing starts them again.
	Restart bool
	Stop    string
	// Runs are the IDs of the runs shown, which alone may be stopped.
	Runs string
}

type jobDialogJob struct {
	Name, Usual string
	Started     hostStamp
}

// newJobDialog is the dialog for the runs that hold a request of action up, of
// which there is at least one. A job that is never stopped leaves no restart to
// offer.
func newJobDialog(runs []hostdeploy.HeldRun, action hostdeploy.Action) jobDialog {
	d := jobDialog{Restart: true, Stop: "Restart"}
	var names, ids []string
	for _, run := range runs {
		j := jobDialogJob{Name: run.Job, Usual: jobLength(run.Usual)}
		if !run.Started.IsZero() {
			j.Started = timeStamp(run.Started)
		}
		if !slices.Contains(names, run.Job) {
			names = append(names, run.Job)
		}
		ids = append(ids, run.ID)
		d.Restart = d.Restart && run.CanStop()
		d.Jobs = append(d.Jobs, j)
	}
	d.Count, d.Runs = len(names), strings.Join(ids, " ")
	does, uses := "This deploy replaces", "it uses."
	switch action {
	case hostdeploy.ActionUpdate:
		does = "This update replaces"
	case hostdeploy.ActionRestart:
		does = "This restart stops"
	case hostdeploy.ActionStop:
		does, d.Stop = "This stops", "Stop"
	case hostdeploy.ActionDown, hostdeploy.ActionTeardown:
		does, d.Stop = "This removes", "Stop"
	}
	d.Title = strconv.Itoa(d.Count) + " jobs are running"
	if d.Count == 1 {
		d.Title = names[0] + " is running"
	} else {
		uses = "they use."
	}
	d.Replaces = does + " what " + uses
	return d
}
