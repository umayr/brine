package webhooks

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Saturation is retryable admission pressure, not evidence of a stack action.
var errAdmissionSaturated = errors.Join(ErrBusy, errors.New("webhook admission saturated"))

// ingress takes deliveries into the queue.
type ingress struct {
	*requests
	admission, waiters chan struct{}
	pushReads          pushReads
	// BodyTimeout is how long a delivery's body may take to arrive. It is set
	// before Ingress serves.
	BodyTimeout time.Duration
}

// bodyTimeout is how long a delivery's body may take to arrive.
const bodyTimeout = 5 * time.Second

// Ingress is mounted outside cookie authentication on an exact /hooks/{id}
// POST route. It performs its own mandatory HMAC authentication. No cookie,
// bearer token, query argument or submitted action can expand the grant.
func (s *ingress) Ingress(dispatcher TriggerDispatcher) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fail := func(code int, message string) {
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]string{"error": message})
		}
		id := strings.TrimPrefix(r.URL.Path, "/hooks/")
		if r.Method != http.MethodPost || !strings.HasPrefix(id, "trg_") || !validID(id) || r.URL.Path != "/hooks/"+id || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
			fail(404, "not found")
			return
		}
		if s.isPush(r.Context(), id) {
			s.servePush(w, r, id, dispatcher)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			fail(415, "expected application/json")
			return
		}
		body, ok := s.readBody(w, r, 4096)
		if !ok {
			return
		}
		accepted, e := s.Accept(r.Context(), id, r.Header.Get("Brine-Timestamp"), r.Header.Get("Brine-Signature"), body, dispatcher)
		if e != nil {
			refuse(w, e)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		if accepted.Binding.Action == ActionRoutine {
			json.NewEncoder(w).Encode(map[string]string{"run": accepted.OperationID})
			return
		}
		json.NewEncoder(w).Encode(Shown(accepted)[0])
	})
}

// readBody reads a delivery's body of at most limit bytes, which has BodyTimeout
// to arrive. When it cannot, it answers and returns false.
func (s *ingress) readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	// A writer that takes no deadline, such as a test's recorder, is read
	// without one.
	deadline := http.NewResponseController(w)
	_ = deadline.SetReadDeadline(time.Now().Add(s.BodyTimeout))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		// The rest of the request has no such limit. After a failure it stays,
		// so that the server does not wait for what is left of the body.
		_ = deadline.SetReadDeadline(time.Time{})
		return body, true
	}
	code, message := 400, "request body could not be read"
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		code, message = 413, "request body too large"
	} else if errors.Is(err, os.ErrDeadlineExceeded) {
		code, message = 408, "the request body did not arrive in time"
	}
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
	return nil, false
}

