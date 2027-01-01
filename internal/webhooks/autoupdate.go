package webhooks

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/updates"
)

// A rule that updates a stack's images by itself is a schedule with a window of
// hours instead of one time. The minute that queues the other schedules asks
// the dispatcher what the last update check found, and queues one change of it
// as an ordinary request.

const (
	// ActionAutoUpdate updates a stack's images by its rule. It is only ever
	// scheduled, and its events are those of an update.
	ActionAutoUpdate = "auto-update"

	// StepSame is a newer image of the same tag. Major is no choice of a rule.
	StepSame  = "same"
	StepPatch = "patch"
	StepMinor = "minor"
	// StepUnclear is no step: the check cannot tell of these images, which a
	// run refuses, so that a person is told.
	StepUnclear = "unclear"
)

var (
	UpdateSteps = []string{StepSame, StepPatch, StepMinor}
	UpdateDays  = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	// changeRefusals are the refusals of one change. Any other is the stack's,
	// and would meet its other changes too.
	changeRefusals = []string{"check_cannot_tell", "image_not_plain", "plan_has_more"}
)

// maxPassing is how often one window tries again after a refusal that goes away
// by itself, such as a busy host. The pause doubles from a minute, so the last
// try is about two hours after the first.
const maxPassing = 7

// UpdateChange is one update a rule may make: of every service with a newer
// image of its tag, or of one service to a later tag.
type UpdateChange struct {
	Step    string `json:"step"`
	Service string `json:"service,omitempty"`
	// From and To are the image as the recipe writes it, for a later tag.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Images are the services and what each would run. One that failed is not
	// tried again.
	Images []string `json:"images"`
}

// Key names the change.
func (c UpdateChange) Key() string {
	return requestDigest([]byte(c.Step + "\x00" + strings.Join(c.Images, "\x00")))
}

// UpdateChooser is a dispatcher that knows what a rule may change now, best
// first. It asks no registry.
type UpdateChooser interface {
	DueUpdates(context.Context, Trigger) []UpdateChange
}

const holdSchema = `CREATE TABLE IF NOT EXISTS update_holds(stack_id TEXT NOT NULL,image TEXT NOT NULL,created INTEGER NOT NULL,PRIMARY KEY(stack_id,image));`

// EventAction is the action the trigger's operations are recorded as.
func (t Trigger) EventAction() string {
	if t.Action == ActionAutoUpdate {
		return ActionUpdate
	}
	return t.Action
}

// setRule puts the rule's choices in order, or refuses them.
func (t *Trigger) setRule() bool {
	if t.Action != ActionAutoUpdate {
		return len(t.Steps) == 0 && len(t.Days) == 0 && t.Until == "" && t.WaitDays == nil
	}
	var ok, valid bool
	t.Steps, ok = inOrder(UpdateSteps, t.Steps)
	t.Days, valid = inOrder(UpdateDays, t.Days)
	if t.WaitDays != nil && (*t.WaitDays < 0 || *t.WaitDays > updates.MaxWaitDays) {
		return false
	}
	// A rule has days of its own.
	return ok && valid && t.Schedule != nil && t.Schedule.Day == "" && DailySchedule{At: t.Until, Zone: t.Schedule.Zone}.Valid()
}

// NormalRule puts the choices of an update rule in order, and reports whether
// they can be saved.
func NormalRule(t Trigger) (Trigger, bool) {
	t.Action = ActionAutoUpdate
	return t, t.setRule() && t.Schedule.Valid()
}

func inOrder(all, given []string) ([]string, bool) {
	out := slices.DeleteFunc(slices.Clone(all), func(v string) bool { return !slices.Contains(given, v) })
	return out, len(out) > 0 && !slices.ContainsFunc(given, func(v string) bool { return !slices.Contains(all, v) })
}

// bounds is when the rule's newest window began and ends, and whether it is
// still open. One that ends no later than it begins ends the next day, and its
// day is the one it began on.
func (t Trigger) bounds(now time.Time) (start, end time.Time, open bool) {
	start, e := t.Schedule.Latest(now)
	until, parsed := time.Parse("15:04", t.Until)
	if e != nil || parsed != nil {
		return start, time.Time{}, false
	}
	day := start.Day()
	if t.Until <= t.Schedule.At {
		day++
	}
	end = time.Date(start.Year(), start.Month(), day, until.Hour(), until.Minute(), 0, 0, start.Location())
	return start, end, now.Before(end) && slices.Contains(t.Days, strings.ToLower(start.Weekday().String()[:3]))
}

