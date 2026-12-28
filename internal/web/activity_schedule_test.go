package web

import (
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// A scheduled run is called that, and one that sent a deploy is listed once.
func TestActivityNamesAScheduledRunOnce(t *testing.T) {
	t.Parallel()
	deploy := deployAt("web", "this machine", "up", "succeeded", time.Hour).Record
	deploy.Actor = "schedule: nightly"
	schedule := webhooks.Trigger{Name: "nightly", Action: "deploy", Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}}
	ran := webhooks.IncomingRequest{ID: "one", Binding: schedule, Status: "completed", Outcome: "success", CreatedAt: attentionNow, Deploy: &webhooks.DeployRef{Stack: "web", ID: deploy.RequestID}}
	refused := webhooks.IncomingRequest{ID: "two", Binding: schedule, Status: "rejected", CreatedAt: attentionNow}

	records := oncePerRun(append(
		deployRecords([]*hostdeploy.Record{deploy}, func(string) string { return "this machine" }, recordHref, attentionNow, time.Hour),
		webhookRecords([]webhooks.IncomingRequest{ran, refused}, activityNames{})...))
	if len(records) != 2 {
		t.Fatalf("records: %+v", records)
	}
	for _, r := range records {
		if r.Source != "Schedule" || r.Actor != "schedule: nightly" {
			t.Errorf("%s: source %q actor %q", r.RecordKind, r.Source, r.Actor)
		}
	}
}
