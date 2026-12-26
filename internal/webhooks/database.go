package webhooks

import (
	"cmp"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// database is what every subject has.
type database struct {
	db    *sql.DB
	crypt cipher.AEAD
	cfg   Config
	now   func() time.Time

	changing sync.Mutex
	changed  chan struct{} // see rest.go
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

// ours reports whether a file is this user's, and nobody else can open it.
func ours(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().Perm()&0077 == 0 && stat.Uid == uint32(os.Geteuid()) && (info.IsDir() || stat.Nlink == 1)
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

// inTx keeps what do writes only when do succeeds.
func (s *database) inTx(ctx context.Context, do func(*sql.Tx) error) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	// A transaction that changes no row wakes no loop.
	const rows = "SELECT total_changes()"
	before, e := count(ctx, tx, rows)
	if e != nil {
		return e
	}
	if e := do(tx); e != nil {
		return e
	}
	after, e := count(ctx, tx, rows)
	if e != nil {
		return e
	}
	if e := tx.Commit(); e != nil {
		return storage(e)
	}
	if after != before {
		s.Wake()
	}
	return nil
}

// BackupTo writes a consistent online copy of the database. It runs on the
// service's single connection, so it is ordered with every write.
func (s *database) BackupTo(ctx context.Context, destination string) error {
	return write(ctx, s.db, "VACUUM INTO ?", destination)
}
