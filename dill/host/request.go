package host

import "time"

// Action is what a request does to a stack. Each behaves as the dill command of
// the same name.
type Action string

const (
	Up       Action = "up"
	Stop     Action = "stop"
	Start    Action = "start"
	Restart  Action = "restart"
	Down     Action = "down"
	Remove   Action = "rm"
	Teardown Action = "teardown" // keeps volumes unless DeleteVolumes
	Job      Action = "job"      // runs one job
	// JobStart starts one job and returns, see "Starting a job". It takes what
	// Job takes.
	JobStart Action = "job_start"
	Recover  Action = "recover" // settles an interrupted Up with Rollback
	Save     Action = "save"    // saves the data of services, see "Saving data by itself"
)

// RecoverChoice says which containers a [Recover] keeps.
type RecoverChoice string

const (
	// RecoverPrevious puts the previous containers back and removes the ones
	// that replaced them.
	RecoverPrevious RecoverChoice = "previous"
	// RecoverCurrent keeps the containers that have the services' names now and
	// removes the previous ones. Every service concerned must have one.
	RecoverCurrent RecoverChoice = "current"
)

// PullPolicy overrides when Up pulls images.
type PullPolicy string

const (
	PullAsConfigured PullPolicy = ""
	PullAlways       PullPolicy = "always"
	PullMissing      PullPolicy = "missing"
	PullNever        PullPolicy = "never"
)

// Recipe is a project on this machine and the values to evaluate it with.
type Recipe struct {
	// Root is the absolute directory of the project. Evaluation is always
	// confined to it: nothing outside can be imported or read, a PklProject's
	// evaluatorSettings are ignored, and no external reader starts.
	//
	// Relative bind mounts resolve against the entrypoint's directory, as the
	// dill command resolves them, unless BindRoot is set. The engine must see
	// the folder they resolve to at the same path.
	Root string
	// Repository, when set, is an absolute directory around Root from which
	// modules, and nothing else, may be imported too: ../shared/web.pkl. What
	// Root means for everything else stays the same.
	Repository string
	// Entrypoint is the configuration file, relative to Root.
	Entrypoint string
	// BindRoot, when set, is a folder that stays the same from one request to
	// the next, such as the stack's own folder when Root is a copy made for one
	// request. Relative bind sources then resolve against it joined with the
	// entrypoint's directory relative to Root, so ./data of an entrypoint at
	// app/main.pkl is BindRoot/app/data. ../ resolves as it does for the dill
	// command. Empty, they resolve against Root as above.
	//
	// It must be a clean absolute path naming an existing directory, itself not
	// a symlink and not writable by group or others. Nothing is created in it.
	BindRoot string
	// ShipBinds, with BindRoot, makes an Up put what the recipe binds relatively
	// into BindRoot, from the copy at Root, before it changes any container. It
	// applies to relative bind sources of the services Up deploys that resolve
	// inside BindRoot; absolute sources and named volumes are left alone.
	//
	// A source that is a file in Root is copied. One that is a directory with
	// files in it is copied file by file. One that is missing in Root, or an
	// empty directory, is a folder for data and is created if it is missing. A
	// file is replaced only when it is missing, equal, or still as Dill last
	// wrote it, and so a file that differs and that Dill did not write, or that
	// was changed since, refuses the request with [ReasonBindConflict] and
	// nothing is changed. Links, and anything else that is not a file or a
	// folder, are refused. Data already on the host is never moved or removed.
	//
	// A service whose bound file was replaced is restarted after the copy, so
	// that it reads the new content. It stays owed that restart until its
	// container has started again, so a later Up makes it when this one ended
	// first. Only Up takes it; any other action refuses it. It needs BindRoot.
	ShipBinds bool
	// Variables are the only environment the configuration can read with
	// read("env:NAME"). Names starting with DILL_ are refused, except those
	// starting with DILL_VAR_, which dill:helpers reads.
	Variables map[string]string
}

