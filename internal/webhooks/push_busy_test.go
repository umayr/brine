package webhooks

import (
	"context"
	"errors"
	"testing"
)

type deferredPush struct {
	anyPush
	owed []string
}

func (d *deferredPush) Deferred(_ context.Context, t Trigger) { d.owed = append(d.owed, t.StackID) }

// A delivery refused as busy is told to the dispatcher, which owes it a pass.
func TestBusyPushIsDeferred(t *testing.T) {
	ctx := context.Background()
	s := testService(t, 10)
	trigger, _, err := s.SaveTrigger(ctx, Trigger{Name: "push", StackID: "demo", TargetID: "local", Action: ActionGitPush, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	_, _, key, err := s.triggerKey(ctx, trigger.ID)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"ref":"refs/heads/main","repository":{}}`)
	d := &deferredPush{}
	send := func(delivery string) error {
		_, _, err := s.acceptPush(ctx, trigger.ID, "push", delivery, PushSignature(key, body), body, d)
		return err
	}
	if err := send("one"); err != nil || len(d.owed) != 0 {
		t.Fatal(err, d.owed)
	}
	if err := send("two"); !errors.Is(err, ErrBusy) || len(d.owed) != 1 || d.owed[0] != "demo" {
		t.Fatal(err, d.owed)
	}
}
