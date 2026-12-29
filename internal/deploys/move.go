package deploys

import (
	"context"
	"errors"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// MoveWork is what package moves asks of Brine to move a stack to another host
// with its data: all of moves.Work but Tell. Its requests pass the hold the move
// puts on the stack.
type MoveWork struct{ Deploys *Service }

func (w MoveWork) Client(host string) (agentapi.HostServiceClient, error) {
	return w.Deploys.Client(host)
}

func (w MoveWork) Survey(ctx context.Context, m moves.Move, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error) {
	in, err := w.input(ctx, m, m.From.ID, hostdeploy.ActionUp)
	if err != nil {
		return nil, err
	}
	return w.Deploys.Requests.SurveyMove(hostdeploy.ForMove(ctx), in, measuring)
}

func (w MoveWork) Check(ctx context.Context, m moves.Move, survey *agentapi.MoveSurvey) (*agentapi.MoveTarget, error) {
	in, err := w.input(ctx, m, m.To.ID, hostdeploy.ActionUp)
	if err != nil {
		return nil, err
	}
	return w.Deploys.Requests.CheckMoveTarget(hostdeploy.ForMove(ctx), in, survey)
}

func (w MoveWork) Down(ctx context.Context, m moves.Move, host string, planned func(string) error) error {
	in, err := w.input(ctx, m, host, hostdeploy.ActionDown)
	if err != nil {
		return err
	}
	in.Check = func(rec *hostdeploy.Record) error { return planned(rec.RequestID) }
	_, err = w.Deploys.Requests.Automate(hostdeploy.ForMove(ctx), in, nil)
	return err
}

func (w MoveWork) Record(stack store.StackID, request string) (*hostdeploy.Record, error) {
	return w.Deploys.Requests.Store.Load(stack, request)
}

func (w MoveWork) Settled(ctx context.Context, stack store.StackID, request string) (*hostdeploy.Record, error) {
	rec, err := w.Deploys.Requests.Await(ctx, stack, request)
	if err == nil && rec == nil {
		return nil, hostdeploy.ErrNotFound
	}
	return rec, err
}

func (w MoveWork) Hold(ctx context.Context, stack store.StackID) (func(), error) {
	// A return can begin while the move still holds the stack.
	return w.Deploys.Hold(hostdeploy.ForMove(ctx), stack)
}

// stack is the stack of m, and not a later one of its name.
func (w MoveWork) stack(m moves.Move) (*store.Stack, error) {
	st, err := w.Deploys.stacks.Get(m.Stack)
	if errors.Is(err, store.ErrStackNotFound) || err == nil && webhooks.StackID(st.ID, st.CreatedAt) != m.Identity {
		return nil, hostdeploy.ErrStackGone
	}
	return st, err
}

// input is what a move plans of its stack on host, which is one of its two. The
// person typed the stack's name.
func (w MoveWork) input(ctx context.Context, m moves.Move, host string, action hostdeploy.Action) (hostdeploy.PlanInput, error) {
	if _, err := w.stack(m); err != nil {
		return hostdeploy.PlanInput{}, err
	}
	in, _, err := w.Deploys.input(ctx, m.Stack, hostdeploy.PlanInput{Actor: m.By.Name, Action: action, SendOptions: hostdeploy.SendOptions{Confirm: m.Name}})
	in.Host = host
	return in, err
}

// Against gives all of the reasons at once.
func (w MoveWork) Against(ctx context.Context, m moves.Move) (out []moves.Reason, asked bool) {
	s := w.Deploys
	add := func(code, detail, remedy string) {
		out = append(out, moves.Reason{Code: code, Detail: detail, Remedy: remedy})
	}
	st, err := w.stack(m)
	if err != nil {
		add("stack_gone", "the stack is no longer in Brine, or cannot be read", "")
		return out, false
	}
	if at, _ := s.Host(st); at != m.From.ID {
		add("target_changed", "the stack's target has changed", "review the move again")
	}
	if m.From.ID == m.To.ID {
		add("same_host", "the stack is on that host already", "choose another one")
		return out, false
	}
	if err := s.stacks.NameFree(storedMoveHost(m.To.ID), st.Name, st.ID); errors.As(err, new(*store.ExistsError)) {
		add("name_taken", m.To.Name+" already has a stack named "+st.Name, "delete that one, or choose another host")
	} else if err != nil {
		add("names_unknown", "which stacks "+m.To.Name+" has cannot be read", "")
	}
	if st.Approval != nil && st.Approval.Required {
		add("approval_needed", "the stack needs a second person, whom a move does not ask", "turn that off in Details for the move, or move the stack by hand")
	}
	if blocking, err := s.Requests.Store.UnresolvedSince(st.ID, st.CreatedAt); err != nil || blocking != nil {
		add("request_unresolved", "a request of the stack has no final answer", "settle it in the stack's History")
	}
	held := s.Requests.AgentSourceHeld(st.ID)
	if code, words := hostdeploy.HeldReason(held); code != "" {
		add(code, words, "")
	} else if held != nil {
		add("agent_source_unknown", "whether an agent wrote the stack's source cannot be read", "")
	}
	asked = held == nil
	for _, host := range []moves.Host{m.From, m.To} {
		if why := moveHostReason(s.Requests.Deployable(ctx, host.ID)); why != nil {
			why.Host = host.Name
			out, asked = append(out, *why), false
		}
	}
	if never, err := s.Requests.NeverDeployed(st.ID, m.From.ID); err != nil || never {
		add("not_deployed_by_brine", "Brine has not deployed the stack on "+m.From.Name+", so it does not take it down there by itself", "deploy it there first, or, if it has no data, change its target")
	}
	if own, err := w.runsItself(ctx, st.Name, m.From.ID); err != nil {
		if asked {
			add("containers_unknown", "the stack's containers on "+m.From.Name+" cannot be read", "")
		}
	} else if own {
		add("brine_itself", "the stack runs Brine or this host's agent, which the move needs", "move it by hand")
	}
	return out, asked
}

func moveHostReason(err error) *moves.Reason {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hostdeploy.ErrNotDeployable) && !errors.Is(err, hostdeploy.ErrNotReady):
		return &moves.Reason{Code: "no_deploy_access", Detail: "its agent has no deploy access", Remedy: "allow it on the host"}
	case errors.Is(err, hosts.ErrNotFound):
		return &moves.Reason{Code: "host_gone", Detail: "it is no longer paired"}
	}
	return &moves.Reason{Code: "host_unavailable", Detail: "it is not connected, or its engine does not answer", Remedy: "review the move again once it does"}
}