// Request says what to do. A field that does not apply to the action must be
// left at its zero value, or the request is refused with
// [ReasonInvalidRequest].
type Request struct {
	Action Action
	// Stack names the stack, and every request needs it: it is recorded before
	// the recipe is read. It overrides a name in the configuration, as
	// -p does. The engine the [Host] opened likewise overrides the
	// configuration's engine, as --engine does, with the same refusal of what
	// that engine does not support.
	Stack string
	// Recipe may be nil only for Stop, Down and Remove of a whole stack. Dill
	// then finds the stack's containers by their ownership labels, for when the
	// project is missing or does not evaluate. It still locks and journals.
	// Without a recipe no dependency order is known, and a stack whose
	// containers declare down hooks is declined.
	Recipe *Recipe
	// Services limits Up, Stop, Start, Restart, Down and Remove to the named
	// services, and Save to the named ones, which each need a snapshot block.
	// Empty means the whole stack.
	Services []string
	// NoDeps leaves out the dependencies of Services for Up, Start and Restart.
	NoDeps bool

	// JobName is the job that Job runs and JobStart starts. RetryJob allows a new attempt when the
	// last one never reached a known exit and is not running.
	JobName  string
	RetryJob bool

	// Prune removes containers of services the recipe no longer has, on a
	// whole-stack Up.
	Prune           bool
	ForceRecreate   bool       // Up
	Pull            PullPolicy // Up
	AllowPrivileged bool       // Up
	// Rollback makes an Up keep each container it replaces, stopped and renamed,
	// until every service is ready, and put them all back if one fails or the
	// request is cancelled. The outcome is still failed or cancelled, and the
	// resources that are back are [ResourceRestored]. It restores containers,
	// not data, and with them the bound files that [Recipe.ShipBinds] replaced.
	// Plan refuses it with [ReasonUnsupported] where that is not enough: with a
	// service in a shared network, lifecycle jobs, or a shipped file whose
	// previous content cannot be kept.
	Rollback bool `json:",omitempty"`
	// TakeOver are the IDs of containers Dill did not make whose services an Up
	// creates in their place: all of [Plan.Held]. See "Taking over running
	// containers" in the package documentation.
	TakeOver []string `json:",omitempty"`
	// Recover is the choice a [Recover] needs, and no other action takes. There
	// is no default: Dill cannot tell which containers are good.
	Recover RecoverChoice `json:",omitempty"`
	// ForceImageRemoval lets Teardown remove the recipe's own image tag when
	// other tags name the same image, which would keep it. It never removes a
	// container or another tag: an image that any container uses is kept, and
	// the result says so.
	ForceImageRemoval bool
	// DeleteVolumes has a Teardown delete the stack's volumes, which cannot be
	// undone: those its Plan lists with [VerbRemove], and no others. See "Stop,
	// down, rm and teardown" in the package documentation.
	DeleteVolumes bool `json:",omitempty"`
	// AllowBrokerRemoval lets Stop, Down and Teardown act on a stack whose
	// containers are managed by a secret broker (they carry its labels), which
	// they refuse otherwise. No secret file is read; a Down whose recipe has
	// hooks is refused, since a hook's job would need them. It is part of what
	// the review's digest binds. Up, Start, Restart and Job never take it.
	AllowBrokerRemoval bool
	// Images makes an Up run recorded images: service name to the ID of a
	// local image, as [ResourceResult.ImageID] gave it. Every service the Up
	// deploys needs an entry, nothing is pulled, and Pull must be empty or
	// [PullNever]. See "Running recorded images" in the package documentation.
	Images map[string]string `json:",omitempty"`
	// JobImages is the same for jobs. Every hook job the Up runs needs an
	// entry.
	JobImages map[string]string `json:",omitempty"`
	// SkipSnapshots names services with a snapshot block that are replaced
	// without their save. Up only.
	SkipSnapshots []string `json:",omitempty"`
	// RemoveSnapshots has an Up or Save that succeeds delete the stored copies
	// of expired snapshots, with each block's remove command: those of
	// [Plan.Removals], and no others. It cannot be undone. Up and Save only,
	// without Restore or AcceptData. See "Removing stored snapshots".
	RemoveSnapshots bool `json:",omitempty"`
	// Restore puts a saved snapshot back, by service and [SnapshotRecord.ID].
	// Up only. It needs Images, which must give each restored service the
	// record's ImageID, and takes no Rollback and no NoDeps. The current data
	// is saved first unless SkipSnapshots names the service. See "Restoring a
	// snapshot".
	Restore map[string]string `json:",omitempty"`
	// AcceptData names services whose data a restore left unknown and that are
	// to be started on it as it is. Up and Start.
	AcceptData []string `json:",omitempty"`

	// Draft plans a recipe that nobody has accepted yet: Up only, and only
	// Plan takes it. The recipe is evaluated on Linux with [DraftMemoryLimit] as
	// its [ValidateOptions.MemoryLimit], and a secret file that is missing or not
	// as granted is listed in [Plan.UncheckedSecrets] instead of refusing the
	// plan. The plan has no Digest, so nothing can apply it. It takes neither
	// recorded images nor a restore, a rollback or a removal of snapshots.
	Draft bool `json:",omitempty"`

	// Timeout bounds waiting for health and jobs, and the engine reads before
	// them. Zero means the CLI's default. Image pulls do not count against it:
	// each has the longer of Timeout and one hour.
	// Stop, Down, Remove, Teardown, Job, JobStart and Save refuse a Timeout that
	// is not zero: the first four wait for neither, a job has its own, and so has
	// each save of a Save.
	Timeout time.Duration

	// Defaults are limits of the host: services and jobs get those their recipe
	// sets none of, and [Change.Defaults] says which. Up, Job, JobStart, Down and
	// Teardown, which create containers. The zero value changes nothing.
	//
	// The memory limit is MemoryPercent of the memory the engine reports,
	// rounded down to a multiple of [MemoryStep] and at least one. When the
	// engine reports no memory, none is set and a [CheckHostDefaults] says so.
	// The log settings apply where the engine's driver writes log files.
	Defaults HostDefaults `json:",omitzero"`
	// MinFreeDisk fails a [CheckDiskFree] of an Up that would create a container
	// or pull an image while the engine's data disk has fewer bytes free. Zero
	// checks nothing, and so does an Up with Images or Restore: going back is
	// never refused.
	MinFreeDisk int64 `json:",omitempty"`
}
