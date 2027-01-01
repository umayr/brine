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

// notNowAsked is what the "not now" dialog says (ui.js): who said no, and the
// action that goes ahead anyway.
type notNowAsked struct {
	Title string      `json:"title"`
	Apps  []notNowApp `json:"apps"`
	Do    string      `json:"do"`
}

type notNowApp struct {
	Service string `json:"service"`
	// Line is the app's own text.
	Line string `json:"line"`
}

// newNotNowAsked is the dialog of a refusal over a "not now", or nil where
// nobody is named to go ahead over.
func newNotNowAsked(asked []hostdeploy.NotNow, do string) *notNowAsked {
	if len(asked) == 0 {
		return nil
	}
	d := &notNowAsked{Title: hostdeploy.NotNowTitle(asked), Do: do}
	for _, n := range asked {
		line := n.Words()
		if n.Failed && len(asked) == 1 {
			line = "" // the title says it
		}
		d.Apps = append(d.Apps, notNowApp{Service: n.Service, Line: line})
	}
	return d
}

// anywayVerb is what the button that goes ahead with rec's request does.
func anywayVerb(rec *hostdeploy.Record) string {
	switch {
	case rec.GoBack != "":
		return "Go back"
	case len(rec.Restores()) > 0:
		return "Restore"
	case rec.ActionName() == hostdeploy.ActionSave:
		return "Save"
	}
	return actionLabel(rec.ActionName())
}
