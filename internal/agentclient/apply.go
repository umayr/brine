package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/umayr/brine/internal/dill"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	journalHeader         = "X-Dill-Journal-Id"
	journalCapacityHeader = "X-Dill-Journal-Capacity"
)

var ErrDeploymentUnknown = errors.New("deployment delivery unknown; look up the same request ID before taking further action")
var ErrJournalCapacity = errors.New("deployment journal capacity reached; preserve the journal and inspect agent state")

// NotAdmittedError is a coded refusal from Dill (v0.24.0 and later) sent
// strictly before the request ID was reserved or any engine mutation. Nothing
// was started for that request ID; a retry needs a fresh review and a new ID.
type NotAdmittedError struct{ Code string }

func (e *NotAdmittedError) Error() string {
	return "request not admitted (" + e.Code + "); nothing was started; review again with a new request ID"
}

// Refusal codes accepted from Dill. Anything else is an unknown outcome.
const (
	RefusalStaleReview       = "STALE_REVIEW"
	RefusalReviewUnavailable = "REVIEW_UNAVAILABLE"
	RefusalNotEligible       = "NOT_ELIGIBLE"
)

var refusalPaths = map[string]bool{
	"/v1/deploy/apply": true, "/v1/deploy/journal-apply": true, "/v1/deploy/checked-apply": true, "/v1/deploy/remove": true,
	"/v1/deploy/start": true, "/v1/deploy/stop": true, "/v1/deploy/restart": true,
}

