package webhooks

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umayr/brine/internal/store"
)

var (
	ErrUnauthorized = errors.New("webhook authentication failed")
	ErrRateLimited  = errors.New("webhook request rate exceeded")
	ErrBusy         = errors.New("webhook action already queued or running")
	ErrUnsupported  = errors.New("webhook action unavailable for this stack and target")
	// ErrHostStack is ErrUnsupported for a trigger whose target is no longer the
	// one the stack deploys to, or whose action is not yet available on a host.
	// It is never run on this machine instead.
	ErrHostStack = fmt.Errorf("%w: the stack deploys to another target than this trigger's", ErrUnsupported)
)

// ActionUpdate pulls newer images and then deploys; "deploy" runs what the
// engine already has.
const ActionUpdate = "update"

var Actions = []string{"plan", "git-sync", ActionGitPush, "deploy", ActionUpdate, "start", "stop", "restart"}

type Trigger struct {
	Schedule          *DailySchedule `json:"schedule,omitempty"`
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	StackID           string         `json:"stack_id"`
	TargetID          string         `json:"target_id"`
	Action            string         `json:"action"`
	Enabled           bool           `json:"enabled"`
	RequestsPerMinute int            `json:"requests_per_minute"`
	// NoEndDate is stored, so that a missing ExpiresAt is never read as one.
	NoEndDate bool      `json:"no_end_date,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Steps, Days and Until are an update rule's: what it may change, and with
	// Schedule the hours it may start in.
	Steps []string `json:"steps,omitempty"`
	Days  []string `json:"days,omitempty"`
	Until string   `json:"until,omitempty"`
	// WaitDays is how long an update rule waits before it takes a new version;
	// nil is as in Settings.
	WaitDays *int `json:"wait_days,omitempty"`
	// Group is the group of stacks an update rule comes from, "" for one set
	// on its stack's page.
	Group string `json:"group,omitempty"`
	// Step marks what one step of a run was queued under; see QueueStep.
	Step bool `json:"step,omitempty"`
	// Stopped lets the update of such a step go on with a stack that is
	// stopped, as its own routine stopped it.
	Stopped bool `json:"stopped,omitempty"`
}

// stackOwn is whether the trigger is set on its stack's page, one for each
// stack.
func (t Trigger) stackOwn() bool { return t.Action == ActionAutoUpdate }

// signed is whether a signed request runs the trigger, and not Brine by itself or
// a person.
func (t Trigger) signed() bool { return t.Schedule == nil && !t.Step }

// Expired is the one test of a trigger's end date.
func (t Trigger) Expired(now time.Time) bool {
	return !t.NoEndDate && !now.Before(t.ExpiresAt)
}

type IncomingRequest struct {
	Binding        Trigger       `json:"binding"`
	ID             string        `json:"id"`
	TriggerID      string        `json:"trigger_id"`
	IdempotencyKey string        `json:"idempotency_key"`
	Status         RequestStatus `json:"status"`
	OperationID    string        `json:"operation_id,omitempty"`
	Outcome        Outcome       `json:"outcome,omitempty"`
	Reason         string        `json:"reason,omitempty"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
	// Deploy is the deploy the request sent, once it has, whose record says how
	// the request ended.
	Deploy *DeployRef `json:"deploy,omitempty"`
	// Plan is the plan that a routine's step left waiting for a second person,
	// whose record says how it went once it is sent.
	Plan string `json:"plan,omitempty"`
	// Change is what an update rule's request is to update.
	Change *UpdateChange `json:"change,omitempty"`
	// Job is what a waiting request waits for. Resumed is when it was last queued
	// again after a wait, from which it is late.
	Job     string    `json:"job,omitempty"`
	Resumed time.Time `json:"resumed,omitzero"`
}

// Waited reports whether the request has been held by a run of a job.
func (r IncomingRequest) Waited() bool { return r.Status == StatusWaiting || !r.Resumed.IsZero() }

