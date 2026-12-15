package dill

import "errors"

const (
	PreflightVersion        = "dill.preflight/1"
	PreflightMaxNameBytes   = 255
	PreflightMaxOutputBytes = 262144
)

// ErrPreflightContract deliberately contains no provider output, field names or inputs.
var ErrPreflightContract = errors.New("Dill preflight evidence unavailable or invalid")

// PreflightTarget is a claim of actual retained qualification, not a selector.
// Consumer syntax validation cannot establish the provenance of that claim.
type PreflightTarget struct {
	Engine                  string `json:"engine"`
	EndpointDigest          string `json:"endpointDigest"`
	QualifiedIdentityDigest string `json:"qualifiedIdentityDigest"`
}
type PreflightScope struct {
	Scope        string `json:"scope"`
	Count        int    `json:"count"`
	PresentCount int    `json:"presentCount"`
	Complete     bool   `json:"complete"`
}
type PreflightCoverage struct {
	Containers PreflightScope `json:"containers"`
	Network    PreflightScope `json:"network"`
	Volumes    PreflightScope `json:"volumes"`
}
type PreflightResource struct {
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Identity     string `json:"identity"`
	IdentityKind string `json:"identityKind"`
	Presence     string `json:"presence"`
	Action       string `json:"action"`
	Retention    string `json:"retention"`
}

// PreflightResult is complete review evidence, never predicted apply success.
// Digests are opaque provider commitments, not reproducible consumer assertions.
type PreflightResult struct {
	Version             string                `json:"version"`
	OperationID         string                `json:"operationId"`
	Operation           string                `json:"operation"`
	Target              *PreflightTarget      `json:"target"`
	Stack               string                `json:"stack"`
	Outcome             string                `json:"outcome"`
	EngineEffects       string                `json:"engineEffects"`
	CoordinationEffects string                `json:"coordinationEffects"`
	InputDigest         *string               `json:"inputDigest"`
	SelectionDigest     *string               `json:"selectionDigest"`
	Coverage            PreflightCoverage     `json:"coverage"`
	Resources           []PreflightResource   `json:"resources"`
	ResourcesTruncated  bool                  `json:"resourcesTruncated"`
	Errors              []OperationDiagnostic `json:"errors"`
}

type OperationDiagnostic struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func preflightAction(s string) bool { return oneOf(s, "up", "start", "restart", "stop", "down") }
