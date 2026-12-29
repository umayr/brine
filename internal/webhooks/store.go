package webhooks

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Service is one database and what works with it, a type for each subject. Their
// exported methods are the Service's.
type Service struct {
	*database
	*senders
	*alerts
	*outbox
	*journal
	*triggers
	*requests
	*ingress
	*apps
	sampler   sampler
	delivery  worker
	lock      *os.File
	closeOnce sync.Once
	closeErr  error
}

func newID(prefix string) string {
	b := make([]byte, 16)
	rand.Read(b) // never fails
	return prefix + hex.EncodeToString(b)
}
func marshal(v any) []byte         { b, _ := json.Marshal(v); return b }
func encodeTime(t time.Time) int64 { return t.UnixMilli() }

// Open requires an exclusively controlled private directory and an externally
// provisioned encryption key. Wrong keys fail closed before workers can run.
func Open(cfg Config) (*Service, error) {
	cfg.MaxPending = cmp.Or(cfg.MaxPending, 10000)
	cfg.Retention = cmp.Or(cfg.Retention, 7*24*time.Hour)
	cfg.RunTimeout = cmp.Or(cfg.RunTimeout, 30*time.Minute)
	if len(cfg.EncryptionKey) != 32 || cfg.Directory == "" || !between(cfg.MaxPending, 1, 100000) || cfg.Retention < 24*time.Hour || cfg.Retention > 90*24*time.Hour {
		return nil, ErrInvalid
	}
	network, e := newDeliveryNetwork(cfg.AllowPrivateCIDRs)
	if e != nil {
		return nil, e
	}
	dir, e := filepath.Abs(cfg.Directory)
	if e != nil {
		return nil, ErrInvalid
	}
	lock, e := lockDirectory(dir)
	if e != nil {
		return nil, storage(e)
	}
	db, e := openDatabase(filepath.Join(dir, "webhooks.db"))
	if e != nil {
		unlock(lock)
		return nil, storage(e)
	}
	block, _ := aes.NewCipher(cfg.EncryptionKey)
	crypt, _ := cipher.NewGCM(block)
	cfg.EncryptionKey = nil // Do not retain an additional cleartext copy.
	d := &database{db: db, crypt: crypt, cfg: cfg, now: func() time.Time { return time.Now().UTC() }}
	if cfg.Now != nil {
		d.now = cfg.Now
	}
	home := &deliveryNetwork{private: true}
	// client makes the dialer ready, which e-mail uses too.
	out := &senders{client: network.client(), privateClient: home.client(), mailDial: network.dialContext, privateMailDial: home.dialContext, sending: map[string]bool{}, sent: make(chan struct{}, 1)}
	s := &Service{database: d, senders: out, lock: lock}
	s.alerts = &alerts{database: d, senders: out}
	s.outbox = &outbox{database: d, senders: out, alerts: s.alerts}
	s.sink = s.outbox
	s.journal = &journal{database: d, outbox: s.outbox}
	s.triggers = &triggers{d}
	s.requests = &requests{database: d, journal: s.journal}
	s.ingress = &ingress{requests: s.requests, admission: make(chan struct{}, 1), waiters: make(chan struct{}, 64), BodyTimeout: bodyTimeout}
	s.apps = &apps{database: d, outbox: s.outbox, file: cfg.Reliability}
	s.sampler.sample = cfg.Sample
	s.delivery.pause, s.incoming.pause = time.Second, time.Second
	ctx := context.Background()
	// The exclusive process lock proves a previous delivery lease is abandoned.
	for _, step := range []func(context.Context) error{s.checkKey, s.recoverClaims, s.recoverOperations, s.recoverIncoming} {
		if e := step(ctx); e != nil {
			s.Close()
			return nil, e
		}
	}
	return s, nil
}

// Run is the delivery worker: it prunes, reconciles, delivers and alerts, until
// ctx ends.
func (s *Service) Run(ctx context.Context) error {
	ctx, end, e := s.delivery.begin(ctx)
	if e != nil {
		return e
	}
	defer end()
	s.delivery.beside.Go(func() { s.sampler.run(ctx, s.sampleLater) })
	defer s.sends.Wait()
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
	for s.awaitOn(ctx) && s.delivery.untilStored(ctx, pass) == nil {
		if started {
			continue
		}
		tick, wake := ticker.C, s.changes()
		if s.resting(ctx) {
			tick = nil
		} else {
			wake = nil
		}
		select {
		case <-ctx.Done():
		case <-s.sent:
		case <-wake:
		case <-tick:
		}
	}
	return nil
}

