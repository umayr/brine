package hostdeploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
)

// NotCheckedError means a drift check cannot plan the deployed revision. Its
// words say why.
type NotCheckedError struct{ Why string }

func (e *NotCheckedError) Error() string { return e.Why }

// DriftPlan asks the host what Dill would change to bring the stack back to its
// deploy rec, with the files that deploy used, which stay on the host. Nothing
// is uploaded, written or saved, and no secret file is delivered: Dill reads the
// files the deploy left. variables must be the values that deploy used, which
// the record keeps only as a digest, so other values are not checked.
//
// The plan is Dill's own; Brine compares nothing of the running stack itself.
func (s *Service) DriftPlan(ctx context.Context, rec *Record, variables map[string]string) (*agentapi.DeployPlan, error) {
	if rec == nil || !IsDeploy(rec.ActionName()) || rec.SnapshotID == "" {
		return nil, &NotCheckedError{"The last deploy has no files to plan from."}
	}
	// A check never waits for, holds up or runs beside a request of Brine's on
	// the stack: while one is being planned or applied, or one has no final
	// answer, there is nothing settled to compare, and the next check asks
	// again. Dill's Plan takes no lock of its own, so a deploy that starts
	// during a check is not declined because of it.
	if s.busy(rec.Stack) {
		return nil, &NotCheckedError{"A request on this stack is being planned or applied; it is checked again afterwards."}
	}
	born, err := s.known(rec.Stack)
	if err != nil {
		return nil, err
	}
	if blocking, err := s.Store.UnresolvedSince(rec.Stack, born); err != nil {
		return nil, err
	} else if blocking != nil {
		return nil, &NotCheckedError{"Request " + blocking.RequestID + " on this stack has no final answer yet."}
	}
	req := &agentapi.DeployRequest{}
	if err := protojson.Unmarshal(rec.Request, req); err != nil || req.GetRecipe() == nil || req.GetRecipe().GetSnapshotId() != rec.SnapshotID {
		return nil, &NotCheckedError{"The request of the last deploy cannot be read."}
	}
	if digest, err := s.Store.Digest(variables); err != nil {
		return nil, err
	} else if digest != rec.VariablesDigest {
		return nil, &NotCheckedError{"The variables changed since the last deploy, and the values it used are not kept."}
	}
	// The process quarantine and the legacy gate apply to a plan on this machine
	// as to any other.
	if _, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (bool, error) {
		return s.admitLocalLogged(ctx, rec.Stack, rec.Host, ActionUp, "", false, func(string, ...any) {})
	}); err != nil {
		return nil, err
	}
	type described struct {
		client agentapi.HostServiceClient
		desc   *agentapi.DescribeResponse
	}
	d, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (described, error) {
		c, desc, err := s.describe(ctx, rec.Host, ActionUp)
		return described{c, desc}, err
	})
	if err != nil {
		return nil, err
	}
	if engine := d.desc.GetEngine().GetId(); engine != rec.EngineID {
		return nil, &NotCheckedError{"The host's engine changed since the last deploy."}
	}
	if pinned(req) && !supportOf(d.desc).PinnedImages {
		return nil, &NotCheckedError{"This host's agent cannot plan with the recorded images the last deploy used."}
	}
	req.Recipe.Variables = variables
	// An update's pull is not replayed: a plan that pulls says what an update
	// would do, not whether the stack still runs what was deployed.
	req.Pull = agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED
	// Nothing is applied, and Dill refuses to plan some rollbacks.
	req.Rollback = false
	plan, err := s.planAsk(ctx, d.client, req)
	if err != nil && agentapi.ReasonOf(err) == agentapi.ReasonNotFound {
		return nil, &NotCheckedError{"The files of the last deploy are no longer on the host."}
	}
	return plan, err
}

// Drifted is the changes in a plan that say the running stack differs from
// what was planned: none and keep leave a resource as it is, and an image that
// is pulled on every deploy says nothing about what runs.
func Drifted(plan *agentapi.DeployPlan) []*agentapi.PlannedChange {
	var out []*agentapi.PlannedChange
	for _, c := range plan.GetChanges() {
		switch c.GetVerb() {
		case "none", "keep", "pull":
		default:
			out = append(out, c)
		}
	}
	return out
}

// ArchiveDigest is the SHA-256 the host reports for the project src uploads,
// as an upload computes it, without uploading anything.
func ArchiveDigest(src Source) (string, error) {
	if src.Archive == nil {
		return "", errors.New("no source")
	}
	archive, err := src.Archive()
	if err != nil {
		return "", &SourceError{err}
	}
	defer archive.Close()
	h := sha256.New()
	if _, err := io.Copy(h, archive); err != nil {
		return "", &SourceError{err}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
