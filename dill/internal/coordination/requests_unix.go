//go:build linux || darwin

package coordination

// The request journal keeps one record per caller-chosen request ID, forever,
// beside the coordination journal in the same state directory, so that an ID
// never runs twice. What became of each resource is kept only for the newest
// requests of a stack and for those that are unresolved (see trim); the other
// records share files (see retire). A request holds
// its own lock while it is live, which is how an interrupted one is told from a
// running one, and its stack's lock while it works.
//
//	received  claimed; nothing on the engine has changed
//	running   about to change, or changing, the engine
//	finished  has an outcome

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/dill/internal/stacklock"
)

const (
	requestVersion   = "dill.request/1"
	maxRequestRecord = 4 << 20
	requestWait      = 10 * time.Second
	momentsWait      = 2 * time.Second
	// keptRequests is how many resolved requests of a stack keep their
	// resources.
	keptRequests = 20

	PhaseReceived = "received"
	PhaseRunning  = "running"
	PhaseFinished = "finished"

	OutcomeSucceeded = "succeeded"
	OutcomeDeclined  = "declined"
	OutcomeCancelled = "cancelled"
	OutcomeFailed    = "failed"
	OutcomeUnknown   = "unknown"

	RequestFenced      = "fenced"
	RequestInterrupted = "interrupted"

	// ActionJobStart records each run before it starts its container, and the
	// records say what became of it. So it never leaves its stack blocked.
	ActionJobStart = "job_start"
)

var (
	ErrRequestInvalid  = errors.New("invalid request")
	ErrRequestNotFound = errors.New("request not recorded")
	// ErrRequestState means the journal cannot be read or written. A record
	// that is damaged is never treated as absent.
	ErrRequestState  = errors.New("request journal unavailable; inspection required")
	ErrRequestReused = errors.New("request ID was used for a different request")
	ErrStackBusy     = errors.New("stack is busy")
	ErrNotBlocking   = errors.New("request does not block its stack")
)

// BlockedError names the request whose unknown outcome blocks a stack.
type BlockedError struct{ RequestID string }

func (*BlockedError) Error() string { return "stack is blocked by an unknown outcome" }

// RequestResource is what happened to one resource.
type RequestResource struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Service     string `json:"service,omitempty"`
	Verb        string `json:"verb"`
	State       string `json:"state,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Detail      string `json:"detail,omitempty"`
	ContainerID string `json:"containerId,omitempty"`
	ImageID     string `json:"imageId,omitempty"`
	// Omitted when false, so that a record without them is read by a version
	// that does not know them.
	Stopped   bool `json:"stopped,omitempty"`
	Restarted bool `json:"restarted,omitempty"`
}

// RequestStep is one thing a request did, in the words of its caller. It holds
// no text of the engine's or an app's.
type RequestStep struct {
	Kind     string    `json:"kind"`
	Resource string    `json:"resource,omitempty"` // its kind
	Name     string    `json:"name,omitempty"`
	Service  string    `json:"service,omitempty"`
	State    string    `json:"state"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
	Cause    string    `json:"cause,omitempty"`
	ExitCode *int      `json:"exitCode,omitempty"`
}

// RequestRecord is the journal entry of one request. It must never hold a
// variable or secret value.
type RequestRecord struct {
	Version string `json:"version"`
	ID      string `json:"id"`
	// Fingerprint identifies the request, keyed by the caller. A fenced ID has
	// none.
	Fingerprint  string            `json:"fingerprint,omitempty"`
	Engine       string            `json:"engine,omitempty"`
	Stack        string            `json:"stack,omitempty"`
	Action       string            `json:"action,omitempty"`
	Phase        string            `json:"phase"`
	Outcome      string            `json:"outcome,omitempty"`
	Reason       string            `json:"reason,omitempty"`
	Resources    []RequestResource `json:"resources,omitempty"`
	Steps        []RequestStep     `json:"steps,omitempty"`
	Events       uint64            `json:"events,omitempty"`
	Acknowledged bool              `json:"acknowledged,omitempty"`
}

func (r RequestRecord) valid(id string) bool {
	if r.Version != requestVersion || r.ID != id {
		return false
	}
	switch r.Phase {
	case PhaseReceived, PhaseRunning:
		return r.Outcome == "" && !r.Acknowledged
	case PhaseFinished:
		return slices.Contains([]string{OutcomeSucceeded, OutcomeDeclined, OutcomeCancelled, OutcomeFailed, OutcomeUnknown}, r.Outcome) &&
			(!r.Acknowledged || r.Outcome == OutcomeUnknown)
	}
	return false
}

func (s *State) requestKey(id string) [32]byte { return s.lockKey("request", id) }
func (s *State) headKey(engine, stack string) [32]byte {
	return s.lockKey("request-stack:"+engine, stack)
}
func recordName(id string) string { return "request-" + id + ".json" }

