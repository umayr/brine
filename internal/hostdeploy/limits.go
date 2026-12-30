package hostdeploy

import (
	"errors"
	"path/filepath"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/settingsfile"
)

// LimitSettingsFile holds, in the data directory, the limits for apps without
// their own and the free disk a deploy needs.
const LimitSettingsFile = "limits.json"

// DefaultFreeDiskGiB is the free disk a deploy needs until an owner sets another.
const DefaultFreeDiskGiB = 2

// The bounds of the settings.
const (
	MinMemoryPercent = 5
	MaxMemoryPercent = 95
	MaxProcessLimit  = 1_000_000
	MaxLogSizeMiB    = 100_000
	MaxLogFiles      = 1000
	MaxFreeDiskGiB   = 100_000
)

// Limits are what a host does about apps that would use it up. Zero is off.
type Limits struct {
	MemoryPercent int `json:"memory_percent,omitempty"`
	Processes     int `json:"processes,omitempty"`
	LogSizeMiB    int `json:"log_size_mib,omitempty"`
	LogFiles      int `json:"log_files,omitempty"`
	FreeDiskGiB   int `json:"free_disk_gib"`
}

// Defaults are the limits as Dill takes them.
func (l Limits) Defaults() host.HostDefaults {
	return host.HostDefaults{MemoryPercent: l.MemoryPercent, PidsLimit: l.Processes,
		LogMaxSize: int64(l.LogSizeMiB) << 20, LogMaxFile: l.LogFiles}
}

// MinFreeDisk is the free disk a deploy needs, in bytes.
func (l Limits) MinFreeDisk() int64 { return int64(l.FreeDiskGiB) << 30 }

// Valid reports whether a host can take them.
func (l Limits) Valid() bool {
	in := func(n, high int) bool { return n >= 0 && n <= high }
	return (l.MemoryPercent == 0 || l.MemoryPercent >= MinMemoryPercent && l.MemoryPercent <= MaxMemoryPercent) &&
		in(l.Processes, MaxProcessLimit) && in(l.LogSizeMiB, MaxLogSizeMiB) && in(l.LogFiles, MaxLogFiles) &&
		in(l.FreeDiskGiB, MaxFreeDiskGiB) && (l.LogFiles == 0 || l.LogSizeMiB > 0)
}

// LimitRules are what values a host can take, for one who gave others.
const LimitRules = "Memory is 5 to 95 percent, a number of log files needs a log size, and no number is negative."

var (
	// ErrLimitSettings is a file that is there and cannot be used. Nothing is
	// planned without it: that would take the limits off running apps.
	ErrLimitSettings = NewNotSent("limits.json is damaged or unreadable, so nothing is planned: save Settings, Reliability again")
)

// LimitStore keeps the limits. File, what the settings file names, wins over what
// is saved.
type LimitStore struct {
	Dir  string
	File settingsfile.Limits
}

type limitDocument struct {
	Version int `json:"version"`
	// All holds for every host. One host's own values go beside it.
	All Limits `json:"all"`
}

// CheckFile refuses a settings file whose values no host can take, alone or with
// what is saved.
func (s *LimitStore) CheckFile() error {
	saved, err := s.saved()
	if err != nil {
		saved = Limits{FreeDiskGiB: DefaultFreeDiskGiB} // For says what is wrong
	}
	if !s.over(saved).Valid() {
		return errors.New(LimitRules)
	}
	return nil
}

// For is what holds on a host. It is the same on every host.
func (s *LimitStore) For(string) (Limits, error) {
	saved, err := s.saved()
	if err != nil {
		return Limits{}, err
	}
	return s.over(saved), nil
}

func (s *LimitStore) saved() (Limits, error) {
	doc := limitDocument{}
	found, err := ownerfile.ReadDocument(filepath.Join(s.Dir, LimitSettingsFile), &doc)
	if err == nil && !found {
		return Limits{FreeDiskGiB: DefaultFreeDiskGiB}, nil
	}
	if err != nil || doc.Version != 1 || !doc.All.Valid() {
		return Limits{}, ErrLimitSettings
	}
	return doc.All, nil
}

// over is l with what the settings file names.
func (s *LimitStore) over(l Limits) Limits {
	set := func(into *int, from *int) {
		if from != nil {
			*into = *from
		}
	}
	set(&l.MemoryPercent, s.File.MemoryPercent)
	set(&l.Processes, s.File.Processes)
	set(&l.LogSizeMiB, s.File.LogSizeMiB)
	set(&l.LogFiles, s.File.LogFiles)
	set(&l.FreeDiskGiB, s.File.FreeDiskGiB)
	return l
}

// Save writes the limits for all hosts. What the settings file names keeps the
// value saved before.
func (s *LimitStore) Save(in Limits) error {
	if !s.over(in).Valid() {
		return errors.New(LimitRules)
	}
	// What cannot be read is replaced.
	saved, err := s.saved()
	if err != nil {
		saved = Limits{FreeDiskGiB: DefaultFreeDiskGiB}
	}
	keep := func(into *int, old int, named *int) {
		if named != nil {
			*into = old
		}
	}
	keep(&in.MemoryPercent, saved.MemoryPercent, s.File.MemoryPercent)
	keep(&in.Processes, saved.Processes, s.File.Processes)
	keep(&in.LogSizeMiB, saved.LogSizeMiB, s.File.LogSizeMiB)
	keep(&in.LogFiles, saved.LogFiles, s.File.LogFiles)
	keep(&in.FreeDiskGiB, saved.FreeDiskGiB, s.File.FreeDiskGiB)
	if ownerfile.WriteDocument(filepath.Join(s.Dir, LimitSettingsFile), limitDocument{1, in}) != nil {
		return errors.New("limits.json could not be saved, so nothing changed")
	}
	return nil
}

// limit puts a host's limits into a request of an action that creates
// containers. A removal goes on where they cannot be read: it must not be held up.
func (s *Service) limit(req *agentapi.DeployRequest, hostID string) error {
	req.Defaults, req.MinFreeDisk = nil, 0
	action := req.GetAction()
	removal := action == protoActions[ActionDown] || action == protoActions[ActionTeardown]
	up := action == protoActions[ActionUp]
	job := action == protoActions[ActionJob] || action == protoActions[ActionJobStart]
	if s.Limits == nil || !up && !removal && !job {
		return nil
	}
	l, err := s.Limits.For(hostID)
	if err != nil {
		if removal {
			return nil
		}
		return err
	}
	req.Defaults = defaultsMessage(l.Defaults())
	if up {
		req.MinFreeDisk = l.MinFreeDisk()
	}
	return nil
}

// defaultsMessage is nil where no default is on.
func defaultsMessage(d host.HostDefaults) *agentapi.HostDefaults {
	out := &agentapi.HostDefaults{MemoryPercent: int32(d.MemoryPercent), PidsLimit: int32(d.PidsLimit),
		LogMaxSize: d.LogMaxSize, LogMaxFile: int32(d.LogMaxFile)}
	if proto.Equal(out, &agentapi.HostDefaults{}) {
		return nil
	}
	return out
}
