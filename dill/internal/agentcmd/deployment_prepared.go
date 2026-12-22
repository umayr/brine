package agentcmd

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

// PreparedExecutor is supplied by the combined binary, not by wire data. It
// must call admit under the qualified native lock before the first effect and
// return a report only after admission. No subprocess or Pkl is used to apply.
type PreparedExecutor func(verify, execute context.Context, socket, daemon, stateDir string, update prepared.BoundUpdate, owned operation.ManagedExpectation, admit func() error) (*operation.Result, error)

type preparedPolicy struct {
	target            preflight.Target
	toolchain, policy string
}

type preparedApplier struct {
	store                    *prepared.Store
	current                  func() (preparedPolicy, error)
	socket, daemon, stateDir string
	execute                  PreparedExecutor
	capture                  preparedCapture
}

func (p *preparedApplier) matches(record prepared.Record) bool {
	policy, err := p.current()
	return err == nil && policy.target == record.Update.Target && policy.toolchain == record.ToolchainDigest && policy.policy == record.PolicyDigest
}

// run is private. The future HTTPS caller must check its separate grant,
// confirmation, journal binding and cancellation before calling it. The
// ordinary apply slot and lock order (stage, runtime, journal) are reused.
func (p *preparedApplier) run(ctx context.Context, h *applyEndpoint, candidate, request string) (deploymentStatus, error) {
	if p == nil || p.store == nil || p.current == nil || p.execute == nil || h == nil || h.stages == nil || h.history == nil || !validApplyID(request) || !preflight.ValidDigest(candidate) {
		return deploymentStatus{}, errOperationConflict
	}
	select {
	case h.slot <- struct{}{}:
		defer func() { <-h.slot }()
	default:
		return deploymentStatus{}, errOperationConflict
	}
	verify, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	record, err := p.store.Read(candidate, time.Now())
	if err != nil || verify.Err() != nil || record.JournalID != h.history.journal || !p.matches(record) {
		return deploymentStatus{}, errOperationConflict
	}
	previous, mode, plain := h.history.managedPlain(record.Update.Stack)
	if !plain || mode != "update" || previous.RequestID != record.PriorRequestID {
		return deploymentStatus{}, errOperationConflict
	}
	manifest := strings.TrimPrefix(record.ManifestDigest, "sha256:")
	pending := deploymentStatus{RequestID: request, Stack: record.Update.Stack, State: "pending", Effects: "unknown"}
	row := deploymentRecord{deploymentStatus: pending, Mode: "update", StageID: record.StageID, Manifest: manifest, CandidateDigest: candidate}
	var admitted bool
	var admissionErr error
	err = h.stages.WithVerifiedEntrypoint(verify, record.StageID, manifest, func(string) error {
		// Hold the catalog lock as with checked apply. Never pass the stage path
		// to the in-process executor: it can execute only the saved typed input.
		execute, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer stop()
		called := false
		admit := func() error {
			if called {
				admissionErr = errOperationConflict
				return admissionErr
			}
			called = true
			if _, err := p.store.Read(candidate, time.Now()); err != nil || !p.matches(record) || verify.Err() != nil || execute.Err() != nil {
				admissionErr = errOperationConflict
				return admissionErr
			}
			admissionErr = h.history.reservePrepared(row, record.PriorRequestID, record.JournalID)
			admitted = admissionErr == nil
			return admissionErr
		}
		// A panic must not leave an admitted request falsely marked running.
		defer func() {
			if admitted {
				h.history.releasePrepared(request, candidate)
			}
		}()
		report, runErr := p.execute(verify, execute, p.socket, p.daemon, p.stateDir, record.Update, ownership("update", previous), admit)
		if !admitted || runErr != nil || admissionErr != nil {
			return runErr
		}
		if status, resources, ok := preparedReceipt(pending, record.Update, report); ok {
			return h.history.finish(status, resources)
		}
		// Unknown stays as durable pending; no new terminal outcome is invented.
		return nil
	})
	if !admitted {
		if errors.Is(admissionErr, errPreparedAdmissionUncertain) || errors.Is(admissionErr, errHistoryCapacity) {
			return deploymentStatus{}, admissionErr
		}
		return deploymentStatus{}, errOperationConflict
	}
	if err != nil {
		pending.State = "unknown"
		return pending, nil
	}
	if status, ok := h.history.status(request); ok {
		return status, nil
	}
	pending.State = "unknown"
	return pending, nil
}

func preparedReceipt(pending deploymentStatus, update prepared.BoundUpdate, report *operation.Result) (deploymentStatus, []operation.ManagedResource, bool) {
	if report == nil || report.Version != operation.Version || report.Operation != "up" || report.Stack != pending.Stack || report.Target == nil ||
		report.Target.Engine != update.Target.Engine || report.Target.EndpointDigest != update.Target.EndpointDigest || report.Target.QualifiedIdentityDigest != update.Target.QualifiedIdentityDigest || report.ResourcesTruncated {
		return deploymentStatus{}, nil, false
	}
	status := pending
	status.State, status.Effects, status.OperationID = report.Outcome, report.Effects, report.OperationID
	if !validDeploymentStatus(status) || status.State != "succeeded" && status.State != "failed" {
		return deploymentStatus{}, nil, false
	}
	if status.State == "failed" && report.ManagedResources == nil {
		status.Errors = statusErrorsFrom(report.Errors)
		return status, nil, true
	}
	if status.State != "succeeded" || status.Effects != "complete" || report.ManagedResources == nil || len(report.Errors) != 0 {
		return deploymentStatus{}, nil, false
	}
	owned := *report.ManagedResources
	if len(owned) != len(update.Replacements)+1 || !(operation.ManagedExpectation{Mode: "update", Resources: owned}).Valid() {
		return deploymentStatus{}, nil, false
	}
	seenIDs := map[string]bool{update.NetworkID: true}
	remaining := make(map[string]bool, len(update.Replacements))
	for _, r := range update.Replacements {
		seenIDs[r.OldID] = true
		remaining[r.ContainerName] = true
	}
	for _, resource := range owned {
		if resource.Kind == "network" {
			if resource.Name != update.Stack || resource.ID != update.NetworkID {
				return deploymentStatus{}, nil, false
			}
			continue
		}
		if !remaining[resource.Name] || seenIDs[resource.ID] {
			return deploymentStatus{}, nil, false
		}
		delete(remaining, resource.Name)
		seenIDs[resource.ID] = true
	}
	return status, append([]operation.ManagedResource{}, owned...), len(remaining) == 0
}