// window is when the rule's newest window began and whether it is still open.
func (t Trigger) window(now time.Time) (start time.Time, open bool) {
	start, _, open = t.bounds(now)
	return start, open
}

// late says why a request queued at created can no longer start.
func (t Trigger) late(created, now time.Time) (reason string, late bool) {
	if t.Action == ActionAutoUpdate {
		_, open := t.window(now)
		return ReasonWindowEnded, !open
	}
	return ReasonQueuedTooLong, now.Sub(created) > LateLimit
}

// nextUpdate is the next change t may queue in its window, if any, and how
// many passing refusals came before it.
func nextUpdate(ctx context.Context, tx *sql.Tx, chooser UpdateChooser, t Trigger, now, start time.Time) (*UpdateChange, int, error) {
	prefix := fmt.Sprintf("window:%d:%s:", t.Version, start.Format("2006-01-02"))
	skip, e := all(ctx, tx, func(image *string) []any { return []any{image} }, `SELECT image FROM update_holds WHERE stack_id=?`, t.StackID)
	if e != nil {
		return nil, 0, e
	}
	earlier, e := records[IncomingRequest](ctx, tx, `SELECT record FROM incoming_requests WHERE trigger_id=? AND substr(idempotency_key,1,?)=? ORDER BY created,rowid`, t.ID, len(prefix), prefix)
	if e != nil {
		return nil, 0, e
	}
	var tried []string
	passing := 0
	var last time.Time
	for _, r := range earlier {
		if r.Change == nil {
			return nil, 0, storage(errDamaged)
		}
		switch {
		case r.Status == StatusRejected && slices.Contains(passingReasons, r.Reason):
			passing, last = passing+1, r.UpdatedAt
			continue
		case r.Status == StatusRejected && !slices.Contains(changeRefusals, r.Reason):
			return nil, 0, nil
		}
		tried = append(tried, r.Change.Key())
	}
	if passing > maxPassing || passing > 0 && now.Before(last.Add(time.Minute<<(passing-1))) {
		return nil, 0, nil
	}
	for _, c := range chooser.DueUpdates(ctx, t) {
		if slices.Contains(tried, c.Key()) || slices.ContainsFunc(c.Images, func(image string) bool { return slices.Contains(skip, image) }) {
			continue
		}
		return &c, passing, nil
	}
	return nil, 0, nil
}

// foundationRank says which foundation a stack is in the order of the list.
func (s *dispatching) foundationRank() map[string]int {
	if s.cfg.Foundations == nil {
		return nil
	}
	at, e := s.cfg.Foundations()
	if e != nil {
		return nil
	}
	rank := make(map[string]int, len(at))
	for i, id := range at {
		if _, ok := rank[id]; !ok && id != "" {
			rank[id] = i
		}
	}
	return rank
}

// foundationHeld reports whether another stack on the same host has an update
// under way or due in an open window, which holds this foundation back.
func (s *dispatching) foundationHeld(ctx context.Context, tx *sql.Tx, chooser UpdateChooser, t Trigger, now time.Time, rank map[string]int) (bool, error) {
	running, e := records[IncomingRequest](ctx, tx, `SELECT record FROM incoming_requests WHERE status IN ('accepted','running') AND json_extract(CAST(binding AS TEXT),'$.target_id')=? AND json_extract(CAST(binding AS TEXT),'$.action')=? AND json_extract(CAST(binding AS TEXT),'$.stack_id')<>?`, t.TargetID, ActionAutoUpdate, t.StackID)
	if e != nil {
		return false, e
	}
	for _, r := range running {
		if r.Binding.Schedule != nil {
			if _, open := r.Binding.window(now); open {
				return true, nil
			}
		}
	}
	others, e := records[Trigger](ctx, tx, `SELECT config FROM triggers WHERE `+listed+` AND json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.target_id')=?`, ActionAutoUpdate, t.TargetID)
	if e != nil {
		return false, e
	}
	for _, other := range others {
		if other.StackID == t.StackID || !other.Enabled || other.Expired(now) {
			continue
		}
		// From the foundations, only those later in the list go before this one.
		if r, ok := rank[other.StackID]; ok && r <= rank[t.StackID] {
			continue
		}
		start, _, open := other.bounds(now)
		if !open {
			continue
		}
		change, _, e := nextUpdate(ctx, tx, chooser, other, now, start)
		if e != nil {
			return false, e
		}
		if change != nil {
			return true, nil
		}
	}
	return false, nil
}

