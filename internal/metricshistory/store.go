// Package metricshistory records the CPU, memory and disk samples hosts report
// into an SQLite file, so that a host page can chart them over time. Recording
// is fixed for a run. Samples are kept for DefaultKeepDays, or as many days as
// an owner sets, who can also clear those older than an age. Nothing else is
// deleted, also when there is no room: while samples cannot be written, Status
// says why, and each new one is tried.
package metricshistory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

// FileName is the history file's name in its folder.
const FileName = "metrics-history.db"

// DefaultKeepDays is how many days are kept until an owner sets it.
const DefaultKeepDays = 90

// keepAll is what the file says when an owner chose to keep everything, as 0
// says that nobody chose. It is more days than there are, so an older Brine,
// which takes it for a number of days, deletes nothing.
const keepAll = 1_000_000

const schema = `CREATE TABLE IF NOT EXISTS samples (
	host TEXT NOT NULL,
	at INTEGER NOT NULL,
	cpu REAL,
	load REAL,
	memory_total INTEGER,
	memory_available INTEGER,
	disk_total INTEGER,
	disk_available INTEGER,
	PRIMARY KEY (host, at)
) WITHOUT ROWID`

// Sample is one host reading. A nil field was not reported.
type Sample struct {
	At                           time.Time
	CPU, Load                    *float64
	MemoryTotal, MemoryAvailable *uint64
	DiskTotal, DiskAvailable     *uint64
}

// Point is one step of a chart: the average of the samples in it. CPU, Memory
// and Disk are used fractions from 0 to 1; Load is the load average per core.
// A nil field means nothing was recorded then.
type Point struct {
	Start  time.Time `json:"start"`
	CPU    *float64  `json:"cpu"`
	Memory *float64  `json:"memory"`
	Disk   *float64  `json:"disk"`
	Load   *float64  `json:"load"`
}

// Status says whether history is recording, and if not, why.
type Status struct {
	Path      string
	Recording bool
	// Reason is set when recording was asked for but does not work.
	Reason string
	// Size is the file's size in bytes, or -1 if it cannot be read.
	Size int64
	// KeepDays is how many days are kept, or 0 for as many as there is room for.
	KeepDays int
}

// History is what the pages read: a Store, or Failed.
type History interface {
	Status() Status
	Read(ctx context.Context, host string, from, to time.Time, step time.Duration) ([]Point, error)
	Hosts(ctx context.Context) ([]string, error)
	Preview(ctx context.Context, host string, before time.Time) (Clearing, error)
	Clear(ctx context.Context, host string, before time.Time) (int64, error)
	Keep(ctx context.Context, days int) error
}

// Clearing is what a clear of history would delete: the samples before a time,
// of one host or of every host, and their time range.
type Clearing struct {
	Samples  int64
	From, To time.Time // zero when Samples is 0
}

// Failed is a history that was asked for but could not be opened.
type Failed Status

func (f Failed) Status() Status {
	st := Status(f)
	st.Recording, st.Size = false, FileSize(st.Path)
	return st
}

func (f Failed) Read(context.Context, string, time.Time, time.Time, time.Duration) ([]Point, error) {
	return nil, errors.New(f.Reason)
}

func (f Failed) Hosts(context.Context) ([]string, error) {
	return nil, errors.New(f.Reason)
}

func (f Failed) Preview(context.Context, string, time.Time) (Clearing, error) {
	return Clearing{}, errors.New(f.Reason)
}

func (f Failed) Clear(context.Context, string, time.Time) (int64, error) {
	return 0, errors.New(f.Reason)
}

func (f Failed) Keep(context.Context, int) error { return errors.New(f.Reason) }

// Store is an open history file. One Brine process owns it.
type Store struct {
	path string
	db   *sql.DB

	mu     sync.Mutex
	reason string // why the last sample was not recorded, or ""
	closed bool
	keep   int // days, or 0 for all
}

