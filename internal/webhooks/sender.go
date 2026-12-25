package webhooks

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
)

// maxSending is how many receivers are sent to at once, one delivery each, so
// that a slow one holds up no other.
const maxSending = 8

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
	defer func() { s.lifecycle.Lock(); close(done); s.running.Store(false); s.lifecycle.Unlock() }()
	if ctx.Err() != nil {
		return nil
	}
	stopSampling := s.startSampling(ctx)
	defer stopSampling()
	alerts := make(chan struct{})
	go func() { defer close(alerts); s.sendAllAlerts(ctx) }()
	defer func() { s.cancel(); <-alerts }()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastPrune := time.Time{}
	sending, results := 0, make(chan error, maxSending)
	defer func() {
		for ; sending > 0; sending-- {
			<-results
		}
	}()
	// A send whose result was not saved, by this process or an earlier one,
	// is read as unconfirmed before anything else is sent.
	stranded := true
	var unsaved error
	landed := func(e error) { sending--; unsaved = errors.Join(unsaved, e) }
	pass := func() error {
		for len(results) > 0 {
			landed(<-results)
		}
		if e := unsaved; e != nil {
			stranded, unsaved = true, nil
			return e
		}
		if stranded && sending == 0 {
			if e := s.recoverClaims(ctx); e != nil {
				return e
			}
			stranded = false
		}
		// One step that fails does not keep the others from running.
		var pruned error
		if s.now().Sub(lastPrune) >= 10*time.Minute {
			if pruned = s.prune(ctx); pruned == nil {
				lastPrune = s.now()
			}
		}
		metadata := s.ReconcileMetadata(ctx)
		operations := s.reconcileOperations(ctx)
		var claim error
		for !stranded && sending < maxSending {
			c, e := s.claim(ctx)
			if errors.Is(e, errDeliveryExpired) {
				continue
			}
			if errors.Is(e, sql.ErrNoRows) {
				break
			}
			if e != nil {
				claim, stranded = e, true
				break
			}
			sending++
			go func() { results <- s.send(ctx, c) }()
		}
		return errors.Join(pruned, metadata, operations, claim)
	}
	for {
		if ctx.Err() != nil || s.untilStored(ctx, &s.deliveryFailing, pass) != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case e := <-results:
			landed(e)
		case <-ticker.C:
		}
	}
}

var errDeliveryExpired = errors.New("delivery expired without send")

type claimedDelivery struct {
	Delivery
	url             string
	secret, payload []byte
}

func (s *Service) claim(ctx context.Context) (claimedDelivery, error) {
	var c claimedDelivery
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return c, errStorage
	}
	defer tx.Rollback()
	// Paused endpoints retain their backlog without blocking other receivers. An
	// endpoint being sent to gets its next delivery after that one.
	query := "SELECT " + deliveryColumns + ",d.url,d.secret FROM deliveries d JOIN events e ON e.id=d.event_id JOIN endpoints ep ON ep.id=d.endpoint_id WHERE d.status='pending' AND d.attempts<100 AND d.next_at<=? AND json_extract(CAST(ep.config AS TEXT),'$.enabled')=1 AND d.url=json_extract(CAST(ep.config AS TEXT),'$.url') AND d.secret=ep.secret AND d.endpoint_id NOT IN (SELECT endpoint_id FROM deliveries WHERE status='sending') ORDER BY d.next_at,d.id LIMIT 1"
	var status, category string
	var next, created, updated int64
	e = tx.QueryRowContext(ctx, query, encodeTime(s.now())).Scan(&c.ID, &c.EndpointID, &c.payload, &status, &c.Attempts, &c.HTTPStatus, &category, &next, &created, &updated, &c.url, &c.secret)
	if errors.Is(e, sql.ErrNoRows) {
		return c, sql.ErrNoRows
	}
	if e != nil {
		return c, errStorage
	}
	c.CreatedAt = time.UnixMilli(created)
	if category != "operator_redelivery" && !s.now().Before(c.CreatedAt.Add(24*time.Hour)) {
		if _, e = tx.ExecContext(ctx, "UPDATE deliveries SET status='exhausted',error_category='retry_window_elapsed',updated=? WHERE id=?", encodeTime(s.now()), c.ID); e != nil {
			return c, errStorage
		}
		if tx.Commit() != nil {
			return c, errStorage
		}
		return c, errDeliveryExpired
	}
	c.Attempts++
	if _, e = tx.ExecContext(ctx, "UPDATE deliveries SET status='sending',attempts=?,updated=? WHERE id=?", c.Attempts, encodeTime(s.now()), c.ID); e != nil {
		return c, errStorage
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO attempts(delivery_id,number,at,duration,http_status,error_category) VALUES(?,?,?,0,0,'delivery_unconfirmed')", c.ID, c.Attempts, encodeTime(s.now())); e != nil {
		return c, errStorage
	}
	if tx.Commit() != nil {
		return c, errStorage
	}
	return c, nil
}

