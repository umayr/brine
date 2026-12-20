package hostdeploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
)

// busyRetries and busyWait bound the retry of a secret write that Dill refuses
// with stack_busy, which only means another operation of the stack is running.
var (
	busyRetries = 5
	busyWait    = time.Second
)

// ErrBroker means the stack uses the secret broker, which has no host path yet.
var ErrBroker = errors.New("this stack uses the secret broker, which does not deploy to hosts")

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
		switch ref.GetReason() {
		case "stack_busy":
			if attempt >= busyRetries {
				return secretfiles.ErrUnavailable
			}
			select {
			case <-time.After(busyWait):
			case <-ctx.Done():
				return secretfiles.ErrUnavailable
			}
		case "secret_file_external":
			return secretfiles.ErrExternal
		case "invalid_request":
			return secretfiles.ErrInvalid
		default:
			return secretfiles.ErrUnavailable
		}
	}
}

func (w hostWriter) Remove(ctx context.Context, stack, name string) error {
	resp, err := w.c.RemoveSecret(ctx, &agentapi.RemoveSecretRequest{Stack: stack, Name: name})
	if err != nil {
		return secretfiles.ErrUnavailable
	}
	switch resp.GetRefusal().GetReason() {
	case "":
		return nil
	case "secret_file_external":
		return secretfiles.ErrExternal
	}
	return secretfiles.ErrUnavailable
}

// writeSecrets writes the stack's managed secret files to the host and returns
// the requirements they were written for. Dill reads the files while it plans,
// so this runs before a review as well as before the request is sent. Values go
// only to the host and are never stored.
func (s *Service) writeSecrets(ctx context.Context, c agentapi.HostServiceClient, desc *agentapi.DescribeResponse, stack, host string, recipe *agentapi.DeployRecipe) ([]secretfiles.Requirement, error) {
	if s.Secrets == nil {
		return nil, nil
	}
	protected, err := s.Secrets.IsProtected(stack)
	if err != nil {
		return nil, err
	}
	if protected {
		return nil, ErrBroker
	}
	target := secretTarget(host)
	open := func(context.Context) (secretfiles.Writer, error) {
		if !desc.GetDeploy().GetSecretFiles() {
			return nil, &secretfiles.Error{Reason: secretfiles.ReasonUnsupported}
		}
		return hostWriter{c}, nil
	}
	requirements := func(ctx context.Context) ([]secretfiles.Requirement, error) {
		return secretRequirements(ctx, c, stack, recipe)
	}
	return s.Secrets.Prepare(ctx, stack, target, open, requirements)
}

// secretRequirements asks the host which secret files the recipe's services
// need.
func secretRequirements(ctx context.Context, c agentapi.HostServiceClient, stack string, recipe *agentapi.DeployRecipe) ([]secretfiles.Requirement, error) {
	resp, err := c.SecretRequirements(ctx, &agentapi.SecretRequirementsRequest{Stack: stack, Recipe: recipe})
	if err != nil {
		return nil, err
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
// this machine while their containers come back. The gate of a deploy on
// Brine's own host applies, so a stack it refuses has nothing written.
func (s *Service) RewriteSecrets(ctx context.Context, in PlanInput) error {
	if _, err := s.admitLocal(ctx, in.Stack, in.Host, ActionUp, cmp.Or(in.Actor, "brine: the startup secret rewrite"), false); err != nil {
		return err
	}
	c, desc, err := s.describe(ctx, in.Host, ActionUp)
	if err != nil {
		return err
	}
	upload, err := s.upload(ctx, c, in)
	if err != nil {
		return err
	}
	req := request(&in, ActionUp, upload.GetSnapshotId())
	req.Recipe.Variables = in.Variables
	_, err = s.writeSecrets(ctx, c, desc, in.Stack, in.Host, req.Recipe)
	return err
}

// Requirements asks the stack's host which secret files its recipe needs. The
// project is uploaded as for a plan; nothing is planned, written or saved.
func (s *Service) Requirements(ctx context.Context, in PlanInput) ([]secretfiles.Requirement, error) {
	c, err := s.Dir.Client(in.Host)
	if err != nil {
		return nil, err
	}
	upload, err := s.upload(ctx, c, in)
	if err != nil {
		return nil, err
	}
	req := request(&in, ActionUp, upload.GetSnapshotId())
	req.Recipe.Variables = in.Variables
	return secretRequirements(ctx, c, in.Stack, req.Recipe)
}

// prepareSecrets writes the files again just before the request is sent, so the
// values are current, and holds their requirements until the outcome is known.
func (s *Service) prepareSecrets(ctx context.Context, c agentapi.HostServiceClient, desc *agentapi.DescribeResponse, rec *Record, req *agentapi.DeployRequest) error {
	if s.Secrets == nil {
		return nil
	}
	required, err := s.writeSecrets(ctx, c, desc, rec.Stack, rec.Host, req.GetRecipe())
	if err != nil {
		return err
	}
	return s.Secrets.Store.Submitted(rec.Stack, secretTarget(rec.Host), rec.RequestID, required)
}

// settleSecrets promotes the requirements of a deploy the host reported done.
func (s *Service) settleSecrets(rec *Record) {
	if s.Secrets == nil || rec.Outcome != OutcomeSucceeded || rec.ActionName() != ActionUp {
		return
	}
	_ = s.Secrets.Store.Succeeded(rec.Stack, secretTarget(rec.Host), rec.RequestID)
}

// SecretStatus asks the host about the stack's secret files, for the grants
// given. It returns each file's status by name, as Dill reports it on the host
// ("present", "missing", "owner_mismatch" and so on). An error means the host
// was not asked or did not answer, which says nothing about the files.
func (s *Service) SecretStatus(ctx context.Context, host, stack string, required []secretfiles.Requirement) (map[string]string, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, err
	}
	req := &agentapi.SecretStatusRequest{Stack: stack}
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
