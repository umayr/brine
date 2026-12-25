package webhooks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"time"
)

func (s *Service) Run(ctx context.Context) error {
	s.lifecycle.Lock()
	if s.closed || !s.running.CompareAndSwap(false, true) {
		s.lifecycle.Unlock()
		return ErrConflict
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	done := s.done
	s.lifecycle.Unlock()
	defer func() {
		s.sends.Wait()
		s.lifecycle.Lock()
		close(done)
		s.running.Store(false)
		s.lifecycle.Unlock()
	}()
	if ctx.Err() != nil {
		return nil
	}
	stopSampling := s.startSampling(ctx)
	defer stopSampling()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastPrune := time.Time{}
	// A send whose result was not saved, by this process or an earlier one,
	// is read as unconfirmed before anything else is sent.
	s.stranded.Store(true)
	started := false
	pass := func() error {
		started = false
		// One step that fails does not keep the others from running.
		var pruned error
		if s.now().Sub(lastPrune) >= 10*time.Minute {
			if pruned = s.prune(ctx); pruned == nil {
				lastPrune = s.now()
			}
		}
		metadata := s.ReconcileMetadata(ctx)
		operations := s.reconcileOperations(ctx)
		waiting := s.deliverWaiting(ctx)
		var send error
		if s.stranded.Load() && len(s.sendingTo()) == 0 {
			if send = s.recoverClaims(ctx); send == nil {
				s.stranded.Store(false)
			}
		}
		if !s.stranded.Load() {
			started, send = s.startDelivery(ctx)
		}
		told := s.startAlert(ctx)
		started = started || told
		return errors.Join(pruned, metadata, operations, waiting, send)
	}
	for {
		if ctx.Err() != nil || s.untilStored(ctx, &s.deliveryFailing, pass) != nil {
			return nil
		}
		if started {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.sent:
		case <-ticker.C:
		}
	}
}

// beside runs send for the endpoint or alert destination to, beside the worker
// and one at a time for each, so one that does not answer delays no other.
func (s *Service) beside(to string, send func()) {
	s.sendMu.Lock()
	s.sending[to] = true
	s.sendMu.Unlock()
	s.sends.Go(func() {
		send()
		s.sendMu.Lock()
		delete(s.sending, to)
		s.sendMu.Unlock()
		select {
		case s.sent <- struct{}{}:
		default:
		}
	})
}

// sendingTo is never nil: SQL would match nothing against a JSON null.
func (s *Service) sendingTo() []string {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return slices.AppendSeq([]string{}, maps.Keys(s.sending))
}

type claimedDelivery struct {
	Delivery
	url             string
	secret, payload []byte
	expired         bool // not sent any more
}

// claim takes the delivery that is due longest, of an endpoint that nothing is
// being sent to, or answers ErrNotFound.
func (s *Service) claim(ctx context.Context) (claimedDelivery, error) {
	var c claimedDelivery
	busy := marshal(s.sendingTo())
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		// Paused endpoints retain their backlog without blocking other receivers.
		if e := one(ctx, tx, "SELECT d.id,d.endpoint_id,e.payload,d.attempts,d.error_category,d.created,d.url,d.secret FROM deliveries d JOIN events e ON e.id=d.event_id JOIN endpoints ep ON ep.id=d.endpoint_id WHERE d.status='pending' AND d.attempts<100 AND d.next_at<=? AND json_extract(CAST(ep.config AS TEXT),'$.enabled')=1 AND d.url=json_extract(CAST(ep.config AS TEXT),'$.url') AND d.secret=ep.secret AND d.endpoint_id NOT IN (SELECT value FROM json_each(?)) ORDER BY d.next_at,d.id LIMIT 1", encodeTime(s.now()), string(busy)).
			into(&c.ID, &c.EndpointID, &c.payload, &c.Attempts, &c.ErrorCategory, timeColumn{&c.CreatedAt}, &c.url, &c.secret); e != nil {
			return e
		}
		now := encodeTime(s.now())
		if c.ErrorCategory != "operator_redelivery" && !s.now().Before(c.CreatedAt.Add(24*time.Hour)) {
			c.expired = true
			return write(ctx, tx, "UPDATE deliveries SET status='exhausted',error_category='retry_window_elapsed',updated=? WHERE id=?", now, c.ID)
		}
		c.Attempts++
		if e := write(ctx, tx, "UPDATE deliveries SET status='sending',attempts=?,updated=? WHERE id=?", c.Attempts, now, c.ID); e != nil {
			return e
		}
		return write(ctx, tx, "INSERT INTO attempts(delivery_id,number,at,duration,http_status,error_category) VALUES(?,?,?,0,0,'delivery_unconfirmed')", c.ID, c.Attempts, now)
	})
	return c, e
}

