package web

import (
	"strconv"

	"github.com/umayr/brine/dill/host"
)

// jobDialog is the job-dialog partial: what a deploy asks while jobs that it is
// in the way of run.
type jobDialog struct {
	Title, Replaces string
	Jobs            []jobDialogJob
	// Restart is whether the jobs may be stopped and started again.
	Restart bool
}

type jobDialogJob struct {
	Name, Usual string
	Started     hostStamp
}

// newJobDialog is the dialog for jobs that run, of which there is at least one.
// A job that a deploy waits for is never restarted, so that one among them
// leaves no restart to offer.
func newJobDialog(running []StackJob) jobDialog {
	d := jobDialog{Title: strconv.Itoa(len(running)) + " jobs are running", Replaces: "This deploy replaces what they use.", Restart: true}
	if len(running) == 1 {
		d.Title, d.Replaces = running[0].Name+" is running", "This deploy replaces what it uses."
	}
	for _, job := range running {
		j := jobDialogJob{Name: job.Name, Usual: jobLength(job.Usual)}
		if job.Current != nil {
			j.Started = timeStamp(job.Current.Started)
		}
		d.Restart = d.Restart && job.OnDeploy != host.JobWait
		d.Jobs = append(d.Jobs, j)
	}
	return d
}
