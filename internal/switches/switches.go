// Package switches keeps which of Brine's features are on. What an option or the
// settings file sets counts first, then what an owner saved in Settings, then the
// default.
package switches

import (
	"errors"
	"sync"
	"time"

	"github.com/umayr/brine/internal/ownerfile"
)

// Name is one feature that can be switched.
type Name string

const (
	// Webhooks is the events sent to endpoints and the signed requests taken.
	Webhooks       Name = "webhooks"
	MetricsHistory Name = "metrics-history"
	// Backup is the snapshots of Brine's own data.
	Backup  Name = "backup"
	Metrics Name = "metrics"
	// Console is the console in the containers of Brine's own host.
	Console Name = "console"
	// GitAccess lets Git clone a stack's files with their versions, and push them.
	GitAccess Name = "git-access"
	// What Needs attention warns of. Turning one off weakens no protection.
	WarnNoBackup       Name = "warn-no-backup"
	WarnChangedOutside Name = "warn-changed-outside"
	WarnDiskFull       Name = "warn-disk-full"
	WarnTriggerExpired Name = "warn-trigger-expired"
	WarnNotNow         Name = "warn-not-now"
)

// warning is whether n turns a warning on or off.
func warning(n Name) bool {
	return n == WarnNoBackup || n == WarnChangedOutside || n == WarnDiskFull || n == WarnTriggerExpired || n == WarnNotNow
}

// The defaults of the backup schedule.
const (
	DefaultEvery = 24 * time.Hour
	DefaultKeep  = 7
	MaxKeep      = 1000
)

// Default is whether a feature is on where nothing says otherwise.
func Default(n Name) bool { return n == Webhooks || n == MetricsHistory || n == Backup || warning(n) }

// By is what a value was set by outside Settings, and empty for none.
type By string

const (
	ByOption By = "option"
	ByFile   By = "file"
)

// Set is a value that an option or the settings file may set.
type Set[T any] struct {
	Is T
	By By
}

// Start is how Brine was started.
type Start struct {
	On    map[Name]Set[bool]
	Every Set[time.Duration]
	Keep  Set[int]
	// Manual makes backups run by hand only unless an interval is set, as they
	// did for a folder and a number to keep given without one.
	Manual bool
	// NoAuth keeps what needs sign-in off, and Dev the console.
	NoAuth, Dev bool
}

// State is one switch as it stands.
type State struct {
	On bool
	// By says what set it, so that Settings cannot.
	By By
	// Unavailable says it cannot be on as Brine was started.
	Unavailable bool
}

// Fixed is whether Settings cannot change it.
func (s State) Fixed() bool { return s.By != "" || s.Unavailable }

// Every is the time between two backups.
type Every = time.Duration

// Schedule is when Brine backs up its own data and how many snapshots it keeps.
type Schedule struct {
	Every           time.Duration // 0: by hand only
	Keep            int
	EveryBy, KeepBy By
}

var (
	ErrFixed   = errors.New("this is set when Brine starts, so it cannot be changed here")
	ErrInvalid = errors.New("back up at most once a minute, or only by hand, and keep 1 to 1000 snapshots")
	errDamaged = errors.New("switches.json cannot be used")
)

// File is the name of the file of saved switches, in the data folder.
const File = "switches.json"

type document struct {
	Version        int   `json:"version"`
	Webhooks       *bool `json:"webhooks,omitempty"`
	MetricsHistory *bool `json:"metricsHistory,omitempty"`
	Backup         *bool `json:"backup,omitempty"`
	// BackupEvery is in seconds; 0 is by hand only.
	BackupEvery *int64 `json:"backupEvery,omitempty"`
	BackupKeep  *int   `json:"backupKeep,omitempty"`
	Metrics     *bool  `json:"metrics,omitempty"`
	Console     *bool  `json:"console,omitempty"`
	GitAccess   *bool  `json:"gitAccess,omitempty"`

	WarnNoBackup       *bool `json:"warnNoBackup,omitempty"`
	WarnChangedOutside *bool `json:"warnChangedOutside,omitempty"`
	WarnDiskFull       *bool `json:"warnDiskFull,omitempty"`
	WarnTriggerExpired *bool `json:"warnTriggerExpired,omitempty"`
	WarnNotNow         *bool `json:"warnNotNow,omitempty"`
}

func (d *document) field(n Name) **bool {
	switch n {
	case Webhooks:
		return &d.Webhooks
	case MetricsHistory:
		return &d.MetricsHistory
	case Backup:
		return &d.Backup
	case Metrics:
		return &d.Metrics
	case GitAccess:
		return &d.GitAccess
	case WarnNoBackup:
		return &d.WarnNoBackup
	case WarnChangedOutside:
		return &d.WarnChangedOutside
	case WarnDiskFull:
		return &d.WarnDiskFull
	case WarnTriggerExpired:
		return &d.WarnTriggerExpired
	case WarnNotNow:
		return &d.WarnNotNow
	}
	return &d.Console
}