func (s *State) readRequest(id string) (RequestRecord, error) {
	var r RequestRecord
	data, err := s.readFile(recordName(id), maxRequestRecord)
	if errors.Is(err, os.ErrNotExist) {
		all, err := s.readRetired(retiredName(id))
		if err != nil {
			return r, err
		}
		r, found := all[id]
		if !found {
			return r, ErrRequestNotFound
		}
		if !r.valid(id) || r.Phase != PhaseFinished {
			return RequestRecord{}, ErrRequestState
		}
		return r, nil
	}
	if err != nil || decodeRecords(data, &r) != nil || !r.valid(id) {
		return RequestRecord{}, ErrRequestState
	}
	return r, nil
}

// decodeRecords reads one record or a file of them, and nothing this version
// does not know.
func decodeRecords(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return ErrRequestState
	}
	return nil
}

func (s *State) writeRequest(r RequestRecord) error {
	data, err := json.Marshal(r)
	if err != nil || len(data) > maxRequestRecord || !r.valid(r.ID) || s.replace(recordName(r.ID), data) != nil {
		return ErrRequestState
	}
	return nil
}

// settle records what became of a request whose process is gone. The caller
// holds the request's lock.
func (s *State) settle(r RequestRecord) (RequestRecord, error) {
	switch r.Phase {
	case PhaseReceived:
		r.Outcome = OutcomeDeclined
	case PhaseRunning:
		r.Outcome = OutcomeUnknown
		if r.Action == ActionJobStart {
			r.Outcome = OutcomeFailed
		}
	default:
		return r, nil
	}
	r.Phase, r.Reason = PhaseFinished, RequestInterrupted
	return r, s.writeRequest(r)
}

// Lookup returns the record of a request, settling one that was interrupted.
func (s *State) Lookup(ctx context.Context, id string) (RequestRecord, error) {
	if !hexID(id, 32) {
		return RequestRecord{}, ErrRequestInvalid
	}
	if err := ctx.Err(); err != nil {
		return RequestRecord{}, err
	}
	r, err := s.readRequest(id)
	if err != nil || r.Phase == PhaseFinished {
		return r, err
	}
	lock, err := stacklock.TryAcquireAt(s.dir, s.requestKey(id))
	if errors.Is(err, stacklock.ErrBusy) {
		return r, nil
	}
	if err != nil {
		return RequestRecord{}, ErrRequestState
	}
	defer lock.Release()
	if r, err = s.readRequest(id); err != nil {
		return r, err
	}
	return s.settle(r)
}

// claim returns the request's lock for an ID not yet recorded, or else the
// record with no lock.
func (s *State) claim(ctx context.Context, id string) (*stacklock.Lock, RequestRecord, error) {
	var none RequestRecord
	for {
		if err := ctx.Err(); err != nil {
			return nil, none, err
		}
		lock, err := stacklock.TryAcquireAt(s.dir, s.requestKey(id))
		busy := errors.Is(err, stacklock.ErrBusy)
		if err != nil && !busy {
			return nil, none, ErrRequestState
		}
		r, err := s.readRequest(id)
		switch {
		case errors.Is(err, ErrRequestNotFound):
			if !busy {
				return lock, none, nil
			}
			// The holder is about to write it, or was only looking.
			select {
			case <-ctx.Done():
				return nil, none, ctx.Err()
			case <-time.After(10 * time.Millisecond):
				continue
			}
		case err == nil && !busy:
			r, err = s.settle(r)
		}
		if lock != nil {
			// A finished request's lock guards nothing, and retire may have
			// been here before it was made.
			if err == nil && r.Phase == PhaseFinished {
				_ = stacklock.RemoveAt(s.dir, s.requestKey(id))
			}
			lock.Release()
		}
		return nil, r, err
	}
}

// PendingRequest is a request this process owns. It is not safe for concurrent
// use.
type PendingRequest struct {
	state       *State
	lock, stack *stacklock.Lock
	record      RequestRecord
}

// Admit records a new request before anything else is done with it. For an ID
// already recorded it returns the record and no PendingRequest, and
// ErrRequestReused if the fingerprint differs. The engine may be empty until
// SetEngine, which comes before Lock.
func (s *State) Admit(ctx context.Context, id, fingerprint, engine, stack, action string) (*PendingRequest, RequestRecord, error) {
	var none RequestRecord
	if !hexID(id, 32) || fingerprint == "" || stack == "" || action == "" {
		return nil, none, ErrRequestInvalid
	}
	lock, existing, err := s.claim(ctx, id)
	if err != nil {
		return nil, none, err
	}
	if lock == nil {
		if existing.Fingerprint != "" && existing.Fingerprint != fingerprint {
			return nil, none, ErrRequestReused
		}
		return nil, existing, nil
	}
	r := RequestRecord{Version: requestVersion, ID: id, Fingerprint: fingerprint, Engine: engine, Stack: stack, Action: action, Phase: PhaseReceived}
	if err := s.writeRequest(r); err != nil {
		lock.Release()
		return nil, none, err
	}
	return &PendingRequest{state: s, lock: lock, record: r}, r, nil
}

