package hostdeploy

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// busyRetries and busyWait bound the retry of a secret write that Dill refuses
// with stack_busy, which only means another operation of the stack is running.
var (
	busyRetries = 5
	busyWait    = time.Second
)

// secretTarget is where a host's secret bindings are kept. Brine's own agent
// writes the files local operations always wrote, so it uses theirs.
func secretTarget(host string) string {
	if host == LocalHost {
		return secretfiles.LocalTarget
	}
	return secretfiles.RemoteTarget(host)
}

type hostWriter struct{ c agentapi.HostServiceClient }

func grantOf(r secretfiles.Requirement) (*agentapi.SecretGrant, error) {
	mode, err := strconv.ParseUint(r.Mode, 8, 32)
	if err != nil {
		return nil, secretfiles.ErrInvalid
	}
	return &agentapi.SecretGrant{Name: r.Name, Uid: int64(r.UID), Gid: int64(r.GID), Mode: uint32(mode)}, nil
}

func (w hostWriter) Write(ctx context.Context, stack string, r secretfiles.Requirement, value []byte) error {
	grant, err := grantOf(r)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		resp, err := w.c.WriteSecret(ctx, &agentapi.WriteSecretRequest{Stack: stack, Grant: grant, Value: value})
		if err != nil {
			return secretfiles.ErrUnavailable
		}
		ref := resp.GetRefusal()
		if ref == nil {
			return nil
		}
		switch Reason(ref.GetReason()) {
		case host.ReasonStackBusy:
			if attempt >= busyRetries {
				return secretfiles.ErrBusy
			}
			select {
			case <-time.After(busyWait):
			case <-ctx.Done():
				return secretfiles.ErrBusy
			}
		case host.ReasonSecretFileExternal:
			return secretfiles.ErrExternal
		case host.ReasonInvalidRequest:
			return secretfiles.ErrInvalid
		default:
			return secretfiles.ErrUnavailable
		}
	}
}

func (w hostWriter) Status(ctx context.Context, stack string, r secretfiles.Requirement) (string, bool, error) {
	grant, err := grantOf(r)
	if err != nil {
		return "", false, err
	}
	resp, err := w.c.SecretStatus(ctx, &agentapi.SecretStatusRequest{Stack: stack, Grants: []*agentapi.SecretGrant{grant}})
	if err != nil || resp.GetRefusal() != nil {
		return "", false, secretfiles.ErrUnavailable
	}
	for _, st := range resp.GetStates().GetItems() {
		if st.GetGrant().GetName() == r.Name {
			return st.GetStatus(), st.GetManaged(), nil
		}
	}
	return "", false, secretfiles.ErrUnavailable
}

func (w hostWriter) Remove(ctx context.Context, stack, name string) error {
	resp, err := w.c.RemoveSecret(ctx, &agentapi.RemoveSecretRequest{Stack: stack, Name: name})
	if err != nil {
		return secretfiles.ErrUnavailable
	}
	switch Reason(resp.GetRefusal().GetReason()) {
	case "":
		return nil
	case host.ReasonSecretFileExternal:
		return secretfiles.ErrExternal
	}
	return secretfiles.ErrUnavailable
}

// writeSecrets writes the stack's managed secret files to the host and returns
// the requirements they were written for. Dill reads the files while it plans,
// so this runs before a review as well as before the request is sent. Values go
// only to the host and are never stored.
func (s *Service) writeSecrets(ctx context.Context, c agentapi.HostServiceClient, desc *agentapi.DescribeResponse, stack store.StackID, host string, recipe *agentapi.DeployRecipe) ([]secretfiles.Requirement, error) {
	return s.writeRequired(ctx, c, desc, stack, host, func(ctx context.Context) ([]secretfiles.Requirement, error) {
		name, err := s.nameOf(stack)
		if err != nil {
			return nil, err
		}
		return secretRequirements(ctx, c, name, recipe)
	})
}

func (s *Service) writeRequired(ctx context.Context, c agentapi.HostServiceClient, desc *agentapi.DescribeResponse, stack store.StackID, host string, requirements func(context.Context) ([]secretfiles.Requirement, error)) ([]secretfiles.Requirement, error) {
	if s.Secrets == nil {
		return nil, nil
	}
	open := func(context.Context) (secretfiles.Writer, error) {
		if !desc.GetDeploy().GetSecretFiles() {
			return nil, &secretfiles.Error{Reason: secretfiles.ReasonUnsupported}
		}
		return hostWriter{c}, nil
	}
	name, err := s.nameOf(stack)
	if err != nil {
		return nil, err
	}
	if err := s.keptForOldCopy(ctx, c, stack, name, host); err != nil {
		return nil, err
	}
	return s.Secrets.Prepare(ctx, stack, name, secretTarget(host), open, requirements)
}

