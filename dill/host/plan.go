package host

import "time"

// ResourceKind is a kind of engine resource.
type ResourceKind string

const (
	Container ResourceKind = "container"
	Network   ResourceKind = "network"
	Volume    ResourceKind = "volume"
	Image     ResourceKind = "image"
	JobRun    ResourceKind = "job"
	// File and Folder are what [Recipe.ShipBinds] puts into BindRoot. Name is the
	// path relative to BindRoot.
	File   ResourceKind = "file"
	Folder ResourceKind = "folder"
	// Port and Bind are what a [Check] looks at: a host port, named as
	// address:port/protocol, and the source path of a bind mount.
	Port ResourceKind = "port"
	Bind ResourceKind = "bind"
	// Snapshot is a save of a service's data. Name is its ID, or the service
	// where there is none.
	Snapshot ResourceKind = "snapshot"
)

// Resource names one thing an operation touches or deliberately leaves.
type Resource struct {
	Kind ResourceKind
	Name string // engine name, or the job name
	// Service is the service it belongs to, when known.
	Service string
}

// Verb is what happens to a resource.
type Verb string

const (
	VerbNone     Verb = "none"
	VerbCreate   Verb = "create"
	VerbRecreate Verb = "recreate"
	VerbStart    Verb = "start"
	VerbStop     Verb = "stop"
	VerbRestart  Verb = "restart"
	VerbRemove   Verb = "remove"
	VerbRun      Verb = "run"
	VerbKeep     Verb = "keep"   // retained on purpose
	VerbPull     Verb = "pull"   // of an image
	VerbUpdate   Verb = "update" // of a shipped file whose content changes
	VerbSave     Verb = "save"   // of a service's data
	// VerbTakeOver stops a container Dill did not make and keeps it under
	// another name, so that its service's container can be created.
	VerbTakeOver Verb = "take_over"
	// VerbRestore puts a container an update set aside back under its own name,
	// and starts it if it was running then. Only [Recover] has it.
	VerbRestore Verb = "restore"
)

// Field is one difference between a live resource and the configuration.
type Field struct {
	Name   string
	Before string
	After  string
	// Redacted means Before and After are placeholders, not the values.
	Redacted bool
	// HostDefault marks a value that is the host's default: see
	// [Request.Defaults].
	HostDefault bool `json:",omitempty"`
}

// ContainerInfo tells containers of the same service apart.
type ContainerInfo struct {
	ID      string
	Image   string // the reference it was created from, when the engine says
	ImageID string
	Created time.Time // zero when the engine does not say
}

// Change is what a request would do to one resource.
type Change struct {
	Resource Resource
	Verb     Verb
	Fields   []Field
	// Container is the container as it is now. Only a [Recover] has it.
	Container *ContainerInfo `json:",omitempty"`
	// Defaults are what of the host's defaults the container of this change
	// runs with, whether or not they differ from what runs now.
	Defaults []Field `json:",omitempty"`
	// External marks a network or volume that exists outside Dill and is only
	// used.
	External bool
	// Detail says why a teardown keeps a network or volume, or warns of what
	// goes with a volume it removes. Of a container an up keeps, it says that
	// the recipe no longer has its service and whether it runs. Of a container
	// restarted for bound files that change, it names up to three of them and how
	// many more, as text to show.
	Detail string `json:",omitempty"`
	// Services and Jobs are those that run the image of a [VerbPull]. On a
	// container an up keeps, Services are those that mount what it mounts.
	Services []string
	Jobs     []string
}

// Hook is a job that a request would run, or require to have succeeded, around
// the services it changes, stops or starts.
type Hook struct {
	// Phase is "beforeStop", "beforeUp", "check", "afterUp" or "afterStart" of an
	// Up, "beforeStop" and "afterStart" of any request that runs them, and
	// "beforeDown" or "afterDown" of a Down.
	Phase    string
	Job      string
	Services []string
	// Manual jobs are required and never run by Up. Plan does not check that one
	// has succeeded; Apply declines with [ReasonJobRequired] before any change
	// if it has not.
	Manual bool
	// Exec jobs run in a service's container, so they have no image.
	Exec bool
}

