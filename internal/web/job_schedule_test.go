package web

import (
	"bytes"
	"net/url"
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

// A job's line says what the Backups tab saved, for that job only.
func TestJobScheduleOfTheBackupsTab(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.Webhooks, r.handler.Triggers = svc, &backupFixtureDispatcher{}
	backupRecipe(t, r).Jobs(t, "backup")
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	of := func() jobSchedule { return deployedJobs{r.handler}.schedule(t.Context(), st) }
	if got := of(); got != (jobSchedule{}) {
		t.Fatalf("none saved: %+v", got)
	}
	oldSchedule(t, r, svc, "backup")
	form := url.Values{"job": {"backup"}, "at": {"03:00"}, "zone": {"Europe/London"}, "max_age_hours": {"36"}}
	if w := r.post("/web/stacks/local/web/backups", form); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	got := of()
	if got.job != "backup" || got.words != "daily at 03:00 (Europe/London)" || got.off != "" || got.next.Format("15:04") != "03:00" || got.next.Location().String() != "Europe/London" {
		t.Fatalf("saved: %+v", got)
	}
}
