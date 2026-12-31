package findings

// What the runs of jobs say. The host's record of a run is what counts for it:
// its container, and the record of its start, only for what has no run.

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// ran reports whether a run has said something of its job. One that waits, or
// that was stopped before it started, has not.
func ran(r *host.JobRunRecord) bool {
	switch r.State {
	case host.JobRunRunning, host.JobRunSucceeded, host.JobRunFailed, host.JobRunUnknown:
		return true
	}
	return !r.Started.IsZero()
}

// ranSince reports whether the job's runs say what the record of a job would:
// one of them is the record's own start, or ran after it was sent.
func ranSince(rec *hostdeploy.Record, job *host.JobStatus) bool {
	if job == nil {
		return false
	}
	for _, r := range []*host.JobRunRecord{job.Current, job.Last} {
		switch {
		case r == nil:
		case rec.ActionName() == hostdeploy.ActionJobStart && r.ID == rec.RequestID, r.Asked.After(rec.Sent()) && ran(r):
			return true
		}
	}
	return job.Succeeded.After(rec.Sent())
}

// jobSubject is what a finding of a job's run is about.
func (j *judging) jobSubject(at, job string) Subject {
	about := of(at)
	about.Job, about.HostName = job, j.LocalName
	about.Host = hostdeploy.LocalHost
	for _, s := range j.Stacks {
		if s.Host != "" && j.at(s.Host, s.Name) == at {
			about.Host, about.HostName = s.Host, ""
			if i := slices.IndexFunc(j.Hosts, func(h hosts.Host) bool { return h.ID == s.Host }); i >= 0 {
				about.HostName = j.Hosts[i].Name
			}
		}
	}
	return about
}

// containerThere is the ID where the run's container was listed, or empty.
func (j *judging) containerThere(on, id string) string {
	containers := j.Containers
	if on != hostdeploy.LocalHost {
		containers = j.HostContainers[on].Containers
	}
	if slices.ContainsFunc(containers, func(c engine.ContainerInfo) bool { return c.ID == id }) {
		return id
	}
	return ""
}

// runFindings is a finding for each job whose last run failed or has no known
// end, unless a run of it has started since.
func (j *judging) runFindings() []Finding {
	var out []Finding
	for _, at := range slices.Sorted(maps.Keys(j.runs)) {
		for _, job := range j.runs[at].Jobs {
			key := at + "\x00" + job.Name
			if c := job.Current; c != nil && ran(c) || j.toldJobs[key] {
				continue
			}
			r := job.Last
			// Nobody can run a job again that the recipe no longer has.
			if r == nil || job.Removed || r.State != host.JobRunFailed && r.State != host.JobRunUnknown {
				continue
			}
			f := Finding{Kind: JobFailed, Severity: Err, Word: "Job failed", Reason: RunWords(*r), Subject: j.jobSubject(at, job.Name),
				Since: r.Ended, SinceIs: Ended, Run: r.ID, Occurrence: once(r.ID)}
			if r.State == host.JobRunUnknown {
				f.Kind, f.Severity, f.Word = JobUnknown, Unknown, "Job outcome unknown"
			}
			if f.Since.IsZero() {
				f.Since, f.SinceIs = r.Asked, Happened
			}
			f.Subject.Container = j.containerThere(f.Subject.Host, r.Container)
			out = append(out, f)
			j.toldJobs[key] = true
		}
	}
	return out
}

// overdueFindings is a finding for each job and save that missed a time of its
// schedule, until a scheduled run of it starts, or the data is saved. That a time
// was missed says nothing of the last run, so it is said beside what that run
// says.
func (j *judging) overdueFindings() []Finding {
	var out []Finding
	for _, at := range slices.Sorted(maps.Keys(j.runs)) {
		add := func(about Subject, missed deploys.Overdue, what string, words ...map[string]string) {
			// A host that is away is told of as that.
			if slices.ContainsFunc(j.Hosts, func(h hosts.Host) bool { return h.ID == about.Host && !h.Connected }) {
				return
			}
			why := Sentence(strings.ReplaceAll(missed.Why, "_", " ")) + "."
			for _, of := range slices.Backward(words) {
				why = cmp.Or(of[missed.Why], why)
			}
			out = append(out, Finding{Kind: JobOverdue, Severity: Warn, Word: "Missed " + PastTime(missed.At, j.now),
				Reason: what + " " + why, Subject: about, Since: missed.At, SinceIs: Happened,
				Occurrence: once(missed.At.UTC().Format(time.RFC3339))})
		}
		overdue, unsaved := j.runs[at].Overdue, j.runs[at].Unsaved
		for _, name := range slices.Sorted(maps.Keys(overdue)) {
			add(j.jobSubject(at, name), overdue[name], "Job "+name+" was not started by its schedule.", overdueSentences, RefusalSentences)
		}
		for _, name := range slices.Sorted(maps.Keys(unsaved)) {
			about := j.jobSubject(at, "")
			about.Service = name
			add(about, unsaved[name], "The data of "+name+" was not saved by its schedule.", unsavedSentences, RefusalSentences, BackupReasons)
		}
	}
	return out
}

// unsavedSentences are overdueSentences of a save.
var unsavedSentences = map[string]string{
	"missed":                     "Nothing could save it in time.",
	"request_unresolved":         "An earlier request on this stack has no final answer.",
	"stack_busy":                 "The stack was busy.",
	"stack_moving":               "The stack was being moved.",
	"schedule_state_unavailable": "What Brine keeps of the schedules cannot be read.",
}

// overdueSentences say why a scheduled time was missed, where no refusal does.
var overdueSentences = map[string]string{
	"missed":                     "Nothing could start it in time.",
	"request_unresolved":         "An earlier start of it has no outcome yet.",
	"schedule_state_unavailable": "What Brine keeps of the job schedules cannot be read.",
}

// notStartedFindings is a finding for each job that a deploy stopped and that
// could not be started again, until it starts or its mark is gone.
func (j *judging) notStartedFindings() []Finding {
	var out []Finding
	for _, at := range slices.Sorted(maps.Keys(j.runs)) {
		runs := j.runs[at]
		for _, name := range slices.Sorted(maps.Keys(runs.NotStarted)) {
			job := runs.Job(name)
			due := deploys.AwaitsStart(job)
			// An answer that is not of now cannot say that the mark is gone.
			if runs.Current && !due {
				continue
			}
			why := runs.NotStarted[name]
			f := Finding{Kind: JobNotStarted, Severity: Err, Word: "Job " + name + " not started again",
				Reason:  cmp.Or(RefusalSentences[why], Sentence(strings.ReplaceAll(why, "_", " "))+"."),
				Subject: j.jobSubject(at, name), Since: j.now, SinceIs: Judged}
			// The run that the deploy stopped, also while the answer is not of now.
			if job != nil && job.Last != nil {
				f.Occurrence = once(job.Last.ID)
			}
			if due {
				f.Run = job.Last.ID
				if !job.Last.Ended.IsZero() {
					f.Since, f.SinceIs = job.Last.Ended, Ended
				}
			}
			out = append(out, f)
			j.toldJobs[at+"\x00"+name] = true
		}
	}
	return out
}
