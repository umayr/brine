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
	Teardown Action = "teardown" // keeps networks and volumes
	Job      Action = "job"      // runs one job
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
	// Variables are the only environment the configuration can read with
	// read("env:NAME"). Names starting with DILL_ are refused.
	Variables map[string]string
}

// Request says what to do. A field that does not apply to the action must be
// left at its zero value, or the request is refused with
// [ReasonInvalidRequest].
type Request struct {
	Action Action
	// Stack names the stack, and every request needs it: it is recorded before
	// the recipe is read. It overrides a name in the configuration, as
	// --stack-name does. The engine the [Host] opened likewise overrides the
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
	// services. Empty means the whole stack.
	Services []string
	// NoDeps leaves out the dependencies of Services for Up, Start and Restart.
	NoDeps bool

	// JobName is the job that Job runs. RetryJob allows a new attempt when the
	// last one never reached a known exit and is not running.
	JobName  string
	RetryJob bool

	// Prune removes containers of services the recipe no longer has, on a
	// whole-stack Up.
	Prune           bool
	ForceRecreate   bool       // Up
	Pull            PullPolicy // Up
	AllowPrivileged bool       // Up
	// ForceImageRemoval lets Teardown remove images other containers reference.
	ForceImageRemoval bool
	// AllowBrokerRemoval lets Stop, Down and Teardown act on a stack whose
	// containers are managed by a secret broker (they carry its labels), which
	// they refuse otherwise. No secret file is read; a Down whose recipe has
	// hooks is refused, since a hook's job would need them. It is part of what
	// the review's digest binds. Up, Start and Restart always refuse such a
	// stack.
	AllowBrokerRemoval bool

	// Timeout bounds waiting for health and jobs. Zero means the CLI's default.
	// Stop, Down, Remove, Teardown and Job refuse a Timeout that is not zero: the
	// first four wait for neither, and a job has its own.
	Timeout time.Duration
}
