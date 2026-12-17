package dill

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// OperationVersion is the only Dill operation contract Brine speaks. A later
// version is refused, never read as this one.
const OperationVersion = "dill.operation/1"

const (
	operationMaxOutputBytes = 1 << 20
	operationMaxResources   = 4096
	operationMaxErrors      = 8
)

// ErrOperationContract deliberately carries no Dill output.
var ErrOperationContract = errors.New("Dill operation result unavailable or invalid")

// Operation outcomes and effects, as Dill reports them. They are independent:
// an operation that failed can still have changed the target.
const (
	OutcomeSucceeded    = "succeeded"
	OutcomeChanges      = "changes"
	OutcomeInvalidInput = "invalid_input"
	OutcomeFailed       = "failed"
	OutcomeCancelled    = "cancelled"
	OutcomeUnknown      = "unknown"

	EffectsNone     = "none"
	EffectsComplete = "complete"
	EffectsPartial  = "partial"
	EffectsUnknown  = "unknown"
)

type OperationTarget struct {
	Engine                  string `json:"engine"`
	EndpointDigest          string `json:"endpointDigest"`
	QualifiedIdentityDigest string `json:"qualifiedIdentityDigest,omitempty"`
}

// OperationResource is an opaque, bounded observation. It is not a recovery inventory.
type OperationResource struct {
	Kind           string `json:"kind"`
	IdentityDigest string `json:"identityDigest"`
	Action         string `json:"action"`
	Effect         string `json:"effect"`
}

// OperationResult is the single terminal document of `dill operation`.
type OperationResult struct {
	Version            string                `json:"version"`
	OperationID        string                `json:"operationId"`
	Operation          string                `json:"operation"`
	Target             *OperationTarget      `json:"target"`
	Stack              string                `json:"stack"`
	Outcome            string                `json:"outcome"`
	Effects            string                `json:"effects"`
	ChangesDetected    bool                  `json:"changesDetected"`
	Resources          []OperationResource   `json:"resources"`
	ResourcesTruncated bool                  `json:"resourcesTruncated"`
	Errors             []OperationDiagnostic `json:"errors"`
}

var (
	operationNames   = []string{"validate", "plan", "diff", "up", "down", "stop", "start", "restart", "rm", "teardown"}
	operationOutcome = []string{OutcomeSucceeded, OutcomeChanges, OutcomeInvalidInput, OutcomeFailed, OutcomeCancelled, OutcomeUnknown}
	operationEffects = []string{EffectsNone, EffectsComplete, EffectsPartial, EffectsUnknown}
	operationKinds   = []string{"service", "container", "image", "network", "volume", "createScope"}
	operationAction  = regexp.MustCompile(`^[A-Za-z][A-Za-z.]{0,63}$`)
)

func operationFrame(b []byte) bool {
	if len(b) == 0 || len(b) > operationMaxOutputBytes || !utf8.Valid(b) {
		return false
	}
	if b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return len(b) > 1 && b[0] == '{' && b[len(b)-1] == '}'
}

func operationObject(b []byte, keys []string, nullable ...string) (map[string]json.RawMessage, error) {
	m, err := preflightObject(b, keys, nullable...)
	if err != nil {
		return nil, ErrOperationContract
	}
	return m, nil
}

// DecodeOperationResult strictly reads one dill.operation/1 document: the exact
// version, every field present, no unknown fields, bounded sizes and closed
// vocabularies. Exit status and the request are checked by the caller.
func DecodeOperationResult(b []byte) (*OperationResult, error) {
	if !operationFrame(b) {
		return nil, ErrOperationContract
	}
	m, err := operationObject(b, []string{"version", "operationId", "operation", "target", "stack", "outcome", "effects", "changesDetected", "resources", "resourcesTruncated", "errors"}, "target")
	if err != nil {
		return nil, err
	}
	if bytes.Equal(m["target"], []byte("null")) {
		// Allowed only before argument validation; the typed check below enforces the rest.
	} else if _, err = operationObject(m["target"], []string{"engine", "endpointDigest"}); err != nil {
		// A qualified target adds one optional digest.
		if _, err2 := operationObject(m["target"], []string{"engine", "endpointDigest", "qualifiedIdentityDigest"}); err2 != nil {
			return nil, ErrOperationContract
		}
	}
	for _, key := range []string{"resources", "errors"} {
		rows, err := preflightArray(m[key])
		if err != nil || (key == "resources" && len(rows) > operationMaxResources) || (key == "errors" && len(rows) > operationMaxErrors) {
			return nil, ErrOperationContract
		}
		keys := []string{"kind", "identityDigest", "action", "effect"}
		if key == "errors" {
			keys = []string{"code", "message"}
		}
		for _, raw := range rows {
			if _, err := operationObject(raw, keys); err != nil {
				return nil, err
			}
		}
	}
	var r OperationResult
	dec := json.NewDecoder(bytes.NewReader(b))
	if dec.Decode(&r) != nil || !validOperationResult(&r) {
		return nil, ErrOperationContract
	}
	return &r, nil
}

