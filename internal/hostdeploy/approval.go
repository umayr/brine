package hostdeploy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// A stack can need a second person: whoever applies a plan must not be whoever
// planned it. Apply is where that is checked, for every caller.

// ApprovalExpiry is how long a plan waits for its second person.
const ApprovalExpiry = 7 * 24 * time.Hour

// AutomaticPlanner is Record.PlannedBy of a plan Brine made on its own, for a
// Git deploy or a trigger. It counts as planned by everyone who changed what it
// reads since the last approved deploy; anyone else may approve it.
const AutomaticPlanner = "automatic"

// ErrNeedsApproval is a plan that waits for another person. Nothing was sent
// and the plan stays.
var ErrNeedsApproval = Named("waiting_for_approval", NewNotSent("waiting for approval"))

var (
	ErrOwnPlan     = fmt.Errorf("%w: you planned this, so another person has to approve it", ErrNeedsApproval)
	ErrOwnSource   = fmt.Errorf("%w: you changed this stack since its last approved deploy, so another person has to approve it", ErrNeedsApproval)
	ErrTokenCannot = fmt.Errorf("%w: a token cannot approve; a person has to, signed in", ErrNeedsApproval)
	ErrAutoCannot  = fmt.Errorf("%w: a person has to approve it", ErrNeedsApproval)
	ErrPlanExpired = fmt.Errorf("%w: this plan waited more than 7 days; plan again", ErrNeedsApproval)
	ErrNoPlanner   = fmt.Errorf("%w: this plan does not say who made it; plan again", ErrNeedsApproval)
	// The plan that is approved is the plan of what the stack is now.
	ErrFilesChanged    = NamedForAPI("files_changed", NewNotSent("the stack's files changed since this was planned; plan again"))
	ErrBindingsChanged = NamedForAPI("bindings_changed", NewNotSent("the stack's secret bindings changed since this was planned; plan again"))
	ErrApprovalOff     = Named("approval_turned_off", NewNotSent("needing a second person was turned off after this was planned; plan again"))
	ErrBackupWaits     = Named("backup_source_not_approved", NewNotSent("the backup was skipped: the stack's files or variables are not those last approved and deployed"))
	// ErrDeployedChanged is ErrBackupWaits for a job started as last deployed.
	ErrDeployedChanged = Named("deployed_source_changed", NewNotSent("the last deploy changed since this was planned, or nobody approved it; deploy the stack"))
	ErrBackupChanged   = NewNotSent("the backup schedule names another job than when this was planned, so plan again")
	errApprovalUnread  = NewNotSent("whether this stack needs a second person cannot be read")
)

// RunsDeployed reports a request that runs what the host kept of the last
// deploy and nothing newer: a save, and a job started as last deployed.
func (r *Record) RunsDeployed() bool {
	return r.ActionName() == ActionSave || r.ActionName() == ActionJobStart && r.Base != ""
}

// NeedsSecondPerson reports whether the request deploys or removes anything.
// Stopping, starting and restarting what is there do not, nor does running what
// was deployed, whose commands were approved if they had to be.
func (r *Record) NeedsSecondPerson() bool {
	if r.RunsDeployed() {
		return false
	}
	switch r.ActionName() {
	case ActionStop, ActionStart, ActionRestart:
		return len(r.Restores())+len(r.Accepts())+len(r.Skips()) > 0 || r.GoBack != "" || r.DeletesData()
	}
	return true
}

// Expired reports whether a waiting plan is too old to be approved.
// A review that waits for a job does not age.
func (r *Record) Expired(now time.Time) bool {
	return r.Waits == nil && now.Sub(r.CreatedAt) > ApprovalExpiry
}

// approval is the stack's setting, nil when it was never set. One that cannot
// be read refuses.
func (s *Service) approval(stack store.StackID) (*store.Approval, error) {
	a, err := s.Approval(stack)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errApprovalUnread, err)
	}
	return a, nil
}

