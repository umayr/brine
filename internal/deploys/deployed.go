package deploys

// What the records say of a stack.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
)

// attemptState is how a deploy record of the stack's host ended, in the terms
// what is deployed is decided by.
type attemptState int

const (
	attemptPending attemptState = iota // sent, no outcome yet
	attemptOK                          // Dill reported success
	attemptError                       // Dill reported failure or cancellation
	attemptUnknown                     // no outcome can be stated
)

// deployAttempt is one deploy, down or teardown of the stack on its host.
type deployAttempt struct {
	Action string // deploy, down, teardown or recover
	State  attemptState
	// Effects is what a request that did not succeed did to the engine, as Dill
	// reported it: none, partial, complete or unknown.
	Effects               string
	StartedAt, FinishedAt time.Time
	// Record is the deploy record the attempt was read from.
	Record *hostdeploy.Record
}

// DeployedState is Brine's derived claim about what a stack's last deploy left,
// built only from its host's deploy records.
type DeployedState string

const (
	// StateDeployed: the newest conclusive record is a deploy that succeeded.
	StateDeployed DeployedState = "deployed"
	// StateUnknown: a newer deploy, down or teardown has no outcome, or did
	// not succeed and changed the target.
	StateUnknown DeployedState = "unknown"
	// StateNever: no deploy has succeeded for this stack.
	StateNever DeployedState = "never"
	// StateRemoved: the newest conclusive record is a down or teardown.
	StateRemoved DeployedState = "removed"
)

type Deployed struct {
	State DeployedState
	// Reason explains StateUnknown.
	Reason string
	// Unanswered: StateUnknown because a newer deploy, down or teardown has
	// no final answer (stale or unknown), not because of what one reported.
	Unanswered bool
	// Last is the record of the deploy that succeeded and decided the state:
	// what the stack last ran.
	Last *hostdeploy.Record
	// Newest is the request ID of the stack's newest request on the host that
	// was sent, of any action and outcome.
	Newest string
	// Stopped is set when the newest such request after Last is a stop: Brine
	// stopped what it deployed, so its plan differing is no drift.
	Stopped bool
	// At is when the deciding record finished (or started, when it never finished).
	At time.Time
	// InProgress: a deploy, down or teardown newer than the deciding record is
	// still pending within the timeout. The deciding record is then history, not
	// the current state.
	InProgress       bool
	InProgressAction string
	InProgressAt     time.Time
	// LastFailed: a newer deploy, down or teardown failed. The marker is
	// unchanged, but the failure must stay visible beside it.
	LastFailed   bool
	LastFailedAt time.Time
}

// deriveDeployed walks attempts (newest first) and decides the deployed marker.
// Only a deploy that succeeded sets StateDeployed. A failure keeps the earlier
// marker unless Dill reported that it changed the target. An unknown or stale
// pending deploy, down or teardown makes the marker unknown until a later
// success. A recent pending attempt is in progress and is skipped.
func deriveDeployed(attempts []deployAttempt, now time.Time, pendingAfter time.Duration) Deployed {
	var flags Deployed
	done := func(d Deployed) Deployed {
		d.InProgress, d.InProgressAction, d.InProgressAt = flags.InProgress, flags.InProgressAction, flags.InProgressAt
		d.LastFailed, d.LastFailedAt = flags.LastFailed, flags.LastFailedAt
		return d
	}
	for _, a := range attempts {
		action := a.Action
		if action != "deploy" && action != "down" && action != "teardown" && action != "recover" {
			continue
		}
		at := a.StartedAt
		if !a.FinishedAt.IsZero() {
			at = a.FinishedAt
		}
		switch a.State {
		case attemptError:
			// Dill reported that the target changed (complete or partial effects)
			// although the request did not succeed: the earlier marker no longer
			// describes it.
			if a.Effects != "none" {
				return done(Deployed{State: StateUnknown, At: at, Reason: "The last " + action + " failed but changed the target (effects " + a.Effects + "). Inspect the target."})
			}
			if action == "deploy" && !flags.LastFailed {
				flags.LastFailed, flags.LastFailedAt = true, at
			}
			continue
		case attemptPending:
			if now.Sub(a.StartedAt) <= pendingAfter {
				if !flags.InProgress {
					flags.InProgress, flags.InProgressAction, flags.InProgressAt = true, action, a.StartedAt
				}
				continue
			}
			return done(Deployed{State: StateUnknown, Unanswered: true, At: at, Reason: "A " + action + " started but no outcome was recorded. Inspect the target."})
		case attemptUnknown:
			return done(Deployed{State: StateUnknown, Unanswered: true, At: at, Reason: "The last " + action + " has an unknown outcome. Inspect the target."})
		case attemptOK:
			if action != "deploy" {
				return done(Deployed{State: StateRemoved, At: at})
			}
			return done(Deployed{State: StateDeployed, At: at, Last: a.Record})
		}
	}
	return done(Deployed{State: StateNever})
}