// queueUpdate queues the next change of a rule whose window is open, when it can
// start now: nothing holds the stack, and no other rule's update is under way on
// its target. A foundation waits while another stack on its host has an update
// due or under way in an open window, except in the last third of its window;
// among foundations the last in the list goes first. Each change is tried once
// in a window, and none after a refusal that would meet them all. A refusal that
// passes counts as no try, but the next one waits longer each time.
func (s *dispatching) queueUpdate(ctx context.Context, tx *sql.Tx, t Trigger, now time.Time) error {
	start, end, open := t.bounds(now)
	chooser, ok := s.does.(UpdateChooser)
	if !open || !ok {
		return nil
	}
	held, e := count(ctx, tx, `SELECT COUNT(*) FROM incoming_requests WHERE status IN ('accepted','running','unknown') AND json_extract(CAST(binding AS TEXT),'$.target_id')=? AND json_extract(CAST(binding AS TEXT),'$.stack_id')=?`, t.TargetID, t.StackID)
	if e != nil || held > 0 {
		return e
	}
	rank := s.foundationRank()
	if _, foundation := rank[t.StackID]; foundation {
		lastThird := !now.Before(start.Add(end.Sub(start) * 2 / 3))
		if !lastThird {
			if held, e := s.foundationHeld(ctx, tx, chooser, t, now, rank); e != nil || held {
				return e
			}
		}
	} else {
		held, e := count(ctx, tx, `SELECT COUNT(*) FROM incoming_requests WHERE status IN ('accepted','running','unknown') AND json_extract(CAST(binding AS TEXT),'$.target_id')=? AND status<>'unknown' AND json_extract(CAST(binding AS TEXT),'$.action')=? AND json_extract(CAST(binding AS TEXT),'$.stack_id')<>?`, t.TargetID, ActionAutoUpdate, t.StackID)
		if e != nil || held > 0 {
			return e
		}
	}
	if total, _, e := queueSize(ctx, tx); e != nil || total >= maxRequests {
		return e
	}
	if s.busy(ctx, t) {
		return nil
	}
	c, passing, e := nextUpdate(ctx, tx, chooser, t, now, start)
	if e != nil || c == nil {
		return e
	}
	prefix := fmt.Sprintf("window:%d:%s:", t.Version, start.Format("2006-01-02"))
	key := prefix + c.Key()
	if passing > 0 {
		key = fmt.Sprintf("%s:%d", key, passing)
	}
	return saveRequest(ctx, tx, IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: key, Status: StatusAccepted, Reason: ReasonScheduleDue, Binding: t, Change: c, CreatedAt: now, UpdatedAt: now}, "")
}

// holdFailed keeps a rule from trying again what a request of its own failed to
// update to.
func holdFailed(ctx context.Context, tx *sql.Tx, r IncomingRequest) error {
	if r.Change == nil || r.Status != StatusCompleted || r.Outcome != OutcomeFailure {
		return nil
	}
	for _, image := range r.Change.Images {
		if e := write(ctx, tx, `INSERT OR IGNORE INTO update_holds(stack_id,image,created) VALUES(?,?,?)`, r.Binding.StackID, image, encodeTime(r.UpdatedAt)); e != nil {
			return e
		}
	}
	return nil
}

// UpdateRule is the rule of a stack, or nil.
func (s *triggers) UpdateRule(ctx context.Context, stackID string) (*Trigger, error) {
	return s.stackTrigger(ctx, stackID, ActionAutoUpdate)
}

// UpdateRefusals are the updates of a stack's rules that were refused before
// anything was sent, newest first. Of the same refusal again and again, only
// the newest is listed.
func (s *requests) UpdateRefusals(ctx context.Context, stackID string) ([]IncomingRequest, error) {
	refused, e := records[IncomingRequest](ctx, s.db, `SELECT record FROM incoming_requests WHERE status='rejected' AND json_extract(CAST(binding AS TEXT),'$.action')=? AND json_extract(CAST(binding AS TEXT),'$.stack_id')=? ORDER BY created DESC,rowid DESC LIMIT 200`, ActionAutoUpdate, stackID)
	if e != nil {
		return nil, e
	}
	var out []IncomingRequest
	seen := map[string]bool{}
	for _, r := range refused {
		if r.Change == nil {
			return nil, storage(errDamaged)
		}
		// One the host declined has a deploy record of its own.
		if key := r.Reason + r.Change.Key(); r.Deploy == nil && !seen[key] {
			seen[key] = true
			out = append(out, r)
		}
	}
	return out, nil
}
