package hostdeploy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// A stack can need a second person: whoever applies a plan must not be whoever
// planned it. Apply is where that is checked, for every caller.

// ApprovalExpiry is how long a plan waits for its second person.
const ApprovalExpiry = 7 * 24 * time.Hour

// AutomaticPlanner is Record.PlannedBy of a plan Brine made on its own, for a
// Git deploy or a trigger. It counts as planned by whoever last changed the
// stack's source; where that is not recorded, any person may approve it.
const AutomaticPlanner = "automatic"

// ErrNeedsApproval is a plan that waits for another person. Nothing was sent
// and the plan stays.
var ErrNeedsApproval = errors.New("waiting for approval")

var (
	ErrOwnPlan     = fmt.Errorf("%w: you planned this, so another person has to approve it", ErrNeedsApproval)
	ErrOwnSource   = fmt.Errorf("%w: you last changed this stack's files, so another person has to approve it", ErrNeedsApproval)
	ErrTokenCannot = fmt.Errorf("%w: a token cannot approve; a person has to, signed in", ErrNeedsApproval)
	ErrAutoCannot  = fmt.Errorf("%w: a person has to approve it", ErrNeedsApproval)
	ErrPlanExpired = fmt.Errorf("%w: this plan waited more than 7 days; plan again", ErrNeedsApproval)
	ErrNoPlanner   = fmt.Errorf("%w: this plan does not say who made it; plan again", ErrNeedsApproval)
	// The plan that is approved is the plan of what the stack is now.
	ErrFilesChanged    = errors.New("the stack's files changed since this was planned; plan again")
	ErrBindingsChanged = errors.New("the stack's secret bindings changed since this was planned; plan again")
	ErrApprovalOff     = errors.New("needing a second person was turned off after this was planned; plan again")
	ErrPlanWaiting     = errors.New("a person's plan is waiting for approval, so nothing was planned")
	ErrBackupWaits     = errors.New("the backup was skipped: the stack's files or variables are not those last approved and deployed")
	errApprovalUnread  = errors.New("whether this stack needs a second person cannot be read")
)

// NeedsSecondPerson reports whether the request deploys or removes anything.
// Stopping, starting and restarting what is there do not.
func (r *Record) NeedsSecondPerson() bool {
	switch r.ActionName() {
	case ActionStop, ActionStart, ActionRestart:
		return len(r.Restores())+len(r.Accepts())+len(r.Skips()) > 0 || r.GoBack != "" || r.DeletesData()
	}
	return true
}

// Expired reports whether a waiting plan is too old to be approved.
func (r *Record) Expired(now time.Time) bool { return now.Sub(r.CreatedAt) > ApprovalExpiry }

// approval is the stack's setting, nil when it was never set. One that cannot
// be read refuses.
func (s *Service) approval(stack string) (*store.Approval, error) {
	if s.Approval == nil {
		return nil, nil
	}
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
	set, err := s.approval(rec.Stack)
	if err != nil || set == nil || !rec.NeedsSecondPerson() {
		return "", err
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
	case rec.PlannedBy == AutomaticPlanner && rec.SourceBy == who:
		return "", ErrOwnSource
	}
	if err := s.stillOfStack(ctx, rec); err != nil {
		return "", err
	}
	return who, nil
}

// stillOfStack refuses a second person's approval of a plan that is no longer of
// the stack's files or secret bindings: what they see on the stack is not what
// would be sent. A plan that deploys an earlier version keeps that version's
// files. Variables and the host are checked for every apply.
func (s *Service) stillOfStack(ctx context.Context, rec *Record) error {
	revision, err := s.bindings(rec.Stack)
	if err != nil {
		return err
	}
	if revision != rec.BindingsRevision {
		return ErrBindingsChanged
	}
	if s.Current == nil || rec.ArchiveDigest == "" || rec.GoBack != "" || rec.Base != "" {
		return nil
	}
	var request agentapi.DeployRequest
	if err := protojson.Unmarshal(rec.Request, &request); err != nil {
		return ErrUnreadable
	}
	source, entrypoint, err := s.Current(ctx, rec.Stack)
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
func (s *Service) bindings(stack string) (int64, error) {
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

// backupCurrent lets a backup job run without a person only on the files and
// variables that the newest deploy of the stack ran, when that deploy succeeded
// and was approved, or was sent before a second person was needed.
func (s *Service) backupCurrent(rec *Record, set *store.Approval, perRun string) error {
	born, err := s.known(rec.Stack)
	if err != nil {
		return err
	}
	records, err := s.Store.ListSince(rec.Stack, born)
	if err != nil {
		return err
	}
	var last *Record
	for _, r := range records {
		if r.Host == rec.Host && r.SentAt != nil && r.Outcome != OutcomeDeclined && IsDeploy(r.ActionName()) &&
			(last == nil || r.SentAt.After(*last.SentAt)) {
			last = r
		}
	}
	if last == nil || last.Outcome != OutcomeSucceeded || (last.ApprovedBy == "" && !last.SentAt.Before(set.At)) ||
		last.EngineID != rec.EngineID || rec.ArchiveDigest == "" || last.ArchiveDigest != rec.ArchiveDigest ||
		last.BindingsRevision != rec.BindingsRevision || entrypointOf(last) != entrypointOf(rec) {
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

// entrypointOf is the file the request's recipe was read from.
func entrypointOf(r *Record) string {
	var request agentapi.DeployRequest
	if protojson.Unmarshal(r.Request, &request) != nil {
		return ""
	}
	return request.GetRecipe().GetEntrypoint()
}

// Waiting is the newest plan of the stack that waits for a second person, or
// nil. It may have expired.
func (s *Service) Waiting(stack string) (*Record, error) {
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
	var newest *Record
	for _, r := range records {
		if r.State == StateReviewed && r.NeedsSecondPerson() && (newest == nil || r.CreatedAt.After(newest.CreatedAt)) {
			newest = r
		}
	}
	return newest, nil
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
	return a.PlannedBy == AutomaticPlanner && b.PlannedBy == AutomaticPlanner && a.SourceBy == b.SourceBy && a.Host == b.Host && a.EngineID == b.EngineID &&
		a.ActionName() == b.ActionName() && a.ArchiveDigest == b.ArchiveDigest && a.Revision == b.Revision &&
		a.VariablesDigest == b.VariablesDigest && a.BindingsRevision == b.BindingsRevision && digest(a) != "" && digest(a) == digest(b)
}

// waits tells whoever is listening that rec was left waiting.
func (s *Service) waits(rec *Record) {
	if s.OnWaiting != nil {
		s.OnWaiting(rec)
	}
}
