package webhooks

import (
	"context"
	"errors"
	"testing"
)

type noRepository struct{ TriggerDispatcher }

func (noRepository) Matches(context.Context, Trigger, Push) (bool, error) { return false, nil }

// Whatever an authentic push event says, it is read, ignored or refused, and
// one for another repository starts nothing.
func FuzzPushEvent(f *testing.F) {
	s := testService(f, 10)
	ctx := context.Background()
	trigger, _, err := s.SaveTrigger(ctx, Trigger{Name: "push", StackID: "stack", TargetID: "target", Action: ActionGitPush, Enabled: true})
	if err != nil {
		f.Fatal(err)
	}
	_, _, key, err := s.triggerKey(ctx, trigger.ID)
	if err != nil {
		f.Fatal(err)
	}
	f.Add("push", "d1", []byte(`{"ref":"refs/heads/main","repository":{"clone_url":"https://git.example.com/a/b.git","ssh_url":"git@git.example.com:a/b.git"}}`))
	f.Add("push", "d2", []byte(`{"ref":"refs/tags/v1"}`))
	f.Add("ping", "", []byte(`{}`))
	f.Add("push", "../x", []byte(`[`))
	f.Fuzz(func(t *testing.T, event, delivery string, body []byte) {
		accepted, _, err := s.acceptPush(ctx, trigger.ID, event, delivery, PushSignature(key, body), body, noRepository{})
		if accepted.ID != "" {
			t.Fatalf("started: %+v %v", accepted, err)
		}
	})
}

type deferredPush struct {
	anyPush
	owed []string
}

func (d *deferredPush) Deferred(_ context.Context, t Trigger) { d.owed = append(d.owed, t.StackID) }

// A delivery refused as busy is told to the dispatcher, which owes it a pass.
func TestBusyPushIsDeferred(t *testing.T) {
	t.Parallel()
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
