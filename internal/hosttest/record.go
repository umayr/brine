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
func NotMoving(string) error { return nil }

// Requests is what a service that sends requests to dir is made of, for stacks
// that are always there, need nobody's approval and are not being moved.
func Requests(dir hostdeploy.Directory, records *hostdeploy.Store) hostdeploy.Deps {
	return hostdeploy.Deps{
		Dir: dir, Store: records, Agents: noAgents{}, Moving: NotMoving,
		Known:           func(string) (time.Time, error) { return time.Time{}, nil },
		StackState:      func() (string, error) { return "", nil },
		Approval:        func(string) (*store.Approval, error) { return nil, nil },
		Changers:        func(string) ([]string, error) { return nil, nil },
		ChangesDeployed: func(string, time.Time) error { return nil },
		Current:         func(context.Context, string) (hostdeploy.Source, string, error) { return hostdeploy.Source{}, "", nil },
		Moved:           func(string, string) string { return "" },
	}
}

type noAgents struct{}

func (noAgents) AgentUnseen(string) (bool, error)        { return false, nil }
func (noAgents) SourceMoved(string) (bool, error)        { return false, nil }
func (noAgents) SourceRestored(string) (bool, error)     { return false, nil }
func (noAgents) AgentSourceSeen(string, time.Time) error { return nil }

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
		Version: 1, RequestID: fmt.Sprintf("%032x", recordSeq.Add(1)), Stack: "demo", Host: host, Action: action,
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
