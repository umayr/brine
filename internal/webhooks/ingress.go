package webhooks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Saturation is retryable admission pressure, not evidence of a stack action.
var errAdmissionSaturated = errors.Join(ErrBusy, errors.New("webhook admission saturated"))

// Ingress is mounted outside cookie authentication on an exact /hooks/{id}
// POST route. It performs its own mandatory HMAC authentication. No cookie,
// bearer token, query argument or submitted action can expand the grant.
func (s *Service) Ingress(dispatcher TriggerDispatcher) http.Handler {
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
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		body, e := io.ReadAll(r.Body)
		if e != nil {
			var large *http.MaxBytesError
			if errors.As(e, &large) {
				fail(413, "request body too large")
			} else {
				fail(400, "request body could not be read")
			}
			return
		}
		accepted, e := s.Accept(r.Context(), id, r.Header.Get("Brine-Timestamp"), r.Header.Get("Brine-Signature"), body, dispatcher)
		if e != nil {
			refuse(w, e)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(accepted)
	})
}

// isPush reports whether the trigger takes a forge's push events, whose bodies
// are larger. Anything else, readable or not, is held to the small signed format.
func (s *Service) isPush(ctx context.Context, id string) bool {
	// Saturated: Accept says so without waiting for the database.
	select {
	case s.incomingWaiters <- struct{}{}:
		defer func() { <-s.incomingWaiters }()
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
	}
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (s *Service) Accept(ctx context.Context, id, timestamp, signature string, body []byte, dispatcher TriggerDispatcher) (IncomingRequest, error) {
	var zero IncomingRequest
	if len(body) > 4096 || len(timestamp) > 20 || len(signature) > 80 {
		return zero, ErrUnauthorized
	}
	ctx, cancelAccept := context.WithTimeout(ctx, 15*time.Second)
	defer cancelAccept()
	// Bound database lookup waiters before authentication too. This is a
	// resource limit, not action admission; no work is queued by this permit.
	select {
	case s.incomingWaiters <- struct{}{}:
		defer func() { <-s.incomingWaiters }()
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
	if Verify(key, timestamp, signature, body, s.now()) != nil || !trigger.Enabled || !s.now().Before(trigger.ExpiresAt) {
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
	return s.admit(ctx, trigger, config, input.ID, requestDigest(body), dispatcher)
}

// triggerKey reads a trigger, its stored form and its signing secret. An unknown
// trigger is unauthorized.
func (s *Service) triggerKey(ctx context.Context, id string) (trigger Trigger, config, key []byte, err error) {
	lookupCtx, stopLookup := context.WithTimeout(ctx, 5*time.Second)
	defer stopLookup()
	var sealed []byte
	e := s.db.QueryRowContext(lookupCtx, "SELECT config,secret FROM triggers WHERE id=?", id).Scan(&config, &sealed)
	if errors.Is(e, sql.ErrNoRows) {
		return trigger, nil, nil, ErrUnauthorized
	}
	if e != nil || json.Unmarshal(config, &trigger) != nil {
		return trigger, nil, nil, errStorage
	}
	if key, e = s.unseal(sealed); e != nil {
		return trigger, nil, nil, errStorage
	}
	return trigger, config, key, nil
}

// admit queues an authenticated delivery, once for each of its IDs.
func (s *Service) admit(ctx context.Context, trigger Trigger, config []byte, key, digest string, dispatcher TriggerDispatcher) (IncomingRequest, error) {
	var zero IncomingRequest
	id := trigger.ID
	waitCtx, stopWaiting := context.WithTimeout(ctx, 5*time.Second)
	defer stopWaiting()
	select {
	case s.incomingAdmission <- struct{}{}:
		defer func() { <-s.incomingAdmission }()
	case <-waitCtx.Done():
		return zero, errAdmissionSaturated
	}
	var refreshed []byte
	e := s.db.QueryRowContext(ctx, "SELECT config FROM triggers WHERE id=?", id).Scan(&refreshed)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return zero, errStorage
	}
	if errors.Is(e, sql.ErrNoRows) || !bytes.Equal(refreshed, config) || !s.now().Before(trigger.ExpiresAt) {
		return zero, ErrUnauthorized
	}
	// Authenticated duplicate delivery returns the same durable request, even
	// while the dispatcher is unavailable. It never queues another execution.
	var existing, digestBefore string
	var priorBinding []byte
	e = s.db.QueryRowContext(ctx, "SELECT record,digest,binding FROM incoming_requests WHERE trigger_id=? AND idempotency_key=?", id, key).Scan(&existing, &digestBefore, &priorBinding)
	if e == nil {
		if digest != digestBefore || !bytes.Equal(priorBinding, config) {
			return zero, ErrConflict
		}
		if json.Unmarshal([]byte(existing), &zero) != nil {
			return zero, errStorage
		}
		return zero, nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return zero, errStorage
	}
	if !s.incomingAdmissionAvailable() {
		return zero, errStorage
	}
	if dispatcher == nil {
		return zero, ErrUnsupported
	}
	if e = s.reserveValidation(ctx, trigger); e != nil {
		return zero, e
	}
	validateCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	validationErr := dispatcher.Validate(validateCtx, trigger)
	timedOut := validateCtx.Err() != nil
	cancel()
	if timedOut || errors.Is(validationErr, context.DeadlineExceeded) || errors.Is(validationErr, context.Canceled) {
		return zero, errStorage
	}
	if errors.Is(validationErr, ErrHostStack) {
		return zero, ErrHostStack
	}
	if validationErr != nil {
		return zero, ErrUnsupported
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return zero, errStorage
	}
	defer tx.Rollback()
	// Re-read after validation: concurrent changes or revocation must invalidate
	// the authenticated snapshot, not turn it into a newly expanded grant.
	var current []byte
	e = tx.QueryRowContext(ctx, "SELECT config FROM triggers WHERE id=?", id).Scan(&current)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return zero, errStorage
	}
	if errors.Is(e, sql.ErrNoRows) || !bytes.Equal(current, config) {
		return zero, ErrConflict
	}
	e = tx.QueryRowContext(ctx, "SELECT record,digest,binding FROM incoming_requests WHERE trigger_id=? AND idempotency_key=?", id, key).Scan(&existing, &digestBefore, &priorBinding)
	if e == nil {
		if digest != digestBefore || !bytes.Equal(priorBinding, config) {
			return zero, ErrConflict
		}
		if json.Unmarshal([]byte(existing), &zero) != nil {
			return zero, errStorage
		}
		return zero, nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return zero, errStorage
	}
	if !s.incomingAdmissionAvailable() {
		return zero, errStorage
	}
	now := s.now()
	if !now.Before(trigger.ExpiresAt) {
		return zero, ErrUnauthorized
	}
	var count int
	if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM incoming_requests WHERE trigger_id=? AND created>=?", id, encodeTime(now.Add(-time.Minute))).Scan(&count) != nil {
		return zero, errStorage
	}
	if count >= trigger.RequestsPerMinute {
		return zero, ErrRateLimited
	}
	if tx.QueryRowContext(ctx, busyQuery(trigger), trigger.StackID, trigger.TargetID).Scan(&count) != nil {
		return zero, errStorage
	}
	if count > 0 {
		return zero, ErrBusy
	}
	if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM incoming_requests WHERE status IN ('accepted','running')").Scan(&count) != nil {
		return zero, errStorage
	}
	if count >= 1000 {
		return zero, ErrCapacity
	}
	if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM incoming_requests").Scan(&count) != nil {
		return zero, errStorage
	}
	if count >= 100000 {
		return zero, ErrCapacity
	}
	accepted := IncomingRequest{ID: newID("req_"), TriggerID: id, IdempotencyKey: key, Status: "accepted", Binding: trigger, CreatedAt: now, UpdatedAt: now}
	if _, e = tx.ExecContext(ctx, "INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,'accepted',?,?)", accepted.ID, id, key, digest, config, marshal(accepted), encodeTime(now), encodeTime(now)); e != nil {
		return zero, errStorage
	}
	if tx.Commit() != nil {
		return zero, errStorage
	}
	return accepted, nil
}

func (s *Service) Requests(ctx context.Context, triggerID string) ([]IncomingRequest, error) {
	query := "SELECT record FROM incoming_requests"
	args := []any{}
	if triggerID != "" {
		query += " WHERE trigger_id=?"
		args = append(args, triggerID)
	}
	query += " ORDER BY created DESC,id LIMIT 200"
	rows, e := s.db.QueryContext(ctx, query, args...)
	if e != nil {
		return nil, errStorage
	}
	defer rows.Close()
	out := []IncomingRequest{}
	for rows.Next() {
		var b []byte
		var r IncomingRequest
		if rows.Scan(&b) != nil || json.Unmarshal(b, &r) != nil {
			return nil, errStorage
		}
		out = append(out, r)
	}
	if rows.Err() != nil {
		return nil, errStorage
	}
	return out, nil
}