func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		delivered, ran := s.delivery.stop(), s.incoming.stop()
		delivered()
		ran()
		s.client.CloseIdleConnections()
		s.privateClient.CloseIdleConnections()
		s.closeErr = s.db.Close()
		unlock(s.lock)
	})
	return s.closeErr
}

const schema = `
CREATE TABLE IF NOT EXISTS metadata(key TEXT PRIMARY KEY,value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS endpoints(id TEXT PRIMARY KEY, config BLOB NOT NULL, secret BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS events(id TEXT PRIMARY KEY, payload BLOB NOT NULL, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS deliveries(
 id TEXT PRIMARY KEY, endpoint_id TEXT NOT NULL, event_id TEXT NOT NULL REFERENCES events(id),
 url TEXT NOT NULL, secret BLOB NOT NULL, status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
 http_status INTEGER NOT NULL DEFAULT 0, error_category TEXT NOT NULL DEFAULT '',
 next_at INTEGER NOT NULL, created INTEGER NOT NULL, updated INTEGER NOT NULL,
 UNIQUE(endpoint_id,event_id));
CREATE TABLE IF NOT EXISTS waiting_events(id TEXT PRIMARY KEY REFERENCES events(id) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS delivery_due ON deliveries(status,next_at);
CREATE INDEX IF NOT EXISTS delivery_event ON deliveries(event_id);
CREATE TABLE IF NOT EXISTS attempts(delivery_id TEXT NOT NULL REFERENCES deliveries(id) ON DELETE CASCADE,
 number INTEGER NOT NULL, at INTEGER NOT NULL, duration INTEGER NOT NULL, http_status INTEGER NOT NULL,
 error_category TEXT NOT NULL, PRIMARY KEY(delivery_id,number));
`

const pruneEvents = "DELETE FROM events WHERE created<? AND NOT EXISTS(SELECT 1 FROM deliveries WHERE event_id=events.id)"

func (s *Service) prune(ctx context.Context) error {
	cutoff := encodeTime(s.now().Add(-s.cfg.Retention))
	// Dedupe is guaranteed for the configured journal retention window.
	olds := []string{
		"DELETE FROM deliveries WHERE updated<? AND status IN ('delivered','exhausted','cancelled')",
		pruneEvents,
		"DELETE FROM incoming_damaged WHERE found<?",
		"DELETE FROM observations WHERE updated<?",
		"DELETE FROM metadata_mutations WHERE state IN ('published','aborted') AND updated<?",
		"DELETE FROM lifecycle_records WHERE terminal_sent=1 AND updated<?",
		`DELETE FROM incoming_requests WHERE updated<? AND status NOT IN ('accepted','running','unknown')
		AND NOT (COALESCE(json_extract(CAST(binding AS TEXT),'$.action'),'') IN ('backup','job') AND EXISTS(SELECT 1 FROM triggers t WHERE t.id=incoming_requests.trigger_id)
		AND rowid IN (
			(SELECT x.rowid FROM incoming_requests x WHERE x.trigger_id=incoming_requests.trigger_id ORDER BY x.created DESC,x.rowid DESC LIMIT 1),
			(SELECT x.rowid FROM incoming_requests x WHERE x.trigger_id=incoming_requests.trigger_id AND ` + succeededRun + ` ORDER BY x.created DESC,x.rowid DESC LIMIT 1),
			(SELECT x.rowid FROM incoming_requests x WHERE x.trigger_id=incoming_requests.trigger_id AND ` + ranRun + ` ORDER BY x.created DESC,x.rowid DESC LIMIT 1)))`,
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		for _, old := range olds {
			if e := write(ctx, tx, old, cutoff); e != nil {
				return e
			}
		}
		return nil
	})
}

// DeleteStackTriggers deletes every schedule and trigger of a stack, and
// cancels what they had queued, and forgets the updates its rule held back and
// its reliability settings and tries.
func (s *Service) DeleteStackTriggers(ctx context.Context, stackID string) error {
	triggers, err := s.Triggers(ctx)
	if err != nil {
		return err
	}
	for _, t := range triggers {
		if stackID != "" && t.StackID == stackID {
			if err := s.DeleteTrigger(ctx, t.ID, t.Version); err != nil {
				return err
			}
		}
	}
	if err := write(ctx, s.db, "DELETE FROM update_holds WHERE stack_id=?", stackID); err != nil {
		return err
	}
	return s.forgetReliability(ctx, stackID)
}