// runsItself reports whether a container of the stack is Brine or the agent.
func (w MoveWork) runsItself(ctx context.Context, stack, host string) (bool, error) {
	c, err := w.Client(host)
	if err != nil {
		return false, err
	}
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	return slices.ContainsFunc(list.GetContainers(), func(c *agentapi.Container) bool { return c.GetStack() == stack && c.GetSelf() }), err
}

// Claim keeps stacks of m's name off the host while take runs.
func (w MoveWork) Claim(m moves.Move, host string, take func() error) error {
	return w.Deploys.stacks.Claim(storedMoveHost(host), m.Name, m.Stack, take)
}

// storedMoveHost is a move's host as a stack names it: "" for this machine.
func storedMoveHost(host string) string {
	if host == hostdeploy.LocalHost {
		return ""
	}
	return host
}

// Target is the deploy ID of the stack's host.
func (w MoveWork) Target(stack store.StackID) (string, error) {
	st, err := w.Deploys.stacks.Get(stack)
	if err != nil {
		return "", err
	}
	id, ok := w.Deploys.Host(st)
	if !ok {
		return "", hostdeploy.ErrNotDeployable
	}
	return id, nil
}

// SetTarget turns Git auto-deploy off first, so that a person applies the first
// plan on the new target.
func (w MoveWork) SetTarget(ctx context.Context, m moves.Move, host string) error {
	host = storedMoveHost(host)
	s := w.Deploys
	return s.Requests.SetTarget(hostdeploy.ForMove(ctx), m.Stack, func() error {
		st, err := w.stack(m)
		if err != nil {
			return err
		}
		if st.Git != nil && st.Git.AutoDeploy {
			if err := s.PauseAutoDeploy(m.Stack); err != nil {
				return err
			}
		}
		// As a change of the target by hand is: before and after.
		if err := s.stacks.RecordChange(m.Stack, m.By.By); err != nil {
			return err
		}
		if err := s.stacks.SetHost(m.Stack, host); err != nil {
			return err
		}
		return s.stacks.RecordChange(m.Stack, m.By.By)
	})
}