// Fence records an unseen ID as declined so that it can never be admitted.
func (s *State) Fence(ctx context.Context, id string) (RequestRecord, error) {
	if !hexID(id, 32) {
		return RequestRecord{}, ErrRequestInvalid
	}
	lock, existing, err := s.claim(ctx, id)
	if err != nil || lock == nil {
		return existing, err
	}
	defer lock.Release()
	r := RequestRecord{Version: requestVersion, ID: id, Phase: PhaseFinished, Outcome: OutcomeDeclined, Reason: RequestFenced}
	if err := s.writeRequest(r); err != nil {
		return RequestRecord{}, err
	}
	return r, nil
}

// head is the last request that started changing a stack on an engine.
type head struct {
	RequestID string `json:"requestId"`
}

func (s *State) headName(engine, stack string) string {
	key := s.headKey(engine, stack)
	return "stack-" + nameFor(key)
}

// SetEngine records the engine of a request admitted without one.
func (p *PendingRequest) SetEngine(engine string) error {
	if p.lock == nil || p.stack != nil || p.record.Phase != PhaseReceived || p.record.Engine != "" || engine == "" {
		return ErrRequestInvalid
	}
	r := p.record
	r.Engine = engine
	if err := p.state.writeRequest(r); err != nil {
		return err
	}
	p.record = r
	return nil
}

// Lock takes the stack's lock without waiting and refuses a blocked stack.
func (p *PendingRequest) Lock(ctx context.Context) error {
	if p.lock == nil || p.stack != nil || p.record.Engine == "" {
		return ErrRequestInvalid
	}
	s := p.state
	lock, err := s.TryLockStack(ctx, p.record.Engine, p.record.Stack)
	if err != nil {
		return err
	}
	p.stack = lock
	return nil
}

// checkBlocked is called with the stack's lock held, so a head still running
// belongs to a process that is gone.
func (s *State) checkBlocked(ctx context.Context, engine, stack string) error {
	data, err := s.readFile(s.headName(engine, stack), 1024)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var h head
	if err != nil || json.Unmarshal(data, &h) != nil || !hexID(h.RequestID, 32) {
		return ErrRequestState
	}
	r, err := s.readRequest(h.RequestID)
	if err != nil {
		return ErrRequestState
	}
	if r.Phase != PhaseFinished {
		ctx, cancel := context.WithTimeout(ctx, requestWait)
		defer cancel()
		lock, err := stacklock.AcquireAt(ctx, s.dir, s.requestKey(h.RequestID))
		if err != nil {
			return ErrRequestState
		}
		defer lock.Release()
		if r, err = s.readRequest(h.RequestID); err != nil {
			return ErrRequestState
		}
		if r, err = s.settle(r); err != nil {
			return err
		}
	}
	if r.Outcome == OutcomeUnknown && !r.Acknowledged {
		return &BlockedError{r.ID}
	}
	return nil
}

// Start must return before the first change to the engine. From here an
// interruption leaves an unknown outcome that blocks the stack.
func (p *PendingRequest) Start() error {
	if p.lock == nil || p.stack == nil || p.record.Phase != PhaseReceived {
		return ErrRequestInvalid
	}
	s := p.state
	data, err := json.Marshal(head{p.record.ID})
	// The head comes first: there is never a running record it does not name.
	if err != nil || s.replace(s.headName(p.record.Engine, p.record.Stack), data) != nil {
		return ErrRequestState
	}
	r := p.record
	r.Phase = PhaseRunning
	if err := s.writeRequest(r); err != nil {
		return err
	}
	p.record = r
	return nil
}

// SetSteps is what the next Update or Finish saves as the request's steps.
func (p *PendingRequest) SetSteps(steps []RequestStep) { p.record.Steps = steps }

// Update saves the progress of a running request.
func (p *PendingRequest) Update(resources []RequestResource, events uint64) error {
	if p.lock == nil || p.record.Phase != PhaseRunning {
		return ErrRequestInvalid
	}
	p.record.Resources, p.record.Events = slices.Clone(resources), events
	return p.state.writeRequest(p.record)
}

