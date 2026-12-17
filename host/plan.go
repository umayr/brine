package host

import "context"

// ResourceKind is a kind of engine resource.
type ResourceKind string

const (
	Container ResourceKind = "container"
	Network   ResourceKind = "network"
	Volume    ResourceKind = "volume"
	Image     ResourceKind = "image"
	JobRun    ResourceKind = "job"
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
	VerbKeep     Verb = "keep" // retained on purpose
)

// Field is one difference between a live resource and the configuration.
type Field struct {
	Name   string
	Before string
	After  string
	// Redacted means Before and After are placeholders, not the values.
	Redacted bool
}

// Change is what a request would do to one resource.
type Change struct {
	Resource Resource
	Verb     Verb
	Fields   []Field
}

// Hook is a job that Up would run, or require to have succeeded, around the
// services it changes.
type Hook struct {
	Phase    string // "beforeUp" or "afterUp"
	Job      string
	Services []string
	Manual   bool // required, never run by Up
}

// Plan is what a request would do now.
type Plan struct {
	Stack  string
	Action Action
	// Digest is passed to Apply. See the package documentation for what it
	// covers.
	Digest string
	// Changes includes resources that are kept, such as the networks and
	// volumes of a teardown.
	Changes []Change
	Hooks   []Hook
}

// Plan evaluates the recipe and compares it with the engine. It changes
// nothing, takes no lock and records nothing. Failures are an [*Error].
func (h *Host) Plan(ctx context.Context, request Request) (Plan, error) {
	return Plan{}, ErrNotImplemented
}