// tooLate says why the request can no longer start at now. One that was asking
// again after a "not now" ends for that.
func (r IncomingRequest) tooLate(now time.Time) (reason string, late bool) {
	reason, late = r.Binding.late(r.since(), now)
	if r.Reason == ReasonNotNow {
		reason = ReasonNotNow
	}
	return reason, late
}

// since is when the request's time to start counts from.
func (r IncomingRequest) since() time.Time {
	if r.Resumed.After(r.CreatedAt) {
		return r.Resumed
	}
	return r.CreatedAt
}

// DeployRef names a deploy record: by its stack's name when it was sent, which
// people are shown, and by the stack's ID, which finds it.
type DeployRef struct {
	Stack   string        `json:"stack"`
	StackID store.StackID `json:"stack_id,omitempty"`
	ID      string        `json:"id"`
}

// Ref is the stack's ID. One noted before stacks had IDs has only the name,
// which is the ID then.
func (r DeployRef) Ref() store.StackID { return cmp.Or(r.StackID, store.StackID(r.Stack)) }

// Shown are requests as an answer has them: without the stacks' IDs, which are
// Brine's own.
func Shown(requests ...IncomingRequest) []IncomingRequest {
	out := slices.Clone(requests)
	for i := range out {
		if out[i].Deploy != nil {
			ref := *out[i].Deploy
			ref.StackID = ""
			out[i].Deploy = &ref
		}
	}
	return out
}

// Settler is a dispatcher that can settle a sent deploy from its record,
// without sending anything. It waits as long as the deploy runs, and reports
// false when ctx ends first.
type Settler interface {
	Settle(context.Context, Trigger, IncomingRequest) (TriggerResult, bool)
	// Settled says whether that record holds its stack no longer: it has an
	// outcome, or a person has dealt with it. It asks no host.
	Settled(IncomingRequest) bool
}

// BusyChecker is a dispatcher that knows of other work on a trigger's stack.
// While there is some, a scheduled request stays queued.
type BusyChecker interface {
	Busy(context.Context, Trigger) bool
}

// TriggerDispatcher MUST reapply ownership/protected-state/capability/approval
// admission at execution. It cannot create browser identities or bypass review.
// Execute is invoked at most once per durable accepted request. An uncertain
// result must be unknown, never automatically retried.
type TriggerDispatcher interface {
	Validate(context.Context, Trigger) error
	Execute(context.Context, Trigger, IncomingRequest) TriggerResult
}
type TriggerResult struct {
	Status              RequestStatus
	Outcome             Outcome
	OperationID, Reason string
	// Deploy goes with StatusSent.
	Deploy *DeployRef
	// Job goes with StatusWaiting.
	Job string
	// Plan goes with a routine's step that waits for a second person.
	Plan string
}

const triggerSchema = `
CREATE TABLE IF NOT EXISTS triggers(id TEXT PRIMARY KEY,config BLOB NOT NULL,secret BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS incoming_requests(
 id TEXT PRIMARY KEY,trigger_id TEXT NOT NULL,idempotency_key TEXT NOT NULL,
 digest TEXT NOT NULL,binding BLOB NOT NULL,record BLOB NOT NULL,
 status TEXT NOT NULL,created INTEGER NOT NULL,updated INTEGER NOT NULL,
 UNIQUE(trigger_id,idempotency_key));
CREATE INDEX IF NOT EXISTS incoming_queue ON incoming_requests(status,created);
CREATE INDEX IF NOT EXISTS incoming_recent ON incoming_requests(trigger_id,created);
CREATE TABLE IF NOT EXISTS trigger_validation(trigger_id TEXT PRIMARY KEY,window INTEGER NOT NULL,used INTEGER NOT NULL);
`

// triggers are the grants: signed webhooks, schedules and update rules.
type triggers struct{ *database }

// listed leaves out rows of the action "backup", which the table may hold and no
// trigger has: they are not listed, run or counted. A routine's address is not
// among the stacks' triggers either.
const listed = `json_extract(CAST(config AS TEXT),'$.action') NOT IN ('backup','routine')`

func (s *triggers) Triggers(ctx context.Context) ([]Trigger, error) {
	return records[Trigger](ctx, s.db, "SELECT config FROM triggers WHERE "+listed+" ORDER BY id")
}

