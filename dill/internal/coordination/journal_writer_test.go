//go:build linux || darwin

package coordination

// The journal's writer. Nothing in Dill starts a qualified operation any more,
// but the records stay a format that HoldQualified refuses on and that
// inspect and acknowledge read, so the tests of those still write them.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/umayr/brine/dill/internal/stacklock"
)

const testDaemon = "synthetic-daemon-1234"

func bounded() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 3*time.Second)
}

// Target is the daemon a record is written for.
type Target struct{ identity string }

func (t *Target) Identity() string { return t.identity }

// StartError correlates an operation whose Begin failed after its ID was
// allocated and state may have been installed.
type StartError struct {
	OperationID string
	cause       error
}

func (e *StartError) Error() string { return "operation start not durable; inspection required" }
func (e *StartError) Unwrap() error { return e.cause }

// Session is not safe for concurrent use. Close releases locks without changing
// any record; incomplete operations remain unknown, never replay instructions.
type Session struct {
	state              *State
	locks              []*stacklock.Lock
	record             Record
	poisoned, finished bool
}

func (s *Session) OperationID() string { return s.record.OperationID }

func (s *State) Begin(ctx context.Context, target *Target, stack, source string, resources []ResourceInput) (*Session, error) {
	if target == nil {
		return nil, errors.New("qualified target required")
	}
	if _, err := s.scope(target.Identity(), stack); err != nil {
		return nil, err
	}
	if source != "cli" && source != "brine" || ValidateInventory(resources) != nil {
		return nil, errors.New("unsupported operation metadata")
	}
	record := Record{Version: JournalVersion, Source: source, Target: target.Identity(), Stack: s.token("stack", stack), Resources: []Resource{}, State: "in_progress", Outcome: "unknown", Effects: "unknown"}
	for _, r := range resources {
		if !resourceOK(r) {
			return nil, errors.New("unsupported resource inventory")
		}
		record.Resources = append(record.Resources, Resource{r.Kind, s.token("resource:"+r.Kind, r.Name), r.Action})
	}
	keys := keysFor(s, record)
	locks, err := s.acquire(ctx, keys)
	if err != nil {
		return nil, err
	}
	session := &Session{state: s, locks: locks, record: record}
	for _, key := range keys {
		old, err := s.load(nameFor(key), record.Target, "")
		if err != nil {
			session.Close()
			return nil, err
		}
		if old != nil && needsInspection(*old) {
			session.Close()
			return nil, &InspectionRequired{old}
		}
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		session.Close()
		return nil, errors.New("operation entropy unavailable")
	}
	session.record.OperationID = "op_" + hex.EncodeToString(id[:])
	// Stack first, so a partial reservation install cannot free the same stack.
	stackKey := s.stackKey(record.Target, record.Stack)
	if err = s.save(nameFor(stackKey), session.record); err == nil {
		for i, key := range keys {
			if key == stackKey || i > 0 && key == keys[i-1] {
				continue
			}
			if err = s.save(nameFor(key), session.record); err != nil {
				break
			}
		}
	}
	if err != nil {
		session.Close()
		return nil, &StartError{OperationID: session.record.OperationID}
	}
	if err = ctx.Err(); err != nil {
		session.Close()
		return nil, &StartError{OperationID: session.record.OperationID, cause: err}
	}
	return session, nil
}

func (s *Session) Finish(outcome, effects string) error {
	if s.finished || s.poisoned || len(s.locks) == 0 {
		return errors.New("operation cannot be finished")
	}
	if !axesOK(outcome, effects) {
		return errors.New("invalid terminal axes")
	}
	r := s.record
	r.State = "terminal"
	r.Outcome = outcome
	r.Effects = effects
	if err := s.state.publish(r, false); err != nil {
		s.poisoned = true
		return errors.New("terminal outcome not durable; effects unknown; inspection required")
	}
	s.finished = true
	return nil
}

func (s *Session) Close() error { err := release(s.locks); s.locks = nil; return err }
