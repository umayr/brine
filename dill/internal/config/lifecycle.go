package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Job is the restricted, one-shot workload specification.
type Job struct {
	Image       string            `json:"image"`
	Command     []string          `json:"command"`
	Environment map[string]string `json:"environment"`
	// NoVolumes is never set. Jobs once encoded "volumes": null, and the
	// down-hooks digest covers that encoding, so it stays.
	NoVolumes  *struct{} `json:"volumes"`
	User       string    `json:"user"`
	PullPolicy string    `json:"pullPolicy"`
	DependsOn  []string  `json:"dependsOn"`
	AfterJobs  []string  `json:"afterJobs"`

	// Omitted from JSON when unset, so existing job and down-hook digests stay stable.
	CapDrop          []string     `json:"capDrop,omitempty"`
	NoNewPrivileges  bool         `json:"noNewPrivileges,omitempty"`
	Trigger          string       `json:"trigger,omitempty"` // "" or "eachDeployment", or "manual"
	Timeout          *GracePeriod `json:"timeout,omitempty"`
	SuccessExitCodes []int        `json:"successExitCodes,omitempty"` // nil means [0]
	Attempts         int          `json:"attempts,omitempty"`         // 0 means 1

	// As a service's. Omitted when unused, so digests stay stable.
	Mounts  []json.RawMessage `json:"mounts,omitempty"`
	Secrets []SecretGrant     `json:"secrets,omitempty"`

	// Set by the loader, as on a service.
	DeclaredVolumes map[string]VolumeDeclaration `json:"-"`
	BaseDir         string                       `json:"-"`

	// PinnedImage is as a service's.
	PinnedImage string `json:"-"`
}

// ImageRef is what the job runs: its pinned image, or what Image names.
func (j *Job) ImageRef() string { return cmp.Or(j.PinnedImage, j.Image) }

// ImageRef is what the service runs: its pinned image, or what Image names.
func (s *Service) ImageRef() string { return cmp.Or(s.PinnedImage, s.Image) }