func validOperationResult(r *OperationResult) bool {
	if r.Version != OperationVersion || !operationIDPattern.MatchString(r.OperationID) ||
		(r.Operation != "" && !oneOf(r.Operation, operationNames...)) ||
		(r.Stack != "" && !operationStackPattern.MatchString(r.Stack)) ||
		!oneOf(r.Outcome, operationOutcome...) || !oneOf(r.Effects, operationEffects...) ||
		r.Resources == nil || r.Errors == nil || len(r.Resources) > operationMaxResources || len(r.Errors) > operationMaxErrors {
		return false
	}
	// Dill reports an unknown outcome only with unknown effects.
	if r.Outcome == OutcomeUnknown && r.Effects != EffectsUnknown {
		return false
	}
	if t := r.Target; t != nil {
		if !oneOf(t.Engine, "docker", "podman") || !operationDigestPattern.MatchString(t.EndpointDigest) ||
			(t.QualifiedIdentityDigest != "" && !operationDigestPattern.MatchString(t.QualifiedIdentityDigest)) {
			return false
		}
	} else if r.Stack != "" {
		return false
	}
	for _, x := range r.Resources {
		if !oneOf(x.Kind, operationKinds...) || !operationDigestPattern.MatchString(x.IdentityDigest) ||
			!operationAction.MatchString(x.Action) || !oneOf(x.Effect, operationEffects...) {
			return false
		}
	}
	for _, e := range r.Errors {
		if e.Code == "" || len(e.Code) > maxStatusErrorCode || len(e.Message) > maxStatusErrorMessage || !utf8.ValidString(e.Message) {
			return false
		}
		for i := 0; i < len(e.Code); i++ {
			c := e.Code[i]
			if !(c >= 'A' && c <= 'Z' || (i > 0 && (c >= '0' && c <= '9' || c == '_'))) {
				return false
			}
		}
		for _, c := range e.Message {
			if !unicode.IsPrint(c) {
				return false
			}
		}
	}
	return true
}

// operationEndpointDigest is the selector digest Dill reports for an explicit
// absolute local socket. It is not daemon identity.
func operationEndpointDigest(socket string) string {
	sum := sha256.Sum256([]byte("unix://" + socket))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// OperationEvidence is what Brine keeps about one finished operation. Reported
// is false when no valid terminal document arrived: the effects are then unknown.
type OperationEvidence struct {
	Reported    bool
	OperationID string
	Operation   string
	Outcome     string
	Effects     string
	// Contradicted means the process result or a fixed error disagrees with the
	// reported outcome, so the attempt is unknown whatever Dill reported.
	Contradicted bool
}

// OperationObserver may be implemented by a LifecycleObserver to receive the
// evidence before Finished. It never grants authority.
type OperationObserver interface {
	Operation(OperationEvidence)
}

// OperationError is any operation that did not succeed cleanly. Evidence keeps
// Dill's reported outcome and effects, or unknown when nothing valid was reported.
type OperationError struct {
	Evidence OperationEvidence
	Detail   string
	Codes    []string
	unknown  bool
}

func (e *OperationError) Error() string {
	var b strings.Builder
	switch {
	case !e.Evidence.Reported:
		b.WriteString("Dill returned no valid operation result; the outcome and effects are unknown")
	default:
		fmt.Fprintf(&b, "%s: outcome %s, effects %s", e.Evidence.Operation, e.Evidence.Outcome, e.Evidence.Effects)
		if e.Evidence.OperationID != "" {
			fmt.Fprintf(&b, " (%s)", e.Evidence.OperationID)
		}
	}
	if len(e.Codes) > 0 {
		b.WriteString(" [" + strings.Join(e.Codes, ", ") + "]")
	}
	if e.Detail != "" {
		b.WriteString(": " + e.Detail)
	}
	return b.String()
}

// Is lets an unreported result read as the unknown-process class.
func (e *OperationError) Is(target error) bool { return e.unknown && target == ErrProcessUnknown }
