package webhooks

import (
	"context"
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
