package agentcmd

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/umayr/brine/dill/internal/brokersecret"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"golang.org/x/sys/unix"
)

const (
	legacyHistoryLimit = 128
	historyByteLimit   = 16 << 20
	// Each valid owned resource encodes fewer than MaxNameBytes + 128 bytes.
	// Reserve an outcome's worst-case expansion before admitting work. Fences
	// use the same limit so they cannot consume this space during execution.
	historyOutcomeSpace = preflight.MaxResources*(preflight.MaxNameBytes+128) + 1024
)

var (
	errOperationConflict          = errors.New("deployment operation conflicts with recorded intent")
	errHistoryCapacity            = errors.New("deployment journal capacity reached; preserve the journal and inspect agent state")
	errPreparedAdmissionUncertain = errors.New("prepared admission unverified; preserve the journal and reconcile the original request")
)

type deploymentStatus struct {
	RequestID   string `json:"requestId"`
	Action      string `json:"action,omitempty"`
	Stack       string `json:"stack"`
	State       string `json:"state"`
	Effects     string `json:"effects"`
	OperationID string `json:"operationId,omitempty"`
	// Errors is present only on a failed status; see statusError. It is stored
	// in the journal row but is not part of any digest or correlation output.
	Errors []statusError `json:"errors,omitempty"`
}

type deploymentRecord struct {
	deploymentStatus
	Mode            string                      `json:"mode"`
	StageID         string                      `json:"stageId,omitempty"`
	Manifest        string                      `json:"manifest,omitempty"`
	Owned           []operation.ManagedResource `json:"owned,omitempty"`
	Broker          *brokersecret.Reference     `json:"broker,omitempty"`
	CandidateDigest string                      `json:"candidateDigest,omitempty"`
	CandidatePrior  string                      `json:"candidatePriorRequestId,omitempty"`
}

type deploymentHistoryFile struct {
	Version int                `json:"version"`
	Target  string             `json:"target"`
	Rows    []deploymentRecord `json:"operations"`
	Journal string             `json:"journalId,omitempty"`
}

type deploymentHistory struct {
	mu       sync.Mutex
	dir      *os.File
	path     string
	target   string
	journal  string // immutable after load; binds a request to one durable history
	rows     []deploymentRecord
	active   map[string]bool
	bytes    int
	poisoned bool
}

func openDeploymentHistory(path, target string, requireExisting ...bool) (*deploymentHistory, error) {
	if err := checkHTTPSDir(path); err != nil || !preflight.ValidDigest(target) {
		return nil, errors.New("deployment history requires a private directory")
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("deployment history unavailable")
	}
	dir := os.NewFile(uintptr(fd), "deployment history")
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		dir.Close()
		return nil, errors.New("deployment history already open or unsupported")
	}
	h := &deploymentHistory{dir: dir, path: path, target: target, active: make(map[string]bool), rows: []deploymentRecord{}}
	if err := h.load(len(requireExisting) != 0 && requireExisting[0]); err != nil {
		dir.Close()
		return nil, errors.New("deployment history unavailable; inspect private state")
	}
	return h, nil
}

func (h *deploymentHistory) load(requireExisting bool) error {
	path := filepath.Join(h.path, "operations.json")
	raw, err := readPrivateHTTPSFile(path, historyByteLimit)
	if err != nil {
		if _, statErr := os.Lstat(path); os.IsNotExist(statErr) && !requireExisting {
			// No mutating request is accepted before the first successful sync.
			return h.initializeJournal()
		}
		return err
	}
	var file deploymentHistoryFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&file) != nil || dec.Decode(new(any)) != io.EOF || (file.Version < 1 || file.Version > 4) || file.Target != h.target || file.Rows == nil || (file.Version == 1 && len(file.Rows) > legacyHistoryLimit) {
		return errors.New("invalid deployment history")
	}
	canonical, err := canonicalHistory(file)
	if err != nil || !bytes.Equal(canonical, raw) || (file.Version >= 2 && !validApplyID(file.Journal)) {
		return errors.New("invalid deployment history encoding")
	}
	seen := make(map[string]bool, len(file.Rows))
	latest := make(map[string]deploymentRecord)
	brokerSeen := make(map[string]bool)
	consumed := make(map[string]bool)
	for _, r := range file.Rows {
		if r.CandidateDigest != "" {
			if file.Version != 4 || consumed[r.CandidateDigest] || r.CandidatePrior != latest[r.Stack].RequestID {
				return errors.New("invalid prepared admission history")
			}
			consumed[r.CandidateDigest] = true
		}
		if (r.Broker != nil && file.Version < 3) || seen[r.RequestID] || !(validDeploymentRecord(r) || file.Version >= 2 && validCompactRecord(r)) || (r.Mode != "fence" && !allowedDeploymentMode(recordNextMode(latest[r.Stack]), r.Mode)) {
			return errors.New("invalid deployment history record")
		}
		if brokerSeen[r.Stack] && r.Broker == nil && r.Mode != "fence" {
			return errors.New("unprotected record after broker history")
		}
		if r.Broker != nil {
			brokerSeen[r.Stack] = true
		}
		seen[r.RequestID] = true
		if !ignoresOwnership(r) {
			latest[r.Stack] = r
		}
	}
	if file.Version == 4 && len(consumed) == 0 {
		return errors.New("missing prepared admission history")
	}
	keep := ownershipPayloads(file.Rows)
	for _, r := range file.Rows {
		if keep[r.RequestID] && !validDeploymentRecord(r) {
			return errors.New("current operation lacks ownership evidence")
		}
	}
	h.rows, h.bytes = file.Rows, len(raw)
	if file.Journal == "" {
		if requireExisting {
			return errors.New("existing deployment journal identity unavailable")
		}
		// Upgrade existing history without discarding ownership or outcomes.
		return h.initializeJournal()
	}
	if !validApplyID(file.Journal) {
		return errOperationConflict
	}
	h.journal = file.Journal
	if file.Version == 1 {
		return h.save(compactHistory(h.rows), 0)
	}
	return h.dir.Sync()
}

