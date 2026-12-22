// Package hosthelper lets Brine run scripts that a host's owner has listed, and
// nothing else. The helper (Server) runs on the host and listens on a Unix
// socket; Client asks it to run a listed name. See docs/host-helper.md.
package hosthelper

import (
	"errors"
	"regexp"
)

// Operation is what a listed script is asked to do.
type Operation string

const (
	Save    Operation = "save"
	Restore Operation = "restore"
	// Remove goes over the socket under a name of its own. The helper of v0.20.0
	// takes the plain "remove" without the owner's allow_remove, and would hand
	// it to a script that may run its save; it refuses this one as malformed,
	// before anything runs. So does this helper the plain one, which no agent
	// sends. No version is asked for: a build without one has the same rules.
	Remove Operation = "remove-opt-in"
)

// String is the operation as a script and the log read it.
func (o Operation) String() string {
	if o == Remove {
		return "remove"
	}
	return string(o)
}

// Request asks for one run. It can name a listed script, never a command, path,
// argument or environment variable.
type Request struct {
	RunID      string    `json:"run_id,omitempty"`     // the key that never runs twice
	RequestID  string    `json:"request_id,omitempty"` // Dill's request, recorded and logged
	Name       string    `json:"name,omitempty"`
	Operation  Operation `json:"operation,omitempty"`
	SnapshotID string    `json:"snapshot_id,omitempty"`
	Stack      string    `json:"stack,omitempty"`
	Service    string    `json:"service,omitempty"`
}

// State is where a run stands. Apart from NotStarted, the script may have
// changed data whatever the state.
type State string

const (
	Succeeded State = "succeeded"
	Failed    State = "failed"
	// Stopped has no result, but every process of the run has ended.
	Stopped State = "stopped"
	// Unknown is anything that is not certain: processes may be left.
	Unknown State = "unknown"
	Running State = "running"
	// NotStarted is recorded: the script never ran and this run ID never will.
	NotStarted State = "not_started"

	// Wire-only states, which Client turns into errors.
	stateRefused  State = "refused"
	stateNotFound State = "not_found"
	stateAllowed  State = "allowed"
	stateError    State = "error"
)

const (
	actionCheck  = "check"
	actionRun    = "run"
	actionLookup = "lookup"
	actionCancel = "cancel"

	maxMessage = 4096
)

type message struct {
	Action string `json:"action"`
	Request
}

type response struct {
	State    State  `json:"state"`
	RunID    string `json:"run_id,omitempty"`
	ExitCode int    `json:"exit_code,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

var (
	// A run ID names its record file, so it is short and lower case: two of them
	// never share a file. No other field is part of a path; a lock file is named
	// by a hash of the stack and service.
	runIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)
	requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	namePattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	snapshotPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	stackPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	servicePattern   = stackPattern
)

// validate checks that a message carries exactly the fields of its action.
func (m message) validate() error {
	r := m.Request
	var want Request
	switch m.Action {
	case actionRun:
		if !runIDPattern.MatchString(r.RunID) || !requestIDPattern.MatchString(r.RequestID) ||
			!snapshotPattern.MatchString(r.SnapshotID) || !servicePattern.MatchString(r.Service) {
			return errors.New("malformed request")
		}
		want = r
		fallthrough
	case actionCheck:
		if !namePattern.MatchString(r.Name) || !stackPattern.MatchString(r.Stack) ||
			(r.Operation != Save && r.Operation != Restore && r.Operation != Remove) {
			return errors.New("malformed request")
		}
		if m.Action == actionCheck {
			want = Request{Name: r.Name, Stack: r.Stack, Operation: r.Operation}
		}
	case actionLookup, actionCancel:
		if !runIDPattern.MatchString(r.RunID) {
			return errors.New("malformed request")
		}
		want = Request{RunID: r.RunID}
	default:
		return errors.New("malformed request")
	}
	if r != want {
		return errors.New("malformed request")
	}
	return nil
}