// mayApply is the one check of who may send rec. It returns who approved it,
// which is empty where nobody had to. perRun names the variable that differs on
// every run of a backup job, and is empty for anything else.
func (s *Service) mayApply(ctx context.Context, rec *Record, perRun string) (string, error) {
	set, err := s.approval(rec.StackID)
	if err != nil {
		return "", err
	}
	// A run of what was deployed needs nobody, and that it still is what is
	// deployed is checked here again, whether or not the stack needs a second
	// person.
	if rec.RunsDeployed() {
		err := s.backupCurrent(rec, set, "")
		if errors.Is(err, ErrBackupWaits) && rec.ActionName() == ActionJobStart {
			return "", ErrDeployedChanged
		}
		return "", err
	}
	if set == nil || !rec.NeedsSecondPerson() {
		return "", nil
	}
	if !set.Required {
		// Whoever turned it off does not send what was waiting then unseen.
		if rec.CreatedAt.Before(set.At) {
			return "", ErrApprovalOff
		}
		return "", nil
	}
	who, token, ok := auth.Who(ctx)
	switch {
	case !ok && perRun != "":
		return "", s.backupCurrent(rec, set, perRun)
	case !ok:
		return "", ErrAutoCannot
	case rec.Expired(time.Now()):
		return "", ErrPlanExpired
	case token:
		return "", ErrTokenCannot
	case rec.PlannedBy == "":
		return "", ErrNoPlanner
	case rec.PlannedBy == who:
		return "", ErrOwnPlan
	}
	if rec.PlannedBy == AutomaticPlanner || rec.ByToken {
		// Who had changed it at the plan, and who has since.
		now, err := s.Changers(rec.StackID)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errApprovalUnread, err)
		}
		if slices.Contains(rec.ChangedBy, who) || slices.Contains(now, who) {
			return "", ErrOwnSource
		}
	}
	if s.BackupJob != nil && IsDeploy(rec.ActionName()) {
		job, err := s.BackupJob(ctx, rec.StackID)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errApprovalUnread, err)
		}
		if job != rec.BackupJob {
			return "", ErrBackupChanged
		}
	}
	if err := s.StillOfStack(ctx, rec); err != nil {
		return "", err
	}
	return who, nil
}

// StillOfStack refuses a plan that is no longer of the stack's files or secret
// bindings: what is on the stack now is not what would be sent. A second
// person's approval and a run's step ask it. A plan that deploys an earlier
// version keeps that version's files. Variables and the host are checked for
// every apply.
func (s *Service) StillOfStack(ctx context.Context, rec *Record) error {
	revision, err := s.bindings(rec.StackID)
	if err != nil {
		return err
	}
	if revision != rec.BindingsRevision {
		return ErrBindingsChanged
	}
	if rec.ArchiveDigest == "" || rec.GoBack != "" || rec.Base != "" {
		return nil
	}
	return s.stillItsFiles(ctx, rec)
}

// stillItsFiles is ErrFilesChanged when the stack has other files or another
// entrypoint than rec was planned with.
func (s *Service) stillItsFiles(ctx context.Context, rec *Record) error {
	request := rec.request()
	if request == nil {
		return ErrUnreadable
	}
	source, entrypoint, err := s.Current(ctx, rec.StackID)
	if err != nil {
		return &SourceError{err}
	}
	digest, err := ArchiveDigest(source)
	if err != nil {
		return err
	}
	if entrypoint != request.GetRecipe().GetEntrypoint() || digest != rec.ArchiveDigest {
		return ErrFilesChanged
	}
	return nil
}

// bindings is the revision of the stack's secret bindings, 0 without any.
func (s *Service) bindings(stack store.StackID) (int64, error) {
	if s.Secrets == nil {
		return 0, nil
	}
	set, err := s.Secrets.Store.Load(stack)
	if err != nil {
		return 0, fmt.Errorf("the stack's secret bindings cannot be read: %w", err)
	}
	return set.Revision, nil
}

// MayApply is what Apply would answer about a second person, for a page to say
// before anyone presses.
func (s *Service) MayApply(ctx context.Context, rec *Record) (string, error) {
	return s.mayApply(ctx, rec, "")
}