// Open opens or creates the history file at path. maxPages, when positive,
// caps the file at that many SQLite pages: a write past it fails as on a full
// disk.
func Open(path string, maxPages int) (*Store, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("the metrics history file cannot be opened: %w", err)
	}
	info, err := f.Stat()
	f.Close()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("the metrics history file is not a regular file")
	}
	pragmas := []string{"busy_timeout(5000)", "synchronous(FULL)", "trusted_schema(OFF)", "temp_store(MEMORY)"}
	if maxPages > 0 {
		pragmas = append(pragmas, fmt.Sprintf("max_page_count(%d)", maxPages))
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"_pragma": pragmas}.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("the metrics history file cannot be opened: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("the metrics history file cannot be read: %w", reason(err))
	}
	s := &Store{path: path, db: db}
	// The days to keep are in the file's user_version, which SQLite leaves to
	// the application and an older Brine does not read.
	if err := db.QueryRow("PRAGMA user_version").Scan(&s.keep); err != nil {
		db.Close()
		return nil, fmt.Errorf("the metrics history file cannot be read: %w", reason(err))
	}
	switch s.keep {
	case 0:
		s.keep = DefaultKeepDays
	case keepAll:
		s.keep = 0
	}
	return s, nil
}

// Keep sets how many days are kept from now on, or 0 for as many as there is
// room for. Run deletes what is older.
func (s *Store) Keep(ctx context.Context, days int) error {
	if days < 0 || days > MaxAgeDays {
		return BadScope(fmt.Sprintf("The days to keep must be 1 to %d, or empty.", MaxAgeDays))
	}
	saved := days
	if days == 0 {
		saved = keepAll
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", saved)); err != nil {
		return errors.New("the days to keep could not be saved: " + reason(err).Error())
	}
	s.keep = days
	return nil
}

// trim deletes what is older than the days to keep, one host after another, so
// that each delete is a range of the primary key.
func (s *Store) trim(ctx context.Context) error {
	keep := s.Status().KeepDays
	if keep == 0 {
		return nil
	}
	hosts, err := s.Hosts(ctx)
	if err != nil {
		return err
	}
	before := time.Now().AddDate(0, 0, -keep).Unix()
	for _, host := range hosts {
		// Not scope: an empty name is a host here, not every host.
		if _, err := s.delete(ctx, hostBefore, host, before); err != nil {
			return err
		}
	}
	return nil
}

// Record stores samples for host, in one transaction.
func (s *Store) Record(host string, samples ...Sample) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if err := s.insert(host, samples); err == nil {
		s.reason = ""
	} else if s.reason == "" {
		s.reason = "Not recording since " + time.Now().UTC().Format(time.RFC3339) + ": " + reason(err).Error() + ". Brine tries again every minute."
	}
}

func (s *Store) insert(host string, samples []Sample) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, sample := range samples {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO samples (host, at, cpu, load, memory_total, memory_available, disk_total, disk_available)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, host, sample.At.Unix(), sample.CPU, sample.Load,
			integer(sample.MemoryTotal), integer(sample.MemoryAvailable), integer(sample.DiskTotal), integer(sample.DiskAvailable)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Status reports the file's state and size.
func (s *Store) Status() Status {
	s.mu.Lock()
	st := Status{Path: s.path, Recording: s.reason == "" && !s.closed, Reason: s.reason, KeepDays: s.keep}
	s.mu.Unlock()
	st.Size = FileSize(s.path)
	return st
}

// FileSize is the size of the file at path with its journal, or -1.
func FileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	size := info.Size()
	if j, err := os.Stat(path + "-journal"); err == nil {
		size += j.Size()
	}
	return size
}

