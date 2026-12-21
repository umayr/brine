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
	Remove  Operation = "remove"
)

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

// Status is the result of a run. Anything that is not known to have succeeded
// or failed is Unknown: the script may have changed data.
type Status string

const (
	Success Status = "success"
	Failed  Status = "failed"
	Unknown Status = "unknown"

	// Wire-only statuses, which Client turns into errors.
	statusRefused  Status = "refused"
	statusNotFound Status = "not_found"
	statusAllowed  Status = "allowed"
	// statusRunning is only ever stored: it reads as Unknown.
	statusRunning Status = "running"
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
	Status   Status `json:"status"`
	RunID    string `json:"run_id,omitempty"`
	ExitCode int    `json:"exit_code,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Running  bool   `json:"running,omitempty"`
	Ended    bool   `json:"ended,omitempty"`
}

var (
	// IDs are lower case so that two of them never share a file name.
	runIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)
	requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	namePattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	snapshotPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	stackPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	servicePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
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
