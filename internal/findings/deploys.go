package findings

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// Deploy is one deploy record of the host that deploys Stack, a "host/name".
type Deploy struct {
	Stack, HostName string
	Record          *hostdeploy.Record
}

// DeployFinding is the finding for a stack whose newest deploy record did not
// end cleanly, with the host's own words. A request still waiting for an answer
// within the timeout, a success and a fenced request (nothing ran) are none.
func DeployFinding(d Deploy, now time.Time, pendingAfter time.Duration) (Finding, bool) {
	r := d.Record
	about := of(d.Stack)
	about.HostName, about.StackID = d.HostName, r.StackID
	about.Job, _ = r.Job()
	out := Finding{Subject: about, Since: r.UpdatedAt, SinceIs: Happened, Request: r.RequestID, Backup: r.Actor == deploys.BackupActor, Occurrence: once(r.RequestID)}
	switch r.Outcome {
	case hostdeploy.OutcomeSucceeded:
		return out, false
	case "", hostdeploy.OutcomeRunning:
		if r.Fenced || now.Sub(d.Record.Sent()) <= pendingAfter {
			return out, false
		}
		out.Kind, out.Severity, out.Since = DeployUnknown, Unknown, d.Record.Sent()
		out.Reason = "No outcome was received from " + d.HostName + ". Open the stack's history to ask again before retrying."
	case hostdeploy.OutcomeUnknown:
		out.Kind, out.Severity, out.Reason = DeployUnknown, Unknown, OutcomeReason(r)
		if out.Acknowledged = r.Acknowledged; out.Acknowledged {
			out.Reason += " The outcome was acknowledged."
		}
	default:
		// A "not now" changed nothing.
		if r.Fenced || r.NotNowDeclined() != nil {
			return out, false
		}
		out.Kind, out.Severity, out.Reason = DeployFailed, Err, OutcomeReason(r)
		if r.Outcome == hostdeploy.OutcomeCancelled {
			out.Kind = DeployCancelled
		}
	}
	out.Word = OutcomeWords(r)
	return out, true
}

// saveKey marks a stack's saves of its data apart from its deploys and jobs,
// those of other services apart from each other. No job's name has a NUL.
const saveKey = "\x00\x00save"

// latestDeploys is each stack's newest record, and each of its jobs', by the
// stack's "host/name", for a job followed by a NUL and its name, and for a save
// of some services by their names. Neither a job nor a save is a deploy: none
// hides another's failure.
func (j *judging) latestDeploys() map[string]Deploy {
	latest := map[string]Deploy{}
	for _, d := range j.Deploys {
		// A scheduled start or save that did not happen is told as overdue, if it
		// is told at all: it may have been asked again since. A save that failed
		// is one that ran.
		job, _ := d.Record.Job()
		save := d.Record.ActionName() == hostdeploy.ActionSave
		if d.Record.Scheduled && (d.Record.Outcome == hostdeploy.OutcomeDeclined || d.Record.Outcome == hostdeploy.OutcomeFailed && !save) {
			continue
		}
		// Nor does a "not now" hide the failure before it.
		if d.Record.NotNowDeclined() != nil {
			continue
		}
		key := d.Stack
		switch {
		case job != "":
			key += "\x00" + job
		case save:
			// One under way says nothing yet of the one that failed before it.
			if (d.Record.Outcome == "" || d.Record.Outcome == hostdeploy.OutcomeRunning) && !d.Record.Fenced && j.now.Sub(d.Record.Sent()) <= j.PendingAfter {
				continue
			}
			key += saveKey + strings.Join(d.Record.SavedNames(), "\x00")
		}
		if cur, ok := latest[key]; !ok || d.Record.Sent().After(cur.Record.Sent()) {
			latest[key] = d
		}
	}
	return latest
}

// jobSucceeded is when the backup job of the stack at "host/name" last did, as
// far as its runs were read, or zero.
func (j *judging) jobSucceeded(stack string) time.Time {
	if job := j.runs[stack].Job(j.backupJobs[stack]); job != nil {
		return job.Succeeded
	}
	return time.Time{}
}