// Read returns the steps from from to to for host, each the average of the
// samples in it. A step with no sample reads as not recorded, unless no sample
// is missing there: samples come about one Interval apart, never exactly, so a
// one-minute step can fall between two of them. Such a step reads as the step
// beside it. Where the samples around a step are one and a half Intervals or
// more apart, at least one was not recorded, and every empty step between them
// says so. Samples are stamped when Brine receives them, a little early or
// late, so two Intervals would hide a single missing one.
func (s *Store) Read(ctx context.Context, host string, from, to time.Time, step time.Duration) ([]Point, error) {
	if step < time.Second || !to.After(from) || to.Sub(from)/step > 10000 {
		return nil, errors.New("invalid range")
	}
	seconds := int64(step / time.Second)
	start := from.Unix()
	rows, err := s.db.QueryContext(ctx, `SELECT (at - ?) / ?, min(at), max(at),
		avg(cpu),
		avg(CASE WHEN memory_total > 0 THEN 1.0 - CAST(memory_available AS REAL) / memory_total END),
		avg(CASE WHEN disk_total > 0 THEN 1.0 - CAST(disk_available AS REAL) / disk_total END),
		avg(load)
		FROM samples WHERE host = ? AND at >= ? AND at < ? GROUP BY 1`, start, seconds, host, start, to.Unix())
	if err != nil {
		return nil, errors.New("the metrics history cannot be read")
	}
	defer rows.Close()
	n := int((to.Unix() - start + seconds - 1) / seconds)
	points := make([]Point, n)
	for i := range points {
		points[i].Start = time.Unix(start+int64(i)*seconds, 0).UTC()
	}
	first, last, has := make([]int64, n), make([]int64, n), make([]bool, n)
	for rows.Next() {
		var i int
		var lo, hi int64
		var cpu, memory, disk, load sql.NullFloat64
		if err := rows.Scan(&i, &lo, &hi, &cpu, &memory, &disk, &load); err != nil {
			return nil, errors.New("the metrics history cannot be read")
		}
		if i < 0 || i >= n {
			continue
		}
		first[i], last[i], has[i] = lo, hi, true
		points[i].CPU, points[i].Memory, points[i].Disk = fraction(cpu), fraction(memory), fraction(disk)
		if load.Valid && load.Float64 >= 0 {
			points[i].Load = &load.Float64
		}
	}
	if rows.Err() != nil {
		return nil, errors.New("the metrics history cannot be read")
	}
	if err := s.bridge(ctx, host, start, to.Unix(), points, first, last, has); err != nil {
		return nil, err
	}
	return points, nil
}

// bridge fills each empty step that no missing sample explains with the
// values of the step beside it. The samples just outside the range count for
// the steps at its edges, and a step after the newest sample is bridged while
// the next one is not yet due.
func (s *Store) bridge(ctx context.Context, host string, start, end int64, points []Point, first, last []int64, has []bool) error {
	near := int64(3 * Interval / 2 / time.Second)
	var before, after sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT max(at) FROM samples WHERE host = ? AND at < ? AND at >= ?`, host, start, start-near).Scan(&before); err != nil {
		return errors.New("the metrics history cannot be read")
	}
	if err := s.db.QueryRowContext(ctx, `SELECT min(at) FROM samples WHERE host = ? AND at >= ? AND at < ?`, host, end, end+near).Scan(&after); err != nil {
		return errors.New("the metrics history cannot be read")
	}
	n := len(points)
	// next[i] is the first sample at or after step i, and from[i] the step it is in.
	next, from := make([]int64, n), make([]int, n)
	nextAt, nextStep := time.Now().Unix(), -1
	if after.Valid {
		nextAt = after.Int64
	}
	for i := n - 1; i >= 0; i-- {
		if has[i] {
			nextAt, nextStep = first[i], i
		}
		next[i], from[i] = nextAt, nextStep
	}
	prevAt, prevStep, prevKnown := before.Int64, -1, before.Valid
	for i := range points {
		if has[i] {
			prevAt, prevStep, prevKnown = last[i], i, true
			continue
		}
		if !prevKnown || next[i]-prevAt >= near {
			continue
		}
		like := prevStep
		if like < 0 {
			like = from[i]
		}
		if like < 0 {
			continue // nothing in the range to read the step as
		}
		p := points[like]
		points[i].CPU, points[i].Memory, points[i].Disk, points[i].Load = p.CPU, p.Memory, p.Disk, p.Load
	}
	return nil
}

// clearBatch is how many samples one clear deletes under the store lock, so a
// recording write waits for a batch, not for the whole clear.
const clearBatch = 5000

// hostBefore is the WHERE clause for one host's samples before a time.
const hostBefore = "host = ? AND at < ?"

// scope is the WHERE clause for the samples of host (all hosts when empty)
// taken before the given time.
func scope(host string, before time.Time) (string, []any) {
	if host == "" {
		return "at < ?", []any{before.Unix()}
	}
	return hostBefore, []any{host, before.Unix()}
}

// hostsQuery steps through the primary key from one host to the next, so it
// reads a few rows per host and not every sample.
const hostsQuery = `WITH RECURSIVE hosts(host) AS (
	SELECT min(host) FROM samples
	UNION ALL
	SELECT (SELECT min(host) FROM samples WHERE host > hosts.host) FROM hosts WHERE hosts.host IS NOT NULL
) SELECT host FROM hosts WHERE host IS NOT NULL ORDER BY host`

// deleteBatch deletes up to a batch of the samples that match cond. A test
// replaces it, to see what a trim runs.
var deleteBatch = func(cond string) string {
	return `DELETE FROM samples WHERE (host, at) IN (SELECT host, at FROM samples WHERE ` + cond + ` LIMIT ?)`
}

// Hosts lists every host that has at least one sample, paired or not.
func (s *Store) Hosts(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, hostsQuery)
	if err != nil {
		return nil, errors.New("the metrics history cannot be read")
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, errors.New("the metrics history cannot be read")
		}
		hosts = append(hosts, host)
	}
	if rows.Err() != nil {
		return nil, errors.New("the metrics history cannot be read")
	}
	return hosts, nil
}

// Preview counts what Clear would delete for the same arguments, and its time
// range, without deleting anything.
func (s *Store) Preview(ctx context.Context, host string, before time.Time) (Clearing, error) {
	cond, args := scope(host, before)
	var n, lo, hi sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT count(*), min(at), max(at) FROM samples WHERE `+cond, args...).Scan(&n, &lo, &hi)
	if err != nil {
		return Clearing{}, errors.New("the metrics history cannot be read")
	}
	c := Clearing{Samples: n.Int64}
	if n.Int64 > 0 {
		c.From, c.To = time.Unix(lo.Int64, 0).UTC(), time.Unix(hi.Int64, 0).UTC()
	}
	return c, nil
}

