package agenthost

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

const (
	// maxDraftBytes is one project with a draft in it: source files.
	maxDraftBytes = 64 << 20
	// One draft is evaluated at a time: its memory is not bounded well.
	maxDraftPlans = 1
)

// draftTimeout bounds planning a draft: nobody has read its recipe, so it gets
// less time than a deploy's. Tests shorten it.
var draftTimeout = 45 * time.Second

// canPlanDrafts is whether a draft's bind mounts can be resolved without making
// the stack's folder.
func (d *Deploying) canPlanDrafts() bool { return (d.BindRoot == nil) == (d.BindPath == nil) }

// PlanDraft plans a project nobody has accepted. What arrives goes into a
// folder of its own that is removed before the call ends, whatever happened;
// nothing of it becomes a snapshot of the stack.
func (s *Service) PlanDraft(stream agentapi.HostService_PlanDraftServer) error {
	d, err := s.deployer()
	if err != nil {
		return err
	}
	if err := s.stopping(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(stream.Context(), draftTimeout)
	defer cancel()
	// Dill says whether it takes a draft. One that does not would plan it as any
	// other request.
	if info, err := d.Deployer.Info(ctx); err != nil || !info.Drafts || !d.canPlanDrafts() {
		return agentapi.NewError(agentapi.ReasonUnsupported, "this agent cannot plan drafts")
	}
	release, ok := s.deploying.drafts.take(maxDraftPlans)
	if !ok {
		return agentapi.NewError(agentapi.ReasonBusy, "the host is planning another draft; try again")
	}
	defer release()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	begin := first.GetBegin()
	if begin == nil || !validStack(begin.GetStack()) {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "a draft starts with a valid stack name")
	}
	failed := agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store the draft")
	incoming := filepath.Join(d.Snapshots, ".incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		return failed
	}
	private, err := os.MkdirTemp(incoming, "draft-*")
	if err != nil {
		return failed
	}
	defer os.RemoveAll(private)
	archive, err := os.OpenFile(filepath.Join(private, "archive"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return failed
	}
	defer archive.Close()
	digest, err := receive(archive, maxDraftBytes, func() (archivePart, error) { return stream.Recv() })
	if err != nil {
		return err
	}
	// Named as the snapshot a deploy of it would use, since a recipe can learn
	// where it is.
	project := filepath.Join(private, filepath.Base(d.Snapshots), begin.GetStack(), snapshotID(begin.GetStack(), digest, 0))
	empty := filepath.Join(private, "empty")
	if err := errors.Join(os.MkdirAll(project, 0o700), os.Mkdir(empty, 0o700)); err != nil {
		return failed
	}
	if _, _, err := unpack(archive, project); err != nil {
		return err
	}

	recipe := host.Recipe{Root: project, Entrypoint: begin.GetEntrypoint(), Variables: begin.GetVariables()}
	shown := strings.NewReplacer(project, begin.GetStack())
	if d.BindPath != nil {
		path, err := d.BindPath(begin.GetStack())
		if err != nil {
			return agentapi.NewError(agentapi.ReasonInternal, "the stack's folder for bind mounts is not available: "+err.Error())
		}
		recipe.BindRoot, recipe.ShipBinds = path, d.ShipBinds
		// A stack that was never deployed has no folder, and gets none for a
		// draft: an empty one stands in for it, under its name in the answer.
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			recipe.BindRoot, shown = empty, strings.NewReplacer(project, begin.GetStack(), empty, path)
		}
	}
	if d.FetchSchema != nil {
		if in, err := os.OpenRoot(project); err == nil {
			if text, err := in.ReadFile(filepath.FromSlash(begin.GetEntrypoint())); err == nil {
				d.FetchSchema(ctx, string(text))
			}
			_ = in.Close()
		}
	}
	// Whether a privileged service may be deployed is asked when it is. The plan
	// itself needs to be told to go past it.
	plan, err := d.Deployer.Plan(ctx, host.Request{Action: host.Up, Stack: begin.GetStack(), Recipe: &recipe, Draft: true, AllowPrivileged: true})
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return callErr
		}
		refusal.Detail = shown.Replace(refusal.GetDetail())
		return stream.SendAndClose(&agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Refusal{Refusal: refusal}})
	}
	s.refuseUnseen(ctx, recipe.BindRoot, &plan)
	plan.Digest = ""
	plan.Checks = slices.Clone(plan.Checks)
	for i := range plan.Checks {
		c := &plan.Checks[i]
		c.Resource.Name, c.Detail = shown.Replace(c.Resource.Name), shown.Replace(c.Detail)
	}
	out, err := fit(&agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Plan{Plan: planMessage(plan)}})
	if err != nil {
		return err
	}
	return stream.SendAndClose(out)
}