// decodeRefusal strictly decodes {"refused":{"code","message","effects":"none"}}.
func decodeRefusal(r io.Reader) (string, bool) {
	b, err := io.ReadAll(io.LimitReader(r, 1025))
	if err != nil || len(b) > 1024 || checkJSON(b) != nil {
		return "", false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(b, &top) != nil || len(top) != 1 || top["refused"] == nil {
		return "", false
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(top["refused"], &inner) != nil || len(inner) != 3 {
		return "", false
	}
	var code, message, effects string
	if json.Unmarshal(inner["code"], &code) != nil || json.Unmarshal(inner["message"], &message) != nil || json.Unmarshal(inner["effects"], &effects) != nil {
		return "", false
	}
	if effects != "none" || message == "" || len(message) > 256 {
		return "", false
	}
	switch code {
	case RefusalStaleReview, RefusalReviewUnavailable, RefusalNotEligible:
		return code, true
	}
	return "", false
}

type DeploymentStatus struct {
	RequestID   string `json:"requestId"`
	Action      string `json:"action,omitempty"`
	Stack       string `json:"stack"`
	State       string `json:"state"`
	Effects     string `json:"effects"`
	OperationID string `json:"operationId,omitempty"`
	// Errors is optional and only valid on a failed state. Agents that predate
	// it omit the key.
	Errors []StatusError `json:"errors,omitempty"`
}

// StatusError is one reason code and fixed message from a failed operation.
type StatusError = dill.StatusError

// validStatusErrorsFor reports whether the optional errors are acceptable for
// this status: absent always, present only when the state is failed.
func validStatusErrorsFor(s DeploymentStatus) bool {
	return s.Errors == nil || (s.State == "failed" && dill.ValidStatusErrors(s.Errors))
}

// canonicalStatusErrors checks the raw shape: an array of objects with exactly
// the keys code and message, so case-insensitive aliases and extras are rejected.
func canonicalStatusErrors(raw json.RawMessage) bool {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return false
	}
	for _, item := range items {
		if len(item) != 2 || item["code"] == nil || item["message"] == nil {
			return false
		}
	}
	return true
}

// canonicalDeploymentStatusKeys rejects case-insensitive struct field aliases.
// checkJSON is still required separately to reject duplicate keys.
func canonicalDeploymentStatusKeys(b []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil || fields == nil {
		return false
	}
	for key := range fields {
		switch key {
		case "action":
			var action string
			if json.Unmarshal(fields[key], &action) != nil || !validLifecycleAction(action) {
				return false
			}
		case "errors":
			if !canonicalStatusErrors(fields[key]) {
				return false
			}
		case "requestId", "stack", "state", "effects", "operationId":
		default:
			return false
		}
	}
	return true
}

func (c *Client) CreateDeployment(ctx context.Context, epoch, stage, manifest, stack, selection, requestID string) (DeploymentStatus, error) {
	return c.ApplyDeployment(ctx, epoch, stage, manifest, stack, selection, requestID, "create")
}

func (c *Client) ApplyDeployment(ctx context.Context, epoch, stage, manifest, stack, selection, requestID, mode string) (DeploymentStatus, error) {
	return c.applyDeployment(ctx, epoch, stage, manifest, stack, selection, requestID, mode, "")
}

func (c *Client) ApplyJournalDeployment(ctx context.Context, epoch, stage, manifest, stack, selection, requestID, mode, journal string) (DeploymentStatus, error) {
	if !canonicalHex(journal, 16) {
		return DeploymentStatus{}, ErrProtocol
	}
	return c.applyDeployment(ctx, epoch, stage, manifest, stack, selection, requestID, mode, journal)
}

func (c *Client) applyDeployment(ctx context.Context, epoch, stage, manifest, stack, selection, requestID, mode, journal string) (DeploymentStatus, error) {
	if (mode != "create" && mode != "update") || !canonicalHex(stage, 16) || !canonicalHex(manifest, 32) || !strings.HasPrefix(selection, "sha256:") || !canonicalHex(strings.TrimPrefix(selection, "sha256:"), 32) || stack == "" || len(stack) > 128 {
		return DeploymentStatus{}, ErrProtocol
	}
	body, err := json.Marshal(map[string]string{"stageId": stage, "manifestSha256": manifest, "stack": stack, "selectionDigest": selection, "requestId": requestID, "confirm": mode})
	if err != nil {
		return DeploymentStatus{}, ErrProtocol
	}
	path := "/v1/deploy/apply"
	if journal != "" {
		path = "/v1/deploy/journal-apply"
	}
	return c.deploymentStatus(ctx, epoch, requestID, stack, path, journal, body)
}

func (c *Client) RemoveDeployment(ctx context.Context, epoch, stack, selection, requestID, prior string) (DeploymentStatus, error) {
	return c.removeDeployment(ctx, epoch, stack, selection, requestID, prior, "")
}

// RemoveJournalDeployment requires the saved original journal and a fresh
// request ID. It never falls back to an unbound removal or retries a write.
func (c *Client) RemoveJournalDeployment(ctx context.Context, epoch, stack, selection, requestID, prior, journal string) (DeploymentStatus, error) {
	if !canonicalHex(journal, 16) || requestID == prior {
		return DeploymentStatus{}, ErrProtocol
	}
	return c.removeDeployment(ctx, epoch, stack, selection, requestID, prior, journal)
}

func (c *Client) removeDeployment(ctx context.Context, epoch, stack, selection, requestID, prior, journal string) (DeploymentStatus, error) {
	if !canonicalHex(prior, 16) || !strings.HasPrefix(selection, "sha256:") || !canonicalHex(strings.TrimPrefix(selection, "sha256:"), 32) || stack == "" || len(stack) > 128 {
		return DeploymentStatus{}, ErrProtocol
	}
	body, err := json.Marshal(map[string]string{"stack": stack, "selectionDigest": selection, "requestId": requestID, "priorRequestId": prior, "confirm": "remove"})
	if err != nil {
		return DeploymentStatus{}, ErrProtocol
	}
	return c.deploymentStatus(ctx, epoch, requestID, stack, "/v1/deploy/remove", journal, body)
}

// DeploymentStatus looks up the same request without submitting a write.
func (c *Client) DeploymentStatus(ctx context.Context, epoch, requestID string) (DeploymentStatus, error) {
	return c.deploymentStatus(ctx, epoch, requestID, "", "", "", nil)
}

func (c *Client) JournalDeploymentStatus(ctx context.Context, epoch, id, stack, journal string) (DeploymentStatus, error) {
	return c.deploymentStatus(ctx, epoch, id, stack, "", journal, nil)
}

// FenceDeployment never submits or cancels an engine operation. Dill either
// durably forbids this request ID from admission or returns its existing status.
func (c *Client) FenceDeployment(ctx context.Context, epoch, id, stack, journal string) (DeploymentStatus, error) {
	if !canonicalHex(journal, 16) || stack == "" || len(stack) > 128 {
		return DeploymentStatus{}, ErrProtocol
	}
	body, err := json.Marshal(map[string]string{"stack": stack, "requestId": id, "confirm": "fence-if-unadmitted"})
	if err != nil {
		return DeploymentStatus{}, ErrProtocol
	}
	return c.deploymentStatus(ctx, epoch, id, stack, "/v1/deploy/fence", journal, body)
}

func (c *Client) deploymentStatus(ctx context.Context, epoch, id, stack, postPath, journal string, body []byte) (DeploymentStatus, error) {
	var empty DeploymentStatus
	session, err := c.httpsSession(epoch)
	if ctx == nil || err != nil || !canonicalHex(id, 16) || (journal != "" && !canonicalHex(journal, 16)) {
		return empty, ErrProtocol
	}
	method, path, limit, failure := http.MethodGet, "/v1/deploy/operations/"+id, 15*time.Second, ErrProtocol
	if body != nil {
		method, path, limit, failure = http.MethodPost, postPath, 6*time.Minute, ErrDeploymentUnknown
	}
	if postPath == "/v1/deploy/fence" {
		limit = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stop := context.AfterFunc(session, cancel)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return empty, failure
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil
	}
	if journal != "" {
		req.Header.Set(journalHeader, journal)
	}
	resp, err := c.do(req)
	if err != nil {
		return empty, failure
	}
	defer resp.Body.Close()
	if journal != "" {
		values := resp.Header.Values(journalHeader)
		if len(values) != 1 || values[0] != journal {
			return empty, failure
		}
	}
	if body != nil && resp.StatusCode == http.StatusInsufficientStorage && resp.Header.Get(journalCapacityHeader) == "low" {
		return empty, ErrJournalCapacity
	}
	if body != nil && journal != "" && resp.StatusCode == http.StatusConflict && refusalPaths[postPath] && resp.Header.Get("Content-Type") == "application/json" {
		if code, ok := decodeRefusal(resp.Body); ok && ctx.Err() == nil && session.Err() == nil {
			return empty, &NotAdmittedError{Code: code}
		}
		return empty, failure
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" {
		return empty, failure
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(b) > 4096 || checkJSON(b) != nil || !canonicalDeploymentStatusKeys(b) || ctx.Err() != nil || session.Err() != nil {
		return empty, failure
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var v DeploymentStatus
	if d.Decode(&v) != nil || v.RequestID != id || v.Stack == "" || len(v.Stack) > 128 || (stack != "" && v.Stack != stack) {
		return empty, failure
	}
	if v.Action != "" && !validLifecycleAction(v.Action) {
		return empty, failure
	}
	if body != nil && postPath != "/v1/deploy/fence" {
		expected := strings.TrimPrefix(postPath, "/v1/deploy/")
		if validLifecycleAction(expected) {
			if v.Action != expected {
				return empty, failure
			}
		} else if v.Action != "" {
			return empty, failure
		}
	}
	if !validStatusErrorsFor(v) {
		return empty, failure
	}
	op := v.OperationID
	if op != "" && (!strings.HasPrefix(op, "op_") || !canonicalHex(strings.TrimPrefix(op, "op_"), 16)) {
		return empty, failure
	}
	switch v.State {
	case "not-admitted":
		if v.Action == "" && v.Effects == "none" && op == "" && (body == nil || postPath == "/v1/deploy/fence") {
			return v, nil
		}
	case "running", "unknown":
		if v.Effects == "unknown" && op == "" {
			return v, nil
		}
	case "succeeded":
		if (v.Effects == "complete" || (validLifecycleAction(v.Action) && v.Effects == "none")) && op != "" {
			return v, nil
		}
	case "failed":
		if v.Effects == "none" || (v.Effects == "partial" && op != "") {
			return v, nil
		}
	}
	return empty, failure
}