// secretRequirements asks the host which secret files the recipe's services
// need.
func secretRequirements(ctx context.Context, c agentapi.HostServiceClient, stack string, recipe *agentapi.DeployRecipe) ([]secretfiles.Requirement, error) {
	resp, err := c.SecretRequirements(ctx, &agentapi.SecretRequirementsRequest{Stack: stack, Recipe: recipe})
	if err != nil {
		return nil, err
	}
	for _, s := range resp.GetRefusal().GetSecrets() {
		if name := s.GetGrant().GetName(); s.GetStatus() == string(host.SecretConflictingGrants) && secretfiles.ValidName(name) {
			return nil, secretfiles.Conflicting(name)
		}
	}
	if ref := resp.GetRefusal(); ref != nil || resp.GetGrants() == nil {
		return nil, &Refused{Refusal: ref}
	}
	var out []secretfiles.Requirement
	for _, g := range resp.GetGrants().GetItems() {
		out = append(out, secretfiles.Requirement{Name: g.GetName(), UID: uint32(g.GetUid()), GID: uint32(g.GetGid()), Mode: fmt.Sprintf("%04o", g.GetMode())})
	}
	return out, nil
}

// RewriteSecrets writes the stack's managed secret files to its host again, as
// before a deploy, and starts nothing: a reboot clears the files of stacks on
// this machine while their containers come back.
func (s *Service) RewriteSecrets(ctx context.Context, in PlanInput) error {
	if err := s.named(&in); err != nil {
		return err
	}
	c, desc, err := s.describe(ctx, in.Host)
	if err != nil {
		return err
	}
	if s.AgentSourceHeld(in.Stack) != nil {
		// What runs is the last deploy, and its files are known without its source.
		_, err := s.writeRequired(ctx, c, desc, in.Stack, in.Host, func(context.Context) ([]secretfiles.Requirement, error) {
			return s.Secrets.Store.Applied(in.Stack, secretTarget(in.Host))
		})
		return err
	}
	upload, err := s.upload(ctx, c, in)
	if err != nil {
		return err
	}
	_, err = s.writeSecrets(ctx, c, desc, in.Stack, in.Host, in.recipe(upload))
	return err
}

// TypeSecret writes a value the owner typed to the file of one secret the
// stack's recipe grants, on the host it deploys to. Nothing is planned or
// started. See [secretfiles.Manager.Type] for what its errors say.
func (s *Service) TypeSecret(ctx context.Context, in PlanInput, name string, revision int64, actor string, value []byte, allowed func() error) error {
	if err := s.named(&in); err != nil {
		return err
	}
	if s.Secrets == nil {
		return &secretfiles.Error{Reason: secretfiles.ReasonUnsupported}
	}
	unlock, err := s.lockCtx(ctx, in.Stack)
	if err != nil {
		return secretfiles.ErrBusy
	}
	defer unlock()
	c, desc, err := s.describe(ctx, in.Host)
	if err != nil {
		return err
	}
	if !desc.GetDeploy().GetSecretFiles() {
		return &secretfiles.Error{Reason: secretfiles.ReasonUnsupported}
	}
	required, err := s.requirements(ctx, c, in)
	if err != nil {
		return err
	}
	if err := s.keptForOldCopy(ctx, c, in.Stack, in.name, in.Host); err != nil {
		return err
	}
	return s.Secrets.Type(ctx, in.Stack, in.name, secretTarget(in.Host), name, revision, actor, required, hostWriter{c}, value, allowed)
}

// SecretTarget names a host in the records of secret files.
func SecretTarget(host string) string { return secretTarget(host) }

// Requirements asks the stack's host which secret files its recipe needs. The
// project is uploaded as for a plan; nothing is planned, written or saved.
func (s *Service) Requirements(ctx context.Context, in PlanInput) ([]secretfiles.Requirement, error) {
	if err := s.named(&in); err != nil {
		return nil, err
	}
	c, err := s.Dir.Client(in.Host)
	if err != nil {
		return nil, err
	}
	return s.requirements(ctx, c, in)
}

// recipe is the uploaded project with the variables' values.
func (in *PlanInput) recipe(upload *agentapi.UploadProjectResponse) *agentapi.DeployRecipe {
	return &agentapi.DeployRecipe{SnapshotId: upload.GetSnapshotId(), Entrypoint: in.Entrypoint, Variables: in.Variables}
}