// PendingAfter is how long a request may go without an answer before its
// outcome counts as unknown.
func (s *Service) PendingAfter() time.Duration {
	if s != nil && s.timeout > 0 {
		return s.timeout + time.Minute
	}
	return 15 * time.Minute
}

// DeployState decides the stack's deployed marker from the deploy records of
// host.
func (s *Service) DeployState(st *store.Stack, host string) (Deployed, error) {
	mine, err := s.Requests.Store.ListSince(st.ID, st.CreatedAt)
	if err != nil {
		return Deployed{}, err
	}
	return StateFrom(mine, host, s.PendingAfter()), nil
}

// StateFrom is DeployState over records already read.
func StateFrom(mine []*hostdeploy.Record, host string, pendingAfter time.Duration) Deployed {
	attempts := hostAttempts(mine, host)
	slices.SortStableFunc(attempts, func(a, b deployAttempt) int { return b.StartedAt.Compare(a.StartedAt) })
	d := deriveDeployed(attempts, time.Now().UTC(), pendingAfter)
	var newest *hostdeploy.Record
	for _, rec := range mine {
		// Neither a job nor a save changes what is deployed or whether it is
		// stopped.
		if rec.Host != host || rec.State == hostdeploy.StateReviewed || !mayChange(rec) {
			continue
		}
		if newest == nil || rec.Sent().After(newest.Sent()) {
			newest = rec
		}
	}
	if newest != nil {
		d.Newest = newest.RequestID
		d.Stopped = d.Last != nil && newest != d.Last && newest.ActionName() == hostdeploy.ActionStop && newest.Sent().After(d.Last.Sent())
	}
	return d
}

// mayChange reports whether the request's action can change what the stack
// runs or whether it does.
func mayChange(r *hostdeploy.Record) bool {
	return r.ActionName() != hostdeploy.ActionJob && r.ActionName() != hostdeploy.ActionSave
}

// hostAttempts puts the deploy records for host in the terms deriveDeployed
// decides by. Only up, update, down, teardown, recover and their outcomes
// count. A request Dill declined or fenced changed nothing, and neither did an
// update whose previous containers it reports back.
func hostAttempts(recs []*hostdeploy.Record, host string) []deployAttempt {
	var out []deployAttempt
	for _, rec := range recs {
		action := ""
		switch rec.ActionName() {
		case hostdeploy.ActionUp, hostdeploy.ActionUpdate:
			action = "deploy"
		case hostdeploy.ActionDown:
			action = "down"
		case hostdeploy.ActionTeardown:
			action = "teardown" // a removal
		case hostdeploy.ActionRecover:
			action = "recover"
		}
		if action == "" || rec.Host != host || rec.State == hostdeploy.StateReviewed || rec.Fenced || rec.Outcome == hostdeploy.OutcomeDeclined {
			continue
		}
		a := deployAttempt{Action: action, StartedAt: rec.Sent(), Record: rec}
		switch rec.Outcome {
		case "", hostdeploy.OutcomeRunning:
			a.State = attemptPending
		case hostdeploy.OutcomeSucceeded:
			a.State, a.FinishedAt = attemptOK, rec.UpdatedAt
		case hostdeploy.OutcomeFailed, hostdeploy.OutcomeCancelled:
			a.State, a.FinishedAt, a.Effects = attemptError, rec.UpdatedAt, resultEffects(rec.Result)
			if a.Effects == "unknown" {
				a.State = attemptUnknown
			}
		default: // unknown, acknowledged or not, and any word Dill adds later
			a.State, a.FinishedAt = attemptUnknown, rec.UpdatedAt
		}
		if rec.RollbackState() == hostdeploy.RolledBack {
			a.State, a.Effects = attemptError, "none"
		}
		out = append(out, a)
	}
	return settleRecovers(out)
}

