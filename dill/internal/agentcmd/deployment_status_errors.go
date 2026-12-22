package agentcmd

import (
	"strings"

	"github.com/umayr/brine/dill/internal/operation"
)

const (
	maxStatusErrors       = 8
	maxStatusErrorCode    = 64
	maxStatusErrorMessage = 200
)

// statusError is the reason reported on a failed deployment status.
//
// Leakage rule: only the operation error code and Dill's own fixed message are
// reported. The operation CLI builds every message from a string literal (see
// TestOperationErrorMessagesAreLiterals), never from engine, evaluator, file,
// environment or path data. The agent does not trust that alone: a code must be
// UPPER_SNAKE (at most 64 bytes) or the entry is dropped, and a message
// must be at most 200 bytes of letters, digits, spaces and . , ; : ( ) ' - _
// or the entry keeps its code and loses its message. That excludes slashes
// (paths), quotes, equals signs and markup, and bounds the encoded size, so a
// status stays far under the 4096 bytes Brine accepts. At most 8 entries are
// kept. CLI stderr is never forwarded.
type statusError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func validStatusErrorCode(code string) bool {
	if code == "" || len(code) > maxStatusErrorCode {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if !(c >= 'A' && c <= 'Z' || i > 0 && (c >= '0' && c <= '9' || c == '_')) {
			return false
		}
	}
	return true
}

func validStatusErrorMessage(message string) bool {
	if len(message) > maxStatusErrorMessage {
		return false
	}
	for i := 0; i < len(message); i++ {
		c := message[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(" .,;:()'-_", c) >= 0) {
			return false
		}
	}
	return true
}

// statusErrorsFrom projects an operation result's errors for a failed status.
// It returns nil, which omits the field, when no entry survives.
func statusErrorsFrom(errs []operation.Error) []statusError {
	var out []statusError
	for _, e := range errs {
		if len(out) == maxStatusErrors {
			break
		}
		if !validStatusErrorCode(e.Code) {
			continue
		}
		message := e.Message
		if !validStatusErrorMessage(message) {
			message = ""
		}
		out = append(out, statusError{Code: e.Code, Message: message})
	}
	return out
}

// validStatusErrors reports whether a status's errors are acceptable. Absent
// is always valid, which keeps every pre-existing record valid unchanged.
func validStatusErrors(r deploymentStatus) bool {
	if r.Errors == nil {
		return true
	}
	if r.State != "failed" || len(r.Errors) == 0 || len(r.Errors) > maxStatusErrors {
		return false
	}
	for _, e := range r.Errors {
		if !validStatusErrorCode(e.Code) || !validStatusErrorMessage(e.Message) {
			return false
		}
	}
	return true
}
