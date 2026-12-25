package webhooks

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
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
	// Job and MaxAgeHours are a backup's: the job it runs and how old the last
	// backup may get.
	Job         string `json:"job,omitempty"`
	MaxAgeHours int    `json:"max_age_hours,omitempty"`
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
}

// stackOwn is whether the trigger is set on its stack's page, one for each
// stack.
func (t Trigger) stackOwn() bool { return t.Action == ActionBackup || t.Action == ActionAutoUpdate }

// Expired is the one test of a trigger's end date.
func (t Trigger) Expired(now time.Time) bool {
	return !t.NoEndDate && !now.Before(t.ExpiresAt)
}

type IncomingRequest struct {
	// BackupID is what a backup run's job reads as BRINE_BACKUP_ID.
	BackupID       string    `json:"backup_id,omitempty"`
	Binding        Trigger   `json:"binding"`
	ID             string    `json:"id"`
	TriggerID      string    `json:"trigger_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	Status         string    `json:"status"`
	OperationID    string    `json:"operation_id,omitempty"`
	Outcome        string    `json:"outcome,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Deploy is the deploy the request sent, once it has, whose record says how
	// the request ended.
	Deploy *DeployRef `json:"deploy,omitempty"`
	// Change is what an update rule's request is to update.
	Change *UpdateChange `json:"change,omitempty"`
}

// DeployRef names a deploy record.
type DeployRef struct {
	Stack string `json:"stack"`
	ID    string `json:"id"`
}

// StatusSent is a result's status when the deploy it sent has no final answer
// yet. The request stays running until Settle says how it ended.
const StatusSent = "sent"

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
	Status, OperationID, Outcome, Reason string
	// Deploy goes with StatusSent.
	Deploy *DeployRef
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