// maxTriggers is the most signed webhooks and plain schedules.
const maxTriggers = 100

func validID(v string) bool {
	if len(v) == 0 || len(v) > 128 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}

func (s *triggers) SaveTrigger(ctx context.Context, t Trigger) (Trigger, string, error) {
	t.Step, t.Stopped = false, false // only QueueStep makes a step
	if !validID(t.StackID) || !validID(t.TargetID) || !(slices.Contains(Actions, t.Action) || (t.Schedule != nil && t.stackOwn())) || len(t.Name) == 0 || len(t.Name) > 100 {
		return Trigger{}, "", ErrInvalid
	}
	if !t.setRule() {
		return Trigger{}, "", ErrInvalid
	}
	if t.Schedule != nil {
		if t.Action == ActionGitPush {
			return Trigger{}, "", ErrInvalid
		}
		if _, e := t.Schedule.location(); e != nil {
			return Trigger{}, "", e
		}
	}
	now := s.now()
	// A trigger saved without a date has none. An update rule never has one: one
	// that stopped by itself would go unnoticed.
	if t.stackOwn() || t.ExpiresAt.IsZero() {
		t.NoEndDate, t.ExpiresAt = true, time.Time{}
	} else if t.NoEndDate || t.Expired(now) {
		return Trigger{}, "", ErrInvalid
	}
	if t.RequestsPerMinute == 0 {
		t.RequestsPerMinute = 5
	}
	if t.RequestsPerMinute < 1 || t.RequestsPerMinute > 60 {
		return Trigger{}, "", ErrInvalid
	}
	secret := ""
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		var sealed []byte
		renew := func() {
			secret = newSecret()
			sealed = s.seal([]byte(secret))
		}
		if t.ID == "" {
			if t.Version != 0 {
				return ErrConflict
			}
			// Those a stack owns are one of a kind for each stack, below.
			if !t.stackOwn() {
				if n, e := count(ctx, tx, "SELECT COUNT(*) FROM triggers WHERE "+listed+" AND json_extract(CAST(config AS TEXT),'$.action')<>?", ActionAutoUpdate); e != nil || n >= maxTriggers {
					return cmp.Or(e, ErrCapacity)
				}
			}
			t.ID, t.Version, t.CreatedAt = newID("trg_"), 1, now
			renew()
		} else {
			var old Trigger
			if e := one(ctx, tx, "SELECT config,secret FROM triggers WHERE id=?", t.ID).into(jsonColumn{&old}, &sealed); e != nil {
				return e
			}
			if old.Action == ActionRoutine || (old.Schedule == nil) != (t.Schedule == nil) || old.Version != t.Version {
				return ErrConflict
			}
			// A credential may not silently gain a different action, stack, or target.
			// Rebinding rotates the key and invalidates the earlier queued grant.
			if old.StackID != t.StackID || old.TargetID != t.TargetID || old.Action != t.Action {
				renew()
			}
			t.Version++
			t.CreatedAt = old.CreatedAt
		}
		if t.stackOwn() { // one for each stack
			if n, e := count(ctx, tx, "SELECT COUNT(*) FROM triggers WHERE id<>? AND json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.stack_id')=?", t.ID, t.Action, t.StackID); e != nil || n > 0 {
				return cmp.Or(e, ErrConflict)
			}
		}
		t.UpdatedAt = now
		if e := write(ctx, tx, "INSERT INTO triggers(id,config,secret) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config,secret=excluded.secret", t.ID, marshal(t), sealed); e != nil {
			return e
		}
		return cancelQueued(ctx, tx, t.ID, now, ReasonTriggerChanged)
	})
	if e != nil {
		return Trigger{}, "", e
	}
	if t.Schedule != nil { // A scheduled grant has no externally usable signing credential.
		secret = ""
	}
	return t, secret, nil
}