// sink is the EventSink contract: it reports only the transport result.
// Claiming, signing-key custody, retry policy and storage stay in send.
// deliver must not retain the key, which is cleared when it returns. Only
// package tests may replace the built-in sink.
type sink interface {
	deliver(ctx context.Context, r sinkRequest) sinkResult
}

type sinkRequest struct {
	url, deliveryID string
	payload, key    []byte
}

// category is empty on success. status is zero when no response was received.
type sinkResult struct {
	status     int
	category   string
	retry      bool
	retryAfter time.Duration
}

// httpSink reads the service's client and clock at delivery time.
type httpSink struct{ service *Service }

func (h httpSink) deliver(ctx context.Context, r sinkRequest) sinkResult {
	if ValidateDestination(r.url) != nil {
		return sinkResult{category: "destination_denied"}
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(r.payload))
	if e != nil {
		return sinkResult{category: "destination_denied"}
	}
	timestamp := strconv.FormatInt(h.service.now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Brine-Webhooks/1")
	req.Header.Set("Brine-Event-ID", extractEventID(r.payload))
	req.Header.Set("Brine-Delivery-ID", r.deliveryID)
	req.Header.Set("Brine-Timestamp", timestamp)
	req.Header.Set("Brine-Signature", Sign(r.key, timestamp, r.payload))
	resp, err := h.service.client.Do(req)
	if err != nil {
		return sinkResult{category: "network_unavailable", retry: true}
	}
	result := sinkResult{status: resp.StatusCode}
	// Bound bytes read; do not store or log any receiver body.
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	result.retry = result.status == 408 || result.status == 429 || result.status >= 500
	if result.status < 200 || result.status >= 300 {
		result.category = "receiver_rejected"
	}
	result.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), h.service.now())
	return result
}

// startDelivery claims the next delivery and sends it beside the worker.
func (s *Service) startDelivery(ctx context.Context) (bool, error) {
	c, e := s.claim(ctx)
	if errors.Is(e, ErrNotFound) {
		return false, nil
	}
	if e == nil && !c.expired {
		s.beside(c.EndpointID, func() {
			if s.send(ctx, c) != nil {
				s.stranded.Store(true)
			}
		})
	}
	return e == nil, e
}

// send makes one attempt of a delivery and records how it went.
func (s *Service) send(ctx context.Context, c claimedDelivery) error {
	started := s.now()
	result := sinkResult{category: "signing_unavailable"}
	if key, e := s.unseal(c.secret); e == nil {
		result = s.sink.deliver(ctx, sinkRequest{url: c.url, deliveryID: c.ID, payload: c.payload, key: key})
		clear(key)
	}
	at := s.now()
	state, next := "exhausted", at
	if result.status >= 200 && result.status < 300 {
		state = "delivered"
	} else if result.retry && c.Attempts < 8 && at.Sub(c.CreatedAt) < 24*time.Hour {
		next = at.Add(max(retryDelay(c.Attempts), result.retryAfter))
		if next.Sub(c.CreatedAt) <= 24*time.Hour {
			state = "pending"
		}
	}
	// Commit even when the request context was cancelled: preserve the observed
	// transport result, but never use it as an execution result. Bound the write.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if e := write(ctx, tx, "UPDATE attempts SET at=?,duration=?,http_status=?,error_category=? WHERE delivery_id=? AND number=?", encodeTime(at), at.Sub(started).Milliseconds(), result.status, result.category, c.ID, c.Attempts); e != nil {
			return e
		}
		current, e := count(ctx, tx, "SELECT COUNT(*) FROM endpoints WHERE id=? AND json_extract(CAST(config AS TEXT),'$.url')=? AND secret=?", c.EndpointID, c.url, c.secret)
		if e != nil {
			return e
		}
		if current == 0 {
			state, result.category = "cancelled", "endpoint_retired"
		}
		return write(ctx, tx, "UPDATE deliveries SET status=?,attempts=?,http_status=?,error_category=?,next_at=?,updated=? WHERE id=?", state, c.Attempts, result.status, result.category, encodeTime(next), encodeTime(at), c.ID)
	})
}

func extractEventID(body []byte) string {
	var e Event
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.ID
}

// retryDelay doubles from half a minute, and adds up to a quarter by chance.
func retryDelay(attempt int) time.Duration {
	base := 30 * time.Second << (min(attempt, 7) - 1)
	return base + rand.N(base/4+1)
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	wait := time.Duration(0)
	if seconds, e := strconv.ParseInt(raw, 10, 64); e == nil {
		wait = time.Duration(min(max(seconds, 0), 3600)) * time.Second
	} else if at, e := http.ParseTime(raw); e == nil {
		wait = at.Sub(now)
	}
	return min(max(wait, 0), time.Hour)
}
