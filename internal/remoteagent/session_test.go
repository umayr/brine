package remoteagent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/targetregistry"
)

type fakeClient struct {
	epoch  string
	err    error
	closed atomic.Int32
	pages  []agentclient.InventoryPage
	calls  int
	logs   func(context.Context) error
}

func (c *fakeClient) Session(context.Context) (string, error) { return c.epoch, c.err }
func (c *fakeClient) Close() error                            { c.closed.Add(1); return nil }
func (c *fakeClient) Inventory(_ context.Context, e string, _ *string, _ int) (agentclient.InventoryPage, error) {
	if e != c.epoch {
		panic("wrong epoch")
	}
	p := c.pages[c.calls]
	c.calls++
	return p, nil
}
func (c *fakeClient) Inspect(context.Context, string, string) (agentclient.InspectResult, error) {
	return agentclient.InspectResult{}, c.err
}
func (c *fakeClient) Logs(ctx context.Context, _ string, _ string, _ agentclient.LogOptions, _ func(context.Context, agentclient.LogEvent) error) error {
	if c.logs != nil {
		return c.logs(ctx)
	}
	return c.err
}

func TestOpenRefusesNonHTTPSRecord(t *testing.T) {
	for _, r := range []targetregistry.Record{{}, {ID: "ssh-box", Revision: 1}} {
		if s, err := Open(context.Background(), r, Config{}); err == nil || s != nil {
			t.Fatal("record without a pinned HTTPS address opened", err)
		}
	}
}

func TestComposition(t *testing.T) {
	c := &fakeClient{epoch: "epoch"}
	next := "next"
	c.pages = []agentclient.InventoryPage{{Items: []agentclient.InventoryItem{{ID: "a"}}, NextCursor: &next}, {Items: []agentclient.InventoryItem{{ID: "b"}}}}
	s := &Session{client: c, epoch: "epoch"}
	items, err := s.Inventory(context.Background(), 2)
	if err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	s.Close()
	s.Close()
	if c.closed.Load() != 1 {
		t.Fatal("not closed once")
	}
}

func TestCursorFailureClosesSession(t *testing.T) {
	c := &fakeClient{epoch: "epoch"}
	next := "cursor"
	c.pages = []agentclient.InventoryPage{{NextCursor: &next}, {NextCursor: &next}}
	s := &Session{client: c, epoch: "epoch"}
	if items, err := s.Inventory(context.Background(), 2); !errors.Is(err, ErrInventoryLimit) || items != nil || c.closed.Load() != 1 {
		t.Fatal("cursor failure", items, err)
	}
}

func TestInventoryOrderingAndLimit(t *testing.T) {
	for _, id := range []string{"a", "0"} {
		t.Run(id, func(t *testing.T) {
			next := "next"
			c := &fakeClient{epoch: "epoch", pages: []agentclient.InventoryPage{{Items: []agentclient.InventoryItem{{ID: "a"}}, NextCursor: &next}, {Items: []agentclient.InventoryItem{{ID: id}}}}}
			s := &Session{client: c, epoch: "epoch"}
			items, err := s.Inventory(context.Background(), 2)
			if err == nil || items != nil || c.closed.Load() != 1 {
				t.Fatal("ordering accepted", items, err)
			}
		})
	}
	c := &fakeClient{}
	s := &Session{client: c}
	if _, err := s.Inventory(context.Background(), 0); err == nil || c.closed.Load() != 1 {
		t.Fatal("invalid limit did not retire")
	}
}

func TestLogsCancellation(t *testing.T) {
	started := make(chan struct{})
	c := &fakeClient{logs: func(ctx context.Context) error { close(started); <-ctx.Done(); return ctx.Err() }}
	s := &Session{client: c, epoch: "epoch"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Logs(ctx, "id", agentclient.LogOptions{}, nil) }()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || c.closed.Load() != 1 {
		t.Fatal("cancellation", err)
	}
}
