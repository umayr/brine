package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"log"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"modernc.org/sqlite"
)

// errStorage is all that a caller, a page or the API learns of a storage failure.
var errStorage = errors.New("webhook storage unavailable")

// fault is a cause that Brine finds itself.
type fault string

func (f fault) Error() string { return string(f) }

var (
	errDamaged error = fault("a saved record is damaged")
	errKey     error = fault("the encryption key does not fit what is saved")
	errUnsafe  error = fault("its folder or a file in it is missing, not private or another user's")
)

// failures is when each place that uses the storage last logged a failure.
var failures struct {
	sync.Mutex
	logged map[string]time.Time
}

// storage logs why the storage failed and answers errStorage, or nil for nil. A
// place logs at most once a minute, since pages and workers ask again and again.
func storage(cause error) error {
	if cause == nil {
		return nil
	}
	if errors.Is(cause, errStorage) || errors.Is(cause, context.Canceled) { // logged, or nobody waits
		return errStorage
	}
	at := place()
	failures.Lock()
	defer failures.Unlock()
	if now := time.Now(); now.Sub(failures.logged[at]) >= time.Minute {
		if failures.logged == nil {
			failures.logged = map[string]time.Time{}
		}
		failures.logged[at] = now
		log.Printf("webhooks: storage failed at %s: %s", at, causeText(cause))
	}
	return errStorage
}

// place is the nearest caller outside this file, whose helpers all share.
func place() string {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		f, more := frames.Next()
		if name := filepath.Base(f.File); name != "storage.go" || !more {
			return fmt.Sprintf("%s:%d", name, f.Line)
		}
	}
}

// causeText is what the log may say of a cause. SQLite and the file system name
// tables, columns and paths, and never a value. Any other error can quote a saved
// value, such as an address with a token in it, so only its type is said.
func causeText(cause error) string {
	var db *sqlite.Error
	var file *fs.PathError
	var system syscall.Errno
	var own fault
	switch {
	case errors.As(cause, &db):
		return db.Error()
	case errors.As(cause, &file):
		return file.Error()
	case errors.As(cause, &system):
		return system.Error()
	case errors.As(cause, &own):
		return own.Error()
	case errors.Is(cause, context.DeadlineExceeded), errors.Is(cause, sql.ErrNoRows), errors.Is(cause, sql.ErrTxDone), errors.Is(cause, sql.ErrConnDone):
		return cause.Error()
	}
	return fmt.Sprintf("%T", cause)
}

// jsonColumn scans a column that holds JSON into what v points to.
type jsonColumn struct{ v any }

func (c jsonColumn) Scan(column any) error {
	data, ok := column.([]byte)
	if text, isText := column.(string); isText {
		data, ok = []byte(text), true
	}
	if !ok || json.Unmarshal(data, c.v) != nil {
		return errDamaged
	}
	return nil
}

// timeColumn scans a column that holds milliseconds.
type timeColumn struct{ t *time.Time }

func (c timeColumn) Scan(column any) error {
	ms, ok := column.(int64)
	if !ok {
		return errDamaged
	}
	*c.t = time.UnixMilli(ms).UTC()
	return nil
}

// querier is the database, or one transaction in it.
type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// inTx keeps what do writes only when do succeeds.
func (s *database) inTx(ctx context.Context, do func(*sql.Tx) error) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	if e := do(tx); e != nil {
		return e
	}
	return storage(tx.Commit())
}

func write(ctx context.Context, q querier, query string, args ...any) error {
	_, e := changed(ctx, q, query, args...)
	return e
}

// changed is write for who needs to know how many rows it met.
func changed(ctx context.Context, q querier, query string, args ...any) (int64, error) {
	res, e := q.ExecContext(ctx, query, args...)
	if e != nil {
		return 0, storage(e)
	}
	n, e := res.RowsAffected()
	return n, storage(e)
}

// oneRow is the first row of a query.
type oneRow struct{ row *sql.Row }

func one(ctx context.Context, q querier, query string, args ...any) oneRow {
	return oneRow{q.QueryRowContext(ctx, query, args...)}
}

// into answers ErrNotFound where there is no row.
func (r oneRow) into(to ...any) error {
	e := r.row.Scan(to...)
	if errors.Is(e, sql.ErrNoRows) {
		return ErrNotFound
	}
	return storage(e)
}

func count(ctx context.Context, q querier, query string, args ...any) (int, error) {
	var n int
	e := one(ctx, q, query, args...).into(&n)
	return n, e
}

// each goes through the rows of a query, each read into what columns names of a
// new T, until the first that fails.
func each[T any](ctx context.Context, q querier, columns func(*T) []any, query string, args ...any) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var none T
		rows, e := q.QueryContext(ctx, query, args...)
		if e != nil {
			yield(none, storage(e))
			return
		}
		defer rows.Close()
		for rows.Next() {
			var v T
			if e := rows.Scan(columns(&v)...); e != nil {
				yield(none, storage(e))
				return
			}
			if !yield(v, nil) {
				return
			}
		}
		if e := rows.Err(); e != nil {
			yield(none, storage(e))
		}
	}
}

// all is every row of each.
func all[T any](ctx context.Context, q querier, columns func(*T) []any, query string, args ...any) ([]T, error) {
	out := []T{}
	for v, e := range each(ctx, q, columns, query, args...) {
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, nil
}

// records reads the rows of a query for one JSON column.
func records[T any](ctx context.Context, q querier, query string, args ...any) ([]T, error) {
	return all(ctx, q, func(v *T) []any { return []any{jsonColumn{v}} }, query, args...)
}