func (s *Service) Triggers(ctx context.Context) ([]Trigger, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT config FROM triggers ORDER BY id")
	if e != nil {
		return nil, errStorage
	}
	defer rows.Close()
	out := []Trigger{}
	for rows.Next() {
		var b []byte
		var t Trigger
		if rows.Scan(&b) != nil || json.Unmarshal(b, &t) != nil {
			return nil, errStorage
		}
		out = append(out, t)
	}
	if rows.Err() != nil {
		return nil, errStorage
	}
	return out, nil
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

func (s *Service) SaveTrigger(ctx context.Context, t Trigger) (Trigger, string, error) {
	if !validID(t.StackID) || !validID(t.TargetID) || !(contains(Actions, t.Action) || (t.Schedule != nil && t.stackOwn())) || len(t.Name) == 0 || len(t.Name) > 100 {
		return Trigger{}, "", ErrInvalid
	}
	if t.Action == ActionBackup {
		if t.MaxAgeHours == 0 {
			t.MaxAgeHours = DefaultBackupMaxAgeHours
		}
		if t.Job == "" || len(t.Job) > 256 || t.MaxAgeHours < 1 || t.MaxAgeHours > maxBackupAgeHours {
			return Trigger{}, "", ErrInvalid
		}
	} else if t.Job != "" || t.MaxAgeHours != 0 {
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
	// A trigger saved without a date has none. A backup or an update rule never
	// has one: one that stopped by itself would go unnoticed.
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
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return Trigger{}, "", errStorage
	}
	defer tx.Rollback()
	var sealed []byte
	secret := ""
	if t.ID == "" {
		if t.Version != 0 {
			return Trigger{}, "", ErrConflict
		}
		// Those a stack owns are one of a kind for each stack, below.
		var count int
		if !t.stackOwn() && tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM triggers WHERE json_extract(CAST(config AS TEXT),'$.action') NOT IN (?,?)", ActionBackup, ActionAutoUpdate).Scan(&count) != nil {
			return Trigger{}, "", errStorage
		}
		if count >= maxTriggers {
			return Trigger{}, "", ErrCapacity
		}
		t.ID = newID("trg_")
		t.Version = 1
		t.CreatedAt = now
		secret, e = newSecret()
		if e != nil {
			return Trigger{}, "", e
		}
		sealed, e = s.seal([]byte(secret))
		if e != nil {
			return Trigger{}, "", e
		}
	} else {
		var b []byte
		var old Trigger
		e = tx.QueryRowContext(ctx, "SELECT config,secret FROM triggers WHERE id=?", t.ID).Scan(&b, &sealed)
		if errors.Is(e, sql.ErrNoRows) {
			return Trigger{}, "", ErrNotFound
		}
		if e != nil || json.Unmarshal(b, &old) != nil {
			return Trigger{}, "", errStorage
		}
		if (old.Schedule == nil) != (t.Schedule == nil) || old.Version != t.Version {
			return Trigger{}, "", ErrConflict
		}
		// A credential may not silently gain a different action, stack, or target.
		// Rebinding rotates the key and invalidates the earlier queued grant.
		if old.StackID != t.StackID || old.TargetID != t.TargetID || old.Action != t.Action {
			secret, e = newSecret()
			if e != nil {
				return Trigger{}, "", e
			}
			sealed, e = s.seal([]byte(secret))
			if e != nil {
				return Trigger{}, "", e
			}
		}
		t.Version++
		t.CreatedAt = old.CreatedAt
	}
	if t.stackOwn() { // one for each stack
		var others int
		if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM triggers WHERE id<>? AND json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.stack_id')=?", t.ID, t.Action, t.StackID).Scan(&others) != nil {
			return Trigger{}, "", errStorage
		}
		if others > 0 {
			return Trigger{}, "", ErrConflict
		}
	}
	t.UpdatedAt = now
	if _, e = tx.ExecContext(ctx, "INSERT INTO triggers(id,config,secret) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config,secret=excluded.secret", t.ID, marshal(t), sealed); e != nil {
		return Trigger{}, "", errStorage
	}
	if e = cancelQueuedTrigger(ctx, tx, t.ID, now, "trigger_changed"); e != nil {
		return Trigger{}, "", e
	}
	if tx.Commit() != nil {
		return Trigger{}, "", errStorage
	}
	if t.Schedule != nil {
		secret = ""
	} // A scheduled grant has no externally usable signing credential.
	return t, secret, nil
}
func cancelQueuedTrigger(ctx context.Context, tx *sql.Tx, id string, now time.Time, reason string) error {
	rows, e := tx.QueryContext(ctx, "SELECT record FROM incoming_requests WHERE trigger_id=? AND status='accepted'", id)
	if e != nil {
		return errStorage
	}
	out := []IncomingRequest{}
	for rows.Next() {
		var b []byte
		var r IncomingRequest
		if rows.Scan(&b) != nil || json.Unmarshal(b, &r) != nil {
			rows.Close()
			return errStorage
		}
		r.Status = "cancelled"
		r.Reason = reason
		r.UpdatedAt = now
		out = append(out, r)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return errStorage
	}
	for _, r := range out {
		if _, e = tx.ExecContext(ctx, "UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=?", r.Status, marshal(r), encodeTime(now), r.ID); e != nil {
			return errStorage
		}
	}
	return nil
}
func (s *Service) DeleteTrigger(ctx context.Context, id string, version int64) error {
	return s.changeTriggerKey(ctx, id, version, true, nil)
}
func (s *Service) RotateTriggerSecret(ctx context.Context, id string, version int64) (string, error) {
	secret, e := newSecret()
	if e != nil {
		return "", e
	}
	e = s.changeTriggerKey(ctx, id, version, false, []byte(secret))
	if e != nil {
		return "", e
	}
	return secret, nil
}
func (s *Service) changeTriggerKey(ctx context.Context, id string, version int64, remove bool, key []byte) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	var b []byte
	var t Trigger
	e = tx.QueryRowContext(ctx, "SELECT config FROM triggers WHERE id=?", id).Scan(&b)
	if errors.Is(e, sql.ErrNoRows) {
		return ErrNotFound
	}
	if e != nil || json.Unmarshal(b, &t) != nil {
		return errStorage
	}
	if t.Version != version || (!remove && t.Schedule != nil) {
		return ErrConflict
	}
	if remove {
		if _, e = tx.ExecContext(ctx, "DELETE FROM trigger_validation WHERE trigger_id=?", id); e != nil {
			return errStorage
		}
		_, e = tx.ExecContext(ctx, "DELETE FROM triggers WHERE id=?", id)
	} else {
		var sealed []byte
		sealed, e = s.seal(key)
		if e != nil {
			return e
		}
		t.Version++
		t.UpdatedAt = s.now()
		_, e = tx.ExecContext(ctx, "UPDATE triggers SET config=?,secret=? WHERE id=?", marshal(t), sealed, id)
	}
	if e != nil {
		return errStorage
	}
	if e = cancelQueuedTrigger(ctx, tx, id, s.now(), "trigger_revoked"); e != nil {
		return e
	}
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
}
func requestDigest(body []byte) string { sum := sha256.Sum256(body); return hex.EncodeToString(sum[:]) }