// settleRecovers applies each recover that succeeded to what was before it, and
// leaves attempts without one as they are.
func settleRecovers(attempts []deployAttempt) []deployAttempt {
	succeeded := func(a deployAttempt) bool { return a.Action == "recover" && a.State == attemptOK }
	if !slices.ContainsFunc(attempts, succeeded) {
		return attempts
	}
	// Oldest first: a recover is about the request before it.
	slices.SortStableFunc(attempts, func(a, b deployAttempt) int { return a.StartedAt.Compare(b.StartedAt) })
	var out []deployAttempt
	for _, a := range attempts {
		if succeeded(a) {
			out = recovered(out, a)
		} else {
			out = append(out, a)
		}
	}
	return out
}

// recovered applies a recover that succeeded to the attempts before it, oldest
// first. It can say what runs only when the request just before it is Brine's
// own update with rollback that did not end cleanly, and that update created no
// container anew. Keeping the previous containers then leaves what was there
// before it. Keeping the current ones is that update only if every container it
// was to replace had been. Anything else leaves it unknown.
func recovered(before []deployAttempt, a deployAttempt) []deployAttempt {
	unknown := a
	unknown.State = attemptUnknown
	n := len(before) - 1
	if n < 0 {
		return append(before, unknown)
	}
	last := before[n]
	if last.Action != "deploy" || last.State == attemptOK || !last.Record.Rollback() || last.Record.RollbackState() == hostdeploy.RolledBack {
		return append(before, unknown)
	}
	update, err := hostdeploy.PlanOf(last.Record)
	if err != nil {
		return append(before, unknown)
	}
	recovery, err := hostdeploy.PlanOf(a.Record)
	if err != nil {
		return append(before, unknown)
	}
	kept := map[string]bool{}
	for _, c := range recovery.GetChanges() {
		if c.GetVerb() == "keep" {
			kept[c.GetResource().GetService()] = true
		}
	}
	whole := true
	for _, c := range update.GetChanges() {
		if c.GetResource().GetKind() != "container" {
			continue
		}
		switch c.GetVerb() {
		case "create":
			return append(before, unknown)
		case "recreate":
			whole = whole && kept[c.GetResource().GetService()]
		}
	}
	switch a.Record.Recover() {
	case hostdeploy.RecoverPrevious:
		return before[:n]
	case hostdeploy.RecoverCurrent:
		if whole {
			before[n].State, before[n].FinishedAt = attemptOK, a.FinishedAt
			return before
		}
	}
	return append(before, unknown)
}

// resultEffects reads what a request that did not succeed did to the engine
// from Dill's per-resource states. Only not_attempted, kept, skipped and
// not_needed mean a resource was left alone: a failed one may have changed the engine before it failed (a
// recreate that removed the old container), so it counts as done. Unknown, a
// state Dill adds later and an unreadable result are unknown.
func resultEffects(raw json.RawMessage) string {
	var res agentapi.DeployResult
	if len(raw) == 0 || protojson.Unmarshal(raw, &res) != nil {
		return "unknown"
	}
	effects := "none"
	for _, r := range res.GetResources() {
		switch r.GetState() {
		case "not_attempted", "kept", "skipped", "not_needed":
		case "done", "failed":
			effects = "partial"
		default:
			return "unknown"
		}
	}
	return effects
}

// Facts is what a stack's records on its host say, read from them once.
type Facts struct {
	host        string
	born, stamp time.Time
	Newest      *hostdeploy.Record // newest request sent, jobs left out
	Deploy      *hostdeploy.Record // newest deploy or update sent
	Last        *hostdeploy.Record // see Deployed.Last
	Stopped     bool               // see Deployed.Stopped
	Same        hostdeploy.SameSource
	// DriftKey changes when a check of what runs is of another deploy.
	DriftKey string
	Refs     map[[2]string]string // see ImageRefs
	Images   updates.Deploy       // see deployedImages
}

// factsCache keeps what each stack's records said until they change, so that a
// list that is read every few seconds does not parse them every time.
type factsCache struct {
	mu sync.Mutex
	by map[store.StackID]Facts
}

