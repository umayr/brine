package server

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/webhooks"
)

// moveWork is what a stack's move asks of Brine.
type moveWork struct {
	deploys.MoveWork
	s *Server
}

var _ moves.Work = moveWork{}

// Tell records how a step ended in the audit log, in the name of whoever started
// the move, and alerts when the move needs a person.
func (w moveWork) Tell(m moves.Move, step moves.Step, why *moves.Reason) {
	host := m.To.ID
	switch step {
	case moves.Survey, moves.Down, moves.Unlock, moves.BackOpen:
		host = m.From.ID
	}
	e := audit.Entry{Time: time.Now(), Actor: m.By.Name, Via: m.By.Via, Action: "stack.move." + string(step), Object: m.Name, Stack: m.Name, StackID: m.Stack, Host: host,
		Result: audit.ResultAccepted, Status: http.StatusOK, Op: m.ID}
	if why != nil {
		e.Result, e.Status, e.Options = audit.ResultInvalid, http.StatusConflict, []string{why.Code}
	}
	w.s.audit.Record(e)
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
		Stack:  webhooks.Resource{ID: m.Identity, Name: m.Name, Kind: "stack"},
		Source: webhooks.Resource{Kind: "unknown"}, Target: target, Action: "move", Reason: why.Code}); err != nil {
		log.Print("A move that waits could not be published; its page shows it")
	}
}
