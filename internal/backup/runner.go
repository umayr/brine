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
	Source      Source
	// Done, when set, hears how each snapshot that was tried ended.
	Done func(Record)
}

// Run takes one snapshot and applies retention only after it succeeded. The
// error is ErrBusy when another run holds the destination; nothing is recorded.
func (r Runner) Run(ctx context.Context, trigger string) (Record, error) {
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
		var unverified []string
		record.Removed, unverified, err = Prune(destination, r.Keep)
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

func (r Runner) done(record Record) {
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

// Schedule runs a snapshot every interval until ctx ends. A failed run is
// retried after one interval.
func (r Runner) Schedule(ctx context.Context, interval time.Duration) {
	wait := due(r.Destination, interval)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		_, _ = r.Run(ctx, "schedule") // Run logs and records its outcome
		wait = interval
	}
}

// Drill restores a snapshot into a new isolated directory, loads it and reports
// what matched the inventory recorded when the snapshot was taken.
func Drill(ctx context.Context, snapshot, target string, keys Keys, report io.Writer) error {
	manifest, err := Restore(snapshot, target)
	if err != nil {
		return err
	}
	fmt.Fprintf(report, "restored %d entries to %s; hashes match the manifest\n", len(manifest.Entries), target)
	for _, key := range manifest.Keys {
		fmt.Fprintf(report, "not in the snapshot, provision separately: %s (%s)\n", key.Name, key.Path)
	}
	restored, loadErr := Load(ctx, manifest, target, keys)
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
