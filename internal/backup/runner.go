package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	historyName  = "history.json"
	historyLimit = 100

	// retryAfter is the wait after a scheduled snapshot failed. It doubles while
	// they keep failing, up to the schedule's interval.
	retryAfter = 10 * time.Minute
	// recheck is how long a kept snapshot counts as good after all its files
	// were read.
	recheck = 7 * 24 * time.Hour

	Succeeded = "succeeded"
	Failed    = "failed"
)

// Record is one snapshot outcome, kept beside the snapshots.
type Record struct {
	At       time.Time `json:"at"`
	Trigger  string    `json:"trigger"` // manual | schedule
	Result   string    `json:"result"`
	Snapshot string    `json:"snapshot,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	Removed  []string  `json:"removed,omitempty"`
}

// Runner takes, retains and records snapshots in one destination.
type Runner struct {
	Destination string
	Keep        int
	// Retain, when set, says how many to keep in place of Keep, asked at each
	// run.
	Retain func() int
	Source Source
	// Done, when set, hears how each snapshot that was tried ended.
	Done func(Record)
	// read says when all files of a snapshot last matched its manifest, by its
	// name. Whoever holds the destination's lock may use it.
	read map[string]time.Time
}

// Run takes one snapshot and applies retention only after it succeeded. The
// error is ErrBusy when another run holds the destination; nothing is recorded.
func (r *Runner) Run(ctx context.Context, trigger string) (Record, error) {
	record := Record{Trigger: trigger, Result: Failed}
	destination, lock, err := openDestination(r.Destination, r.Source)
	if err != nil {
		record.At, record.Reason = time.Now().UTC(), err.Error()
		log.Printf("backup failed (%s): %s", trigger, record.Reason)
		if !errors.Is(err, ErrBusy) {
			r.done(record)
		}
		return record, err
	}
	defer lock.Close()
	record.Snapshot, err = take(ctx, destination, r.Source)
	if err != nil {
		record.Reason = err.Error()
		log.Printf("backup failed (%s): %s", trigger, record.Reason)
	} else {
		record.Result = Succeeded
		log.Printf("backup succeeded (%s): %s", trigger, record.Snapshot)
		if r.read == nil {
			r.read = map[string]time.Time{}
		}
		r.read[record.Snapshot] = time.Now() // take read it back
		var unverified []string
		keep := r.Keep
		if r.Retain != nil {
			keep = r.Retain()
		}
		record.Removed, unverified, err = prune(destination, keep, r.read)
		if err != nil {
			record.Reason = err.Error()
		} else if len(unverified) > 0 {
			record.Reason = "snapshots that no longer verify were left in place: " + strings.Join(unverified, ", ")
		}
		if record.Reason != "" {
			log.Printf("backup retention: %s", record.Reason)
		}
	}
	record.At = time.Now().UTC()
	if err := appendHistory(destination, record); err != nil {
		log.Printf("backup outcome could not be recorded in the history file")
	}
	r.done(record)
	return record, nil
}

func (r *Runner) done(record Record) {
	if r.Done != nil {
		r.Done(record)
	}
}

// History returns recorded outcomes, oldest first.
func History(destination string) ([]Record, error) {
	data, err := os.ReadFile(filepath.Join(destination, historyName))
	if errors.Is(err, fs.ErrNotExist) {
		return []Record{}, nil
	}
	var records []Record
	if err != nil || json.Unmarshal(data, &records) != nil {
		return nil, errors.New("backup history is unreadable")
	}
	return records, nil
}

func appendHistory(destination string, record Record) error {
	records, err := History(destination)
	if err != nil {
		return err // never overwrite a history that cannot be read
	}
	records = append(records, record)
	records = records[max(0, len(records)-historyLimit):]
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	temporary := filepath.Join(destination, ".history.tmp")
	if err := os.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := writeFile(temporary, data); err != nil {
		return err
	}
	if err := os.Rename(temporary, filepath.Join(destination, historyName)); err != nil {
		return err
	}
	return syncDir(destination)
}

// due is how long until the next scheduled snapshot: one interval after the
// newest published one, so restarts neither postpone nor repeat it.
func due(destination string, interval time.Duration) time.Duration {
	names, err := snapshots(destination)
	if err != nil || len(names) == 0 {
		return 0
	}
	newest, err := time.Parse("20060102T150405.000000000Z", strings.TrimPrefix(names[0], "brine-"))
	if err != nil {
		return 0
	}
	return min(max(0, time.Until(newest.Add(interval))), interval)
}

// Schedule runs snapshots until ctx ends. next says how long there is between
// them, 0 for none, and is asked again when its channel closes. A snapshot that
// failed is tried again after retryAfter.
func (r *Runner) Schedule(ctx context.Context, next func() (time.Duration, <-chan struct{})) {
	var failed time.Time // no earlier than this after a failure
	retry := retryAfter
	for ctx.Err() == nil {
		interval, changed := next()
		var timer <-chan time.Time
		if interval > 0 {
			timer = time.After(max(due(r.Destination, interval), min(time.Until(failed), interval)))
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
			continue
		case <-timer:
		}
		// Run logs and records its outcome.
		if record, _ := r.Run(ctx, "schedule"); record.Result == Succeeded {
			failed, retry = time.Time{}, retryAfter
		} else {
			failed, retry = time.Now().Add(min(retry, interval)), min(2*retry, interval)
		}
	}
}

// Drill restores a snapshot into a new isolated directory, loads it and reports
// what matched the inventory recorded when the snapshot was taken.
func Drill(ctx context.Context, snapshot, target string, report io.Writer) error {
	manifest, out, err := Restore(snapshot, target)
	if err != nil {
		return err
	}
	fmt.Fprintf(report, "restored %d entries to %s; hashes match the manifest\n", len(manifest.Entries)-len(out), target)
	for _, name := range out {
		fmt.Fprintf(report, "not restored, this link leads outside the restore or nowhere: %q\n", name)
	}
	restored, loadErr := Load(ctx, manifest, target)
	sections := []string{}
	for section := range manifest.Inventory {
		sections = append(sections, section)
	}
	for section := range restored {
		if _, ok := manifest.Inventory[section]; !ok {
			sections = append(sections, section)
		}
	}
	slices.Sort(sections)
	mismatched := false
	for _, section := range sections {
		want, got := manifest.Inventory[section], restored[section]
		if slices.Equal(want, got) {
			fmt.Fprintf(report, "%s: matched %d %v\n", section, len(got), got)
			continue
		}
		mismatched = true
		fmt.Fprintf(report, "%s: MISMATCH snapshot %v, restored %v\n", section, want, got)
	}
	if loadErr != nil {
		return loadErr
	}
	if mismatched {
		return errors.New("the restored state does not match the snapshot")
	}
	return nil
}
