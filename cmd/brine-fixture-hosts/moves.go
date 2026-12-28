package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// fixtureMoves pairs four hosts whose data is in memory. "notes" moves from
// attic to barn, the first copy of "wiki" from cabin to dock arrives changed, and
// "ledger" on dock cannot move to cabin.
func fixtureMoves(d *web.Deps) (func(), error) {
	stacks, dir := d.Stacks, d.DataDir
	lab, err := hosttest.NewLab(filepath.Join(dir, "lab"))
	if err != nil {
		return nil, err
	}
	work := &fixtureMove{stacks: stacks, hosts: map[string]*hosttest.MoveHost{}, clients: map[string]agentapi.HostServiceClient{}, sent: map[string]*hostdeploy.Record{}}
	stops := []func(){lab.Close}
	stop := func() {
		for _, stop := range slices.Backward(stops) {
			stop()
		}
	}
	for host, stack := range map[string]string{"attic": "notes", "barn": "", "cabin": "wiki", "dock": "ledger"} {
		h := &hosttest.MoveHost{Data: map[string][]byte{}, Pause: 20 * time.Millisecond, Survey: &agentapi.MoveSurvey{}}
		client, end, err := h.Dial()
		if err != nil {
			stop()
			return nil, err
		}
		stops = append(stops, end)
		if _, err := lab.Pair(host, deploy, &hosttest.Service{Description: describe("Debian 12", 4, 8*gib, engDocker, "27.3.1", "docker-"+host), Engine: hosttest.NewEngine("docker-" + host)}); err != nil {
			stop()
			return nil, err
		}
		list := lab.Manager().List()
		id := ""
		for _, paired := range list {
			if paired.Name == host {
				id = paired.ID
			}
		}
		work.hosts[id], work.clients[id] = h, client
		if stack == "" {
			continue
		}
		var made *store.Stack
		if made, err = stacks.Create(stack, "// synthetic\n"); err == nil {
			err = stacks.SetHost(made.ID, id)
		}
		if err != nil {
			stop()
			return nil, err
		}
		h.Runs = host != "dock" // which wiki moves to
		h.Data = map[string][]byte{stack + "_db": bytes.Repeat([]byte("synthetic "), 9000), "data/uploads": bytes.Repeat([]byte("file"), 1500)}
		for _, item := range [][2]string{{"volume", stack + "_db"}, {"folder", "data/uploads"}} {
			size, files := uint64(len(h.Data[item[1]])), uint64(12)
			h.Survey.Items = append(h.Survey.Items, &agentapi.MoveItem{Kind: item[0], Name: item[1], SizeBytes: &size, FileCount: &files})
		}
		h.Survey.Reasons = []*agentapi.MoveReason{{Code: "snapshots_stay", Warning: true, Detail: "the 2 snapshots of this stack stay on this host"}}
		switch host {
		case "dock":
			h.Spoil = 1
			h.Survey.Reasons = append(h.Survey.Reasons, &agentapi.MoveReason{Code: "volume_not_owned", Resource: &agentapi.DeployResource{Kind: "volume", Name: "shared_books"}, Detail: "the stack uses a volume that is not its own", Remedy: "copy it by hand"})
		case "cabin":
			h.Stops = []*agentapi.MoveReason{{Code: "port_in_use", Detail: "port 8080 is in use by another program", Remedy: "free the port"}}
		}
	}
	d.Paired, d.Pairing = lab.Manager(), lab.Manager()
	d.Moves = moves.Open(filepath.Join(dir, "moves"), work)
	if err := fixtureDeploys(d, &deploys.Hosts{Paired: lab.Manager()}, dir); err != nil {
		stop()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	go d.Moves.Run(ctx)
	stops = append(stops, cancel)
	return stop, nil
}

// fixtureMove is what a move asks of Brine, without a deploy service.
type fixtureMove struct {
	stacks  *store.FSStore
	hosts   map[string]*hosttest.MoveHost
	clients map[string]agentapi.HostServiceClient
	mu      sync.Mutex
	sent    map[string]*hostdeploy.Record
}

func (f *fixtureMove) Client(host string) (agentapi.HostServiceClient, error) {
	if c := f.clients[host]; c != nil {
		return c, nil
	}
	return nil, hosts.ErrNotFound
}

func (f *fixtureMove) Against(context.Context, moves.Move) ([]moves.Reason, bool) { return nil, true }

func (f *fixtureMove) Survey(_ context.Context, m moves.Move, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error) {
	survey := f.hosts[m.From.ID].Survey
	measuring(survey.Items[0])
	time.Sleep(time.Second)
	return survey, nil
}

func (f *fixtureMove) Check(_ context.Context, m moves.Move, _ *agentapi.MoveSurvey) (*agentapi.MoveTarget, error) {
	return &agentapi.MoveTarget{Reasons: f.hosts[m.To.ID].Stops}, nil
}

func (f *fixtureMove) Down(_ context.Context, _ moves.Move, host string, planned func(string) error) error {
	f.mu.Lock()
	id := fmt.Sprintf("%032x", len(f.sent)+1)
	f.sent[id] = &hostdeploy.Record{RequestID: id, State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded}
	f.mu.Unlock()
	if err := planned(id); err != nil {
		return err
	}
	h := f.hosts[host]
	h.Lock()
	defer h.Unlock()
	h.Runs = false
	return nil
}

func (f *fixtureMove) Record(_ store.StackID, request string) (*hostdeploy.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec := f.sent[request]; rec != nil {
		return rec, nil
	}
	return nil, hostdeploy.ErrNotFound
}

func (f *fixtureMove) Settled(_ context.Context, stack store.StackID, request string) (*hostdeploy.Record, error) {
	return f.Record(stack, request)
}

func (f *fixtureMove) Claim(_ moves.Move, _ string, take func() error) error { return take() }

func (f *fixtureMove) Target(stack store.StackID) (string, error) {
	st, err := f.stacks.Get(stack)
	if err != nil {
		return "", err
	}
	return st.Host, nil
}

func (f *fixtureMove) SetTarget(_ context.Context, m moves.Move, host string) error {
	return f.stacks.SetHost(m.Stack, host)
}

func (f *fixtureMove) Hold(context.Context, store.StackID) (func(), error) { return func() {}, nil }
func (f *fixtureMove) Tell(moves.Move, moves.Step, *moves.Reason)          {}
