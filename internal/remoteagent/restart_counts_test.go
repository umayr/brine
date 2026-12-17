package remoteagent

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agentclient"
)

type restartClient struct {
	fakeClient
	optedIn []bool
	plain   int
}

func (c *restartClient) Inventory(ctx context.Context, e string, cur *string, l int) (agentclient.InventoryPage, error) {
	c.plain++
	return c.fakeClient.Inventory(ctx, e, cur, l)
}
func (c *restartClient) InventoryWithRestartCounts(_ context.Context, _ string, _ *string, _ int) (agentclient.InventoryPage, error) {
	c.optedIn = append(c.optedIn, true)
	p := c.pages[c.calls]
	c.calls++
	return p, nil
}

func TestInventoryWithRestartCountsStopsOptingInAfterFallback(t *testing.T) {
	next, next2 := "n1", "n2"
	c := &restartClient{fakeClient: fakeClient{epoch: "e", pages: []agentclient.InventoryPage{
		{Items: []agentclient.InventoryItem{{ID: "a", RestartReported: true}}, NextCursor: &next},
		{Items: []agentclient.InventoryItem{{ID: "b"}}, NextCursor: &next2, RestartFallback: "limit"},
		{Items: []agentclient.InventoryItem{{ID: "c"}}},
	}}}
	s := &Session{client: c, epoch: "e"}
	items, err := s.InventoryWithRestartCounts(context.Background(), 3)
	if err != nil || len(items) != 3 {
		t.Fatal(items, err)
	}
	if len(c.optedIn) != 2 || c.plain != 1 {
		t.Fatalf("opt-in after a fallback: opted=%d plain=%d", len(c.optedIn), c.plain)
	}
	if !items[0].RestartReported || items[1].RestartReported || items[2].RestartReported {
		t.Fatalf("reporting flags: %+v", items)
	}
}

func TestPlainInventoryNeverOptsIn(t *testing.T) {
	c := &restartClient{fakeClient: fakeClient{epoch: "e", pages: []agentclient.InventoryPage{{Items: []agentclient.InventoryItem{{ID: "a"}}}}}}
	s := &Session{client: c, epoch: "e"}
	if _, err := s.Inventory(context.Background(), 1); err != nil || len(c.optedIn) != 0 || c.plain != 1 {
		t.Fatal(err, c.optedIn, c.plain)
	}
}

func TestRestartInventoryWithoutCapabilityIsPlain(t *testing.T) {
	c := &fakeClient{epoch: "e", pages: []agentclient.InventoryPage{{Items: []agentclient.InventoryItem{{ID: "a"}}}}}
	s := &Session{client: c, epoch: "e"}
	items, err := s.InventoryWithRestartCounts(context.Background(), 1)
	if err != nil || len(items) != 1 || items[0].RestartReported {
		t.Fatal(items, err)
	}
}