// saveIsOver reports whether a save that did not succeed needs no word: every
// service of it has been saved since, or the stack as deployed since has no
// snapshot block, or it failed for a run's backup and the stack's backup job has
// succeeded since.
func (j *judging) saveIsOver(d Deploy) bool {
	sent := d.Record.Sent()
	switch d.Record.Outcome {
	case hostdeploy.OutcomeFailed, hostdeploy.OutcomeDeclined, hostdeploy.OutcomeCancelled:
		if d.Record.Actor == deploys.BackupActor && j.jobSucceeded(d.Stack).After(sent) {
			return true
		}
	}
	var saved []*hostdeploy.Record
	var deployed *hostdeploy.Record
	for _, other := range j.Deploys {
		r := other.Record
		switch {
		case other.Stack != d.Stack || !r.Sent().After(sent):
		case r.ActionName() == hostdeploy.ActionSave && r.Outcome == hostdeploy.OutcomeSucceeded:
			saved = append(saved, r)
		case hostdeploy.IsDeploy(r.ActionName()) && r.Succeeded() && (deployed == nil || r.Sent().After(deployed.Sent())):
			deployed = r
		}
	}
	if deployed != nil {
		// A plan that cannot be read says nothing of the recipe.
		plan, err := hostdeploy.PlanOf(deployed)
		if err == nil && plan.GetImages() != nil && !slices.ContainsFunc(plan.GetImages().GetItems(), func(i *agentapi.PlannedImage) bool { return len(i.GetSnapshots()) > 0 }) {
			return true
		}
	}
	covers := func(service string) bool {
		return slices.ContainsFunc(saved, func(r *hostdeploy.Record) bool {
			named := r.SavedNames()
			return len(named) == 0 || service != "" && slices.Contains(named, service)
		})
	}
	services := d.Record.SavedNames()
	if len(services) == 0 {
		// A save of everything is over only by another of everything.
		return covers("")
	}
	return !slices.ContainsFunc(services, func(service string) bool { return !covers(service) })
}

func (j *judging) deployFindings(latest map[string]Deploy) []Finding {
	var out []Finding
	for _, key := range slices.Sorted(maps.Keys(latest)) {
		d := latest[key]
		job, _ := d.Record.Job()
		if job != "" && (j.toldJobs[key] || ranSince(d.Record, j.runs[d.Stack].Job(job))) {
			continue
		}
		save := d.Record.ActionName() == hostdeploy.ActionSave
		if save && j.saveIsOver(d) {
			continue
		}
		if f, ok := DeployFinding(d, j.now, j.PendingAfter); ok {
			// The stack's backup job has succeeded since a run's backup ran a job,
			// whose container is left.
			if f.Kind == DeployFailed && f.Backup && job != "" && j.jobSucceeded(d.Stack).After(d.Record.Sent()) {
				j.toldJobs[key] = true
				continue
			}
			if services := d.Record.SavedNames(); len(services) > 0 {
				f.Reason += " Save of " + strings.Join(services, ", ") + "."
				if len(services) == 1 {
					f.Subject.Service = services[0]
				}
			}
			f.Reason += " Sent by " + d.Record.Actor + " to " + d.HostName + "."
			if d.Record.ActionName() == hostdeploy.ActionJobStart {
				f.Run = d.Record.RequestID
			}
			out = append(out, f)
			j.toldJobs[key] = true
		}
	}
	if j.DeploysRead == Failed {
		out = append(out, Finding{Kind: DeployRecordsUnavailable, Severity: Unknown, Word: "Unavailable",
			Reason:  "Recorded deploy outcomes could not be read, so none can be assumed fine.",
			Subject: Subject{Name: "Deploy records"}, Since: j.now, SinceIs: Judged})
	}
	return out
}

// Noted is what the host of one stack last said is unknown.
type Noted struct {
	Stack, HostName, Host string
	Born                  time.Time
	Noted                 hostdeploy.Noted
}

// byStack is each stack's records, and the name of the host that deploys it.
func byStack(deployed []Deploy) (records map[string][]*hostdeploy.Record, hostNames map[string]string) {
	records, hostNames = map[string][]*hostdeploy.Record{}, map[string]string{}
	for _, d := range deployed {
		records[d.Stack] = append(records[d.Stack], d.Record)
		hostNames[d.Stack] = d.HostName
	}
	return records, hostNames
}