// Switches is every switch. A nil one has everything on, for what is made without.
type Switches struct {
	path  string
	start Start

	mu      sync.Mutex
	saved   document
	damaged error
	changed chan struct{}
	hooks   []func()
}

// Open reads the switches saved at path. A file that cannot be used is never
// permission: what reaches into Brine or changes stacks is then off, no backup
// is removed, and Damaged says so.
func Open(path string, start Start) *Switches {
	s := &Switches{path: path, start: start, changed: make(chan struct{})}
	var doc document
	found, err := ownerfile.ReadDocument(path, &doc)
	if found && err == nil && (doc.Version != 1 || doc.BackupEvery != nil && !validEvery(time.Duration(*doc.BackupEvery)*time.Second) ||
		doc.BackupKeep != nil && !validKeep(*doc.BackupKeep)) {
		err = errDamaged
	}
	if err != nil {
		s.damaged = errDamaged
		off := false
		doc = document{Webhooks: &off, Metrics: &off, Console: &off}
	}
	s.saved = doc
	return s
}

func validEvery(d time.Duration) bool { return d == 0 || d >= time.Minute && d <= 365*24*time.Hour }
func validKeep(n int) bool            { return n >= 1 && n <= MaxKeep }

// Damaged is why the saved switches cannot be used, or nil.
func (s *Switches) Damaged() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.damaged
}

// On is whether n is on now.
func (s *Switches) On(n Name) bool { return s == nil || s.State(n).On }

// State is n as it stands.
func (s *Switches) State(n Name) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state(n)
}

func (s *Switches) state(n Name) State {
	unavailable := s.start.NoAuth && n != MetricsHistory && !warning(n) || s.start.Dev && n == Console
	if set, ok := s.start.On[n]; ok && set.By != "" {
		return State{On: set.Is, By: set.By}
	}
	if unavailable {
		return State{Unavailable: true}
	}
	if saved := *s.saved.field(n); saved != nil {
		return State{On: *saved}
	}
	return State{On: Default(n)}
}

// Schedule is the backup schedule as it stands.
func (s *Switches) Schedule() Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Schedule{Every: DefaultEvery, Keep: DefaultKeep, EveryBy: s.start.Every.By, KeepBy: s.start.Keep.By}
	if s.start.Manual {
		out.Every = 0
	}
	switch {
	case out.EveryBy != "":
		out.Every = s.start.Every.Is
	case s.saved.BackupEvery != nil:
		out.Every = time.Duration(*s.saved.BackupEvery) * time.Second
	}
	switch {
	case out.KeepBy != "":
		out.Keep = s.start.Keep.Is
	case s.saved.BackupKeep != nil:
		out.Keep = *s.saved.BackupKeep
	}
	return out
}

// Retain is how many snapshots to keep now: all of them while the saved number
// may be one that cannot be read.
func (s *Switches) Retain() int {
	keep := s.Schedule()
	if keep.KeepBy == "" && s.Damaged() != nil {
		return int(^uint(0) >> 1)
	}
	return keep.Keep
}

// Turn saves n as on or off.
func (s *Switches) Turn(n Name, on bool) error {
	return s.save(func(doc *document) error {
		if now := s.state(n); now.Fixed() {
			return ErrFixed
		}
		*doc.field(n) = &on
		return nil
	})
}

// SaveBackup saves the backup switch and its schedule. A nil one stays.
func (s *Switches) SaveBackup(on *bool, every *time.Duration, keep *int) error {
	return s.save(func(doc *document) error {
		if on != nil {
			if s.state(Backup).Fixed() {
				return ErrFixed
			}
			doc.Backup = on
		}
		if every != nil {
			if s.start.Every.By != "" {
				return ErrFixed
			}
			if !validEvery(*every) {
				return ErrInvalid
			}
			seconds := int64(*every / time.Second)
			doc.BackupEvery = &seconds
		}
		if keep != nil {
			if s.start.Keep.By != "" {
				return ErrFixed
			}
			if !validKeep(*keep) {
				return ErrInvalid
			}
			doc.BackupKeep = keep
		}
		return nil
	})
}

// save changes the saved switches, replacing a file that cannot be used, and
// tells who waits for a change. Nothing changes when it cannot be written.
func (s *Switches) save(change func(*document) error) error {
	s.mu.Lock()
	next := s.saved
	err := change(&next)
	if err == nil {
		next.Version = 1
		err = ownerfile.WriteDocument(s.path, next)
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.saved, s.damaged = next, nil
	close(s.changed)
	s.changed = make(chan struct{})
	hooks := s.hooks
	s.mu.Unlock()
	for _, hook := range hooks {
		hook()
	}
	return nil
}

// Changed is closed at the next change. Ask for it before reading a switch that
// is to be waited for.
func (s *Switches) Changed() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// OnChange has hook run after each change.
func (s *Switches) OnChange(hook func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, hook)
}
