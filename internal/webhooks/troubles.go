package webhooks

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Some of what Needs attention lists is alerted of. No event says it: whoever
// judges gives what it finds wrong now, and alert_state keeps what each
// destination was told of. What is wrong is not decided here.

// What a Trouble is of.
const (
	TroubleEngine = "engine" // this machine's container engine
	TroubleDisk   = "disk"
	TroubleJob    = "job"
	TroubleBackup = "backup" // overdue: a stack's, or Brine's own with no stack
	TroubleMissed = "missed" // a job that was not started by its schedule
	// TroubleUnsaved is a service whose data was not saved by its schedule. It is
	// told as a missed job is, under its own subject: it may have a job's name.
	TroubleUnsaved = "unsaved"
)

// troubleAlerts is the kind of alert each is told as, and the state that is
// kept once it was. A job's is which run of it was wrong.
var troubleAlerts = map[string]struct{ kind, state string }{
	TroubleEngine:  {"host", "gone"},
	TroubleDisk:    {"disk_full", "full"},
	TroubleJob:     {"job_failed", ""},
	TroubleBackup:  {"backup_failed", "overdue"},
	TroubleMissed:  {"job_overdue", "overdue"},
	TroubleUnsaved: {"job_overdue", "overdue"},
}

// Trouble is one thing that is wrong now.
type Trouble struct {
	// Subject names it, the same for as long as it is the same trouble.
	Subject string
	Of      string
	// State is what a message says of it: of a job "failed" or "unknown", of a
	// backup "overdue" or "missing", of a disk how full it is, and of a missed
	// job the time, such as "07:40" or "yesterday 07:40".
	State         string
	Stack, Target Resource
	Job           string
	// Service is the one of an unsaved.
	Service string
	// Why is the fixed words of why a job was not started again.
	Why string
	// Run is set where the host has a record of the run, which the Jobs tab shows.
	Run bool
	// LeftAt is when a run ended whose container is gone, and zero for every
	// other trouble. One from before runs were judged here is not told: it may
	// have been told by its container, and forgotten when that was removed.
	LeftAt time.Time
	// Request and Container are the run of a job, each as far as it is known.
	Request, Container string
	// Quiet is remembered as told and never told, as a cancelled run is.
	Quiet bool
	// After is how long it lasts before it is told.
	After time.Duration
	// Unless is the subject of another alert that, while it stands, told this.
	Unless string
}

// troublePrefix starts the subjects of troubles in alert_state, and
// runsSinceSubject is that of runsSince.
const (
	troublePrefix    = "found|"
	runsSinceSubject = "runs-since"
)

// BackupSubject is that of the alert of a failed backup of a stack on a target,
// or of Brine's own with neither.
func BackupSubject(stackID, targetID string) string {
	if stackID == "" {
		return "brine-backup"
	}
	return "backup|" + stackID + "|" + targetID
}

// jobRun is a run of a job.
type jobRun struct{ request, container string }

// after is what to keep of the run where was was kept, and whether it is
// another run. Its record may be removed and its container read later, so only
// what is known of both runs tells them apart.
func (r jobRun) after(was string) (keep string, another bool) {
	request, container, _ := strings.Cut(was, " ")
	differs := func(a, b string) bool { return a != "" && b != "" && a != b }
	if was == "" || differs(request, r.request) || differs(container, r.container) {
		return r.request + " " + r.container, true
	}
	return cmp.Or(r.request, request) + " " + cmp.Or(r.container, container), false
}

func (t Trouble) change() alertChange {
	a := troubleAlerts[t.Of]
	c := alertChange{kinds: []string{a.kind}, subject: troublePrefix + t.Subject, state: a.state, quiet: t.Quiet, unless: t.Unless,
		item: alertItem{Type: "found." + t.Of, State: t.State, Stack: t.Stack, Target: t.Target, Job: t.Job, Why: t.Why, Run: t.Run}}
	if t.Service != "" {
		c.item.Services = []string{t.Service}
	}
	if t.Of == TroubleJob {
		c.run = &jobRun{t.Request, t.Container}
	}
	return c
}

