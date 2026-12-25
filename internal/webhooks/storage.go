package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	_, file, line, _ := runtime.Caller(1)
	at := fmt.Sprintf("%s:%d", filepath.Base(file), line)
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
