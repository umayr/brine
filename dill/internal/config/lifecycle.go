package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Job is the restricted, one-shot workload specification.
type Job struct {
	Image   string   `json:"image"`
	Command []string `json:"command"`
	// RunIn is the service whose running container the command is run in, by
	// the engine's exec. Such a job has no container of its own.
	RunIn string `json:"runIn,omitempty"`
	// Omitted when unset, so job and down-hook digests stay stable.
	Entrypoint  []string          `json:"entrypoint,omitempty"`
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
	// OnDeploy is about a run, not about what runs: no revision, digest of down
	// hooks or label covers it.
	OnDeploy string `json:"onDeploy,omitempty"` // "" or "ask", "restart", "wait"
	// Schedule is as OnDeploy. Omitted when unset, so the keyed hash that the
	// host notes of the job stays as it was.
	Schedule *Schedule `json:"schedule,omitempty"`

	// As a service's. Omitted when unused, so digests stay stable.
	Mounts  []json.RawMessage `json:"mounts,omitempty"`
	Secrets []SecretGrant     `json:"secrets,omitempty"`

	// As a service's. Omitted when unset, so digests stay stable.
	Networks   []NetworkAttachment `json:"networks,omitempty"`
	ExtraHosts []ExtraHost         `json:"extraHosts,omitempty"`
	MemLimit   *int64              `json:"memLimit,omitempty"` // bytes
	CPUs       *float64            `json:"cpus,omitempty"`
	PidsLimit  *int                `json:"pidsLimit,omitempty"`
	Devices    []Device            `json:"devices,omitempty"`
	Init       *bool               `json:"init,omitempty"`
	Logging    *Logging            `json:"logging,omitempty"`

	// Set by the loader, as on a service.
	DeclaredVolumes  map[string]VolumeDeclaration  `json:"-"`
	DeclaredNetworks map[string]NetworkDeclaration `json:"-"`
	BaseDir          string                        `json:"-"`

	// PinnedImage is as a service's.
	PinnedImage string `json:"-"`
	// Limits are the host's defaults: see [ApplyHostDefaults]. Left out of the
	// job's digests, which cover what the recipe says.
	Limits Limits `json:"-"`
}

// ImageRef is what the job runs: its pinned image, or what Image names.
func (j *Job) ImageRef() string { return cmp.Or(j.PinnedImage, j.Image) }

// ImageRef is what the service runs: its pinned image, or what Image names.
func (s *Service) ImageRef() string { return cmp.Or(s.PinnedImage, s.Image) }