// Clear deletes the samples taken before the given time, of host or of every
// host when host is empty, and returns how many it deleted. It deletes in
// batches, each under the store lock, so recording goes on between them. The
// file does not shrink: SQLite reuses the freed pages for new samples. On error
// the count is the samples deleted before it.
func (s *Store) Clear(ctx context.Context, host string, before time.Time) (int64, error) {
	cond, args := scope(host, before)
	return s.delete(ctx, cond, args...)
}

// delete is Clear for the samples that match cond.
func (s *Store) delete(ctx context.Context, cond string, args ...any) (int64, error) {
	var total int64
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return total, errors.New("the metrics history is closed")
		}
		batch := append(append([]any(nil), args...), clearBatch)
		res, err := s.db.ExecContext(ctx, deleteBatch(cond), batch...)
		s.mu.Unlock()
		if err != nil {
			return total, errors.New("the samples could not be deleted: " + reason(err).Error())
		}
		n, _ := res.RowsAffected()
		total += n
		if n < clearBatch {
			return total, nil
		}
	}
}

// Close stops recording and closes the file.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.db.Close()
}

// Backup writes a consistent copy of the history file at path to destination,
// whether or not this process is recording into it: SQLite's locks order the
// copy with any write.
func Backup(ctx context.Context, path, destination string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(5000)"}}.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return errors.New("the metrics history file cannot be opened")
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", destination); err != nil {
		return errors.New("the metrics history file cannot be copied")
	}
	return nil
}

func integer(v *uint64) any {
	if v == nil || *v > 1<<63-1 {
		return nil
	}
	return int64(*v)
}

func fraction(v sql.NullFloat64) *float64 {
	if !v.Valid || v.Float64 < 0 || v.Float64 > 1 {
		return nil
	}
	f := v.Float64
	return &f
}

// reason turns a database error into words for the operator, without paths.
func reason(err error) error {
	if err == nil {
		return nil
	}
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "full"):
		return errors.New("the disk or the history's size limit is full")
	case strings.Contains(text, "readonly"), strings.Contains(text, "read-only"), strings.Contains(text, "permission"):
		return errors.New("the history file cannot be written")
	case strings.Contains(text, "corrupt"), strings.Contains(text, "not a database"):
		return errors.New("the history file is damaged")
	}
	return errors.New("a write to the history file failed")
}