// Snapshot saves a service's data before its image changes.
type Snapshot struct {
	// Host names a command of the host instead of a container. With it, only
	// SaveWhile, Keep, Timeout and RemoveHost are set.
	Host    string   `json:"host,omitempty"`
	Image   string   `json:"image"`
	Save    []string `json:"save"`
	Restore []string `json:"restore,omitempty"`
	Remove  []string `json:"remove,omitempty"`
	// RemoveHost is a host command's "remove: true".
	RemoveHost  bool              `json:"removeHost,omitempty"`
	User        string            `json:"user,omitempty"`
	PullPolicy  string            `json:"pullPolicy,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	Mounts      []json.RawMessage `json:"mounts,omitempty"`
	Secrets     []SecretGrant     `json:"secrets,omitempty"`
	SaveWhile   string            `json:"saveWhile,omitempty"` // "" or "stopped", or "running"
	Keep        SnapshotKeep      `json:"keep"`
	Timeout     *GracePeriod      `json:"timeout,omitempty"`

	// Set by the loader, as on a service.
	DeclaredVolumes map[string]VolumeDeclaration `json:"-"`
	BaseDir         string                       `json:"-"`
}

// Removes reports that the block can delete a stored snapshot.
func (s *Snapshot) Removes() bool { return len(s.Remove) != 0 || s.RemoveHost }

// UnmarshalJSON reads "remove", which is a command in a container block and a
// switch in a host one.
func (s *Snapshot) UnmarshalJSON(data []byte) error {
	type plain Snapshot
	out := struct {
		*plain
		Remove json.RawMessage `json:"remove"`
	}{plain: (*plain)(s)}
	if err := json.Unmarshal(data, &out); err != nil {
		return err
	}
	switch string(out.Remove) {
	case "", "null", "false":
		return nil
	case "true":
		s.RemoveHost = true
		return nil
	}
	return json.Unmarshal(out.Remove, &s.Remove)
}

// SnapshotKeep says which saved snapshots stay. Zero and nil are no limit.
type SnapshotKeep struct {
	Count int          `json:"count,omitempty"`
	Age   *GracePeriod `json:"age,omitempty"`
}

// WhileRunning reports whether the service is left running during a save.
func (s *Snapshot) WhileRunning() bool { return s.SaveWhile == "running" }

// Workload is the snapshot's container as a service's.
func (s *Snapshot) Workload() *Service {
	return &Service{Image: s.Image, User: s.User, Environment: s.Environment,
		Mounts: s.Mounts, Secrets: s.Secrets, DeclaredVolumes: s.DeclaredVolumes, BaseDir: s.BaseDir}
}

// SnapshotWorkload names a service's snapshot among the workloads. No service
// or job can have the name.
func SnapshotWorkload(service string) string { return "snapshot:" + service }

// SnapshotServices lists, in order, the services that have a snapshot block.
func (c *DillConfig) SnapshotServices() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(c.Services)) {
		if s := c.Services[name]; s != nil && s.Snapshot != nil {
			out = append(out, name)
		}
	}
	return out
}

var snapshotHostName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

func validateSnapshots(cfg *DillConfig) error {
	for _, name := range cfg.SnapshotServices() {
		s := cfg.Services[name].Snapshot
		refuse := func(format string, args ...any) error {
			return fmt.Errorf("service %q snapshot: "+format, append([]any{name}, args...)...)
		}
		switch {
		case s.Host != "":
			if !snapshotHostName.MatchString(s.Host) {
				return refuse("invalid host name")
			}
			if s.Image != "" || len(s.Save)+len(s.Restore)+len(s.Remove) != 0 || s.User != "" || len(s.Environment)+len(s.Mounts)+len(s.Secrets) != 0 {
				return refuse("a host command takes none of a container's settings")
			}
		case s.RemoveHost:
			return refuse("a container's remove is a command")
		case strings.TrimSpace(s.Image) == "" || len(s.Save) == 0 || strings.TrimSpace(s.Save[0]) == "":
			return refuse("it requires image and save, or host")
		case s.Restore != nil && (len(s.Restore) == 0 || strings.TrimSpace(s.Restore[0]) == ""):
			return refuse("restore requires a command")
		case s.Remove != nil && (len(s.Remove) == 0 || strings.TrimSpace(s.Remove[0]) == ""):
			return refuse("remove requires a command")
		}
		if _, err := s.Workload().NormalizedVolumes(); err != nil {
			return refuse("%w", err)
		}
		if s.PullPolicy != "" && s.PullPolicy != "always" && s.PullPolicy != "missing" && s.PullPolicy != "never" {
			return refuse("invalid pullPolicy")
		}
		if s.SaveWhile != "" && s.SaveWhile != "stopped" && s.SaveWhile != "running" {
			return refuse("invalid saveWhile")
		}
		if s.Keep.Count < 0 || s.Keep.Count == 0 && s.Keep.Age == nil || s.Keep.Age != nil && *s.Keep.Age < 1 {
			return refuse("keep requires a count or an age")
		}
		if s.Timeout != nil && *s.Timeout < 1 {
			return refuse("timeout must be at least 1s")
		}
	}
	return nil
}

// HasStorage reports whether the job mounts anything.
func (j *Job) HasStorage() bool { return j != nil && len(j.Mounts)+len(j.Secrets) > 0 }

// Workload is the job's container as a service's, for the checks and engine
// code that mounts and secrets share.
func (j *Job) Workload() *Service {
	return &Service{Image: j.Image, PinnedImage: j.PinnedImage, User: j.User, Environment: j.Environment, CapDrop: j.CapDrop, NoNewPrivileges: j.NoNewPrivileges,
		Mounts: j.Mounts, Secrets: j.Secrets, DeclaredVolumes: j.DeclaredVolumes, BaseDir: j.BaseDir}
}

// StorageWorkload is one service or job that can mount volumes and secrets.
type StorageWorkload struct {
	Name     string
	Job      bool
	Workload *Service
}

// StorageWorkloads lists the services and then the jobs of a configuration,
// each in name order. A nil entry has a nil Workload.
func (c *DillConfig) StorageWorkloads() []StorageWorkload {
	out := make([]StorageWorkload, 0, len(c.Services)+len(c.Jobs))
	for _, name := range slices.Sorted(maps.Keys(c.Services)) {
		out = append(out, StorageWorkload{Name: name, Workload: c.Services[name]})
	}
	for _, name := range slices.Sorted(maps.Keys(c.Jobs)) {
		w := StorageWorkload{Name: name, Job: true}
		if j := c.Jobs[name]; j != nil {
			w.Workload = j.Workload()
		}
		out = append(out, w)
	}
	for _, name := range c.SnapshotServices() {
		if c.Services[name].Snapshot.Host != "" {
			continue
		}
		out = append(out, StorageWorkload{Name: SnapshotWorkload(name), Job: true, Workload: c.Services[name].Snapshot.Workload()})
	}
	return out
}

// Manual reports whether the job runs only when named on `dill job`.
func (j *Job) Manual() bool { return j.Trigger == "manual" }

// Succeeded reports whether an exit code counts as success.
func (j *Job) Succeeded(code int) bool {
	if j.SuccessExitCodes == nil {
		return code == 0
	}
	return slices.Contains(j.SuccessExitCodes, code)
}

// normalizeJobDefaults clears rendered defaults, so that job and down-hook
// digests do not change for jobs that do not set the newer fields.
func normalizeJobDefaults(jobs map[string]*Job) {
	for _, j := range jobs {
		if j == nil {
			continue
		}
		if j.Trigger == "eachDeployment" {
			j.Trigger = ""
		}
		if slices.Equal(j.SuccessExitCodes, []int{0}) {
			j.SuccessExitCodes = nil
		}
		if j.Attempts == 1 {
			j.Attempts = 0
		}
	}
}

// Hook names a job and optionally restricts an up event to a change kind.
type Hook struct {
	Job      string `json:"job"`
	OnChange string `json:"onChange,omitempty"`
}

// MatchedJobs returns jobs in declaration order for an event and change.
func MatchedJobs(h *LifecycleHooks, phase, change string) []string {
	if h == nil {
		return nil
	}
	var canonical []Hook
	switch phase {
	case "beforeUp":
		canonical = h.BeforeUp
	case "afterUp":
		canonical = h.AfterUp
	case "beforeDown":
		canonical = h.BeforeDown
	case "afterDown":
		canonical = h.AfterDown
	default:
		return nil
	}
	var jobs []string
	for _, hook := range canonical {
		if phase == "beforeDown" || phase == "afterDown" || ((change == "create" || change == "replace") && (hook.OnChange == "" || hook.OnChange == "createOrReplace" || hook.OnChange == change)) {
			jobs = append(jobs, hook.Job)
		}
	}
	return jobs
}

// LifecycleHooks holds the lifecycle events.
type LifecycleHooks struct {
	BeforeUp   []Hook `json:"beforeUp"`
	AfterUp    []Hook `json:"afterUp"`
	BeforeDown []Hook `json:"beforeDown"`
	AfterDown  []Hook `json:"afterDown"`
}

func validateLifecycle(cfg *DillConfig) error {
	if err := validateSnapshots(cfg); err != nil {
		return err
	}
	edges := map[string][]string{}
	for name, j := range cfg.Jobs {
		if j == nil {
			return fmt.Errorf("job %q is nil", name)
		}
		if strings.TrimSpace(j.Image) == "" || len(j.Command) == 0 || strings.TrimSpace(j.Command[0]) == "" {
			return fmt.Errorf("job %q requires image and command", name)
		}
		if j.NoVolumes != nil {
			return fmt.Errorf("job %q: volumes are unsupported; use mounts", name)
		}
		if _, err := j.Workload().NormalizedVolumes(); err != nil {
			return fmt.Errorf("job %q: %w", name, err)
		}
		if err := validateCapDrop(nil, j.CapDrop); err != nil {
			return fmt.Errorf("job %q: %w", name, err)
		}
		if j.PullPolicy != "" && j.PullPolicy != "always" && j.PullPolicy != "missing" && j.PullPolicy != "never" {
			return fmt.Errorf("job %q: invalid pullPolicy", name)
		}
		if j.Trigger != "" && j.Trigger != "eachDeployment" && j.Trigger != "manual" {
			return fmt.Errorf("job %q: invalid trigger", name)
		}
		if j.Timeout != nil && *j.Timeout < 1 {
			return fmt.Errorf("job %q: timeout must be at least 1s", name)
		}
		if j.Attempts < 0 || j.Attempts > 5 {
			return fmt.Errorf("job %q: attempts must be from 1 to 5", name)
		}
		if j.SuccessExitCodes != nil {
			seen := map[int]bool{}
			for _, code := range j.SuccessExitCodes {
				if code < 0 || code > 255 || seen[code] {
					return fmt.Errorf("job %q: successExitCodes must be distinct codes from 0 to 255", name)
				}
				seen[code] = true
			}
			if len(seen) == 0 {
				return fmt.Errorf("job %q: successExitCodes must not be empty", name)
			}
		}
		if err := distinctNames(j.DependsOn); err != nil {
			return fmt.Errorf("job %q dependsOn: %w", name, err)
		}
		if err := distinctNames(j.AfterJobs); err != nil {
			return fmt.Errorf("job %q afterJobs: %w", name, err)
		}
		for _, dep := range j.DependsOn {
			if cfg.Services[dep] == nil {
				return fmt.Errorf("job %q: unknown service %q", name, dep)
			}
			edges["j:"+name] = append(edges["j:"+name], "s:"+dep)
		}
		for _, dep := range j.AfterJobs {
			if cfg.Jobs[dep] == nil {
				return fmt.Errorf("job %q: unknown afterJobs job %q", name, dep)
			}
			edges["j:"+name] = append(edges["j:"+name], "j:"+dep)
		}
	}
	for name, svc := range cfg.Services {
		if svc == nil {
			continue
		}
		for _, dep := range svc.DependsOn {
			edges["s:"+name] = append(edges["s:"+name], "s:"+dep)
		}
		if svc.Hooks == nil {
			continue
		}
		h := svc.Hooks
		groups := []struct {
			name  string
			hooks []Hook
			up    bool
		}{{"beforeUp", h.BeforeUp, true}, {"afterUp", h.AfterUp, true}, {"beforeDown", h.BeforeDown, false}, {"afterDown", h.AfterDown, false}}
		for _, g := range groups {
			for _, hook := range g.hooks {
				if cfg.Jobs[hook.Job] == nil {
					return fmt.Errorf("service %q %s: unknown job %q", name, g.name, hook.Job)
				}
				if g.name != "beforeUp" && cfg.Jobs[hook.Job].Manual() {
					return fmt.Errorf("service %q %s: manual job %q can only be a beforeUp prerequisite", name, g.name, hook.Job)
				}
				if g.up {
					if hook.OnChange != "" && hook.OnChange != "createOrReplace" && hook.OnChange != "create" && hook.OnChange != "replace" {
						return fmt.Errorf("service %q %s: invalid onChange %q", name, g.name, hook.OnChange)
					}
				} else if hook.OnChange != "" {
					return fmt.Errorf("service %q %s: onChange is unsupported", name, g.name)
				}
			}
		}
		for _, phase := range []string{"beforeUp", "afterUp", "beforeDown", "afterDown"} {
			for _, change := range []string{"create", "replace"} {
				seen := map[string]bool{}
				for _, job := range MatchedJobs(h, phase, change) {
					if seen[job] {
						return fmt.Errorf("service %q %s: overlapping job %q", name, phase, job)
					}
					seen[job] = true
					if phase == "beforeUp" {
						edges["s:"+name] = append(edges["s:"+name], "j:"+job)
					}
				}
			}
		}
	}
	if len(cfg.Jobs) == 0 {
		return nil
	} // Preserve ordinary service graph diagnostics.
	state := map[string]int{}
	var visit func(string) error
	visit = func(n string) error {
		if state[n] == 1 {
			return fmt.Errorf("lifecycle dependency cycle involving %s", n)
		}
		if state[n] == 2 {
			return nil
		}
		state[n] = 1
		for _, d := range edges[n] {
			if err := visit(d); err != nil {
				return err
			}
		}
		state[n] = 2
		return nil
	}
	for n := range edges {
		if err := visit(n); err != nil {
			return err
		}
	}
	return nil
}

// distinctNames mirrors Listing<ResourceName>(isDistinct).
func distinctNames(names []string) error {
	seen := map[string]bool{}
	for _, n := range names {
		if len(n) > 255 || !resourceName.MatchString(n) {
			return fmt.Errorf("invalid name %q", n)
		}
		if seen[n] {
			return fmt.Errorf("duplicate %q", n)
		}
		seen[n] = true
	}
	return nil
}