// isPush reports whether the trigger takes a forge's push events, whose bodies
// are larger. Anything else, readable or not, is held to the small signed format.
func (s *ingress) isPush(ctx context.Context, id string) bool {
	// Saturated: Accept says so without waiting for the database.
	select {
	case s.waiters <- struct{}{}:
		defer func() { <-s.waiters }()
	default:
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var action string
	return s.db.QueryRowContext(ctx, "SELECT json_extract(CAST(config AS TEXT),'$.action') FROM triggers WHERE id=?", id).Scan(&action) == nil && action == ActionGitPush
}

// refuse answers a delivery that started nothing.
func refuse(w http.ResponseWriter, e error) {
	code := 503
	message := "webhook service unavailable"
	switch {
	case errors.Is(e, ErrUnauthorized), errors.Is(e, ErrNotFound):
		code = 401
		message = "webhook authentication failed"
	case errors.Is(e, ErrInvalid):
		code = 400
		message = "invalid webhook request"
	case errors.Is(e, ErrConflict):
		code = 409
		message = "idempotency key reused with different input or trigger changed"
	case errors.Is(e, errAdmissionSaturated):
		code = 429
		message = "webhook admission busy; retry the same request id"
		w.Header().Set("Retry-After", "1")
	case errors.Is(e, ErrBusy):
		code = 409
		message = "stack action blocked by a queued, active, or unresolved request"
	case errors.Is(e, ErrRateLimited):
		code = 429
		message = "webhook request rate exceeded"
		w.Header().Set("Retry-After", "60")
	case errors.Is(e, ErrHostStack):
		code = 403
		message = "the stack deploys to another target than this trigger's; nothing was run"
	case errors.Is(e, ErrUnsupported):
		code = 403
		message = "action unavailable; existing admission and review rules apply"
	case errors.Is(e, ErrOff):
		code = 403
		message = "webhooks are off in Settings; nothing was run"
	}
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (s *ingress) Accept(ctx context.Context, id, timestamp, signature string, body []byte, dispatcher TriggerDispatcher) (IncomingRequest, error) {
	var zero IncomingRequest
	if len(body) > 4096 || len(timestamp) > 20 || len(signature) > 80 {
		return zero, ErrUnauthorized
	}
	ctx, cancelAccept := context.WithTimeout(ctx, 15*time.Second)
	defer cancelAccept()
	// Bound database lookup waiters before authentication too. This is a
	// resource limit, not action admission; no work is queued by this permit.
	select {
	case s.waiters <- struct{}{}:
		defer func() { <-s.waiters }()
	default:
		return zero, errAdmissionSaturated
	}
	trigger, config, key, e := s.triggerKey(ctx, id)
	if e != nil {
		return zero, e
	}
	defer clear(key)
	if trigger.Schedule != nil || trigger.Action == ActionGitPush {
		return zero, ErrUnauthorized
	}
	if Verify(key, timestamp, signature, body, s.now()) != nil || !trigger.Enabled || trigger.Expired(s.now()) {
		return zero, ErrUnauthorized
	}
	var input struct {
		ID string `json:"id"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	// Exactly one semantic lowercase id member; struct decoding alone accepts
	// duplicate members and case-insensitive aliases.
	open, openErr := decoder.Token()
	field, fieldErr := decoder.Token()
	if openErr != nil || open != json.Delim('{') || fieldErr != nil || field != "id" || decoder.Decode(&input.ID) != nil {
		return zero, ErrInvalid
	}
	close, closeErr := decoder.Token()
	if closeErr != nil || close != json.Delim('}') || decoder.Decode(new(any)) != io.EOF || !validID(input.ID) {
		return zero, ErrInvalid
	}
	delivery := admission{trigger, config, input.ID, requestDigest(body)}
	if trigger.Action == ActionRoutine {
		return s.startRoutine(ctx, delivery, dispatcher)
	}
	return s.admit(ctx, delivery, dispatcher)
}

// triggerKey reads a trigger, its stored form and its signing secret. An unknown
// trigger is unauthorized.
func (s *ingress) triggerKey(ctx context.Context, id string) (trigger Trigger, config, key []byte, err error) {
	lookupCtx, stopLookup := context.WithTimeout(ctx, 5*time.Second)
	defer stopLookup()
	var sealed []byte
	e := one(lookupCtx, s.db, "SELECT config,secret FROM triggers WHERE id=?", id).into(&config, &sealed)
	if errors.Is(e, ErrNotFound) {
		return trigger, nil, nil, ErrUnauthorized
	}
	if e == nil && json.Unmarshal(config, &trigger) != nil {
		e = storage(errDamaged)
	}
	if e == nil {
		key, e = s.unseal(sealed)
	}
	return trigger, config, key, e
}

// admission is one authenticated delivery on its way into the queue. config is
// the trigger as it was stored when the delivery was authenticated.
type admission struct {
	trigger     Trigger
	config      []byte
	key, digest string
}

// admit queues an authenticated delivery, once for each of its IDs.
func (s *ingress) admit(ctx context.Context, a admission, dispatcher TriggerDispatcher) (IncomingRequest, error) {
	var zero IncomingRequest
	waitCtx, stopWaiting := context.WithTimeout(ctx, 5*time.Second)
	defer stopWaiting()
	select {
	case s.admission <- struct{}{}:
		defer func() { <-s.admission }()
	case <-waitCtx.Done():
		return zero, errAdmissionSaturated
	}
	if stands, e := a.stands(ctx, s.db); e != nil || !stands || a.trigger.Expired(s.now()) {
		return zero, cmp.Or(e, ErrUnauthorized)
	}
	// Authenticated duplicate delivery returns the same durable request, even
	// while the dispatcher is unavailable. It never queues another execution.
	if before, e := a.earlier(ctx, s.db); !errors.Is(e, ErrNotFound) {
		return before, e
	}
	if s.incoming.stopped() {
		return zero, errStorage
	}
	if dispatcher == nil {
		return zero, ErrUnsupported
	}
	if e := s.reserveValidation(ctx, a.trigger); e != nil {
		return zero, e
	}
	validateCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	validationErr := dispatcher.Validate(validateCtx, a.trigger)
	timedOut := validateCtx.Err() != nil
	cancel()
	switch {
	case timedOut || errors.Is(validationErr, context.DeadlineExceeded) || errors.Is(validationErr, context.Canceled):
		return zero, errStorage
	case errors.Is(validationErr, ErrHostStack):
		return zero, ErrHostStack
	case validationErr != nil:
		return zero, ErrUnsupported
	}
	var accepted IncomingRequest
	e := s.inTx(ctx, func(tx *sql.Tx) (e error) {
		accepted, e = s.accept(ctx, tx, a)
		return e
	})
	if e != nil {
		return zero, e
	}
	return accepted, nil
}

// stands reports whether the trigger is still stored as it was.
func (a admission) stands(ctx context.Context, q querier) (bool, error) {
	var now []byte
	e := one(ctx, q, "SELECT config FROM triggers WHERE id=?", a.trigger.ID).into(&now)
	if errors.Is(e, ErrNotFound) {
		return false, nil
	}
	return bytes.Equal(now, a.config), e
}

// earlier is the request that the same delivery made before, or ErrNotFound.
func (a admission) earlier(ctx context.Context, q querier) (IncomingRequest, error) {
	var r IncomingRequest
	var record, binding []byte
	var digest string
	if e := one(ctx, q, "SELECT record,digest,binding FROM incoming_requests WHERE trigger_id=? AND idempotency_key=?", a.trigger.ID, a.key).into(&record, &digest, &binding); e != nil {
		return r, e
	}
	if digest != a.digest || !bytes.Equal(binding, a.config) {
		return r, ErrConflict
	}
	if json.Unmarshal(record, &r) != nil {
		return IncomingRequest{}, storage(errDamaged)
	}
	return r, nil
}

// accept decides after the dispatcher's validation, and queues. Everything is
// read again: concurrent changes or revocation must invalidate the authenticated
// snapshot, not turn it into a newly expanded grant.
func (s *ingress) accept(ctx context.Context, tx *sql.Tx, a admission) (IncomingRequest, error) {
	var zero IncomingRequest
	t := a.trigger
	if stands, e := a.stands(ctx, tx); e != nil || !stands {
		return zero, cmp.Or(e, ErrConflict)
	}
	if before, e := a.earlier(ctx, tx); !errors.Is(e, ErrNotFound) {
		return before, e
	}
	if s.incoming.stopped() {
		return zero, errStorage
	}
	now := s.now()
	if t.Expired(now) {
		return zero, ErrUnauthorized
	}
	if n, e := count(ctx, tx, requestsSince, t.ID, encodeTime(now.Add(-time.Minute))); e != nil || n >= t.RequestsPerMinute {
		return zero, cmp.Or(e, ErrRateLimited)
	}
	if n, e := count(ctx, tx, busyQuery(t), t.StackID, t.TargetID); e != nil || n > 0 {
		return zero, cmp.Or(e, ErrBusy)
	}
	if e := queueRoom(ctx, tx); e != nil {
		return zero, e
	}
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: a.key, Status: StatusAccepted, Binding: t, CreatedAt: now, UpdatedAt: now}
	if e := saveRequest(ctx, tx, r, ""); e != nil {
		return zero, e
	}
	// What earlier compares the same delivery with: its body, and the trigger as
	// it is stored.
	return r, write(ctx, tx, "UPDATE incoming_requests SET digest=?,binding=? WHERE id=?", a.digest, a.config, r.ID)
}

// busyQuery counts what keeps a stack and target from taking t's next request. A
// push may queue behind a running one, whose pull may be older than it; the
// worker still runs a stack's requests one at a time.
func busyQuery(t Trigger) string {
	if t.Action == ActionGitPush {
		return strings.Replace(busyRequests, "'running',", "", 1)
	}
	return busyRequests
}

func (s *ingress) reserveValidation(ctx context.Context, t Trigger) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if n, e := count(ctx, tx, busyQuery(t), t.StackID, t.TargetID); e != nil || n > 0 {
			return cmp.Or(e, ErrBusy)
		}
		var window int64
		var used int
		nowWindow := s.now().Unix() / 60
		e := one(ctx, tx, "SELECT window,used FROM trigger_validation WHERE trigger_id=?", t.ID).into(&window, &used)
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		if window != nowWindow {
			used = 0
		}
		if used >= t.RequestsPerMinute {
			return ErrRateLimited
		}
		return write(ctx, tx, "INSERT INTO trigger_validation(trigger_id,window,used) VALUES(?,?,?) ON CONFLICT(trigger_id) DO UPDATE SET window=excluded.window,used=excluded.used", t.ID, nowWindow, used+1)
	})
}