// Plan is what a request would do now.
type Plan struct {
	Stack  string
	Action Action
	// Digest is passed to Apply. See the package documentation for what it
	// covers. It covers every field of the [Request], Timeout included, so
	// Apply must be sent the identical Request.
	Digest string
	// Changes includes resources that are kept, such as the networks and
	// volumes of a teardown.
	Changes []Change
	Hooks   []Hook
	// Checks are those of an [Up], see "Checks" in the package documentation.
	// Of a job run they are the [CheckBindSource] of the jobs it runs, none of
	// them a [CheckFail]. Of a [Save] they are the [CheckSnapshot] of its saves.
	// They are not part of Digest.
	Checks []Check
	// Snapshots are the saves an Up would run before it replaces a service, or
	// those a Save would run.
	Snapshots []SnapshotStep `json:",omitempty"`
	// Removals has an entry for each service whose snapshot block has a remove
	// command, in name order.
	Removals []SnapshotRemoval `json:",omitempty"`
	// Held are the containers Dill did not make that hold services of an [Up]'s
	// stack, which [Request.TakeOver] takes over.
	Held []Held `json:",omitempty"`
	// DataUnknown lists the services a restore left with unknown data.
	DataUnknown []DataUnknown `json:",omitempty"`
	// Images are those the recipe of an [Up] uses, unchanged services
	// included, and those of the jobs a [Job] runs. They are not part of Digest.
	Images []PlanImage
	// Imports are the files the recipe of an [Up] imports, as the function
	// [Imports] names them. ImportsUnknown says that they could not be listed.
	// They are not part of Digest, which covers what the recipe gives.
	Imports        []string `json:",omitempty"`
	ImportsUnknown bool     `json:",omitempty"`
	// UncheckedSecrets names the granted secrets of a [Request.Draft] whose
	// files are missing or not as granted, in name order.
	UncheckedSecrets []string `json:",omitempty"`
	// Commands are, of an [Up], those of jobs and snapshot blocks that are not
	// what this host last deployed or ran, and of a [Job], those of the jobs it
	// runs. CommandsLeftOut counts those past [MaxPlanCommands]. They are not
	// part of Digest, which covers the recipe.
	Commands        []PlanCommand `json:",omitempty"`
	CommandsLeftOut int           `json:",omitempty"`
	// Runs are the runs of jobs that the request is in the way of, in the order
	// of their jobs' names, see "Runs in the way of a request". They are not part
	// of Digest, as runs come and go.
	Runs []PlanRun `json:",omitempty"`
	// Asks are the services that will be asked whether they may be stopped, in
	// name order, see "Asking before a stop". Planning asks nothing. They are
	// not part of Digest, as they follow what runs.
	Asks []PlanAsk `json:",omitempty"`
	// AsksFirst are the services of the request's recipe that have a canStop
	// hook, running or not, in name order. It is no part of Digest.
	AsksFirst []string `json:",omitempty"`
	// Jobs are the jobs of the recipe of an [Up] that are not as the last up on
	// this host left them, in name order. No container changes with them, but
	// only an Up has this host know of them. They are not part of Digest, which
	// covers the recipe.
	Jobs []PlanJob `json:",omitempty"`
	// SaveSchedules are, of an [Up], the services whose snapshot block has a
	// schedule that is not as the last up on this host left it, in name order.
	// Nothing is saved or replaced for it, and only an Up has this host know of
	// it. As Jobs, they are not part of Digest.
	SaveSchedules []PlanSaveSchedule `json:",omitempty"`
}

// PlanAsk is a service that will be asked before its container is stopped, and
// the canStop jobs that are asked, in order.
type PlanAsk struct {
	Service string
	Jobs    []string
}

// PlanSaveSchedule is a service whose data is saved on another schedule than
// the last up had. Where that noted none, each schedule of the recipe is added.
type PlanSaveSchedule struct {
	Service string
	Change  JobChange
}

// PlanJob is a job that differs from the last up. Where that left no record,
// each job of the recipe is added.
type PlanJob struct {
	Job    string
	Change JobChange
}

// JobChange is what became of a job, or of a save's schedule, since the last up.
type JobChange string

const (
	JobAdded   JobChange = "added"
	JobChanged JobChange = "changed"
	JobRemoved JobChange = "removed"
)

// PlanRun is a chain of runs that a request is in the way of: the run that is
// current, with those that follow it.
type PlanRun struct {
	// Run and Job are of the current run, and so are State and Started. Run is
	// what [ApplyRequest.StopRuns] names.
	Run, Job string
	State    JobRunState
	Started  time.Time `json:",omitzero"`
	// Usual is as [JobStatus.Usual], of Job.
	Usual time.Duration `json:",omitempty"`
	// OnDeploy is the strictest that a run of the chain was started with:
	// JobWait, then JobAsk, then JobRestart.
	OnDeploy JobOnDeploy
	// Unstarted says that no run of the chain has started, ended ones included.
	Unstarted bool
	// Named is the job of the chain's last run, which a replacement starts.
	Named string
	// About is what of the request the chain is in the way of: containers,
	// networks, volumes, shipped files and folders, and a job that a hook runs
	// too. Of an rm or teardown, which every run is in the way of, it can be
	// empty.
	About []Resource
}
