package hosttest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// NotMoving is the answer for a stack that is not being moved.
func NotMoving(store.StackID) error { return nil }

// Requests is what a service that sends requests to dir is made of, for stacks
// that are always there, need nobody's approval and are not being moved.
func Requests(dir hostdeploy.Directory, records *hostdeploy.Store) hostdeploy.Deps {
	return hostdeploy.Deps{
		Dir: dir, Store: records, Agents: noAgents{}, Moving: NotMoving,
		Known:           func(id store.StackID) (*store.Stack, error) { return Stack(id, time.Time{}), nil },
		StackState:      func() (string, error) { return "", nil },
		Approval:        func(store.StackID) (*store.Approval, error) { return nil, nil },
		Changers:        func(store.StackID) ([]string, error) { return nil, nil },
		ChangesDeployed: func(store.StackID, time.Time) error { return nil },
		Current: func(context.Context, store.StackID) (hostdeploy.Source, string, error) {
			return hostdeploy.Source{}, "", nil
		},
		Moved: func(store.StackID, string) string { return "" },
	}
}

type noAgents struct{}

func (noAgents) AgentUnseen(store.StackID) (bool, error)        { return false, nil }
func (noAgents) SourceMoved(store.StackID) (bool, error)        { return false, nil }
func (noAgents) SourceRestored(store.StackID) (bool, error)     { return false, nil }
func (noAgents) SourceProposed(store.StackID) (bool, error)     { return false, nil }
func (noAgents) AgentSourceSeen(store.StackID, time.Time) error { return nil }

// Requester is a service made of Requests.
func Requester(t testing.TB, dir hostdeploy.Directory, records *hostdeploy.Store) *hostdeploy.Service {
	t.Helper()
	s, err := hostdeploy.New(Requests(dir, records))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var recordSeq atomic.Int64

// RevID is a made-up revision of a deploy record.
func RevID(n int) string { return strings.Repeat(fmt.Sprintf("%x", n), 64) }

// Record is a deploy record sent ago before now, as the service saves it.
func Record(host string, action hostdeploy.Action, outcome hostdeploy.Outcome, source, rev string, ago time.Duration, result string) *hostdeploy.Record {
	sent := time.Now().UTC().Add(-ago)
	rec := &hostdeploy.Record{
		Version: 1, RequestID: fmt.Sprintf("%032x", recordSeq.Add(1)), Stack: "demo", StackID: "demo", Host: host, Action: action,
		CreatedAt: sent.Add(-time.Minute), SentAt: &sent, Source: source, Revision: rev,
		State: hostdeploy.StateRecorded, Outcome: outcome,
	}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	if result != "" {
		rec.Result = json.RawMessage(result)
	}
	return rec
}

// Stack is a stack made at born, whose ID is its name.
func Stack(id store.StackID, born time.Time) *store.Stack {
	return &store.Stack{ID: id, Name: string(id), CreatedAt: born}
}