// Finish records the outcome and releases the request. Only a started request
// can be unknown, and a started one is not declined. If it fails the record
// stays as it was and is settled as interrupted.
func (p *PendingRequest) Finish(outcome, reason string, resources []RequestResource, events uint64) (RequestRecord, error) {
	started := p.record.Phase == PhaseRunning
	if p.lock == nil || outcome == OutcomeUnknown && !started || outcome == OutcomeDeclined && started {
		return RequestRecord{}, ErrRequestInvalid
	}
	r := p.record
	r.Phase, r.Outcome, r.Reason = PhaseFinished, outcome, reason
	r.Resources, r.Events = slices.Clone(resources), events
	if !r.valid(r.ID) {
		return RequestRecord{}, ErrRequestInvalid
	}
	defer p.Close()
	if err := p.state.writeRequest(r); err != nil {
		return RequestRecord{}, err
	}
	p.record = r
	if p.stack != nil {
		p.state.trim(r.Engine, r.Stack)
	}
	return r, nil
}

// trim drops the resources and steps of a stack's old resolved requests, which
// are what makes the journal grow, and retires every resolved request with none.
// A request's ID, fingerprint and outcome stay for good, so that a repeated ID is
// still seen however late it comes, and Lookup never denies what ran. A request
// that is live or has an unaccepted unknown outcome is left whole, as is a record
// that cannot be read. It is best effort: what fails is tried again after the
// next request. The caller holds the stack's lock.
func (s *State) trim(engine, stack string) {
	entries, err := s.names()
	if err != nil {
		return
	}
	type old struct {
		record   RequestRecord
		modified int64
	}
	var all []old
	var done []RequestRecord
	for _, name := range entries {
		id, isRequest := strings.CutPrefix(name, "request-")
		id, isJSON := strings.CutSuffix(id, ".json")
		if !isRequest || !isJSON || !hexID(id, 32) {
			continue
		}
		var st unix.Stat_t
		if unix.Fstatat(int(s.dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
			continue
		}
		r, err := s.readRequest(id)
		if err != nil || r.Phase != PhaseFinished || r.Outcome == OutcomeUnknown && !r.Acknowledged {
			continue
		}
		if len(r.Resources)+len(r.Steps) == 0 {
			done = append(done, r)
		} else if r.Engine == engine && r.Stack == stack {
			all = append(all, old{r, st.Mtim.Nano()})
		}
	}
	slices.SortFunc(all, func(a, b old) int { return cmp.Compare(b.modified, a.modified) })
	for i := keptRequests; i < len(all); i++ {
		r := all[i].record
		r.Resources, r.Steps = nil, nil
		done = append(done, r)
	}
	s.retire(done)
}

// names lists the state directory through a descriptor of its own: btrfs lists
// only what existed when a descriptor was opened.
func (s *State) names() ([]string, error) {
	fd, err := unix.Openat(int(s.dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), "coordination state")
	defer dir.Close()
	return dir.Readdirnames(-1)
}

// Close releases the locks without recording anything. It is safe to repeat.
func (p *PendingRequest) Close() {
	if p.stack != nil {
		p.stack.Release()
		p.stack = nil
	}
	if p.lock != nil {
		p.lock.Release()
		p.lock = nil
	}
}

// Accept records an operator's word that an unknown outcome was inspected, and
// unblocks the stack. Nothing is retried or replayed.
func (s *State) Accept(ctx context.Context, id string) (RequestRecord, error) {
	r, err := s.Lookup(ctx, id)
	if err != nil {
		return r, err
	}
	// The watcher of the stack's jobs looks every so often whether the stack is
	// still blocked. It then holds both locks for a moment.
	if r.Phase != PhaseFinished {
		lock, err := s.await(ctx, s.requestKey(id))
		if err != nil {
			return RequestRecord{}, err
		}
		if r, err = s.readRequest(id); err == nil {
			r, err = s.settle(r)
		}
		lock.Release()
		if err != nil {
			return r, err
		}
	}
	if r.Outcome != OutcomeUnknown || r.Acknowledged {
		return RequestRecord{}, ErrNotBlocking
	}
	lock, err := s.await(ctx, s.headKey(r.Engine, r.Stack))
	if err != nil {
		return RequestRecord{}, err
	}
	defer lock.Release()
	// Read again under the lock: another caller may have accepted it.
	if r, err = s.readRequest(id); err != nil {
		return r, err
	}
	if r.Acknowledged {
		return RequestRecord{}, ErrNotBlocking
	}
	r.Acknowledged = true
	if err := s.writeRequest(r); err != nil {
		return RequestRecord{}, err
	}
	return r, nil
}

// await takes a lock that another may hold for a moment. One held for longer is
// ErrStackBusy.
func (s *State) await(ctx context.Context, key [32]byte) (*stacklock.Lock, error) {
	wait, cancel := context.WithTimeout(ctx, momentsWait)
	defer cancel()
	lock, err := stacklock.AcquireAt(wait, s.dir, key)
	switch {
	case err == nil:
		return lock, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, stacklock.ErrBusy):
		return nil, ErrStackBusy
	}
	return nil, ErrRequestState
}