// The original encoding included empty snapshot fields on fences.
func canonicalHistory(file deploymentHistoryFile) ([]byte, error) {
	if file.Version != 1 {
		return json.Marshal(file)
	}
	type legacyRecord struct {
		deploymentStatus
		Mode     string                      `json:"mode"`
		StageID  string                      `json:"stageId"`
		Manifest string                      `json:"manifest"`
		Owned    []operation.ManagedResource `json:"owned,omitempty"`
	}
	legacy := struct {
		Version int            `json:"version"`
		Target  string         `json:"target"`
		Rows    []legacyRecord `json:"operations"`
		Journal string         `json:"journalId,omitempty"`
	}{file.Version, file.Target, make([]legacyRecord, 0, len(file.Rows)), file.Journal}
	for _, r := range file.Rows {
		legacy.Rows = append(legacy.Rows, legacyRecord{r.deploymentStatus, r.Mode, r.StageID, r.Manifest, r.Owned})
	}
	return json.Marshal(legacy)
}

func (h *deploymentHistory) initializeJournal() error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	h.journal = hex.EncodeToString(id[:])
	return h.save(compactHistory(h.rows), 0)
}

func (h *deploymentHistory) save(rows []deploymentRecord, headroom int) error {
	version := 2
	for _, r := range rows {
		if r.CandidateDigest != "" {
			version = 4
			break
		}
		if r.Broker != nil {
			version = 3
		}
	}
	b, err := json.Marshal(deploymentHistoryFile{Version: version, Target: h.target, Rows: rows, Journal: h.journal})
	if err != nil {
		return err
	}
	if len(b) > historyByteLimit-headroom {
		return errHistoryCapacity
	}
	f, err := os.CreateTemp(h.path, ".operations-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(b)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(h.path, "operations.json")); err != nil {
		return err
	}
	if err := h.dir.Sync(); err != nil {
		return err
	}
	h.rows, h.bytes = rows, len(b)
	return nil
}

// Drop snapshot and resource payloads only when they can no longer influence
// admission. Request IDs, consumed candidates, terminal results and the mode
// chain are permanent.
func compactHistory(rows []deploymentRecord) []deploymentRecord {
	keep := ownershipPayloads(rows)
	for i := range rows {
		r := &rows[i]
		if !keep[r.RequestID] {
			r.StageID, r.Manifest, r.Owned = "", "", nil
		}
	}
	return rows
}

// Keep unresolved intent and the last established ownership even when a
// subsequent operation on that stack left its effects unresolved.
func ownershipPayloads(rows []deploymentRecord) map[string]bool {
	keep := make(map[string]bool)
	settled := make(map[string]bool)
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if ignoresOwnership(r) {
			continue
		}
		if r.State != "succeeded" {
			keep[r.RequestID] = true
			continue
		}
		if !settled[r.Stack] && r.Mode != "remove" {
			keep[r.RequestID] = true
		}
		settled[r.Stack] = true
	}
	return keep
}

func validCompactRecord(r deploymentRecord) bool {
	if !validCandidateRow(r) {
		return false
	}
	if r.Broker != nil && (r.Action != "" || !r.Broker.Valid() || r.Broker.Scope.Stack != r.Stack || r.Mode == "remove") {
		return false
	}
	return (r.Action == "" || validLifecycleAction(r.Action) && r.Mode == "update") && validApplyID(r.RequestID) && validDeployStack(r.Stack) && validRecordStatus(r) &&
		(r.Mode == "create" || r.Mode == "update" || r.Mode == "remove") &&
		r.StageID == "" && r.Manifest == "" && len(r.Owned) == 0 &&
		(r.State == "succeeded" || r.State == "failed" && r.Effects == "none")
}

