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
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"syscall"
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

// database is what every subject has.
type database struct {
	db    *sql.DB
	crypt cipher.AEAD
	cfg   Config
	now   func() time.Time
}

func newID(prefix string) string {
	b := make([]byte, 16)
	rand.Read(b) // never fails
	return prefix + hex.EncodeToString(b)
}
func (s *database) seal(clear []byte) []byte {
	n := make([]byte, s.crypt.NonceSize())
	rand.Read(n)
	return s.crypt.Seal(n, n, clear, []byte("brine-webhooks-v1"))
}
func (s *database) unseal(b []byte) ([]byte, error) {
	n := s.crypt.NonceSize()
	if len(b) < n {
		return nil, storage(errDamaged)
	}
	out, e := s.crypt.Open(nil, b[:n], b[n:], []byte("brine-webhooks-v1"))
	if e != nil {
		return nil, storage(e)
	}
	return out, nil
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
	client, e := NewDeliveryClient(cfg.AllowPrivateCIDRs)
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
	d := &database{db, crypt, cfg, func() time.Time { return time.Now().UTC() }}
	if cfg.Now != nil {
		d.now = cfg.Now
	}
	out := &senders{client: client, privateClient: (&deliveryNetwork{private: true}).client(), sending: map[string]bool{}, sent: make(chan struct{}, 1)}
	s := &Service{database: d, senders: out, lock: lock}
	s.alerts = &alerts{database: d, senders: out}
	s.outbox = &outbox{database: d, senders: out, alerts: s.alerts}
	s.sink = s.outbox
	s.journal = &journal{database: d, outbox: s.outbox}
	s.triggers = &triggers{d}
	s.requests = &requests{database: d, journal: s.journal}
	s.ingress = &ingress{requests: s.requests, admission: make(chan struct{}, 1), waiters: make(chan struct{}, 64), pushReads: make(chan struct{}, maxPushReads)}
	s.apps = &apps{database: d, outbox: s.outbox}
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

// ours reports whether a file is this user's, and nobody else can open it.
func ours(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().Perm()&0077 == 0 && stat.Uid == uint32(os.Geteuid()) && (info.IsDir() || stat.Nlink == 1)
}

// lockDirectory makes dir, or checks what is in it, and holds its lock.
func lockDirectory(dir string) (*os.File, error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode().Perm() != 0700 || !ours(info) {
		return nil, cmp.Or(e, errUnsafe)
	}
	// The owner-only directory prevents other users racing pathname checks.
	there := map[string]os.FileInfo{}
	for _, name := range []string{"webhooks.lock", "webhooks.db", "webhooks.db-wal", "webhooks.db-shm", "webhooks.db-journal"} {
		info, e := os.Lstat(filepath.Join(dir, name))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || !info.Mode().IsRegular() || !ours(info) {
			return nil, cmp.Or(e, errUnsafe)
		}
		there[name] = info
	}
	db := there["webhooks.db"]
	if (there["webhooks.lock"] == nil) != (db == nil) || db != nil && db.Size() == 0 {
		return nil, errUnsafe
	}
	lock, e := os.OpenFile(filepath.Join(dir, "webhooks.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		lock.Close()
		return nil, e
	}
	return lock, nil
}

func unlock(lock *os.File) {
	syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	lock.Close()
}

func openDatabase(path string) (*sql.DB, error) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	f.Close()
	pragmas := []string{"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)"}
	u := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"_pragma": pragmas}.Encode()}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	// In one transaction: each statement would be synced on its own.
	if _, e = db.Exec("BEGIN;" + schema + triggerSchema + operationSchema + metadataSchema + observationSchema + damagedSchema + alertSchema + holdSchema + appSchema + reliabilitySchema + "COMMIT"); e != nil {
		db.Close()
		return nil, e
	}
	return db, nil
}

// checkKey refuses a key that is not the one the database was made with.
func (s *database) checkKey(ctx context.Context) error {
	const known = "brine-webhooks-key-v1"
	var verifier []byte
	e := one(ctx, s.db, "SELECT value FROM metadata WHERE key='key-check'").into(&verifier)
	if errors.Is(e, ErrNotFound) {
		populated, e := count(ctx, s.db, "SELECT (SELECT COUNT(*) FROM endpoints)+(SELECT COUNT(*) FROM events)+(SELECT COUNT(*) FROM triggers)+(SELECT COUNT(*) FROM incoming_requests)+(SELECT COUNT(*) FROM lifecycle_records)+(SELECT COUNT(*) FROM metadata_mutations)+(SELECT COUNT(*) FROM alert_destinations)")
		if e == nil && populated != 0 {
			e = storage(errKey)
		}
		if e != nil {
			return e
		}
		return write(ctx, s.db, "INSERT INTO metadata(key,value) VALUES('key-check',?)", s.seal([]byte(known)))
	}
	if e != nil {
		return e
	}
	clear, e := s.unseal(verifier)
	if e == nil && string(clear) != known {
		e = storage(errKey)
	}
	return e
}

// Run is the delivery worker: it prunes, reconciles, delivers and alerts, until
// ctx ends.
func (s *Service) Run(ctx context.Context) error {
	ctx, end, e := s.delivery.begin(ctx)
	if e != nil {
		return e
	}
	defer end()
	s.delivery.beside.Go(func() { s.sampler.run(ctx) })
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
	for ctx.Err() == nil && s.delivery.untilStored(ctx, pass) == nil {
		if started {
			continue
		}
		select {
		case <-ctx.Done():
		case <-s.sent:
		case <-ticker.C:
		}
	}
	return nil
}

// recoverClaims charges abandoned sends against their already reserved attempt.
func (s *outbox) recoverClaims(ctx context.Context) error {
	return write(ctx, s.db, `UPDATE deliveries SET status=CASE
 WHEN NOT EXISTS(SELECT 1 FROM endpoints ep WHERE ep.id=deliveries.endpoint_id AND json_extract(CAST(ep.config AS TEXT),'$.url')=deliveries.url AND ep.secret=deliveries.secret) THEN 'cancelled'
 WHEN attempts>=8 OR created<? THEN 'exhausted' ELSE 'pending' END,
 error_category='delivery_unconfirmed',updated=? WHERE status='sending'`, encodeTime(s.now().Add(-24*time.Hour)), encodeTime(s.now()))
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

func (s *outbox) Endpoints(ctx context.Context) ([]Endpoint, error) {
	return records[Endpoint](ctx, s.db, "SELECT config FROM endpoints ORDER BY id LIMIT 100")
}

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
		AND NOT (COALESCE(json_extract(CAST(binding AS TEXT),'$.action'),'')='backup' AND EXISTS(SELECT 1 FROM triggers t WHERE t.id=incoming_requests.trigger_id)
		AND rowid IN (
			(SELECT x.rowid FROM incoming_requests x WHERE x.trigger_id=incoming_requests.trigger_id ORDER BY x.created DESC,x.rowid DESC LIMIT 1),
			(SELECT x.rowid FROM incoming_requests x WHERE x.trigger_id=incoming_requests.trigger_id AND ` + succeededRun + ` ORDER BY x.created DESC,x.rowid DESC LIMIT 1)))`,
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
