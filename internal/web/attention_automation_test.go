package web

import (
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

func TestAttentionSaysStorageIsFailing(t *testing.T) {
	t.Parallel()
	for health, want := range map[webhooks.Health]int{
		{Incoming: "running", Delivery: "running"}: 0,
		{Incoming: "failing", Delivery: "running"}: 1,
		{Incoming: "failing", Delivery: "failing"}: 2,
		// Unreadable triggers do not hide it.
		{Incoming: "failing"}: 1,
	} {
		items := triggerAttention(attentionInput{Automation: health})
		if len(items) != want {
			t.Errorf("%+v: %+v", health, items)
		}
	}
	if items := triggerAttention(attentionInput{Automation: webhooks.Health{Incoming: "failing"}, TriggersUnavailable: true}); len(items) != 2 {
		t.Errorf("%+v", items)
	}
}