func (h *deploymentHistory) nearCapacity() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.bytes >= historyByteLimit*9/10
}

func ignoresOwnership(r deploymentRecord) bool {
	return r.Mode == "fence" || (r.State == "failed" && r.Effects == "none")
}

// managedLocked ignores fences and failures that prove no engine effects. A
// removal is a tombstone: retained resources are never silently adopted.
func (h *deploymentHistory) managedLocked(stack string) (deploymentRecord, string) {
	if h.poisoned {
		return deploymentRecord{}, ""
	}
	for i := len(h.rows) - 1; i >= 0; i-- {
		r := h.rows[i]
		if r.Stack != stack || ignoresOwnership(r) {
			continue
		}
		return r, recordNextMode(r)
	}
	return deploymentRecord{}, "create"
}

func recordNextMode(r deploymentRecord) string {
	if r.RequestID == "" {
		return "create"
	}
	if r.State == "succeeded" && r.Mode != "remove" {
		return "update"
	}
	return ""
}

func allowedDeploymentMode(next, actual string) bool {
	return next != "" && (actual == next || (next == "update" && actual == "remove"))
}

// managedPlain selects the retained snapshot and checks sticky protection in
// one locked read, so a newly protected stage never reaches a plain preview.
func (h *deploymentHistory) managedPlain(stack string) (deploymentRecord, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.poisoned {
		return deploymentRecord{}, "", false
	}
	for _, row := range h.rows {
		if row.Stack == stack && row.Broker != nil {
			return deploymentRecord{}, "", false
		}
	}
	previous, mode := h.managedLocked(stack)
	return previous, mode, true
}
func (h *deploymentHistory) managed(stack string) (deploymentRecord, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.managedLocked(stack)
}