// sink is the EventSink contract: it reports only the transport result.
// Claiming, signing-key custody, retry policy and storage stay in claim and send.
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

// send delivers what was claimed and saves the result. Its error is storage's.
func (s *Service) send(ctx context.Context, c claimedDelivery) error {
	started := s.now()
	var result sinkResult
	key, e := s.unseal(c.secret)
	if e != nil {
		result.category = "signing_unavailable"
	} else {
		result = s.sink.deliver(ctx, sinkRequest{url: c.url, deliveryID: c.ID, payload: c.payload, key: key})
	}
	clear(key)
	status, category, retry, retryAfter := result.status, result.category, result.retry, result.retryAfter
	attempt := c.Attempts
	at := s.now()
	state := "exhausted"
	next := at
	if status >= 200 && status < 300 {
		state = "delivered"
	} else if retry && attempt < 8 && at.Sub(c.CreatedAt) < 24*time.Hour {
		state = "pending"
		delay := retryDelay(attempt)
		if retryAfter > delay {
			delay = retryAfter
		}
		next = at.Add(delay)
		if next.Sub(c.CreatedAt) > 24*time.Hour {
			state = "exhausted"
		}
	}
	// Commit even when the request context was cancelled: preserve the observed
	// transport result, but never use it as an execution result. Bound the write.
	saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, e := s.db.BeginTx(saveCtx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(saveCtx, "UPDATE attempts SET at=?,duration=?,http_status=?,error_category=? WHERE delivery_id=? AND number=?", encodeTime(at), at.Sub(started).Milliseconds(), status, category, c.ID, attempt); e != nil {
		return errStorage
	}
	var current int
	if tx.QueryRowContext(saveCtx, "SELECT COUNT(*) FROM endpoints WHERE id=? AND json_extract(CAST(config AS TEXT),'$.url')=? AND secret=?", c.EndpointID, c.url, c.secret).Scan(&current) != nil {
		return errStorage
	}
	if current == 0 {
		state = "cancelled"
		category = "endpoint_retired"
	}
	if _, e = tx.ExecContext(saveCtx, "UPDATE deliveries SET status=?,attempts=?,http_status=?,error_category=?,next_at=?,updated=? WHERE id=?", state, attempt, status, category, encodeTime(next), encodeTime(at), c.ID); e != nil {
		return errStorage
	}
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
}

func extractEventID(body []byte) string {
	var e Event
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.ID
}

func retryDelay(attempt int) time.Duration {
	if attempt > 7 {
		attempt = 7
	}
	base := time.Duration(1<<uint(attempt-1)) * 30 * time.Second
	var b [8]byte
	if _, e := rand.Read(b[:]); e != nil {
		return base
	}
	return base + time.Duration(binary.BigEndian.Uint64(b[:])%uint64(base/4+1))
}
func parseRetryAfter(raw string, now time.Time) time.Duration {
	const capDelay = time.Hour
	if seconds, e := strconv.ParseInt(raw, 10, 64); e == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds > 3600 {
			return capDelay
		}
		return time.Duration(seconds) * time.Second
	}
	if at, e := http.ParseTime(raw); e == nil {
		d := at.Sub(now)
		if d < 0 {
			return 0
		}
		if d > capDelay {
			return capDelay
		}
		return d
	}
	return 0
}