// Facts reads the records of a stack for host.
func (s *Service) Facts(st *store.Stack, host string) (Facts, error) {
	if s == nil {
		return Facts{}, hostdeploy.ErrNotDeployable
	}
	records := s.Requests.Store
	stamp, err := records.Stamp(st.ID)
	if errors.Is(err, fs.ErrNotExist) {
		return Facts{Images: updates.Deploy{Host: host}}, nil
	}
	if err != nil {
		return Facts{}, err
	}
	s.facts.mu.Lock()
	defer s.facts.mu.Unlock()
	if c, ok := s.facts.by[st.ID]; ok && c.host == host && c.born.Equal(st.CreatedAt) && c.stamp.Equal(stamp) {
		return c, nil
	}
	recs, err := records.ListSince(st.ID, st.CreatedAt)
	if err != nil {
		return Facts{}, err
	}
	out := Facts{host: host, born: st.CreatedAt, stamp: stamp, Same: records.SameSource(st.ID), Refs: ImageRefs(recs), Images: deployedImages(recs, host)}
	for _, r := range recs {
		if r.Host != host || r.State == hostdeploy.StateReviewed || !mayChange(r) {
			continue
		}
		if out.Newest == nil || r.Sent().After(out.Newest.Sent()) {
			out.Newest = r
		}
		if hostdeploy.IsDeploy(r.ActionName()) && !r.Fenced && (out.Deploy == nil || r.Sent().After(out.Deploy.Sent())) {
			out.Deploy = r
		}
	}
	d := StateFrom(recs, host, s.PendingAfter())
	out.Stopped, out.Last = d.Stopped, d.Last
	if d.Last != nil {
		out.DriftKey = d.Last.RequestID + " " + d.Newest
	}
	delete(s.facts.by, st.ID)
	// A folder changed this recently may change again within the same tick of
	// the file system's clock, so it is read again next time.
	if time.Since(stamp) > 2*time.Second {
		if s.facts.by == nil {
			s.facts.by = map[store.StackID]Facts{}
		}
		s.facts.by[st.ID] = out
	}
	return out, nil
}

// StoppedByBrine is set when the newest request on the stack's last deploy was
// a stop. Records that cannot be read say nothing.
func (s *Service) StoppedByBrine(st *store.Stack) bool {
	host, ok := s.Host(st)
	if !ok {
		return false
	}
	read, err := s.Facts(st, host)
	return err == nil && read.Stopped
}

// Image is what a service's containers run: how the recipe named it, and the
// short ID.
type Image struct{ Ref, ID string }

// ImagesOf is the image of each service a deploy was to run, and then what Dill
// reported its containers to run.
func ImagesOf(rec *hostdeploy.Record) map[string]Image {
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return nil
	}
	out := map[string]Image{}
	for _, image := range plan.GetImages().GetItems() {
		for _, service := range image.GetServices() {
			out[service] = Image{image.GetReference(), hostdeploy.ShortImageID(image.GetId())}
		}
	}
	for _, r := range hostdeploy.ResultOf(rec).GetResources() {
		service := r.GetResource().GetService()
		if image, ok := out[service]; ok && r.GetResource().GetKind() == "container" && r.GetState() == "done" && r.GetImageId() != "" {
			image.ID = hostdeploy.ShortImageID(r.GetImageId())
			out[service] = image
		}
	}
	return out
}

// BareImage reports an image named by its ID alone, as the engine names one
// Dill ran by ID, after a go back or a restore of data.
func BareImage(image string) bool {
	return strings.HasPrefix(image, "sha256:") || len(image) == 64 && strings.Trim(image, "0123456789abcdef") == ""
}

// ImageRefs says which reference each service's image ID was deployed as, by
// service and short ID. The newest deploy that says so wins.
func ImageRefs(records []*hostdeploy.Record) map[[2]string]string {
	sorted := slices.SortedFunc(slices.Values(records), func(a, b *hostdeploy.Record) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out := map[[2]string]string{}
	for _, rec := range sorted {
		for service, image := range ImagesOf(rec) {
			if image.ID != "" && !BareImage(image.Ref) {
				out[[2]string{service, image.ID}] = image.Ref
			}
		}
	}
	return out
}