// unknownData is a finding for each service a restore left with unknown data,
// by the records or by what the host said: the service is down until someone
// chooses a way on.
func (j *judging) unknownData() []Finding {
	records, hostNames := byStack(j.Deploys)
	unknown := map[string][]hostdeploy.Unknown{}
	for stack, list := range records {
		unknown[stack] = hostdeploy.DataUnknown(list, list[0].Host)
	}
	for _, n := range j.Noted {
		unknown[n.Stack] = n.Noted.With(unknown[n.Stack], records[n.Stack], n.Host, n.Born)
		hostNames[n.Stack] = n.HostName
	}
	var out []Finding
	for _, stack := range slices.Sorted(maps.Keys(unknown)) {
		for _, u := range unknown[stack] {
			cause, at := unknownCause(u), unknownSince(records[stack], u)
			if u.FromHost {
				cause = "The host says a restore left its data unknown, and Brine has no record of that restore."
			}
			if u.MayBeWriting {
				cause += " The restore command may still be writing."
			}
			about := of(stack)
			about.HostName, about.Service = hostNames[stack], u.Service
			out = append(out, Finding{Kind: DataUnknown, Severity: Err, Word: "Data unknown: " + u.Service + " is down",
				Reason: cause + " Open the stack to choose a way on.", Subject: about, Since: at, SinceIs: RestoreBegan, Occurrence: once(u.RequestID)})
		}
	}
	return out
}

// stuckRemovals is a finding for each expired snapshot whose removal failed or
// has no known end. The deploy it ran with is not failed by it, so nothing else
// would say so.
func (j *judging) stuckRemovals() []Finding {
	records, hostNames := byStack(j.Deploys)
	var out []Finding
	for _, stack := range slices.Sorted(maps.Keys(records)) {
		for _, x := range hostdeploy.StuckRemovals(records[stack], records[stack][0].Host) {
			about := of(stack)
			about.HostName, about.Service = hostNames[stack], x.Service
			f := Finding{Kind: SnapshotNotDeleted, Severity: Warn, Word: "Expired snapshot of " + x.Service + " not deleted",
				Reason:  "Deleting snapshot " + x.ID + " failed, and it can no longer be restored. A later deploy that deletes expired snapshots tries again.",
				Subject: about, Since: x.At, SinceIs: DeployBegan, Occurrence: once(x.ID)}
			if x.State == "remove_unknown" {
				f.Kind, f.Severity, f.Word = SnapshotRemovalUnknown, Unknown, "Snapshot removal of "+x.Service+" unknown"
				f.Reason = "Whether snapshot " + x.ID + " was deleted is unknown, and its remove command may still be running. The next deploy that saves, restores or removes for " + x.Service + " first stops what is left of it."
			}
			out = append(out, f)
		}
	}
	return out
}

func unknownCause(u hostdeploy.Unknown) string {
	if u.RequestID == "" {
		return "A restore left its data unknown."
	}
	return fmt.Sprintf("Restore request %.8s did not finish, so its data is unknown.", u.RequestID)
}

func unknownSince(records []*hostdeploy.Record, u hostdeploy.Unknown) time.Time {
	for _, r := range records {
		if r.RequestID == u.RequestID {
			return r.CreatedAt
		}
	}
	return time.Time{}
}

// lastNoCounts is how long a "not now" says that automatic work is still being
// told no, where none waits: a rule asks once a day in its window.
const lastNoCounts = 25 * time.Hour

// notNowFindings says of each stack that its automatic work has been told not
// now for a day, with nothing gone ahead since, and still is: work waits, or it
// was told so lately. The words a service said are left out, as a finding is
// told in alerts.
func (j *judging) notNowFindings() []Finding {
	records := map[string][]*hostdeploy.Record{}
	about := map[string]Deploy{}
	for _, d := range j.Deploys {
		records[d.Stack] = append(records[d.Stack], d.Record)
		about[d.Stack] = d
	}
	var out []Finding
	for _, stack := range slices.Sorted(maps.Keys(records)) {
		all := records[stack]
		slices.SortStableFunc(all, func(a, b *hostdeploy.Record) int { return b.Sent().Compare(a.Sent()) })
		r := hostdeploy.NotNowStanding(all, all[0].Host)
		if r == nil || r.NotNowSince.IsZero() || j.now.Sub(r.NotNowSince) < 24*time.Hour || !j.NotNowWaits[stack] && j.now.Sub(r.Sent()) > lastNoCounts {
			continue
		}
		var words string
		switch said := r.NotNow(); len(said) {
		case 0: // the answer that named them was lost
			words = "Apps have said not now for a day"
		case 1:
			words = said[0].Service + " has said not now for a day"
		default:
			words = strconv.Itoa(len(said)) + " apps have said not now for a day"
		}
		subject := of(stack)
		subject.HostName, subject.StackID = about[stack].HostName, r.StackID
		out = append(out, Finding{Kind: NotNowForADay, Severity: Warn, Word: words, Subject: subject,
			Since: r.NotNowSince, SinceIs: Happened, Occurrence: once(r.NotNowSince.UTC().Format(time.RFC3339))})
	}
	return out
}
