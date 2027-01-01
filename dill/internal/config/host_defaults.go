package config

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// MemoryStep is what a memory limit taken from a percentage of the host's
// memory is rounded down to, so that an engine that counts its memory a little
// differently after a restart does not make every container differ.
const MemoryStep = 64 << 20

// HostDefaults are the limits a host gives a service or job that sets none. A
// zero value of a field gives nothing. What a recipe sets always wins.
type HostDefaults struct {
	MemoryPercent int   `json:",omitempty"` // of the host's memory, 5 to 95
	PidsLimit     int   `json:",omitempty"`
	LogMaxSize    int64 `json:",omitempty"` // bytes, for drivers that write log files
	LogMaxFile    int   `json:",omitempty"` // files kept; needs LogMaxSize
}

// Validate refuses values that no engine or setting can take.
func (d HostDefaults) Validate() error {
	switch {
	case d.MemoryPercent != 0 && (d.MemoryPercent < 5 || d.MemoryPercent > 95):
		return fmt.Errorf("the default memory limit is 5 to 95 percent of the host's memory")
	case d.PidsLimit < 0:
		return fmt.Errorf("the default process limit is a positive number")
	case d.LogMaxSize < 0:
		return fmt.Errorf("the default log size is a positive size")
	case d.LogMaxFile < 0 || d.LogMaxFile > 1000:
		return fmt.Errorf("the default number of log files is 1 to 1000")
	case d.LogMaxFile > 0 && d.LogMaxSize == 0:
		return fmt.Errorf("a number of log files needs a log size")
	}
	return nil
}

// EngineLimits is what the defaults need to know of the engine.
type EngineLimits struct {
	Memory    int64  // the host's memory in bytes, 0 when unknown
	LogDriver string // the driver a container that names none gets
	// NoMemory and NoPids are an engine that cannot set the limit, such as a
	// rootless one without the cgroup controller.
	NoMemory, NoPids bool
	// NoLogFiles is an engine that cannot set how many log files are kept.
	NoLogFiles bool
}

// MemoryLimit is the default memory limit in bytes, or 0 for none.
func (d HostDefaults) MemoryLimit(hostMemory int64) int64 {
	if d.MemoryPercent == 0 || hostMemory <= 0 {
		return 0
	}
	return max(hostMemory*int64(d.MemoryPercent)/100/MemoryStep, 1) * MemoryStep
}

// Limits are the host's defaults a job's container gets, for what its recipe
// does not set. Logging is the recipe's with the default sizes, where the
// recipe names a driver and no size.
type Limits struct {
	Memory    int64
	PidsLimit int
	Logging   *Logging
}

// Given is one default a service or job got, named as the plan's field is.
type Given struct {
	Name, Value string
}

// GivenDefaults says what [ApplyHostDefaults] did.
type GivenDefaults struct {
	Services, Jobs map[string][]Given
	// Left says why a default that is on was not used.
	Left []string
}

// ApplyHostDefaults sets on the services and jobs of cfg the limits they set
// none of. With no default on it changes nothing.
func ApplyHostDefaults(cfg *DillConfig, d HostDefaults, engine EngineLimits) GivenDefaults {
	given := GivenDefaults{Services: map[string][]Given{}, Jobs: map[string][]Given{}}
	memory := d.MemoryLimit(engine.Memory)
	switch {
	case d.MemoryPercent == 0:
	case engine.NoMemory:
		memory = 0
		given.Left = append(given.Left, "The engine cannot limit memory here, so the default memory limit is not used.")
	case engine.Memory <= 0:
		given.Left = append(given.Left, "The host's memory is not known, so the default memory limit is not used.")
	}
	pids := d.PidsLimit
	if pids > 0 && engine.NoPids {
		pids = 0
		given.Left = append(given.Left, "The engine cannot limit processes here, so the default process limit is not used.")
	}
	driver := engine.LogDriver
	if driver == "k8s-file" {
		driver = "json-file" // Podman's other name for it
	}
	var logging *Logging
	if d.LogMaxSize > 0 {
		size := d.LogMaxSize
		logging = &Logging{Driver: driver, MaxSize: &size}
		if d.LogMaxFile > 0 && !engine.NoLogFiles {
			files := d.LogMaxFile
			logging.MaxFile = &files
		}
	}

	var journal []string // who logs to journald, where a default size is on
	// give sets on svc what it sets none of.
	give := func(who string, svc *Service) []Given {
		var got []Given
		if memory > 0 && svc.MemLimit == nil {
			if svc.MemReservation != nil && *svc.MemReservation > memory {
				given.Left = append(given.Left, who+" reserves more memory than the default limit, so it gets no memory limit.")
			} else {
				value := memory
				svc.MemLimit = &value
				got = append(got, Given{"memLimit", formatSize(memory)})
			}
		}
		if pids > 0 && svc.PidsLimit == nil {
			value := pids
			svc.PidsLimit = &value
			got = append(got, Given{"pidsLimit", strconv.Itoa(pids)})
		}
		if logging != nil {
			switch {
			case svc.Logging == nil && driver == "journald", svc.Logging != nil && svc.Logging.Driver == "journald":
				journal = append(journal, who)
			case svc.Logging == nil && logging.RotatesLogs():
				value := *logging
				svc.Logging = &value
				got = append(got, Given{"logging", describeLogFiles(value)})
			case svc.Logging != nil && svc.Logging.RotatesLogs() && svc.Logging.MaxSize == nil:
				// The recipe names a driver and no size.
				value := *svc.Logging
				value.MaxSize, value.MaxFile = logging.MaxSize, logging.MaxFile
				svc.Logging = &value
				got = append(got, Given{"logging", describeLogFiles(value)})
			}
		}
		return got
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		if svc := cfg.Services[name]; svc != nil {
			if got := give("Service "+name, svc); len(got) > 0 {
				given.Services[name] = got
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Jobs)) {
		job := cfg.Jobs[name]
		if job == nil || job.RunIn != "" {
			continue
		}
		// What a job gets is kept apart from what its recipe says.
		w := job.Workload()
		got := give("Job "+name, w)
		for _, g := range got {
			switch g.Name {
			case "memLimit":
				job.Limits.Memory = *w.MemLimit
			case "pidsLimit":
				job.Limits.PidsLimit = *w.PidsLimit
			case "logging":
				job.Limits.Logging = w.Logging
			}
		}
		if len(got) > 0 {
			given.Jobs[name] = got
		}
	}
	if len(journal) > 0 {
		given.Left = append(given.Left, "The default log size does nothing with the journald driver: "+strings.Join(journal, ", ")+".")
	}
	return given
}

func describeLogFiles(l Logging) string {
	out := formatSize(*l.MaxSize)
	if l.MaxFile != nil {
		out += " × " + strconv.Itoa(*l.MaxFile)
	}
	return out
}

// formatSize writes bytes in the largest binary unit that keeps a whole number
// or one decimal.
func formatSize(n int64) string {
	for _, u := range []struct {
		size int64
		name string
	}{{1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if n >= u.size {
			return strconv.FormatFloat(float64(n*10/u.size)/10, 'f', -1, 64) + " " + u.name
		}
	}
	return strconv.FormatInt(n, 10) + " B"
}