// WantsTroubles reports whether a destination wants a kind of alert that a
// Trouble is told as.
func (s *alerts) WantsTroubles(ctx context.Context) (bool, error) {
	all, e := s.destinations(ctx, s.db)
	return slices.ContainsFunc(all, func(d savedDestination) bool {
		for _, a := range troubleAlerts {
			if !d.Broken && slices.Contains(d.Kinds, a.kind) {
				return true
			}
		}
		return false
	}), e
}

// ForgetTroubles starts the times of what has to last again.
func (s *alerts) ForgetTroubles() {
	s.troubles.Lock()
	defer s.troubles.Unlock()
	s.since = nil
}

// WatchTroubles takes what is wrong now and tells each destination what is news
// to it. over says of a subject that is not among troubles whether it was judged
// and is well, or gone; of the others nothing changes.
func (s *alerts) WatchTroubles(ctx context.Context, troubles []Trouble, over func(subject string) bool) error {
	s.troubles.Lock()
	defer s.troubles.Unlock()
	now, since := s.now(), map[string]time.Time{}
	present := map[string]bool{}
	var due []Trouble
	for _, t := range troubles {
		present[t.Subject] = true
		if t.After > 0 {
			first, ok := s.since[t.Subject]
			if !ok {
				first = now
			}
			since[t.Subject] = first
			if now.Sub(first) < t.After {
				continue
			}
		}
		due = append(due, t)
	}
	for subject, first := range s.since {
		if !present[subject] && !over(subject) {
			since[subject] = first
		}
	}
	s.since = since
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		all, e := s.destinations(ctx, tx)
		if e != nil {
			return e
		}
		runsSince, e := s.runsSince(ctx, tx)
		if e != nil {
			return e
		}
		for i := range due {
			due[i].Quiet = due[i].Quiet || !due[i].LeftAt.IsZero() && due[i].LeftAt.Before(runsSince)
		}
		for _, d := range all {
			if d.Broken {
				continue
			}
			if e := s.endTroubles(ctx, tx, d.AlertDestination, present, over); e != nil {
				return e
			}
			for _, t := range due {
				if e := s.alertOne(ctx, tx, d.AlertDestination, t.change()); e != nil {
					return e
				}
			}
		}
		return nil
	})
	if e != nil && ctx.Err() == nil {
		s.alertLost()
	}
	return e
}

// runsSince is when troubles were first judged by the runs of jobs, kept under
// no destination.
func (s *alerts) runsSince(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var kept string
	if e := ifAny(one(ctx, tx, "SELECT state FROM alert_state WHERE destination='' AND subject=?", runsSinceSubject).into(&kept)); e != nil {
		return time.Time{}, e
	}
	if at, err := strconv.ParseInt(kept, 10, 64); err == nil {
		return time.UnixMilli(at), nil
	}
	now := s.now()
	return now, write(ctx, tx, keepState, "", runsSinceSubject, strconv.FormatInt(encodeTime(now), 10))
}

// endTroubles forgets what d was told of that is over. Only the engine is said
// to be back.
func (s *alerts) endTroubles(ctx context.Context, tx *sql.Tx, d AlertDestination, present map[string]bool, over func(string) bool) error {
	subjects, e := all(ctx, tx, func(v *string) []any { return []any{v} }, "SELECT subject FROM alert_state WHERE destination=? AND substr(subject,1,?)=?", d.ID, len(troublePrefix), troublePrefix)
	if e != nil {
		return e
	}
	for _, subject := range subjects {
		name := strings.TrimPrefix(subject, troublePrefix)
		if present[name] || !over(name) {
			continue
		}
		if name == TroubleEngine {
			back := Trouble{Subject: name, Of: TroubleEngine, State: "back", Target: Resource{ID: "local"}}.change()
			back.state, back.back = "", true
			if e := s.alertOne(ctx, tx, d, back); e != nil {
				return e
			}
		}
		if e := write(ctx, tx, forgetState, d.ID, subject); e != nil {
			return e
		}
	}
	return nil
}
