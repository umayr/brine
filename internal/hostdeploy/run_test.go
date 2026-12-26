package hostdeploy

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

func seqs(events []*agentapi.DeployEvent) (out []uint64) {
	for _, e := range events {
		out = append(out, e.GetSeq())
	}
	return out
}

func TestRunKeepsEventsWithinTheirTotalSize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newRun("web", "r1")
	// Three of these fit in what is kept, and four do not.
	event := func(seq uint64) *agentapi.DeployEvent {
		return &agentapi.DeployEvent{Seq: seq, Detail: strings.Repeat("x", maxEventBytes*3/10)}
	}
	for seq := range uint64(3) {
		run.add(event(seq + 1))
	}
	early := run.Wait(ctx, 0)
	if got := seqs(early.Events); !slices.Equal(got, []uint64{1, 2, 3}) || early.Next != 3 {
		t.Fatalf("kept %v, next %d", got, early.Next)
	}
	run.add(event(4))
	run.add(event(5))

	// A reader that attaches late gets the newest, placed by the whole run.
	late := run.Wait(ctx, 0)
	if got := seqs(late.Events); !slices.Equal(got, []uint64{3, 4, 5}) || late.Next != 5 {
		t.Fatalf("late: %v, next %d", got, late.Next)
	}
	// One that had read some goes on from there.
	if got := seqs(run.Wait(ctx, early.Next).Events); !slices.Equal(got, []uint64{4, 5}) {
		t.Fatalf("from %d: %v", early.Next, got)
	}

	// One larger than all that is kept is not, and moves nothing.
	run.add(&agentapi.DeployEvent{Seq: 6, Detail: strings.Repeat("x", maxEventBytes)})
	run.add(&agentapi.DeployEvent{Seq: 7})
	next := run.Wait(ctx, late.Next)
	if got := seqs(next.Events); !slices.Equal(got, []uint64{7}) || next.Next != 6 {
		t.Fatalf("after one too large: %v, next %d", got, next.Next)
	}
	if got := seqs(run.Wait(ctx, 0).Events); !slices.Equal(got, []uint64{3, 4, 5, 7}) {
		t.Fatalf("kept %v", got)
	}
}