func (h *deploymentHistory) reserve(row deploymentRecord, expectedPrevious string) error {
	if row.CandidateDigest != "" || row.CandidatePrior != "" {
		return errOperationConflict
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reserveLocked(row, expectedPrevious)
}

// reservePrepared atomically spends the candidate together with the one
// request that may execute it. The caller must separately authenticate and
// prove the loaded candidate and current locked inputs before admission.
func (h *deploymentHistory) reservePrepared(row deploymentRecord, expectedPrevious, expectedJournal string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !validApplyID(expectedJournal) || expectedJournal != h.journal || !validApplyID(expectedPrevious) || !preflight.ValidDigest(row.CandidateDigest) || row.CandidatePrior != "" {
		return errOperationConflict
	}
	if h.poisoned {
		return errPreparedAdmissionUncertain
	}
	row.CandidatePrior = expectedPrevious
	err := h.reserveLocked(row, expectedPrevious)
	// A failed save may already have published the pending row. Execution
	// requires a confirmed save; this error is not proof of non-admission.
	if h.poisoned {
		return errPreparedAdmissionUncertain
	}
	return err
}

func (h *deploymentHistory) reserveLocked(row deploymentRecord, expectedPrevious string) error {
	previous, mode := h.managedLocked(row.Stack)
	// Recheck the monotonic broker boundary under the same reservation lock.
	// A failed/none broker attempt still retires unprotected admission.
	if row.Broker == nil {
		for _, previous := range h.rows {
			if previous.Stack == row.Stack && previous.Broker != nil {
				return errOperationConflict
			}
		}
	}
	if len(h.active) != 0 || !allowedDeploymentMode(mode, row.Mode) || previous.RequestID != expectedPrevious || row.State != "pending" || !validDeploymentRecord(row) {
		return errOperationConflict
	}
	for _, r := range h.rows {
		if r.RequestID == row.RequestID || row.CandidateDigest != "" && row.CandidateDigest == r.CandidateDigest {
			return errOperationConflict
		}
	}
	if row.Broker != nil {
		ref := *row.Broker
		row.Broker = &ref
	}
	rows := append(append([]deploymentRecord{}, h.rows...), row)
	if err := h.save(rows, historyOutcomeSpace); err != nil {
		h.poisoned = !errors.Is(err, errHistoryCapacity)
		return err
	}
	h.active[row.RequestID] = true
	return nil
}

// fence and reserve compete under the same lock and use the same durable
// journal. Even an apply that has already started preflight cannot pass a fence.
func (h *deploymentHistory) fence(id, stack string) (deploymentStatus, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.poisoned || !validApplyID(id) || !validDeployStack(stack) {
		return deploymentStatus{}, errOperationConflict
	}
	if status, exists := h.statusLocked(id); exists {
		if status.Stack != stack {
			return deploymentStatus{}, errOperationConflict
		}
		return status, nil
	}
	status := deploymentStatus{RequestID: id, Stack: stack, State: "not-admitted", Effects: "none"}
	rows := append(append([]deploymentRecord{}, h.rows...), deploymentRecord{deploymentStatus: status, Mode: "fence"})
	if err := h.save(rows, historyOutcomeSpace); err != nil {
		h.poisoned = !errors.Is(err, errHistoryCapacity)
		return deploymentStatus{}, err
	}
	return status, nil
}

func validRecordStatus(r deploymentRecord) bool {
	return validDeploymentStatus(r.deploymentStatus) && !(r.State == "succeeded" && r.Effects == "none" && r.Broker == nil && !validLifecycleAction(r.Action))
}
func validCandidateRow(r deploymentRecord) bool {
	if r.CandidateDigest == "" {
		return r.CandidatePrior == ""
	}
	return preflight.ValidDigest(r.CandidateDigest) && validApplyID(r.CandidatePrior) && r.Mode == "update" && r.Broker == nil && r.Action == ""
}

func validDeploymentRecord(r deploymentRecord) bool {
	if !validCandidateRow(r) {
		return false
	}
	if r.Broker != nil && (r.Action != "" || !r.Broker.Valid() || r.Broker.Scope.Stack != r.Stack || r.Broker.Scope.SourceDigest != "sha256:"+r.Manifest || r.Mode == "remove" || r.Mode == "fence") {
		return false
	}
	if r.Action != "" && (!validLifecycleAction(r.Action) || r.Mode != "update") {
		return false
	}
	if r.Mode == "fence" {
		return validApplyID(r.RequestID) && validDeployStack(r.Stack) && r.State == "not-admitted" && r.Effects == "none" && r.OperationID == "" && r.StageID == "" && r.Manifest == "" && len(r.Owned) == 0
	}
	if !validApplyID(r.RequestID) || !validDeployStack(r.Stack) || !validApplyID(r.StageID) || !preflight.ValidDigest("sha256:"+r.Manifest) || !validRecordStatus(r) ||
		(r.Mode != "create" && r.Mode != "update" && r.Mode != "remove") {
		return false
	}
	if r.State == "succeeded" && r.Mode != "remove" {
		return (operation.ManagedExpectation{Mode: "update", Resources: r.Owned}).Valid()
	}
	return len(r.Owned) == 0
}

func (h *deploymentHistory) finish(result deploymentStatus, owned []operation.ManagedResource) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.active, result.RequestID)
	if h.poisoned || !validDeploymentStatus(result) || result.State == "pending" {
		return errOperationConflict
	}
	for i, row := range h.rows {
		if row.RequestID == result.RequestID && row.Stack == result.Stack && row.Action == result.Action && row.State == "pending" {
			rows := append([]deploymentRecord{}, h.rows...)
			rows[i].deploymentStatus, rows[i].Owned = result, owned
			if !validDeploymentRecord(rows[i]) {
				return errOperationConflict
			}
			if err := h.save(compactHistory(rows), 0); err != nil {
				h.poisoned = true
				return errOperationConflict
			}
			return nil
		}
	}
	return errOperationConflict
}

// releasePrepared ends the in-process running observation. Any unresolved
// pending row remains in the durable journal and reads as unknown, including
// after restart. Do not turn an unconfirmed outcome into a definitive failure.
func (h *deploymentHistory) releasePrepared(request, candidate string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.active[request] {
		return
	}
	for _, row := range h.rows {
		if row.RequestID == request && row.CandidateDigest == candidate && row.State == "pending" {
			delete(h.active, request)
			return
		}
	}
}

func (h *deploymentHistory) status(id string) (deploymentStatus, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.statusLocked(id)
}

func (h *deploymentHistory) statusLocked(id string) (deploymentStatus, bool) {
	status, found, _ := h.lookupLocked(id)
	return status, found
}

func (h *deploymentHistory) available() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.poisoned
}

// lookupStatus is for the exact-request HTTPS observation. The in-memory
// index may be behind a published row if journal sync failed.
func (h *deploymentHistory) lookupStatus(id string) (status deploymentStatus, found, prepared, available bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.poisoned {
		return deploymentStatus{}, false, false, false
	}
	status, found, prepared = h.lookupLocked(id)
	return status, found, prepared, true
}

func (h *deploymentHistory) lookupLocked(id string) (deploymentStatus, bool, bool) {
	for _, row := range h.rows {
		if row.RequestID == id {
			if row.State == "pending" {
				row.State = "unknown"
				if h.active[id] {
					row.State = "running"
				}
			}
			return row.deploymentStatus, true, row.CandidateDigest != ""
		}
	}
	return deploymentStatus{}, false, false
}