func (s *Service) requirements(ctx context.Context, c agentapi.HostServiceClient, in PlanInput) ([]secretfiles.Requirement, error) {
	if held := s.AgentSourceHeld(in.Stack); held != nil {
		return s.heldRequirements(ctx, in.Stack, held)
	}
	upload, err := s.upload(ctx, c, in)
	if err != nil {
		return nil, err
	}
	return secretRequirements(ctx, c, in.name, in.recipe(upload))
}

// prepareSecrets writes the files again just before the request is sent, so the
// values are current, and holds their requirements until the outcome is known.
func (s *Service) prepareSecrets(ctx context.Context, c agentapi.HostServiceClient, desc *agentapi.DescribeResponse, rec *Record, req *agentapi.DeployRequest) error {
	if s.Secrets == nil {
		return nil
	}
	required, err := s.writeSecrets(ctx, c, desc, rec.StackID, rec.Host, req.GetRecipe())
	if err != nil {
		return err
	}
	return s.Secrets.Store.Submitted(rec.StackID, secretTarget(rec.Host), rec.RequestID, required)
}

// settleSecrets promotes the requirements of a deploy the host reported done.
func (s *Service) settleSecrets(rec *Record) {
	if s.Secrets == nil || rec.Outcome != OutcomeSucceeded || !IsDeploy(rec.ActionName()) {
		return
	}
	_ = s.Secrets.Store.Succeeded(rec.StackID, secretTarget(rec.Host), rec.RequestID)
}

// SecretStatus asks the host about the stack's secret files, for the grants
// given. It returns each file's status by name, as Dill reports it on the host
// ("present", "missing", "owner_mismatch" and so on). An error means the host
// was not asked or did not answer, which says nothing about the files.
func (s *Service) SecretStatus(ctx context.Context, host string, stack store.StackID, required []secretfiles.Requirement) (map[string]string, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, err
	}
	name, err := s.nameOf(stack)
	if err != nil {
		return nil, err
	}
	req := &agentapi.SecretStatusRequest{Stack: name}
	for _, r := range required {
		grant, err := grantOf(r)
		if err != nil {
			return nil, err
		}
		req.Grants = append(req.Grants, grant)
	}
	resp, err := c.SecretStatus(ctx, req)
	if err != nil {
		return nil, err
	}
	if ref := resp.GetRefusal(); ref != nil {
		return nil, &Refused{Refusal: ref}
	}
	out := map[string]string{}
	for _, st := range resp.GetStates().GetItems() {
		out[st.GetGrant().GetName()] = st.GetStatus()
	}
	return out, nil
}

// SecretFilesWritten counts the secret files Brine wrote for stack on host.
func (s *Service) SecretFilesWritten(stack store.StackID, host string) (int, error) {
	if s.Secrets == nil {
		return 0, nil
	}
	written, err := s.Secrets.Store.Written(stack, secretTarget(host))
	return len(written), err
}

// RemoveSecretFiles removes the secret files Brine wrote for stack on host.
// Dill removes only files it manages, so one put there by other means stays.
func (s *Service) RemoveSecretFiles(ctx context.Context, stack store.StackID, host string) error {
	if n, err := s.SecretFilesWritten(stack, host); err != nil || n == 0 {
		return err
	}
	c, desc, err := s.describe(ctx, host)
	if err != nil {
		return err
	}
	if !desc.GetDeploy().GetSecretFiles() {
		return &secretfiles.Error{Reason: secretfiles.ReasonUnsupported}
	}
	name, err := s.nameOf(stack)
	if err != nil {
		return err
	}
	if err := s.keptForOldCopy(ctx, c, stack, name, host); err != nil {
		return err
	}
	return s.Secrets.RemoveWritten(ctx, stack, name, secretTarget(host), hostWriter{c})
}

// keptForOldCopy refuses to write or remove secret files under a stack's name
// while another stack's are there for the old copy of a move: the host holds
// that move's mark until someone ends it there. Without files of another stack
// the host is not asked.
func (s *Service) keptForOldCopy(ctx context.Context, c agentapi.HostServiceClient, stack store.StackID, name, at string) error {
	left, err := s.Secrets.Store.Left(stack, secretTarget(at))
	if err != nil || !left {
		return err
	}
	answer, err := c.MoveStatus(ctx, &agentapi.MoveStatusRequest{Stack: name})
	if err != nil {
		return secretfiles.ErrUnavailable
	}
	state, refusal := answer.GetAnswer().GetState(), answer.GetAnswer().GetRefusal()
	switch {
	case state == nil && refusal != nil && refusal.GetReason() != "not_found":
		return secretfiles.ErrUnavailable
	case state.GetState() == "", state.GetState() == host.MoveFinished, state.GetState() == host.MoveCancelled:
		return nil
	}
	return &secretfiles.Error{Reason: "a stack of this name was moved off this host, and its old copy's secret files are still here. End the unfinished move first"}
}
