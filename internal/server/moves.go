package server

// moveWork is what a stack's move asks of Brine: its deploy service, its hosts
// and the stack's files. The move's own calls pass the hold it puts on the stack.

import (
	"context"
	"log"
	"net/http"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/webhooks"
)

type moveWork struct{ s *Server }

var _ moves.Work = moveWork{}

// enableMoves opens the records of moves, which hold their stacks from here on.
// It is startup-only.
func (s *Server) enableMoves() {
	if s.web == nil || s.store == nil || s.cfg.DataDir == "" {
		return
	}
	s.moves = moves.Open(filepath.Join(s.cfg.DataDir, "moves"), moveWork{s})
	s.deploys.Requests.Moving, s.deploys.Requests.Moved = s.moves.Held, s.moves.Arrived
	s.web.EnableMoves(s.moves)
}

// startMoves goes on with the moves that have not ended, until ctx ends.
func (s *Server) startMoves(ctx context.Context) (wait func()) {
	done := make(chan struct{})
	s.stopping = append(s.stopping, stoppingWorker{"a move", done})
	go func() {
		defer close(done)
		s.moves.Run(ctx)
	}()
	return func() { <-done }
}

func (w moveWork) Client(host string) (agentapi.HostServiceClient, error) {
	return w.s.hosts.Client(host)
}

func (w moveWork) Against(ctx context.Context, m moves.Move) ([]moves.Reason, bool) {
	return w.s.web.MoveAgainst(ctx, m)
}

func (w moveWork) Target(stack string) (string, error) { return w.s.web.MoveTarget(stack) }

func (w moveWork) SetTarget(ctx context.Context, m moves.Move, host string) error {
	return w.s.web.SetMoveTarget(ctx, m, host)
}

func (w moveWork) Survey(ctx context.Context, m moves.Move, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error) {
	in, err := w.s.web.MoveInput(ctx, m, m.From.ID, hostdeploy.ActionUp)
	if err != nil {
		return nil, err
	}
	return w.s.deploys.Requests.SurveyMove(hostdeploy.ForMove(ctx), in, measuring)
}

func (w moveWork) Check(ctx context.Context, m moves.Move, survey *agentapi.MoveSurvey) (*agentapi.MoveTarget, error) {
	in, err := w.s.web.MoveInput(ctx, m, m.To.ID, hostdeploy.ActionUp)
	if err != nil {
		return nil, err
	}
	return w.s.deploys.Requests.CheckMoveTarget(hostdeploy.ForMove(ctx), in, survey)
}

func (w moveWork) Down(ctx context.Context, m moves.Move, host string, planned func(string) error) error {
	in, err := w.s.web.MoveInput(ctx, m, host, hostdeploy.ActionDown)
	if err != nil {
		return err
	}
	in.Check = func(rec *hostdeploy.Record) error { return planned(rec.RequestID) }
	_, err = w.s.deploys.Requests.Automate(hostdeploy.ForMove(ctx), in, nil)
	return err
}

func (w moveWork) Record(stack, request string) (*hostdeploy.Record, error) {
	return w.s.deploys.Requests.Store.Load(stack, request)
}

func (w moveWork) Settled(ctx context.Context, stack, request string) (*hostdeploy.Record, error) {
	rec, err := w.s.deploys.Requests.Await(ctx, stack, request)
	if err == nil && rec == nil {
		return nil, hostdeploy.ErrNotFound
	}
	return rec, err
}

func (w moveWork) Hold(ctx context.Context, stack string) (func(), error) {
	// A return can begin while the move still holds the stack.
	return w.s.deploys.Hold(hostdeploy.ForMove(ctx), stack)
}

// Tell records how a step ended in the audit log, in the name of whoever started
// the move, and alerts when the move needs a person.
func (w moveWork) Tell(m moves.Move, step string, why *moves.Reason) {
	host := m.To.ID
	switch step {
	case moves.Survey, moves.Down, "cancel", moves.BackOpen:
		host = m.From.ID
	}
	e := audit.Entry{Time: time.Now(), Actor: m.By.Name, Via: m.By.Via, Action: "stack.move." + step, Object: m.Stack, Stack: m.Stack, Host: host,
		Result: audit.ResultAccepted, Status: http.StatusOK, Op: m.ID}
	if why != nil {
		e.Result, e.Status, e.Options = audit.ResultInvalid, http.StatusConflict, []string{why.Code}
	}
	if w.s.audit != nil {
		w.s.audit.Record(e)
	}
	if why == nil || w.s.webhooks == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	target := webhooks.Resource{ID: hostTargetID(m.From.ID), Name: m.From.Name, Kind: "host"}
	if m.From.ID == hostdeploy.LocalHost {
		target = webhooks.Resource{ID: (&webhookDispatcher{s: w.s}).localTargetID(), Kind: "local"}
	}
	if err := w.s.webhooks.Publish(ctx, webhooks.Event{ID: webhooks.NewOperationID(), SchemaVersion: 1, Type: webhooks.MoveWaiting, OccurredAt: time.Now(),
		Stack:  webhooks.Resource{ID: m.StackID, Name: m.Stack, Kind: "stack"},
		Source: webhooks.Resource{Kind: "unknown"}, Target: target, Action: "move", Reason: why.Code}); err != nil {
		log.Print("A move that waits could not be published; its page shows it")
	}
}