// backupCurrent lets a backup run without a person only on the files and
// variables that the newest deploy of the stack ran, when that deploy succeeded
// and was approved, or was sent before a second person was needed. A backup is a
// job run or a save. set is nil where a second person was never asked for.
func (s *Service) backupCurrent(rec *Record, set *store.Approval, perRun string) error {
	var last *Record
	var recovered bool
	var err error
	if rec.RunsDeployed() {
		last, recovered, err = s.runningDeploy(rec.StackID, rec.Host)
	} else {
		last, err = s.lastDeploy(rec.StackID, rec.Host)
	}
	if err != nil {
		return err
	}
	if last == nil || recovered || last.Outcome != OutcomeSucceeded || unapproved(last, set) ||
		last.EngineID != rec.EngineID || rec.ArchiveDigest == "" || last.ArchiveDigest != rec.ArchiveDigest ||
		last.BindingsRevision != rec.BindingsRevision || last.request().GetRecipe().GetEntrypoint() != rec.request().GetRecipe().GetEntrypoint() {
		return ErrBackupWaits
	}
	// Only the job that was the backup when that deploy was sent. A run of what
	// was deployed is not held to it: its commands are those that were approved.
	if !rec.RunsDeployed() && (jobName(rec) == "" || last.BackupJob != jobName(rec)) {
		return ErrBackupWaits
	}
	now, then := maps.Clone(rec.VariableDigests), maps.Clone(last.VariableDigests)
	delete(now, perRun)
	delete(then, perRun)
	if !maps.Equal(now, then) {
		return ErrBackupWaits
	}
	return nil
}

// unapproved reports a deploy that needed a second person and records none.
func unapproved(r *Record, set *store.Approval) bool {
	return set != nil && set.Required && r.ApprovedBy == "" && !r.SentAt.Before(set.At)
}

func jobName(r *Record) string {
	name, _ := r.Job()
	return name
}

// deployedAll reports a deploy that succeeded with all of the stack as it was at
// r.ReadAt: not an earlier version, and not some of its services.
func deployedAll(r *Record) bool {
	if r.Outcome != OutcomeSucceeded || !IsDeploy(r.ActionName()) || r.GoBack != "" || r.Base != "" || r.ReadAt.IsZero() {
		return false
	}
	request := r.request()
	return request != nil && len(request.GetServices()) == 0
}

// settleChanges ends the record of who changed what, once a deploy that a second
// person approved has succeeded.
func (s *Service) settleChanges(r *Record) {
	if r.ApprovedBy == "" || !deployedAll(r) {
		return
	}
	if err := s.ChangesDeployed(r.StackID, r.ReadAt); err != nil {
		log.Print("Who changed a stack could not be cleared after its deploy; they stay unable to approve its automatic plans")
	}
}

// Waiting is the newest plan of the stack that waits for a second person, or
// nil. It may have expired.
func (s *Service) Waiting(stack store.StackID) (*Record, error) {
	all, err := s.WaitingPlans(stack)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

// WaitingPlans are the plans of the stack that wait for a second person, newest
// first: one of each person who planned, so some may have expired. One made
// before an approved deploy that has since succeeded is left out.
func (s *Service) WaitingPlans(stack store.StackID) ([]*Record, error) {
	set, err := s.approval(stack)
	if err != nil || set == nil || !set.Required {
		return nil, err
	}
	born, err := s.known(stack)
	if err != nil {
		return nil, err
	}
	records, err := s.Store.ListSince(stack, born)
	if err != nil {
		return nil, err
	}
	var deployed time.Time
	for _, r := range records {
		if r.Succeeded() && r.ApprovedBy != "" && r.SentAt != nil && r.SentAt.After(deployed) {
			deployed = *r.SentAt
		}
	}
	var waiting []*Record
	for _, r := range records {
		if r.State == StateReviewed && r.NeedsSecondPerson() && r.CreatedAt.After(deployed) {
			waiting = append(waiting, r)
		}
	}
	slices.SortFunc(waiting, func(a, b *Record) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return waiting, nil
}

// samePlan reports whether two automatic plans would deploy the same thing to
// the same place.
func samePlan(a, b *Record) bool {
	digest := func(r *Record) string {
		p, err := PlanOf(r)
		if err != nil {
			return ""
		}
		return p.GetDigest()
	}
	return a.PlannedBy == AutomaticPlanner && b.PlannedBy == AutomaticPlanner && a.BackupJob == b.BackupJob && slices.Equal(a.ChangedBy, b.ChangedBy) && a.Host == b.Host && a.EngineID == b.EngineID &&
		a.ActionName() == b.ActionName() && a.ArchiveDigest == b.ArchiveDigest && a.Revision == b.Revision &&
		a.VariablesDigest == b.VariablesDigest && a.BindingsRevision == b.BindingsRevision && digest(a) != "" && digest(a) == digest(b)
}

// waits tells whoever is listening that rec was left waiting.
func (s *Service) waits(rec *Record) {
	if s.OnWaiting != nil {
		s.OnWaiting(rec)
	}
}