// cancelQueued ends what a trigger has queued and nobody has claimed.
func cancelQueued(ctx context.Context, tx *sql.Tx, id string, now time.Time, reason string) error {
	queued, e := records[IncomingRequest](ctx, tx, "SELECT record FROM incoming_requests WHERE trigger_id=? AND status IN ('accepted','waiting')", id)
	if e != nil {
		return e
	}
	for _, r := range queued {
		was := r.Status
		if r.Waited() {
			if e := closeWaited(ctx, tx, r.ID, reason, now); e != nil {
				return e
			}
		}
		r.Status, r.Reason, r.UpdatedAt, r.Job = StatusCancelled, reason, now, ""
		if e := saveRequest(ctx, tx, r, was); e != nil {
			return e
		}
	}
	return nil
}

// CancelStep takes a routine's queued step off the queue, if nothing has begun
// on it. One that is claimed, or was never queued, is left as it is.
func (s *requests) CancelStep(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		r, e := firstRecord[IncomingRequest](ctx, tx, "SELECT record FROM incoming_requests WHERE id=?", id)
		if e != nil || r == nil || r.Status != StatusAccepted {
			return e
		}
		r.Status, r.Reason, r.UpdatedAt = StatusCancelled, ReasonRoutineStopped, s.now()
		return saveRequest(ctx, tx, *r, StatusAccepted)
	})
}

func (s *triggers) DeleteTrigger(ctx context.Context, id string, version int64) error {
	return s.retire(ctx, id, version, func(tx *sql.Tx, _ Trigger) error {
		if e := write(ctx, tx, "DELETE FROM trigger_validation WHERE trigger_id=?", id); e != nil {
			return e
		}
		return write(ctx, tx, "DELETE FROM triggers WHERE id=?", id)
	})
}

func (s *triggers) RotateTriggerSecret(ctx context.Context, id string, version int64) (string, error) {
	secret := newSecret()
	e := s.retire(ctx, id, version, func(tx *sql.Tx, t Trigger) error {
		if t.Schedule != nil {
			return ErrConflict
		}
		t.Version++
		t.UpdatedAt = s.now()
		return write(ctx, tx, "UPDATE triggers SET config=?,secret=? WHERE id=?", marshal(t), s.seal([]byte(secret)), id)
	})
	if e != nil {
		return "", e
	}
	return secret, nil
}

// retire makes a change that ends what a trigger was allowed to do so far.
func (s *triggers) retire(ctx context.Context, id string, version int64, change func(*sql.Tx, Trigger) error) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var t Trigger
		if e := one(ctx, tx, "SELECT config FROM triggers WHERE id=?", id).into(jsonColumn{&t}); e != nil {
			return e
		}
		if t.Version != version {
			return ErrConflict
		}
		if e := change(tx, t); e != nil {
			return e
		}
		return cancelQueued(ctx, tx, id, s.now(), ReasonTriggerRevoked)
	})
}

func requestDigest(body []byte) string { sum := sha256.Sum256(body); return hex.EncodeToString(sum[:]) }

// stackTrigger is a stack's one trigger of an action, or nil.
func (s *triggers) stackTrigger(ctx context.Context, stackID, action string) (*Trigger, error) {
	return firstRecord[Trigger](ctx, s.db, "SELECT config FROM triggers WHERE json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.stack_id')=?", action, stackID)
}

// firstRecord is the first record of a query, or nil when there is none.
func firstRecord[T any](ctx context.Context, q querier, query string, args ...any) (*T, error) {
	v := new(T)
	switch e := one(ctx, q, query, args...).into(jsonColumn{v}); {
	case errors.Is(e, ErrNotFound):
		return nil, nil
	case e != nil:
		return nil, e
	}
	return v, nil
}

// StackID names a stack in a trigger and in events: a stack made later has
// another one, and renaming changes nothing. It is empty for a stack without an
// ID or a creation time.
func StackID(id store.StackID, created time.Time) string {
	if id == "" || created.IsZero() {
		return ""
	}
	sum := sha256.Sum256([]byte(string(id) + "\x00" + created.UTC().Format(time.RFC3339Nano)))
	return "stack_" + hex.EncodeToString(sum[:])
}