// Snapshot saves a service's data before its image changes.
type Snapshot struct {
	Image       string            `json:"image"`
	Save        []string          `json:"save"`
	Restore     []string          `json:"restore,omitempty"`
	Remove      []string          `json:"remove,omitempty"`
	User        string            `json:"user,omitempty"`
	PullPolicy  string            `json:"pullPolicy,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	Mounts      []json.RawMessage `json:"mounts,omitempty"`
	Secrets     []SecretGrant     `json:"secrets,omitempty"`
	SaveWhile   string            `json:"saveWhile,omitempty"` // "" or "stopped", or "running"
	Keep        SnapshotKeep      `json:"keep"`
	Timeout     *GracePeriod      `json:"timeout,omitempty"`
	// Schedule changes nothing of the container, of when a save is needed or of
	// where a copy is. Omitted when unset, so digests stay as they were.
	Schedule *Schedule `json:"schedule,omitempty"`

	// Set by the loader, as on a service.
	DeclaredVolumes map[string]VolumeDeclaration `json:"-"`
	BaseDir         string                       `json:"-"`
}

// Removes reports that the block can delete a stored snapshot.
func (s *Snapshot) Removes() bool { return len(s.Remove) != 0 }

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

func validateSnapshots(cfg *DillConfig) error {
	for _, name := range cfg.SnapshotServices() {
		s := cfg.Services[name].Snapshot
		refuse := func(format string, args ...any) error {
			return fmt.Errorf("service %q snapshot: "+format, append([]any{name}, args...)...)
		}
		switch {
		case strings.TrimSpace(s.Image) == "" || len(s.Save) == 0 || strings.TrimSpace(s.Save[0]) == "":
			return refuse("it requires image and save")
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
		if s.Schedule != nil {
			if err := s.Schedule.check(); err != nil {
				return refuse("%w", err)
			}
		}
	}
	return nil
}

// HasStorage reports whether the job mounts anything.
func (j *Job) HasStorage() bool { return j != nil && len(j.Mounts)+len(j.Secrets) > 0 }

// Workload is the job's container as a service's, for the checks and engine
// code that the two share. It has what the recipe says, without the host's
// defaults.
func (j *Job) Workload() *Service {
	return &Service{Image: j.Image, PinnedImage: j.PinnedImage, User: j.User, Environment: j.Environment, CapDrop: j.CapDrop, NoNewPrivileges: j.NoNewPrivileges,
		Mounts: j.Mounts, Secrets: j.Secrets, DeclaredVolumes: j.DeclaredVolumes, BaseDir: j.BaseDir,
		Networks: j.Networks, DeclaredNetworks: j.DeclaredNetworks, ExtraHosts: j.ExtraHosts, Devices: j.Devices, Init: j.Init,
		MemLimit: j.MemLimit, CPUs: j.CPUs, PidsLimit: j.PidsLimit, Logging: j.Logging}
}

// Container is what the job's container gets: the recipe's settings, and the
// host's defaults where it sets none.
func (j *Job) Container() *Service {
	w := j.Workload()
	if l := j.Limits; l.Memory != 0 {
		w.MemLimit = &l.Memory
	}
	if l := j.Limits; l.PidsLimit != 0 {
		w.PidsLimit = &l.PidsLimit
	}
	if j.Limits.Logging != nil {
		w.Logging = j.Limits.Logging
	}
	return w
}

// ResolveNetworks is Service.ResolveNetworks for a job, which is not resolved
// by its name: only the aliases it declares are.
func (j *Job) ResolveNetworks(stack string) ([]ResolvedNetwork, error) {
	return j.Workload().ResolveNetworks(stack, "")
}

// StorageWorkload is one service or job that can mount volumes and secrets.
type StorageWorkload struct {
	Name     string
	Job      bool
	Workload *Service
}

// StorageWorkloads lists the services and then the jobs of a configuration,
// each in name order. A nil entry has a nil Workload. A job with RunIn has no
// container of its own, and so is none.
func (c *DillConfig) StorageWorkloads() []StorageWorkload {
	out := make([]StorageWorkload, 0, len(c.Services)+len(c.Jobs))
	for _, name := range slices.Sorted(maps.Keys(c.Services)) {
		out = append(out, StorageWorkload{Name: name, Workload: c.Services[name]})
	}
	for _, name := range slices.Sorted(maps.Keys(c.Jobs)) {
		w := StorageWorkload{Name: name, Job: true}
		if j := c.Jobs[name]; j != nil && j.RunIn != "" {
			continue
		} else if j != nil {
			w.Workload = j.Workload()
		}
		out = append(out, w)
	}
	for _, name := range c.SnapshotServices() {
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
		if j.OnDeploy == "ask" {
			j.OnDeploy = ""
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
	case "canStop": // whatever stops it
		return slices.Clone(h.CanStop)
	case "beforeStop":
		return slices.Clone(h.BeforeStop)
	case "afterStart":
		return slices.Clone(h.AfterStart)
	case "check":
		if change != "create" && change != "replace" {
			return nil
		}
		return slices.Clone(h.Check)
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
	// CanStop names jobs asked whether the running container may be stopped.
	// Omitted when unused, as Check is.
	CanStop []string `json:"canStop,omitempty"`
	// BeforeStop and AfterStart name jobs run before the running container is
	// stopped and after each start of it. Omitted when unused, as Check is.
	BeforeStop []string `json:"beforeStop,omitempty"`
	AfterStart []string `json:"afterStart,omitempty"`
	BeforeUp   []Hook   `json:"beforeUp"`
	// Check names jobs that check the service and change nothing. Omitted when
	// unused, so that what an existing recipe encodes to stays as it was.
	Check      []string `json:"check,omitempty"`
	AfterUp    []Hook   `json:"afterUp"`
	BeforeDown []Hook   `json:"beforeDown"`
	AfterDown  []Hook   `json:"afterDown"`
}

// Checks are the jobs that a check hook names. Such a job is in no other hook.
func (c *DillConfig) Checks() map[string]bool {
	out := map[string]bool{}
	for _, s := range c.Services {
		if s != nil && s.Hooks != nil {
			for _, name := range s.Hooks.Check {
				out[name] = true
			}
		}
	}
	return out
}

// WithAfterJobs lists names with the jobs that run first for them, each once
// and in the order they run.
func (c *DillConfig) WithAfterJobs(names []string) []string {
	var out []string
	seen := map[string]bool{}
	var visit func(string)
	visit = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		if j := c.Jobs[name]; j != nil {
			for _, dep := range j.AfterJobs {
				visit(dep)
			}
		}
		out = append(out, name)
	}
	for _, name := range names {
		visit(name)
	}
	return out
}

// validateChecks holds each check and canStop job to changing nothing, as far
// as that can be done.
func validateChecks(cfg *DillConfig) error {
	others := map[string]bool{}
	for _, s := range cfg.Services {
		if s == nil || s.Hooks == nil {
			continue
		}
		for _, hook := range slices.Concat(s.Hooks.BeforeUp, s.Hooks.AfterUp, s.Hooks.BeforeDown, s.Hooks.AfterDown) {
			others[hook.Job] = true
		}
		for _, job := range slices.Concat(s.Hooks.BeforeStop, s.Hooks.AfterStart) {
			others[job] = true
		}
	}
	checks := cfg.Checks()
	if err := changeNothing(cfg, checks, others, "check job", "a check"); err != nil {
		return err
	}
	maps.Copy(others, checks)
	return changeNothing(cfg, cfg.Asked(), others, "canStop job", "in canStop")
}

// changeNothing holds the jobs of one kind of hook to changing nothing. kind
// and is are how a refusal names one of them.
func changeNothing(cfg *DillConfig, names, others map[string]bool, kind, is string) error {
	for _, name := range slices.Sorted(maps.Keys(names)) {
		j := cfg.Jobs[name]
		if others[name] {
			return fmt.Errorf("job %q is %s, so it can be in no other hook", name, is)
		}
		mounts, err := j.Workload().NormalizedVolumes()
		if err != nil {
			return fmt.Errorf("job %q: %w", name, err)
		}
		for _, m := range mounts {
			if m.Type != "tmpfs" && !m.ReadOnly {
				return fmt.Errorf("%s %q cannot mount %s read-write", kind, name, m.Target)
			}
		}
		for _, d := range j.Devices {
			// The default, "rwm", lets the job write to the host's device.
			if d.Normalized().Permissions != "r" {
				return fmt.Errorf(`%s %q can have device %s only with permissions "r"`, kind, name, d.HostPath)
			}
		}
		for _, dep := range j.AfterJobs {
			if !names[dep] {
				return fmt.Errorf("%s %q: afterJobs job %q is not %s", kind, name, dep, is)
			}
		}
	}
	return nil
}

func validateLifecycle(cfg *DillConfig) error {
	if err := validateSnapshots(cfg); err != nil {
		return err
	}
	for name, j := range cfg.Jobs {
		if err := validateJob(cfg, name, j); err != nil {
			return err
		}
	}
	for name, svc := range cfg.Services {
		if svc == nil || svc.Hooks == nil {
			continue
		}
		if err := validateHooks(cfg, name, svc.Hooks); err != nil {
			return err
		}
	}
	if err := validateChecks(cfg); err != nil {
		return err
	}
	if err := validateRunInNamed(cfg); err != nil {
		return err
	}
	if len(cfg.Jobs) == 0 {
		return nil // ValidateGraph says it better of services alone
	}
	return lifecycleCycle(cfg)
}

func validateJob(cfg *DillConfig, name string, j *Job) error {
	if j == nil {
		return fmt.Errorf("job %q is nil", name)
	}
	if j.RunIn != "" {
		return validateRunIn(cfg, name, j)
	}
	if strings.TrimSpace(j.Image) == "" || len(j.Command) == 0 || strings.TrimSpace(j.Command[0]) == "" {
		return fmt.Errorf("job %q requires image and command", name)
	}
	if j.Entrypoint != nil && (len(j.Entrypoint) == 0 || j.Entrypoint[0] == "" ||
		slices.ContainsFunc(j.Entrypoint, func(a string) bool { return strings.IndexByte(a, 0) >= 0 })) {
		return fmt.Errorf("job %q: entrypoint requires a non-empty executable", name)
	}
	if j.NoVolumes != nil {
		return fmt.Errorf("job %q: volumes are unsupported; use mounts", name)
	}
	w := j.Workload()
	if _, err := w.NormalizedVolumes(); err != nil {
		return fmt.Errorf("job %q: %w", name, err)
	}
	if _, err := NormalizeResources(w); err != nil {
		return fmt.Errorf("job %q: %w", name, err)
	}
	if err := ValidateServiceFields(w); err != nil {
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
	if !slices.Contains([]string{"", "ask", "restart", "wait"}, j.OnDeploy) {
		return fmt.Errorf("job %q: invalid onDeploy", name)
	}
	if err := validateSchedule(name, j); err != nil {
		return err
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
	}
	for _, dep := range j.AfterJobs {
		if cfg.Jobs[dep] == nil {
			return fmt.Errorf("job %q: unknown afterJobs job %q", name, dep)
		}
		if cfg.Jobs[dep].RunIn != "" {
			return fmt.Errorf("job %q: afterJobs job %q has runIn, so only canStop, beforeStop and afterStart can name it", name, dep)
		}
	}
	return nil
}

func validateHooks(cfg *DillConfig, service string, h *LifecycleHooks) error {
	named := func(jobs []string) []Hook {
		out := make([]Hook, len(jobs))
		for i, job := range jobs {
			out[i] = Hook{Job: job}
		}
		return out
	}
	check, canStop := named(h.Check), named(h.CanStop)
	for _, phase := range []struct {
		name  string
		hooks []Hook
	}{{"canStop", canStop}, {"beforeStop", named(h.BeforeStop)}, {"beforeUp", h.BeforeUp}, {"check", check}, {"afterUp", h.AfterUp},
		{"afterStart", named(h.AfterStart)}, {"beforeDown", h.BeforeDown}, {"afterDown", h.AfterDown}} {
		up := phase.name == "beforeUp" || phase.name == "afterUp"
		for _, hook := range phase.hooks {
			switch job := cfg.Jobs[hook.Job]; {
			case job == nil:
				return fmt.Errorf("service %q %s: unknown job %q", service, phase.name, hook.Job)
			case job.RunIn != "" && !slices.Contains(execPhases, phase.name):
				return fmt.Errorf("service %q %s: job %q has runIn, so only canStop, beforeStop and afterStart can name it", service, phase.name, hook.Job)
			case phase.name != "beforeUp" && job.Manual():
				return fmt.Errorf("service %q %s: manual job %q can only be a beforeUp prerequisite", service, phase.name, hook.Job)
			case !up && hook.OnChange != "":
				return fmt.Errorf("service %q %s: onChange is unsupported", service, phase.name)
			case !slices.Contains([]string{"", "createOrReplace", "create", "replace"}, hook.OnChange):
				return fmt.Errorf("service %q %s: invalid onChange %q", service, phase.name, hook.OnChange)
			}
		}
	}
	for _, phase := range []string{"canStop", "beforeStop", "beforeUp", "check", "afterUp", "afterStart", "beforeDown", "afterDown"} {
		for _, change := range []string{"create", "replace"} {
			seen := map[string]bool{}
			for _, job := range MatchedJobs(h, phase, change) {
				if seen[job] {
					return fmt.Errorf("service %q %s: overlapping job %q", service, phase, job)
				}
				seen[job] = true
			}
		}
	}
	return nil
}

// lifecycleCycle refuses jobs and services that wait for each other in a
// circle. A service waits for its beforeUp jobs. Nothing waits for a check: it
// runs after every service, so it may need the service it checks.
func lifecycleCycle(cfg *DillConfig) error {
	edges := map[string][]string{}
	edge := func(from, kind string, to []string) {
		for _, name := range to {
			edges[from] = append(edges[from], kind+name)
		}
	}
	for name, j := range cfg.Jobs {
		edge("j:"+name, "s:", j.DependsOn)
		edge("j:"+name, "j:", j.AfterJobs)
	}
	for name, svc := range cfg.Services {
		if svc == nil {
			continue
		}
		edge("s:"+name, "s:", svc.DependsOn)
		edge("s:"+name, "j:", MatchedJobs(svc.Hooks, "beforeUp", "create"))
		edge("s:"+name, "j:", MatchedJobs(svc.Hooks, "beforeUp", "replace"))
	}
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
